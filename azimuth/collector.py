#!/usr/bin/env python3
"""
Azimuth deterministic collector and model-lineage tree compiler.

Zero LLM calls, zero SSH keys, zero cluster privileges.
Reads declarative YAML files (`tuneables.yaml`, `lineage.yaml`), optional
benchmark JSONL logs, optional inference router config, and optional Git
provenance (`snapshot.json`), polls allowlisted GitHub / Hugging Face APIs
with ETag caching, tracks per-source health and silent failures in SQLite,
and atomically writes:
  - <out-dir>/tree.json    (compiled parent-inherited lineage + hydrated metrics + scorecard)
  - <out-dir>/status.json  (per-source health, validation errors, silent-source states)
  - <out-dir>/intake.json  (new un-triaged items from watched sources)
  - <out-dir>/health.json  (lightweight health probe endpoint)

If `lineage.yaml` fails parsing or schema validation, any previously published
`tree.json` is preserved on disk while `status.json` and `health.json` report
the exact validation error and transition `overall` to `degraded`.
"""
from __future__ import annotations

import argparse
import datetime as dt
import html
import json
import os
import re
import signal
import sqlite3
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path
from typing import Any

import yaml

SCHEMA_VERSION = 1
DEFAULT_USER_AGENT = "azimuth/0.1 (+https://github.com/mattmartinez/azimuth)"
HTTP_TIMEOUT = 15

DEFAULT_GROUPS: list[list[Any]] = [
    [
        "Model & weights",
        [
            ["base", "Base model"],
            ["quant", "Quant"],
            ["format", "Format"],
        ],
    ],
    [
        "Engine",
        [
            ["build", "Build"],
            ["gpu", "GPU target"],
        ],
    ],
    [
        "Adapters & loops",
        [
            ["lora", "LoRA"],
            ["vector", "Control vector"],
            ["adapter", "Loop adapter"],
            ["passes", "Loop passes"],
            ["omega", "LoopCD omega"],
        ],
    ],
    [
        "Context & modalities",
        [
            ["context", "Max context"],
            ["kv", "KV dtype"],
            ["hostkv", "Host KV"],
            ["vision", "Vision"],
            ["gdn", "GDN state"],
        ],
    ],
    [
        "Cache & offload",
        [
            ["residency", "Expert residency"],
            ["cache", "Expert cache"],
            ["adaptive", "Adaptive cache"],
            ["ngram", "N-gram table"],
        ],
    ],
    [
        "Drafting",
        [
            ["draft", "Method"],
            ["tokens", "Draft tokens"],
        ],
    ],
    [
        "Sampling",
        [
            ["temp", "Temperature"],
            ["topk", "Top-k"],
            ["topp", "Top-p"],
            ["minp", "Min-p"],
            ["reason", "Reasoning loop"],
        ],
    ],
]

VALID_STEP_STATES = {"live", "sup", "testing", "planned"}
VALID_BRANCH_STATES = {"queued", "pruned", "testing"}
VALID_HOST_ROLES = {"workstation", "laptop"}
VALID_TIERS = {"active", "standby"}


class ValidationError(ValueError):
    """Raised when lineage.yaml fails structural or referential validation."""


def utcnow() -> dt.datetime:
    return dt.datetime.now(dt.timezone.utc)


def iso_now() -> str:
    return utcnow().strftime("%Y-%m-%dT%H:%M:%SZ")


def atomic_write_json(path: Path, payload: Any) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_suffix(path.suffix + ".tmp")
    tmp.write_text(json.dumps(payload, indent=2, sort_keys=False) + "\n", encoding="utf-8")
    os.replace(tmp, path)


def init_db(db_path: Path) -> sqlite3.Connection:
    db_path.parent.mkdir(parents=True, exist_ok=True)
    conn = sqlite3.connect(str(db_path))
    conn.row_factory = sqlite3.Row
    conn.executescript(
        """
        CREATE TABLE IF NOT EXISTS sources (
            source_id TEXT PRIMARY KEY,
            kind TEXT NOT NULL,
            target TEXT NOT NULL,
            etag TEXT,
            last_try TEXT,
            last_ok TEXT,
            last_item_seen TEXT,
            consecutive_failures INTEGER NOT NULL DEFAULT 0,
            last_error TEXT,
            state TEXT NOT NULL DEFAULT 'new',
            items_30d INTEGER NOT NULL DEFAULT 0
        );
        CREATE TABLE IF NOT EXISTS items (
            item_id TEXT PRIMARY KEY,
            source_id TEXT NOT NULL,
            kind TEXT NOT NULL,
            title TEXT NOT NULL,
            url TEXT NOT NULL,
            published_at TEXT,
            summary TEXT,
            priority_hits TEXT NOT NULL DEFAULT '[]',
            first_seen TEXT NOT NULL,
            triaged INTEGER NOT NULL DEFAULT 0,
            raw_json TEXT
        );
        CREATE INDEX IF NOT EXISTS idx_items_triaged ON items(triaged, first_seen);
        CREATE INDEX IF NOT EXISTS idx_items_source ON items(source_id, first_seen);
        CREATE TABLE IF NOT EXISTS hf_models (
            repo_id TEXT PRIMARY KEY,
            etag TEXT,
            fetched_at TEXT NOT NULL,
            base_models_json TEXT NOT NULL DEFAULT '[]',
            relation TEXT,
            license TEXT,
            pipeline_tag TEXT,
            tags_json TEXT NOT NULL DEFAULT '[]',
            quant_info_json TEXT NOT NULL DEFAULT '{}',
            summary TEXT
        );
        """
    )
    conn.commit()
    return conn


def http_get_json(
    url: str,
    etag: str | None = None,
    headers: dict[str, str] | None = None,
    user_agent: str = DEFAULT_USER_AGENT,
) -> tuple[int, Any, str | None]:
    req_headers = {"User-Agent": user_agent, "Accept": "application/json"}
    if etag:
        req_headers["If-None-Match"] = etag
    if headers:
        req_headers.update(headers)
    req = urllib.request.Request(url, headers=req_headers)
    try:
        with urllib.request.urlopen(req, timeout=HTTP_TIMEOUT) as resp:
            new_etag = resp.headers.get("ETag")
            body = resp.read().decode("utf-8", errors="replace")
            return resp.status, json.loads(body), new_etag
    except urllib.error.HTTPError as e:
        if e.code == 304:
            return 304, None, etag
        snippet = ""
        try:
            snippet = e.read().decode("utf-8", errors="replace")[:240].strip()
        except Exception:
            pass
        raise RuntimeError(f"HTTP {e.code}: {snippet or e.reason}") from e


def match_keywords(text: str, keywords: list[str]) -> list[str]:
    low = (text or "").lower()
    return [kw for kw in keywords if kw.lower() in low]


def fetch_github_tags(
    cfg: dict[str, Any],
    etag: str | None,
    user_agent: str = DEFAULT_USER_AGENT,
) -> tuple[int, list[dict[str, Any]], str | None]:
    repo = cfg["repo"]
    limit = int(cfg.get("limit", 15))
    url = f"https://api.github.com/repos/{repo}/tags?per_page={limit}"
    headers = {"Accept": "application/vnd.github+json"}
    token = os.environ.get("GITHUB_TOKEN")
    if token:
        headers["Authorization"] = f"Bearer {token}"
    status, data, new_etag = http_get_json(url, etag=etag, headers=headers, user_agent=user_agent)
    if status == 304 or not isinstance(data, list):
        return status, [], new_etag
    out = []
    for t in data:
        name = t.get("name")
        if not name:
            continue
        sha = ((t.get("commit") or {}).get("sha") or "")[:8]
        out.append(
            {
                "item_id": f"gh_tag:{repo}:{name}",
                "kind": "github_tag",
                "title": f"{repo} tag {name}",
                "url": f"https://github.com/{repo}/releases/tag/{name}",
                "published_at": None,
                "summary": f"commit={sha}",
            }
        )
    return status, out, new_etag


def fetch_github_releases(
    cfg: dict[str, Any],
    etag: str | None,
    user_agent: str = DEFAULT_USER_AGENT,
) -> tuple[int, list[dict[str, Any]], str | None]:
    repo = cfg["repo"]
    limit = int(cfg.get("limit", 10))
    url = f"https://api.github.com/repos/{repo}/releases?per_page={limit}"
    headers = {"Accept": "application/vnd.github+json"}
    token = os.environ.get("GITHUB_TOKEN")
    if token:
        headers["Authorization"] = f"Bearer {token}"
    status, data, new_etag = http_get_json(url, etag=etag, headers=headers, user_agent=user_agent)
    if status == 304 or not isinstance(data, list):
        return status, [], new_etag
    out = []
    for r in data:
        tag = r.get("tag_name") or str(r.get("id"))
        body = (r.get("body") or "").strip()
        out.append(
            {
                "item_id": f"gh_rel:{repo}:{tag}",
                "kind": "github_release",
                "title": f"{repo} {tag}"
                + (f" — {r.get('name')}" if r.get("name") and r.get("name") != tag else ""),
                "url": r.get("html_url") or f"https://github.com/{repo}/releases/tag/{tag}",
                "published_at": r.get("published_at") or r.get("created_at"),
                "summary": body[:600],
            }
        )
    return status, out, new_etag


def fetch_github_prs(
    cfg: dict[str, Any],
    etag: str | None,
    user_agent: str = DEFAULT_USER_AGENT,
) -> tuple[int, list[dict[str, Any]], str | None]:
    repo = cfg["repo"]
    limit = int(cfg.get("limit", 15))
    state = cfg.get("state", "all")
    url = f"https://api.github.com/repos/{repo}/pulls?state={state}&sort=updated&direction=desc&per_page={limit}"
    headers = {"Accept": "application/vnd.github+json"}
    token = os.environ.get("GITHUB_TOKEN")
    if token:
        headers["Authorization"] = f"Bearer {token}"
    status, data, new_etag = http_get_json(url, etag=etag, headers=headers, user_agent=user_agent)
    if status == 304 or not isinstance(data, list):
        return status, [], new_etag
    out = []
    for pr in data:
        num = pr.get("number")
        pr_state = "merged" if pr.get("merged_at") else (pr.get("state") or "open")
        body = (pr.get("body") or "").strip()
        out.append(
            {
                "item_id": f"gh_pr:{repo}:#{num}:{pr_state}",
                "kind": "github_pr",
                "title": f"{repo} #{num} [{pr_state}]: {pr.get('title') or ''}",
                "url": pr.get("html_url") or f"https://github.com/{repo}/pull/{num}",
                "published_at": pr.get("merged_at") or pr.get("updated_at") or pr.get("created_at"),
                "summary": body[:600],
            }
        )
    return status, out, new_etag


def fetch_hf_org(
    cfg: dict[str, Any],
    etag: str | None,
    user_agent: str = DEFAULT_USER_AGENT,
) -> tuple[int, list[dict[str, Any]], str | None]:
    author = cfg["author"]
    limit = int(cfg.get("limit", 15))
    qs = urllib.parse.urlencode(
        {"author": author, "sort": "lastModified", "direction": "-1", "limit": limit}
    )
    url = f"https://huggingface.co/api/models?{qs}"
    status, data, new_etag = http_get_json(url, etag=etag, user_agent=user_agent)
    if status == 304 or not isinstance(data, list):
        return status, [], new_etag
    out = []
    for m in data:
        mid = m.get("id") or m.get("modelId")
        if not mid:
            continue
        lm = m.get("lastModified") or m.get("createdAt") or ""
        tags = ", ".join((m.get("tags") or [])[:12])
        out.append(
            {
                "item_id": f"hf_model:{mid}",
                "kind": "hf_model",
                "title": mid,
                "url": f"https://huggingface.co/{mid}",
                "published_at": lm,
                "summary": f"downloads={m.get('downloads', 0)} likes={m.get('likes', 0)} tags=[{tags}]",
            }
        )
    return status, out, new_etag


HF_REPO_RE = re.compile(r"^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$")
HF_URL_RE = re.compile(r"^https?://huggingface\.co/([A-Za-z0-9._-]+/[A-Za-z0-9._-]+)(?:/|$|\?)")
QUANT_SCHEME_RE = re.compile(
    r"\b(UD-[A-Z0-9_]+|IQ\d_[A-Z0-9]+|Q\d_[A-Z0-9_]+|PQ\d_\d|PTQ\d_\d|NVFP4|MXFP8|FP8|BF16|FP16|EXL3|AWQ|GPTQ)\b",
    re.IGNORECASE,
)
SIGNAL_TAGS = {
    "abliterated",
    "uncensored",
    "derisked",
    "dwm",
    "baked-weights",
    "lora",
    "adapter",
    "ternary",
    "2-bit",
    "4-bit",
    "mtp",
    "dspark",
    "loop-transformer",
    "exl3",
    "mlx",
    "gguf",
    "ninfer",
}


def http_get_text(
    url: str,
    user_agent: str = DEFAULT_USER_AGENT,
    max_bytes: int = 12288,
) -> str | None:
    req = urllib.request.Request(url, headers={"User-Agent": user_agent})
    try:
        with urllib.request.urlopen(req, timeout=HTTP_TIMEOUT) as resp:
            return resp.read(max_bytes).decode("utf-8", errors="replace")
    except Exception:
        return None


def extract_readme_summary(readme: str | None) -> str:
    """Extract the first clean descriptive paragraph from a Hugging Face README.md."""
    if not readme:
        return ""
    text = readme.strip()
    if text.startswith("---"):
        parts = text.split("---", 2)
        if len(parts) == 3:
            text = parts[2]
    # Remove noisy HTML containers (tables, badges, sub-banners, headings, nav <p>)
    text = re.sub(r"<(table|script|style|sub|h[1-6])[\s\S]*?</\1>", "\n\n", text, flags=re.IGNORECASE)
    text = re.sub(r"<[^>]+>", " ", text)
    text = html.unescape(text).replace("\u00a0", " ")

    # Group into markdown paragraphs so soft-wrapped sentences stay intact
    blocks = re.split(r"\n\s*\n", text)
    for blk in blocks:
        kept_lines = []
        for raw_line in blk.splitlines():
            line = raw_line.strip()
            if not line:
                continue
            if line.startswith(("#", "```", "|", "![", "[![", "---", "***", ">")):
                continue
            kept_lines.append(line)
        if not kept_lines:
            continue
        clean = " ".join(kept_lines)
        clean = re.sub(r"\[([^\]]+)\]\([^)]+\)", r"\1", clean)
        clean = re.sub(r"[*_`]+", "", clean)
        clean = re.sub(r"\s+", " ", clean).strip()
        if len(clean) < 40:
            continue
        # Skip link navigation strips ("Demo | Examples | Docs" or "A · B · C · D")
        if clean.count(" | ") >= 2 or (clean.count(" · ") >= 3 and len(clean) < 160):
            continue
        # Skip ALL-CAPS decorative banners
        letters = [c for c in clean if c.isalpha()]
        if letters and sum(1 for c in letters if c.isupper()) / len(letters) > 0.78:
            continue
        return clean[:320].rstrip()
    return ""


def extract_hf_quant_info(meta: dict[str, Any]) -> dict[str, Any]:
    """Derive weight formats, quant schemes, file counts, and key tags from HF model metadata."""
    siblings = meta.get("siblings") or []
    card = meta.get("cardData") or {}
    all_tags = list(meta.get("tags") or []) + list(card.get("tags") or [])
    repo_id = str(meta.get("id") or meta.get("modelId") or "")

    formats: list[str] = []
    schemes: list[str] = []
    weight_files = 0
    sample_files: list[str] = []

    def add_unique(lst: list[str], val: str) -> None:
        if val not in lst:
            lst.append(val)

    for s in siblings:
        fn = str(s.get("rfilename") or "")
        low = fn.lower()
        if low.endswith(".gguf"):
            add_unique(formats, "GGUF")
            weight_files += 1
            if len(sample_files) < 6:
                sample_files.append(fn)
        elif low.endswith(".ninfer"):
            add_unique(formats, "NInfer")
            weight_files += 1
            if len(sample_files) < 6:
                sample_files.append(fn)
        elif low.endswith(".safetensors"):
            add_unique(formats, "safetensors")
            weight_files += 1
        for m in QUANT_SCHEME_RE.findall(fn):
            add_unique(schemes, m.upper() if len(m) <= 6 else m)

    tag_blob = " ".join([repo_id] + [str(t) for t in all_tags])
    for m in QUANT_SCHEME_RE.findall(tag_blob):
        add_unique(schemes, m.upper() if len(m) <= 6 else m)

    low_tags = {str(t).lower() for t in all_tags}
    if "exl3" in low_tags or "exl3" in repo_id.lower():
        add_unique(formats, "EXL3")
    if "mlx" in low_tags or "mlx" in repo_id.lower():
        add_unique(formats, "MLX")
    if "gguf" in low_tags:
        add_unique(formats, "GGUF")
    if "ninfer" in low_tags:
        add_unique(formats, "NInfer")

    key_tags = sorted(t for t in low_tags if t in SIGNAL_TAGS)
    return {
        "formats": formats[:6],
        "schemes": schemes[:10],
        "weight_files": weight_files,
        "sample_files": sample_files,
        "key_tags": key_tags,
    }


def _parse_hf_base_models(meta: dict[str, Any]) -> tuple[list[str], str | None]:
    """Return ordered direct parent repo IDs and base_model_relation from HF API payload."""
    card = meta.get("cardData") or {}
    raw_bm = card.get("base_model")
    parents: list[str] = []
    if isinstance(raw_bm, str) and HF_REPO_RE.match(raw_bm.strip()):
        parents.append(raw_bm.strip())
    elif isinstance(raw_bm, list):
        for item in raw_bm:
            if isinstance(item, str) and HF_REPO_RE.match(item.strip()):
                p = item.strip()
                if p not in parents:
                    parents.append(p)

    relation = card.get("base_model_relation")
    if isinstance(relation, str):
        relation = relation.strip().lower() or None
    else:
        relation = None

    for tag in meta.get("tags") or []:
        t = str(tag)
        if t.startswith("base_model:"):
            parts = t.split(":")
            if len(parts) == 3:
                rel_tag, parent_id = parts[1].strip().lower(), parts[2].strip()
                if HF_REPO_RE.match(parent_id) and parent_id not in parents:
                    parents.append(parent_id)
                if not relation and rel_tag:
                    relation = rel_tag
            elif len(parts) == 2:
                parent_id = parts[1].strip()
                if HF_REPO_RE.match(parent_id) and parent_id not in parents:
                    parents.append(parent_id)
    return parents, relation


def fetch_hf_model_record(
    conn: sqlite3.Connection,
    repo_id: str,
    skip_network: bool,
    user_agent: str = DEFAULT_USER_AGENT,
) -> dict[str, Any] | None:
    """Fetch and cache a single Hugging Face model card + quant metadata in SQLite."""
    row = conn.execute("SELECT * FROM hf_models WHERE repo_id = ?", (repo_id,)).fetchone()
    if skip_network:
        if not row:
            return None
        return {
            "repo_id": row["repo_id"],
            "url": f"https://huggingface.co/{row['repo_id']}",
            "base_models": json.loads(row["base_models_json"] or "[]"),
            "relation": row["relation"],
            "license": row["license"],
            "pipeline_tag": row["pipeline_tag"],
            "tags": json.loads(row["tags_json"] or "[]"),
            "quant": json.loads(row["quant_info_json"] or "{}"),
            "summary": row["summary"] or "",
        }

    etag = row["etag"] if row else None
    api_url = f"https://huggingface.co/api/models/{urllib.parse.quote(repo_id, safe='/')}"
    try:
        status, meta, new_etag = http_get_json(api_url, etag=etag, user_agent=user_agent)
        if status == 304 and row:
            return {
                "repo_id": row["repo_id"],
                "url": f"https://huggingface.co/{row['repo_id']}",
                "base_models": json.loads(row["base_models_json"] or "[]"),
                "relation": row["relation"],
                "license": row["license"],
                "pipeline_tag": row["pipeline_tag"],
                "tags": json.loads(row["tags_json"] or "[]"),
                "quant": json.loads(row["quant_info_json"] or "{}"),
                "summary": row["summary"] or "",
            }
        if not isinstance(meta, dict):
            return None

        parents, relation = _parse_hf_base_models(meta)
        card = meta.get("cardData") or {}
        lic = card.get("license")
        if isinstance(lic, list):
            lic = ", ".join(str(x) for x in lic if x)
        lic_str = str(lic) if lic else None
        pipeline_tag = meta.get("pipeline_tag") or card.get("pipeline_tag")
        quant_info = extract_hf_quant_info(meta)

        readme_url = f"https://huggingface.co/{urllib.parse.quote(repo_id, safe='/')}/raw/main/README.md"
        summary = extract_readme_summary(http_get_text(readme_url, user_agent=user_agent))
        if not summary and row and row["summary"]:
            summary = row["summary"]

        now = iso_now()
        conn.execute(
            """
            INSERT INTO hf_models(repo_id, etag, fetched_at, base_models_json, relation,
                                  license, pipeline_tag, tags_json, quant_info_json, summary)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
            ON CONFLICT(repo_id) DO UPDATE SET
                etag=excluded.etag, fetched_at=excluded.fetched_at,
                base_models_json=excluded.base_models_json, relation=excluded.relation,
                license=excluded.license, pipeline_tag=excluded.pipeline_tag,
                tags_json=excluded.tags_json, quant_info_json=excluded.quant_info_json,
                summary=excluded.summary
            """,
            (
                repo_id,
                new_etag,
                now,
                json.dumps(parents),
                relation,
                lic_str,
                str(pipeline_tag) if pipeline_tag else None,
                json.dumps(quant_info.get("key_tags") or []),
                json.dumps(quant_info),
                summary,
            ),
        )
        conn.commit()
        return {
            "repo_id": repo_id,
            "url": f"https://huggingface.co/{repo_id}",
            "base_models": parents,
            "relation": relation,
            "license": lic_str,
            "pipeline_tag": str(pipeline_tag) if pipeline_tag else None,
            "tags": quant_info.get("key_tags") or [],
            "quant": quant_info,
            "summary": summary,
        }
    except Exception:
        if row:
            return {
                "repo_id": row["repo_id"],
                "url": f"https://huggingface.co/{row['repo_id']}",
                "base_models": json.loads(row["base_models_json"] or "[]"),
                "relation": row["relation"],
                "license": row["license"],
                "pipeline_tag": row["pipeline_tag"],
                "tags": json.loads(row["tags_json"] or "[]"),
                "quant": json.loads(row["quant_info_json"] or "{}"),
                "summary": row["summary"] or "",
            }
        return None


def resolve_hf_lineage_map(
    conn: sqlite3.Connection,
    lineage: dict[str, Any],
    skip_network: bool,
    user_agent: str = DEFAULT_USER_AGENT,
    max_depth: int = 4,
) -> dict[str, list[dict[str, Any]]]:
    """
    Collect all hf_repo references from lineage.yaml and walk base_model
    recursively on Hugging Face (cached in SQLite) to build root->leaf chains.
    """
    seed_repos: set[str] = set()
    for fam in lineage.get("families") or []:
        if fam.get("hf_repo"):
            seed_repos.add(str(fam["hf_repo"]).strip())
        for step in fam.get("steps") or []:
            if step.get("hf_repo"):
                seed_repos.add(str(step["hf_repo"]).strip())
        for br in fam.get("branches") or []:
            if br.get("hf_repo"):
                seed_repos.add(str(br["hf_repo"]).strip())
            else:
                for ev in br.get("evidence") or []:
                    if isinstance(ev, dict) and ev.get("url"):
                        m = HF_URL_RE.match(str(ev["url"]).strip())
                        if m:
                            seed_repos.add(m.group(1))

    records: dict[str, dict[str, Any]] = {}
    queue: list[tuple[str, int]] = [(r, 0) for r in sorted(seed_repos)]
    seen: set[str] = set()
    while queue:
        rid, depth = queue.pop(0)
        if rid in seen or depth > max_depth:
            continue
        seen.add(rid)
        rec = fetch_hf_model_record(conn, rid, skip_network=skip_network, user_agent=user_agent)
        if not rec:
            continue
        records[rid] = rec
        if depth < max_depth:
            for parent in rec.get("base_models") or []:
                if parent not in seen:
                    queue.append((parent, depth + 1))

    chains: dict[str, list[dict[str, Any]]] = {}
    for rid in seed_repos:
        if rid not in records:
            continue
        chain: list[dict[str, Any]] = []
        visited_local: set[str] = set()
        cur: str | None = rid
        depth = 0
        while cur and cur not in visited_local and depth <= max_depth:
            visited_local.add(cur)
            rec = records.get(cur)
            if not rec:
                chain.append(
                    {
                        "repo_id": cur,
                        "url": f"https://huggingface.co/{cur}",
                        "relation": "root",
                        "license": None,
                        "tags": [],
                        "quant": {},
                        "summary": "",
                    }
                )
                break
            parents = rec.get("base_models") or []
            chain.append(
                {
                    "repo_id": rec["repo_id"],
                    "url": rec["url"],
                    "relation": rec.get("relation") or ("derived" if parents else "root"),
                    "license": rec.get("license"),
                    "tags": rec.get("tags") or [],
                    "quant": rec.get("quant") or {},
                    "summary": rec.get("summary") or "",
                }
            )
            cur = parents[0] if parents else None
            depth += 1
        chain.reverse()
        if chain:
            chain[0]["relation"] = "root"
        chains[rid] = chain
    return chains


def poll_sources(
    conn: sqlite3.Connection,
    tuneables: dict[str, Any],
    seed: bool,
    skip_network: bool,
    user_agent: str = DEFAULT_USER_AGENT,
) -> dict[str, Any]:
    now = iso_now()
    keywords = tuneables.get("priority_keywords") or []
    sources_cfg = tuneables.get("sources") or {}

    jobs: list[tuple[str, str, str, dict[str, Any], Any]] = []
    for c in sources_cfg.get("github_tags") or []:
        jobs.append((c["id"], "github_tags", c["repo"], c, fetch_github_tags))
    for c in sources_cfg.get("github_releases") or []:
        jobs.append((c["id"], "github_releases", c["repo"], c, fetch_github_releases))
    for c in sources_cfg.get("github_prs") or []:
        jobs.append((c["id"], "github_prs", c["repo"], c, fetch_github_prs))
    for c in sources_cfg.get("hf_orgs") or []:
        jobs.append((c["id"], "hf_orgs", c["author"], c, fetch_hf_org))

    active_ids = {sid for sid, *_ in jobs}
    if active_ids:
        placeholders = ",".join("?" for _ in active_ids)
        conn.execute(
            f"DELETE FROM sources WHERE source_id NOT IN ({placeholders})",
            tuple(active_ids),
        )
        conn.commit()

    new_count_total = 0
    for sid, kind, target, cfg, fn in jobs:
        row = conn.execute("SELECT * FROM sources WHERE source_id = ?", (sid,)).fetchone()
        etag = row["etag"] if row else None
        prev_failures = row["consecutive_failures"] if row else 0
        prev_last_ok = row["last_ok"] if row else None
        prev_last_item = row["last_item_seen"] if row else None
        prev_state = row["state"] if row else "new"

        if skip_network:
            if not row:
                conn.execute(
                    "INSERT INTO sources(source_id, kind, target, state) VALUES (?, ?, ?, ?)",
                    (sid, kind, target, "skipped"),
                )
                conn.commit()
            continue

        # Respect needs_auth pause so expired keys don't trigger retry storms
        if prev_state == "needs_auth":
            conn.execute("UPDATE sources SET last_try = ? WHERE source_id = ?", (now, sid))
            conn.commit()
            continue

        try:
            status_code, fetched, new_etag = fn(cfg, etag, user_agent=user_agent)
            latest_item_ts = prev_last_item
            for item in fetched:
                text_blob = f"{item['title']} {item.get('summary', '')}"
                hits = match_keywords(text_blob, keywords)
                cur = conn.execute(
                    "SELECT 1 FROM items WHERE item_id = ?", (item["item_id"],)
                ).fetchone()
                if not cur:
                    conn.execute(
                        """
                        INSERT INTO items(item_id, source_id, kind, title, url, published_at, summary,
                                          priority_hits, first_seen, triaged, raw_json)
                        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
                        """,
                        (
                            item["item_id"],
                            sid,
                            item["kind"],
                            item["title"],
                            item["url"],
                            item.get("published_at"),
                            item.get("summary", ""),
                            json.dumps(hits),
                            now,
                            1 if seed else 0,
                            json.dumps(item),
                        ),
                    )
                    new_count_total += 1
                pub = item.get("published_at") or now
                if not latest_item_ts or pub > latest_item_ts:
                    latest_item_ts = pub

            # Silent-source detection (HTTP 200/304 with no items within quiet_after_days)
            state = "ok"
            quiet_days = int(cfg.get("quiet_after_days", 30))
            if latest_item_ts:
                try:
                    ts = dt.datetime.fromisoformat(latest_item_ts.replace("Z", "+00:00"))
                    if (utcnow() - ts).days > quiet_days:
                        state = "quiet"
                except ValueError:
                    pass

            conn.execute(
                """
                INSERT INTO sources(source_id, kind, target, etag, last_try, last_ok, last_item_seen,
                                    consecutive_failures, last_error, state)
                VALUES (?, ?, ?, ?, ?, ?, ?, 0, NULL, ?)
                ON CONFLICT(source_id) DO UPDATE SET
                    kind=excluded.kind, target=excluded.target, etag=excluded.etag,
                    last_try=excluded.last_try, last_ok=excluded.last_ok,
                    last_item_seen=excluded.last_item_seen, consecutive_failures=0,
                    last_error=NULL, state=excluded.state
                """,
                (sid, kind, target, new_etag, now, now, latest_item_ts, state),
            )
            conn.commit()
        except Exception as exc:
            err_str = str(exc)[:300]
            fails = prev_failures + 1
            if any(code in err_str for code in ("HTTP 401", "HTTP 402")):
                state = "needs_auth"
            elif "HTTP 403" in err_str and "rate limit" not in err_str.lower():
                state = "needs_auth"
            elif fails >= 3:
                state = "broken"
            else:
                state = "degraded"
            conn.execute(
                """
                INSERT INTO sources(source_id, kind, target, etag, last_try, last_ok, last_item_seen,
                                    consecutive_failures, last_error, state)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
                ON CONFLICT(source_id) DO UPDATE SET
                    kind=excluded.kind, target=excluded.target, last_try=excluded.last_try,
                    consecutive_failures=excluded.consecutive_failures,
                    last_error=excluded.last_error, state=excluded.state
                """,
                (sid, kind, target, etag, now, prev_last_ok, prev_last_item, fails, err_str, state),
            )
            conn.commit()

    cutoff = (utcnow() - dt.timedelta(days=30)).strftime("%Y-%m-%dT%H:%M:%SZ")
    source_rows = conn.execute("SELECT * FROM sources ORDER BY source_id").fetchall()
    sources_out = []
    overall = "ok"
    for r in source_rows:
        cnt30 = conn.execute(
            "SELECT COUNT(*) FROM items WHERE source_id = ? AND first_seen >= ?",
            (r["source_id"], cutoff),
        ).fetchone()[0]
        st = r["state"]
        if st in ("broken", "needs_auth"):
            overall = "degraded"
        elif st in ("degraded", "quiet") and overall == "ok":
            overall = "warning"
        sources_out.append(
            {
                "id": r["source_id"],
                "kind": r["kind"],
                "target": r["target"],
                "state": st,
                "last_try": r["last_try"],
                "last_ok": r["last_ok"],
                "last_item_seen": r["last_item_seen"],
                "consecutive_failures": r["consecutive_failures"],
                "last_error": r["last_error"],
                "items_30d": cnt30,
            }
        )

    pending_intake = conn.execute("SELECT COUNT(*) FROM items WHERE triaged = 0").fetchone()[0]
    return {
        "schema_version": SCHEMA_VERSION,
        "generated_at": now,
        "collector_last_run": now,
        "overall": overall,
        "validation_error": None,
        "new_items_this_run": new_count_total,
        "pending_intake_count": pending_intake,
        "seed_mode": seed,
        "sources": sources_out,
    }


def load_workbench_aggregates(results_path: Path) -> dict[str, dict[str, Any]]:
    """Aggregate measured benchmark scenarios per model directly from results.jsonl."""
    if not results_path.exists():
        return {}
    by_model: dict[str, dict[str, dict[str, Any]]] = {}
    for line in results_path.read_text(encoding="utf-8").splitlines():
        line = line.strip()
        if not line:
            continue
        try:
            rec = json.loads(line)
        except json.JSONDecodeError:
            continue
        model = rec.get("model")
        scen = rec.get("scenario")
        if not model or not scen:
            continue
        by_model.setdefault(model, {})[scen] = rec

    agg: dict[str, dict[str, Any]] = {}
    for model, scens in by_model.items():
        total_wall = 0.0
        tok_rates: list[float] = []
        cache_rates: list[float] = []
        passed = 0
        total = len(scens)
        fps = 0
        turns = 0
        per_scen: dict[str, Any] = {}
        for sname, rec in sorted(scens.items()):
            wall = float(rec.get("wall_s") or rec.get("wall_seconds") or 0.0)
            total_wall += wall
            tps = rec.get("tok_per_s") or rec.get("decode_tok_s")
            if isinstance(tps, (int, float)) and tps > 0:
                tok_rates.append(float(tps))
            cr = rec.get("cache_hit_pct")
            if isinstance(cr, (int, float)):
                cache_rates.append(float(cr))
            turns += int(rec.get("turns") or 0)
            if sname.startswith("R"):
                found = rec.get("bugs_found")
                expected = rec.get("bugs_total")
                ok = found is not None and expected is not None and int(found) == int(expected)
                fp = int(rec.get("false_positives") or 0)
                fps += fp
                per_scen[sname] = {
                    "wall_s": round(wall, 2),
                    "bugs": f"{found}/{expected}" if found is not None else None,
                    "fps": fp,
                    "pass": ok,
                }
            else:
                ok = bool(rec.get("plan_pass"))
                per_scen[sname] = {"wall_s": round(wall, 2), "pass": ok}
            if ok:
                passed += 1
        agg[model] = {
            "scenarios_passed": f"{passed}/{total}",
            "total_wall_s": round(total_wall, 1),
            "avg_tok_s": round(sum(tok_rates) / len(tok_rates), 1) if tok_rates else None,
            "avg_cache_pct": round(sum(cache_rates) / len(cache_rates), 1) if cache_rates else None,
            "false_positives": fps,
            "total_turns": turns,
            "scenarios": per_scen,
        }
    return agg


def parse_router_config(router_conf: Path) -> tuple[dict[str, dict[str, str]], dict[str, str]]:
    """
    Extract live per-model effective settings (merged with `[*]`) from a
    systemd drop-in or INI preset file such as `profile-router.conf`.
    """
    if not router_conf.exists():
        return {}, {}
    text = router_conf.read_text(encoding="utf-8")

    meta: dict[str, str] = {}
    bin_match = re.search(r"ninfer-serve-([0-9]{4}-[0-9]{2}-[0-9]{2}\.\d+)(?:-([a-zA-Z0-9]+))?", text)
    if bin_match:
        meta["build_tag"] = bin_match.group(1)
        if bin_match.group(2):
            meta["gpu_target"] = bin_match.group(2).upper()

    lines: list[str] = []
    echo_matches = re.findall(r'echo "([^"]*)"', text)
    if echo_matches:
        lines = echo_matches
    else:
        lines = text.splitlines()

    defaults: dict[str, str] = {}
    raw_sections: dict[str, dict[str, str]] = {}
    cur_name: str | None = None
    for raw in lines:
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        if line.startswith("[") and line.endswith("]"):
            cur_name = line[1:-1].strip()
            if cur_name != "*" and cur_name not in raw_sections:
                raw_sections[cur_name] = {}
        elif "=" in line and cur_name is not None:
            k, v = [p.strip() for p in line.split("=", 1)]
            if cur_name == "*":
                defaults[k] = v
            else:
                raw_sections[cur_name][k] = v

    merged: dict[str, dict[str, str]] = {}
    for mid, overrides in raw_sections.items():
        eff = dict(defaults)
        eff.update(overrides)
        merged[mid] = eff
    return merged, meta


def _parse_int(val: Any) -> int | None:
    m = re.search(r"-?\d+", str(val).replace(",", ""))
    return int(m.group(0)) if m else None


def _parse_float(val: Any) -> float | None:
    m = re.search(r"-?\d+(?:\.\d+)?", str(val).replace(",", ""))
    return float(m.group(0)) if m else None


def _norm_bool(val: Any) -> bool | None:
    s = str(val).strip().lower()
    if s in ("on", "true", "yes", "1", "enabled"):
        return True
    if s in ("off", "false", "no", "0", "disabled", "none"):
        return False
    return None


def detect_router_drift(
    model_id: str | None,
    values: dict[str, str],
    na_keys: set[str],
    router_by_id: dict[str, dict[str, str]],
) -> list[str]:
    """Compare a live family's declared knob values against its live router preset."""
    if not model_id or not router_by_id:
        return []
    rset = router_by_id.get(model_id)
    if rset is None:
        return [f"model_id '{model_id}' not found in router config"]

    drifts: list[str] = []

    if "context" not in na_keys and "max-context" in rset and "context" in values:
        v_int = _parse_int(values["context"])
        r_int = _parse_int(rset["max-context"])
        if v_int is not None and r_int is not None and v_int != r_int:
            drifts.append(f"context lineage={values['context']} vs router={rset['max-context']}")

    if "kv" not in na_keys and "kv-dtype" in rset and "kv" in values:
        if values["kv"].strip().lower() != rset["kv-dtype"].strip().lower():
            drifts.append(f"kv lineage={values['kv']} vs router={rset['kv-dtype']}")

    if "hostkv" not in na_keys and "host-kv-mib" in rset and "hostkv" in values:
        v_int = _parse_int(values["hostkv"])
        r_int = _parse_int(rset["host-kv-mib"])
        if v_int is not None and r_int is not None and v_int != r_int:
            drifts.append(f"hostkv lineage={values['hostkv']} vs router={rset['host-kv-mib']} MiB")

    if "vision" not in na_keys and "vision" in values:
        v_bool = _norm_bool(values["vision"])
        r_bool = _norm_bool(rset.get("vision", "false"))
        if v_bool is not None and r_bool is not None and v_bool != r_bool:
            drifts.append(f"vision lineage={values['vision']} vs router={'on' if r_bool else 'off'}")

    if "residency" not in na_keys and "expert-residency" in rset and "residency" in values:
        if values["residency"].strip().lower() != rset["expert-residency"].strip().lower():
            drifts.append(f"residency lineage={values['residency']} vs router={rset['expert-residency']}")

    if "cache" not in na_keys and "expert-cache-mib" in rset and "cache" in values:
        rc = rset["expert-cache-mib"].strip().lower()
        vc = values["cache"].strip().lower()
        if rc == "auto":
            if not vc.startswith("auto"):
                drifts.append(f"cache lineage={values['cache']} vs router=auto")
        else:
            v_int = _parse_int(vc)
            r_int = _parse_int(rc)
            if v_int is not None and r_int is not None and v_int != r_int:
                drifts.append(f"cache lineage={values['cache']} vs router={rset['expert-cache-mib']} MiB")

    if "adaptive" not in na_keys and "expert-residency" in rset and "adaptive" in values:
        v_bool = _norm_bool(values["adaptive"])
        r_bool = _norm_bool(rset.get("expert-cache-adaptive", "false"))
        if v_bool is not None and r_bool is not None and v_bool != r_bool:
            drifts.append(f"adaptive lineage={values['adaptive']} vs router={'on' if r_bool else 'off'}")

    if "tokens" not in na_keys and "draft-tokens" in rset and "tokens" in values:
        v_int = _parse_int(values["tokens"])
        r_int = _parse_int(rset["draft-tokens"])
        if v_int is not None and r_int is not None and v_int != r_int:
            drifts.append(f"draft tokens lineage={values['tokens']} vs router={rset['draft-tokens']}")

    for knob, rkey in (("temp", "temperature"), ("topp", "top-p"), ("minp", "min-p")):
        if knob not in na_keys and rkey in rset and knob in values:
            vf = _parse_float(values[knob])
            rf = _parse_float(rset[rkey])
            if vf is not None and rf is not None and abs(vf - rf) > 1e-6:
                drifts.append(f"{knob} lineage={values[knob]} vs router={rset[rkey]}")

    if "topk" not in na_keys and "top-k" in rset and "topk" in values:
        vi = _parse_int(values["topk"])
        ri = _parse_int(rset["top-k"])
        if vi is not None and ri is not None and vi != ri:
            drifts.append(f"topk lineage={values['topk']} vs router={rset['top-k']}")

    if "reason" not in na_keys and "reasoning-loop" in rset and "reason" in values:
        if values["reason"].strip().lower() != rset["reasoning-loop"].strip().lower():
            drifts.append(f"reason lineage={values['reason']} vs router={rset['reasoning-loop']}")

    return drifts


def resolve_groups(lineage: dict[str, Any]) -> tuple[list[list[Any]], set[str]]:
    raw_groups = lineage.get("groups")
    if raw_groups is None:
        groups = DEFAULT_GROUPS
    else:
        if not isinstance(raw_groups, list) or not raw_groups:
            raise ValidationError("groups must be a non-empty list")
        groups = []
        for idx, g in enumerate(raw_groups):
            if not isinstance(g, list) or len(g) != 2:
                raise ValidationError(f"groups[{idx}] must be [title, [[key, label], ...]]")
            gtitle, knobs = g
            if not isinstance(gtitle, str) or not gtitle.strip():
                raise ValidationError(f"groups[{idx}] title must be a non-empty string")
            if not isinstance(knobs, list) or not knobs:
                raise ValidationError(f"groups[{idx}] knobs must be a non-empty list")
            norm_knobs = []
            for kidx, pair in enumerate(knobs):
                if not isinstance(pair, list) or len(pair) != 2:
                    raise ValidationError(f"groups[{idx}][1][{kidx}] must be [key, label]")
                k, lbl = pair
                if not isinstance(k, str) or not k.strip() or not isinstance(lbl, str) or not lbl.strip():
                    raise ValidationError(f"groups[{idx}][1][{kidx}] key/label must be non-empty strings")
                norm_knobs.append([k.strip(), lbl.strip()])
            groups.append([gtitle.strip(), norm_knobs])

    valid_keys: set[str] = set()
    for _, knobs in groups:
        for k, _ in knobs:
            if k in valid_keys:
                raise ValidationError(f"Duplicate knob key '{k}' in groups")
            valid_keys.add(k)
    return groups, valid_keys


def validate_lineage(lineage: Any) -> tuple[list[list[Any]], set[str]]:
    """Validate lineage.yaml structure and referential integrity before publishing."""
    if not isinstance(lineage, dict):
        raise ValidationError("lineage.yaml root must be a YAML mapping")

    ver = lineage.get("version", lineage.get("schema_version"))
    if ver != SCHEMA_VERSION:
        raise ValidationError(f"Unsupported lineage version: expected {SCHEMA_VERSION}, got {ver!r}")

    groups, valid_keys = resolve_groups(lineage)

    families = lineage.get("families")
    if not isinstance(families, list) or not families:
        raise ValidationError("lineage.yaml must define a non-empty 'families' list")

    seen_fam_ids: set[str] = set()
    for fidx, fam in enumerate(families):
        if not isinstance(fam, dict):
            raise ValidationError(f"families[{fidx}] must be a mapping")
        fid = fam.get("id")
        if not isinstance(fid, str) or not fid.strip():
            raise ValidationError(f"families[{fidx}] missing non-empty string 'id'")
        if fid in seen_fam_ids:
            raise ValidationError(f"Duplicate family id '{fid}'")
        seen_fam_ids.add(fid)

        for req_field in ("name", "desc"):
            if not isinstance(fam.get(req_field), str) or not fam[req_field].strip():
                raise ValidationError(f"Family '{fid}' missing non-empty string '{req_field}'")

        host_role = fam.get("host_role", "workstation")
        if host_role not in VALID_HOST_ROLES:
            raise ValidationError(f"Family '{fid}' invalid host_role '{host_role}' (expected workstation|laptop)")

        tier = fam.get("tier")
        if tier is not None and tier not in VALID_TIERS:
            raise ValidationError(f"Family '{fid}' invalid tier '{tier}' (expected active|standby)")

        fam_hf = fam.get("hf_repo")
        if fam_hf is not None and (not isinstance(fam_hf, str) or not HF_REPO_RE.match(fam_hf.strip())):
            raise ValidationError(f"Family '{fid}' invalid hf_repo '{fam_hf}' (expected owner/repo)")

        na_list = fam.get("na") or []
        if not isinstance(na_list, list):
            raise ValidationError(f"Family '{fid}' field 'na' must be a list")
        for k in na_list:
            if k not in valid_keys:
                raise ValidationError(f"Family '{fid}' na references unknown knob '{k}'")

        ov_keys = fam.get("overview_keys") or []
        if not isinstance(ov_keys, list):
            raise ValidationError(f"Family '{fid}' field 'overview_keys' must be a list")
        for k in ov_keys:
            if k not in valid_keys:
                raise ValidationError(f"Family '{fid}' overview_keys references unknown knob '{k}'")

        base_cfg = fam.get("base_config") or {}
        if not isinstance(base_cfg, dict):
            raise ValidationError(f"Family '{fid}' field 'base_config' must be a mapping")
        for k in base_cfg:
            if k not in valid_keys:
                raise ValidationError(f"Family '{fid}' base_config references unknown knob '{k}'")

        steps = fam.get("steps")
        if not isinstance(steps, list) or not steps:
            raise ValidationError(f"Family '{fid}' must have a non-empty 'steps' list")

        seen_step_ids: set[str] = set()
        for sidx, step in enumerate(steps):
            if not isinstance(step, dict):
                raise ValidationError(f"Family '{fid}' steps[{sidx}] must be a mapping")
            sid = step.get("id")
            if not isinstance(sid, str) or not sid.strip():
                raise ValidationError(f"Family '{fid}' steps[{sidx}] missing string 'id'")
            if sid in seen_step_ids:
                raise ValidationError(f"Family '{fid}' duplicate step id '{sid}'")
            seen_step_ids.add(sid)

            if not isinstance(step.get("title"), str) or not step["title"].strip():
                raise ValidationError(f"Family '{fid}' step '{sid}' missing string 'title'")

            st = step.get("state", "sup")
            if st not in VALID_STEP_STATES:
                raise ValidationError(f"Family '{fid}' step '{sid}' invalid state '{st}'")

            step_hf = step.get("hf_repo")
            if step_hf is not None and (not isinstance(step_hf, str) or not HF_REPO_RE.match(step_hf.strip())):
                raise ValidationError(f"Family '{fid}' step '{sid}' invalid hf_repo '{step_hf}'")

            set_map = step.get("set") or {}
            if not isinstance(set_map, dict):
                raise ValidationError(f"Family '{fid}' step '{sid}' field 'set' must be a mapping")
            for k in set_map:
                if k not in valid_keys:
                    raise ValidationError(f"Family '{fid}' step '{sid}' sets unknown knob '{k}'")

            changes_map = step.get("changes") or {}
            if not isinstance(changes_map, dict):
                raise ValidationError(f"Family '{fid}' step '{sid}' field 'changes' must be a mapping")
            for k, diff in changes_map.items():
                if k not in valid_keys:
                    raise ValidationError(f"Family '{fid}' step '{sid}' changes unknown knob '{k}'")
                if not isinstance(diff, list) or len(diff) != 2:
                    raise ValidationError(f"Family '{fid}' step '{sid}' change '{k}' must be [before, after]")

            metrics = step.get("metrics") or []
            if not isinstance(metrics, list):
                raise ValidationError(f"Family '{fid}' step '{sid}' field 'metrics' must be a list")
            for midx, row in enumerate(metrics):
                if not isinstance(row, list) or len(row) != 3:
                    raise ValidationError(
                        f"Family '{fid}' step '{sid}' metrics[{midx}] must be [name, before, after]"
                    )

        branches = fam.get("branches") or []
        if not isinstance(branches, list):
            raise ValidationError(f"Family '{fid}' field 'branches' must be a list")

        seen_branch_ids: set[str] = set()
        for bidx, br in enumerate(branches):
            if not isinstance(br, dict):
                raise ValidationError(f"Family '{fid}' branches[{bidx}] must be a mapping")
            bid = br.get("id")
            if not isinstance(bid, str) or not bid.strip():
                raise ValidationError(f"Family '{fid}' branches[{bidx}] missing string 'id'")
            if bid in seen_branch_ids:
                raise ValidationError(f"Family '{fid}' duplicate branch id '{bid}'")
            seen_branch_ids.add(bid)

            bkey = br.get("key")
            if bkey not in valid_keys:
                raise ValidationError(f"Family '{fid}' branch '{bid}' references unknown knob '{bkey}'")

            if not isinstance(br.get("title"), str) or not br["title"].strip():
                raise ValidationError(f"Family '{fid}' branch '{bid}' missing string 'title'")

            bst = br.get("state")
            if bst not in VALID_BRANCH_STATES:
                raise ValidationError(f"Family '{fid}' branch '{bid}' invalid state '{bst}'")

            br_hf = br.get("hf_repo")
            if br_hf is not None and (not isinstance(br_hf, str) or not HF_REPO_RE.match(br_hf.strip())):
                raise ValidationError(f"Family '{fid}' branch '{bid}' invalid hf_repo '{br_hf}'")

            parent = br.get("parent")
            if parent is not None and parent not in seen_step_ids:
                raise ValidationError(
                    f"Family '{fid}' branch '{bid}' references unknown parent step '{parent}'"
                )

            bmetrics = br.get("metrics") or []
            if not isinstance(bmetrics, list):
                raise ValidationError(f"Family '{fid}' branch '{bid}' field 'metrics' must be a list")
            for midx, row in enumerate(bmetrics):
                if not isinstance(row, list) or len(row) != 3:
                    raise ValidationError(
                        f"Family '{fid}' branch '{bid}' metrics[{midx}] must be [name, before, after]"
                    )

    return groups, valid_keys


def _has_metric(metrics: list[list[str]], needle: str) -> bool:
    low = needle.lower()
    return any(low in str(row[0]).lower() for row in metrics)


def _format_wall(wall_s: float) -> str:
    return f"{wall_s:.1f} s"


def load_snapshot_provenance(config_dir: Path, repo_root: Path) -> dict[str, Any]:
    """Read Git provenance from snapshot.json or local git metadata if present."""
    for candidate in (config_dir / "snapshot.json", repo_root / "snapshot.json"):
        if candidate.exists():
            try:
                data = json.loads(candidate.read_text(encoding="utf-8"))
                if isinstance(data, dict):
                    return {
                        "commit": data.get("commit"),
                        "date": data.get("date"),
                        "dirty": bool(data.get("dirty", False)),
                    }
            except (json.JSONDecodeError, OSError):
                pass

    # Fallback: read local git metadata when running directly against a git checkout
    if (repo_root / ".git").exists():
        try:
            sha = subprocess.check_output(
                ["git", "-C", str(repo_root), "rev-parse", "--short", "HEAD"],
                stderr=subprocess.DEVNULL,
                text=True,
                timeout=3,
            ).strip()
            cdate = subprocess.check_output(
                ["git", "-C", str(repo_root), "show", "-s", "--format=%cs", "HEAD"],
                stderr=subprocess.DEVNULL,
                text=True,
                timeout=3,
            ).strip()
            dirty_out = subprocess.check_output(
                ["git", "-C", str(repo_root), "status", "--porcelain"],
                stderr=subprocess.DEVNULL,
                text=True,
                timeout=3,
            ).strip()
            return {"commit": sha or None, "date": cdate or None, "dirty": bool(dirty_out)}
        except Exception:
            pass

    return {}


def _infer_subsystems(keys: list[str], key_to_group: dict[str, str]) -> list[str]:
    seen: list[str] = []
    for k in keys:
        grp = key_to_group.get(k)
        if grp and grp not in seen:
            seen.append(grp)
    return seen


def _extract_wall_s(metrics: list[list[str]], wb: dict[str, Any] | None) -> float | None:
    if wb and wb.get("total_wall_s") is not None:
        return float(wb["total_wall_s"])
    for row in metrics:
        if len(row) >= 3 and "benchmark" in str(row[0]).lower():
            m = re.search(r"(\d+(?:\.\d+)?)\s*s\b", str(row[2]))
            if m:
                return float(m.group(1))
    return None


def compile_family(
    fam: dict[str, Any],
    wb_agg: dict[str, dict[str, Any]],
    router_by_id: dict[str, dict[str, str]],
    key_to_group: dict[str, str],
    default_tier: str,
    hf_lineage_map: dict[str, list[dict[str, Any]]] | None = None,
) -> dict[str, Any]:
    """Resolve parent-inherited step snapshots, diffs, workbench hydration, HF lineage, and router drift."""
    hf_map = hf_lineage_map or {}
    na_list = list(fam.get("na") or [])
    na_set = set(na_list)

    current: dict[str, str] = {k: str(v) for k, v in (fam.get("base_config") or {}).items()}
    current_hf_repo: str | None = str(fam["hf_repo"]).strip() if fam.get("hf_repo") else None
    compiled_steps: list[dict[str, Any]] = []
    prev_wb: dict[str, Any] | None = None
    step_wb_by_id: dict[str, dict[str, Any]] = {}
    family_benchmarks: list[dict[str, Any]] = []

    for idx, step in enumerate(fam.get("steps") or []):
        if step.get("hf_repo"):
            current_hf_repo = str(step["hf_repo"]).strip()
        step_hf_lineage = hf_map.get(current_hf_repo, []) if current_hf_repo else []

        changes: dict[str, list[str]] = {}

        # Apply explicit changes first if declared
        for k, pair in (step.get("changes") or {}).items():
            old_v, new_v = str(pair[0]), str(pair[1])
            changes[k] = [old_v, new_v]
            current[k] = new_v

        # Apply parent-inherited `set` overrides and compute diffs automatically
        for k, raw_new in (step.get("set") or {}).items():
            new_v = str(raw_new)
            old_v = current.get(k, "—")
            if idx > 0 and old_v != new_v:
                changes[k] = [old_v, new_v]
            elif idx == 0 and k in current and old_v != new_v:
                changes[k] = [old_v, new_v]
            current[k] = new_v

        metrics: list[list[str]] = [[str(c) for c in row] for row in (step.get("metrics") or [])]

        wb_id = step.get("workbench_id")
        wb = wb_agg.get(wb_id) if wb_id else None
        if wb:
            step_wb_by_id[step["id"]] = wb
            prev_wall = _format_wall(prev_wb["total_wall_s"]) if prev_wb else "—"
            prev_pass = prev_wb["scenarios_passed"] if prev_wb else "—"
            prev_tps = f"{prev_wb['avg_tok_s']} tok/s" if (prev_wb and prev_wb.get("avg_tok_s")) else "—"
            if not _has_metric(metrics, "benchmark"):
                metrics.insert(0, ["Benchmark time", prev_wall, _format_wall(wb["total_wall_s"])])
            if not _has_metric(metrics, "pass rate"):
                metrics.append(["Pass rate", prev_pass, f"{wb['scenarios_passed']} ({wb['false_positives']} FPs)"])
            if wb.get("avg_tok_s") and not _has_metric(metrics, "decode"):
                metrics.append(["Avg decode", prev_tps, f"{wb['avg_tok_s']} tok/s"])
            prev_wb = wb

        evidence = [
            {"url": str(ev.get("url", "")), "note": str(ev.get("note", ""))}
            for ev in (step.get("evidence") or [])
            if isinstance(ev, dict) and ev.get("url")
        ]

        subsystems = _infer_subsystems(list(changes.keys()), key_to_group)
        if not subsystems:
            subsystems = ["Model & weights"]

        wall_s = _extract_wall_s(metrics, wb)
        if wall_s is not None:
            family_benchmarks.append(
                {
                    "family_id": fam["id"],
                    "family_name": fam["name"],
                    "id": step["id"],
                    "kind": "step",
                    "title": step["title"],
                    "state": step.get("state", "sup"),
                    "wall_s": round(wall_s, 1),
                    "avg_tok_s": wb.get("avg_tok_s") if wb else None,
                    "pass_rate": wb.get("scenarios_passed") if wb else None,
                    "false_positives": wb.get("false_positives") if wb else None,
                }
            )

        compiled_steps.append(
            {
                "id": step["id"],
                "title": step["title"],
                "state": step.get("state", "sup"),
                "date": step.get("date"),
                "hf_repo": current_hf_repo,
                "hf_lineage": step_hf_lineage,
                "subsystems": subsystems,
                "changes": changes,
                "effective_config": dict(current),
                "metrics": metrics,
                "wall_s": round(wall_s, 1) if wall_s is not None else None,
                "why": step.get("why") or "",
                "evidence": evidence,
                "thread_url": step.get("thread_url"),
                "workbench_id": wb_id,
            }
        )

    # Identify live step's workbench record (if any) for automatic hero & pruned comparisons
    live_step = next((s for s in reversed(compiled_steps) if s["state"] == "live"), compiled_steps[-1])
    live_wb = step_wb_by_id.get(live_step["id"])

    compiled_branches: list[dict[str, Any]] = []
    for br in fam.get("branches") or []:
        metrics = [[str(c) for c in row] for row in (br.get("metrics") or [])]
        wb_id = br.get("workbench_id")
        wb = wb_agg.get(wb_id) if wb_id else None
        if wb:
            ref_wb = step_wb_by_id.get(br.get("parent") or "") or live_wb
            ref_wall = _format_wall(ref_wb["total_wall_s"]) if ref_wb else "—"
            if not _has_metric(metrics, "benchmark"):
                metrics.insert(0, ["Benchmark time", ref_wall, _format_wall(wb["total_wall_s"])])
            if not _has_metric(metrics, "pass rate"):
                metrics.append(["Pass rate", ref_wb["scenarios_passed"] if ref_wb else "—", f"{wb['scenarios_passed']} ({wb['false_positives']} FPs)"])
            if wb.get("avg_tok_s") and not _has_metric(metrics, "decode"):
                ref_tps = f"{ref_wb['avg_tok_s']} tok/s" if (ref_wb and ref_wb.get("avg_tok_s")) else "—"
                metrics.append(["Avg decode", ref_tps, f"{wb['avg_tok_s']} tok/s"])

        old_val = br.get("old")
        if old_val is None:
            parent_step = next((s for s in compiled_steps if s["id"] == br.get("parent")), None)
            if parent_step:
                old_val = parent_step["effective_config"].get(br["key"], "—")
            else:
                old_val = current.get(br["key"], "—")

        evidence = [
            {"url": str(ev.get("url", "")), "note": str(ev.get("note", ""))}
            for ev in (br.get("evidence") or [])
            if isinstance(ev, dict) and ev.get("url")
        ]

        br_hf_repo: str | None = str(br["hf_repo"]).strip() if br.get("hf_repo") else None
        if not br_hf_repo:
            for ev in evidence:
                m = HF_URL_RE.match(ev["url"].strip())
                if m:
                    br_hf_repo = m.group(1)
                    break
        br_hf_lineage = hf_map.get(br_hf_repo, []) if br_hf_repo else []

        b_subsystems = _infer_subsystems([br["key"]], key_to_group)
        b_wall_s = _extract_wall_s(metrics, wb)
        if b_wall_s is not None:
            family_benchmarks.append(
                {
                    "family_id": fam["id"],
                    "family_name": fam["name"],
                    "id": br["id"],
                    "kind": "branch",
                    "title": br["title"],
                    "state": br["state"],
                    "wall_s": round(b_wall_s, 1),
                    "avg_tok_s": wb.get("avg_tok_s") if wb else None,
                    "pass_rate": wb.get("scenarios_passed") if wb else None,
                    "false_positives": wb.get("false_positives") if wb else None,
                }
            )

        compiled_branches.append(
            {
                "id": br["id"],
                "key": br["key"],
                "subsystems": b_subsystems,
                "title": br["title"],
                "state": br["state"],
                "idea_stage": br.get("idea_stage"),
                "stage": br.get("stage"),
                "block": br.get("block"),
                "parent": br.get("parent"),
                "date": br.get("date"),
                "hf_repo": br_hf_repo,
                "hf_lineage": br_hf_lineage,
                "old": str(old_val),
                "new": str(br.get("new", "—")),
                "metrics": metrics,
                "wall_s": round(b_wall_s, 1) if b_wall_s is not None else None,
                "why": br.get("why") or "",
                "evidence": evidence,
                "thread_url": br.get("thread_url"),
                "workbench_id": wb_id,
            }
        )

    # Resolve hero / unit / delta from explicit fields or auto-derive from live workbench run
    hero = fam.get("hero")
    unit = fam.get("unit", "s")
    delta = fam.get("delta")
    if (hero is None or hero == "auto") and live_wb:
        hero = f"{live_wb['total_wall_s']:.1f}"
        unit = "s"
        if delta is None:
            prior_wbs = [
                step_wb_by_id[s["id"]]
                for s in compiled_steps
                if s["id"] != live_step["id"] and s["id"] in step_wb_by_id
            ]
            if prior_wbs:
                p_wall = prior_wbs[-1]["total_wall_s"]
                if p_wall > 0:
                    pct = ((live_wb["total_wall_s"] - p_wall) / p_wall) * 100.0
                    delta = f"{pct:+.1f}% vs parent · {p_wall:.1f} s → {live_wb['total_wall_s']:.1f} s"
            if delta is None:
                delta = f"Workbench {live_wb['scenarios_passed']} pass · {live_wb['false_positives']} FPs"
    if hero is None:
        hero = "—"

    stats = [[str(r[0]), str(r[1])] for r in (fam.get("stats") or []) if isinstance(r, list) and len(r) == 2]
    if live_wb:
        stat_keys = {r[0].lower() for r in stats}
        if "pass rate" not in stat_keys:
            stats.append(["Pass rate", f"{live_wb['scenarios_passed']} ({live_wb['false_positives']} FPs)"])
        if "throughput" not in stat_keys and live_wb.get("avg_tok_s"):
            stats.append(["Throughput", f"{live_wb['avg_tok_s']} tok/s avg"])
        if "cache hit rate" not in stat_keys and live_wb.get("avg_cache_pct") is not None:
            stats.append(["Cache hit rate", f"{live_wb['avg_cache_pct']}%"])

    recent = [[str(r[0]), str(r[1])] for r in (fam.get("recent") or []) if isinstance(r, list) and len(r) == 2]
    model_id = fam.get("model_id")
    drifts = detect_router_drift(model_id, current, na_set, router_by_id)
    tier = fam.get("tier") or default_tier

    fam_hf_repo = str(fam["hf_repo"]).strip() if fam.get("hf_repo") else live_step.get("hf_repo")
    fam_hf_lineage = hf_map.get(fam_hf_repo, []) if fam_hf_repo else []

    # Catch stale `base` knob if HF provenance shows a derived model but `base` still names only the upstream root
    if len(fam_hf_lineage) >= 2 and current.get("base"):
        root_slug = fam_hf_lineage[0]["repo_id"].split("/")[-1].lower()
        leaf_slug = fam_hf_lineage[-1]["repo_id"].split("/")[-1].lower()
        base_norm = current["base"].lower()
        if root_slug in base_norm and leaf_slug not in base_norm and fam_hf_lineage[-1].get("relation") not in ("quantized", "adapter"):
            drifts.append(
                f"HF lineage mismatch: live hf_repo is {fam_hf_lineage[-1]['repo_id']} (derived from {fam_hf_lineage[0]['repo_id']}), but base='{current['base']}'"
            )

    return {
        "id": fam["id"],
        "name": fam["name"],
        "short_name": fam.get("short_name") or fam["name"],
        "host_role": fam.get("host_role", "workstation"),
        "tier": tier,
        "desc": fam["desc"],
        "summary": fam.get("summary") or fam["desc"],
        "model_id": model_id,
        "hf_repo": fam_hf_repo,
        "hf_lineage": fam_hf_lineage,
        "values": current,
        "na": na_list,
        "overview_keys": list(fam.get("overview_keys") or ["base", "quant", "build", "context", "draft"]),
        "hero": str(hero),
        "unit": str(unit) if hero != "—" else "",
        "delta": delta or "",
        "stats": stats,
        "recent": recent,
        "benchmarks": family_benchmarks,
        "config_drift": drifts,
        "steps": compiled_steps,
        "branches": compiled_branches,
    }


def build_tree_json(
    repo_root: Path,
    config_dir: Path,
    tuneables: dict[str, Any],
    lineage: dict[str, Any],
    hf_lineage_map: dict[str, list[dict[str, Any]]] | None = None,
) -> dict[str, Any]:
    groups, _ = validate_lineage(lineage)
    key_to_group: dict[str, str] = {}
    for gtitle, knobs in groups:
        for k, _ in knobs:
            key_to_group[k] = gtitle

    rig = tuneables.get("rig") or {}
    ws = rig.get("workstation") or {}
    lap = rig.get("laptop") or {}
    wb_rel = ws.get("workbench_results") or lap.get("workbench_results")
    router_rel = ws.get("router_config") or lap.get("router_config")

    wb_agg = load_workbench_aggregates(repo_root / wb_rel) if wb_rel else {}
    router_by_id, _ = parse_router_config(repo_root / router_rel) if router_rel else ({}, {})
    snapshot = load_snapshot_provenance(config_dir, repo_root)

    families: list[dict[str, Any]] = []
    ws_seen = 0
    for f in lineage["families"]:
        role = f.get("host_role", "workstation")
        if role == "laptop":
            default_tier = "active"
        else:
            default_tier = "active" if ws_seen < 2 else "standby"
            ws_seen += 1
        families.append(
            compile_family(f, wb_agg, router_by_id, key_to_group, default_tier, hf_lineage_map=hf_lineage_map)
        )

    all_benchmarks = [b for f in families for b in f["benchmarks"]]
    all_benchmarks.sort(key=lambda b: b["wall_s"])

    live_count = sum(1 for f in families if any(s["state"] == "live" for s in f["steps"]))
    active_count = sum(1 for f in families if f["tier"] == "active")
    queued_count = sum(
        sum(1 for b in f["branches"] if b["state"] == "queued") for f in families
    )
    pruned_count = sum(
        sum(1 for b in f["branches"] if b["state"] == "pruned") for f in families
    )
    drift_count = sum(len(f["config_drift"]) for f in families)

    return {
        "schema_version": SCHEMA_VERSION,
        "generated_at": iso_now(),
        "snapshot": snapshot,
        "footnote": lineage.get("footnote") or "",
        "rig": tuneables.get("rig") or {},
        "router_models": sorted(router_by_id.keys()),
        "counts": {
            "families": len(families),
            "active": active_count,
            "live": live_count,
            "queued": queued_count,
            "pruned": pruned_count,
            "config_drifts": drift_count,
        },
        "scorecard": lineage.get("scorecard") or {},
        "groups": groups,
        "benchmarks": all_benchmarks,
        "families": families,
    }


def build_intake_json(conn: sqlite3.Connection) -> dict[str, Any]:
    rows = conn.execute(
        """
        SELECT item_id, source_id, kind, title, url, published_at, summary, priority_hits, first_seen
        FROM items
        WHERE triaged = 0
        ORDER BY first_seen DESC, published_at DESC
        LIMIT 200
        """
    ).fetchall()
    items = []
    for r in rows:
        hits = json.loads(r["priority_hits"] or "[]")
        items.append(
            {
                "id": r["item_id"],
                "source_id": r["source_id"],
                "kind": r["kind"],
                "title": r["title"],
                "url": r["url"],
                "published_at": r["published_at"],
                "first_seen": r["first_seen"],
                "priority": len(hits) > 0,
                "priority_hits": hits,
                "summary": r["summary"],
            }
        )
    return {
        "schema_version": SCHEMA_VERSION,
        "generated_at": iso_now(),
        "count": len(items),
        "priority_count": sum(1 for i in items if i["priority"]),
        "items": items,
    }


def resolve_paths(repo_root: Path | None, config_dir: Path | None) -> tuple[Path, Path]:
    if config_dir is not None:
        resolved_cfg = config_dir.resolve()
        resolved_repo = repo_root.resolve() if repo_root is not None else resolved_cfg
        return resolved_repo, resolved_cfg
    if repo_root is None:
        raise SystemExit("Either --repo-root or --config-dir must be provided")
    resolved_repo = repo_root.resolve()
    return resolved_repo, resolved_repo


def run_collector(
    repo_root: Path | None,
    config_dir: Path | None,
    db_path: Path,
    out_dir: Path,
    seed: bool = False,
    skip_network: bool = False,
    strict: bool = False,
    user_agent: str = DEFAULT_USER_AGENT,
) -> int:
    resolved_repo, resolved_cfg = resolve_paths(repo_root, config_dir)

    tuneables_path = resolved_cfg / "tuneables.yaml"
    lineage_path = resolved_cfg / "lineage.yaml"

    tuneables = yaml.safe_load(tuneables_path.read_text(encoding="utf-8")) or {}

    conn = init_db(db_path)
    tree: dict[str, Any] | None = None
    validation_error: str | None = None
    try:
        status = poll_sources(
            conn, tuneables, seed=seed, skip_network=skip_network, user_agent=user_agent
        )
        intake = build_intake_json(conn)

        try:
            lineage = yaml.safe_load(lineage_path.read_text(encoding="utf-8"))
            validate_lineage(lineage)
            hf_lineage_map = resolve_hf_lineage_map(
                conn, lineage, skip_network=skip_network, user_agent=user_agent
            )
            tree = build_tree_json(
                resolved_repo, resolved_cfg, tuneables, lineage, hf_lineage_map=hf_lineage_map
            )
        except Exception as exc:
            validation_error = f"{type(exc).__name__}: {exc}"
            status["validation_error"] = validation_error
            status["overall"] = "degraded"
    finally:
        conn.close()

    tree_path = out_dir / "tree.json"
    if tree is not None:
        atomic_write_json(tree_path, tree)
        live_nodes = tree["counts"]["live"]
        queued_ideas = tree["counts"]["queued"]
        drift_count = tree["counts"]["config_drifts"]
    else:
        # Preserve the last good tree.json on disk if one exists
        live_nodes = None
        queued_ideas = None
        drift_count = None
        if tree_path.exists():
            try:
                prev = json.loads(tree_path.read_text(encoding="utf-8"))
                live_nodes = (prev.get("counts") or {}).get("live")
                queued_ideas = (prev.get("counts") or {}).get("queued")
                drift_count = (prev.get("counts") or {}).get("config_drifts")
            except Exception:
                pass

    health = {
        "schema_version": SCHEMA_VERSION,
        "ok": status["overall"] != "degraded" and validation_error is None,
        "overall": status["overall"],
        "validation_error": validation_error,
        "collector_last_run": status["collector_last_run"],
        "pending_intake_count": status["pending_intake_count"],
        "live_families": live_nodes,
        "queued_ideas": queued_ideas,
        "config_drifts": drift_count,
    }

    atomic_write_json(out_dir / "status.json", status)
    atomic_write_json(out_dir / "intake.json", intake)
    atomic_write_json(out_dir / "health.json", health)

    print(
        f"azimuth-collector: overall={status['overall']} sources={len(status['sources'])} "
        f"new={status['new_items_this_run']} pending_intake={status['pending_intake_count']} "
        f"families={len(tree['families']) if tree else 'preserved'} "
        f"drifts={drift_count if drift_count is not None else 'n/a'}"
        + (f" validation_error={validation_error}" if validation_error else ""),
        flush=True,
    )
    if strict and validation_error is not None:
        return 2
    return 0


def _config_fingerprint(config_dir: Path) -> tuple[tuple[str, int, int], ...]:
    """Return a cheap (filename, mtime_ns, size) tuple for watched config files."""
    fp: list[tuple[str, int, int]] = []
    for name in ("lineage.yaml", "tuneables.yaml", "snapshot.json"):
        p = config_dir / name
        try:
            st = p.stat()
            fp.append((name, st.st_mtime_ns, st.st_size))
        except OSError:
            fp.append((name, 0, -1))
    return tuple(fp)


def run_collector_loop(
    repo_root: Path | None,
    config_dir: Path | None,
    db_path: Path,
    out_dir: Path,
    interval: int,
    seed: bool = False,
    auto_seed: bool = False,
    skip_network: bool = False,
    strict: bool = False,
    user_agent: str = DEFAULT_USER_AGENT,
    watch_seconds: float = 2.0,
) -> int:
    """Run an initial compile+poll pass, then refresh every `interval` seconds and on config edits."""
    _, resolved_cfg = resolve_paths(repo_root, config_dir)
    initial_seed = seed or (auto_seed and not db_path.exists())

    rc = run_collector(
        repo_root=repo_root,
        config_dir=config_dir,
        db_path=db_path,
        out_dir=out_dir,
        seed=initial_seed,
        skip_network=skip_network,
        strict=strict,
        user_agent=user_agent,
    )
    if rc != 0:
        return rc

    stop = False

    def _handle_signal(_signum: int, _frame: Any) -> None:
        nonlocal stop
        stop = True

    for sig in (signal.SIGTERM, signal.SIGINT):
        try:
            signal.signal(sig, _handle_signal)
        except (ValueError, OSError):
            pass

    last_fp = _config_fingerprint(resolved_cfg)
    next_poll = time.monotonic() + max(1, interval)

    while not stop:
        remaining = next_poll - time.monotonic()
        if remaining > 0:
            time.sleep(min(watch_seconds, remaining))
        if stop:
            break

        now = time.monotonic()
        fp = _config_fingerprint(resolved_cfg)
        if now >= next_poll:
            run_collector(
                repo_root=repo_root,
                config_dir=config_dir,
                db_path=db_path,
                out_dir=out_dir,
                seed=False,
                skip_network=skip_network,
                strict=False,
                user_agent=user_agent,
            )
            last_fp = _config_fingerprint(resolved_cfg)
            next_poll = time.monotonic() + max(1, interval)
        elif fp != last_fp:
            last_fp = fp
            run_collector(
                repo_root=repo_root,
                config_dir=config_dir,
                db_path=db_path,
                out_dir=out_dir,
                seed=False,
                skip_network=True,
                strict=False,
                user_agent=user_agent,
            )

    return 0


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(description="Azimuth deterministic collector & lineage compiler")
    ap.add_argument("--repo-root", type=Path, default=None, help="Repository root containing config and optional bench/router files")
    ap.add_argument("--config-dir", type=Path, default=None, help="Directory containing tuneables.yaml and lineage.yaml")
    ap.add_argument("--db", type=Path, required=True, help="Path to SQLite state DB")
    ap.add_argument("--out-dir", type=Path, required=True, help="Directory for tree.json, status.json, intake.json, health.json")
    ap.add_argument("--seed", action="store_true", help="Mark initially fetched items as already triaged")
    ap.add_argument("--auto-seed", action="store_true", help="Seed automatically only when the SQLite state DB does not exist yet")
    ap.add_argument("--skip-network", action="store_true", help="Skip external API polling and only recompile JSON outputs")
    ap.add_argument("--strict", action="store_true", help="Exit non-zero if lineage.yaml validation fails (useful in CI)")
    ap.add_argument("--interval", type=int, default=0, help="If > 0, stay running: refresh upstream every N seconds and auto-recompile on config edits")
    ap.add_argument("--user-agent", default=DEFAULT_USER_AGENT, help="HTTP User-Agent string for source polling")
    args = ap.parse_args(argv)

    env_skip = os.environ.get("AZIMUTH_SKIP_NETWORK", "").strip().lower() in ("1", "true", "yes")
    skip_network = args.skip_network or env_skip

    if args.interval and args.interval > 0:
        return run_collector_loop(
            repo_root=args.repo_root,
            config_dir=args.config_dir,
            db_path=args.db,
            out_dir=args.out_dir,
            interval=args.interval,
            seed=args.seed,
            auto_seed=args.auto_seed,
            skip_network=skip_network,
            strict=args.strict,
            user_agent=args.user_agent,
        )

    effective_seed = args.seed or (args.auto_seed and not args.db.exists())
    return run_collector(
        repo_root=args.repo_root,
        config_dir=args.config_dir,
        db_path=args.db,
        out_dir=args.out_dir,
        seed=effective_seed,
        skip_network=skip_network,
        strict=args.strict,
        user_agent=args.user_agent,
    )


if __name__ == "__main__":
    sys.exit(main())
