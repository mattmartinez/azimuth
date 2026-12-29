#!/usr/bin/env python3
"""Headless Chromium visual and DOM regression check for Azimuth against examples/.

Zero third-party dependencies: compiles examples/ via Azimuth, serves the static
bundle over localhost, renders desktop (1440x900), ultrawide (2560x1080), and
phone (390x844) views, and also verifies an edge-case fixture covering a long
model name, a missing result, a regression, and unchecked drift.

Usage:
  python3 scripts/check-ui.py [--out-dir /tmp/azimuth-shots] [--binary /tmp/azimuth]
"""

from __future__ import annotations

import argparse
import http.server
import json
import os
import pathlib
import re
import shutil
import socketserver
import subprocess
import sys
import tempfile
import threading

ROOT = pathlib.Path(__file__).resolve().parent.parent


def find_browser() -> str | None:
    for cand in ("chromium", "chromium-browser", "google-chrome", "google-chrome-stable"):
        found = shutil.which(cand)
        if found:
            return found
    return None


def make_edge_case_tree(tree: dict) -> dict:
    """Mutate a copy of examples/ tree.json to stress long names, missing results, regressions, and unchecked drift."""
    out = json.loads(json.dumps(tree))
    out["router_models"] = []
    if "counts" in out:
        out["counts"]["config_drifts"] = 0
    fams = out.get("families") or []
    if not fams:
        return out
    fam = fams[0]
    fam["name"] = "Qwen4-35B-A3B-Super-Long-Quant-Name-STQ-3.00bpw-Attn3.50-DFlash2-SM120a-Edition"
    fam["short_name"] = "Qwen4-35B Long"
    steps = fam.get("steps") or []
    if len(steps) >= 2:
        last = steps[-1]
        last["title"] = "Florian STQ 3.00bpw-Attn3.50 on Basalt v0.11.0 (clean upstream main 75550c55eb)"
        last["kept_reason"] = "Live Slot #1 · +26.3% struct decode (858 tok/s), 5/6 swe26 in 29.0m"
        last["changes"] = {
            "build": [
                "Basalt v0.11.0 (clean upstream main 2e35c718e0)",
                "Basalt v0.11.0 (clean upstream main 75550c55eb, --vram-reserve-mib 128)",
            ]
        }
        # Include a prose range that used to trick the regex scraper ("21-25%") plus a missing result.
        last["metrics"] = [
            ["GPU memory util", "-", "GPU mem util only 21-25% during prefill"],
            ["Missing metric", "-", "-"],
        ]
        last["wall_s"] = None
        last["run_ids"] = ["swe26-live-edge"]
        last["run_results"] = [{
            "run_id": "swe26-live-edge",
            "suite": "swe26",
            "suite_label": "swe26",
            "task": "swe26 (6 tasks)",
            "source": "imported",
            "status": "completed",
            "comparison_key": "edge-swe26",
            "baseline_run_id": "swe26-prev-edge",
            "comparable": True,
            "mismatch_reasons": [],
            "deltas": [{
                "key": "solve_rate",
                "label": "Solve rate",
                "unit": "%",
                "direction": "higher",
                "before": 70.8,
                "before_ci_low": 50.8,
                "before_ci_high": 85.1,
                "before_passed": 17,
                "before_total": 24,
                "after": 72.2,
                "after_ci_low": 49.1,
                "after_ci_high": 87.5,
                "after_passed": 13,
                "after_total": 18,
                "delta": 1.4,
                "delta_pct": 2.0,
                "improved": False,
                "within_noise": True,
            }],
            "metrics": [{
                "key": "solve_rate",
                "label": "Solve rate",
                "value": 72.2,
                "ci_low": 49.1,
                "ci_high": 87.5,
                "passed": 13,
                "total": 18,
                "seeds": [5, 4, 4],
                "seed_of": 6,
                "seed_count": 3,
                "unit": "%",
                "direction": "higher",
            }, {
                "key": "run_time_min",
                "label": "Elapsed per run",
                "value": 37.3,
                "seed_count": 3,
                "unit": "min",
                "direction": "lower",
            }, {
                "key": "out_ktok",
                "label": "Output tokens per run",
                "value": 197.8,
                "seed_count": 3,
                "unit": "ktok",
                "direction": "lower",
            }],
            "per_task": [
                {"task": "swe26_django_annot_transform", "passed": 3, "total": 3},
                {"task": "swe26_sympy_cse", "passed": 0, "total": 3},
            ],
            "baseline_per_task": [
                {"task": "swe26_django_annot_transform", "passed": 4, "total": 4},
                {"task": "swe26_sympy_cse", "passed": 0, "total": 4},
            ],
        }]
        prev = steps[-2]
        prev["run_ids"] = ["swe26-prev-edge"]
        prev["run_results"] = [{
            "run_id": "swe26-prev-edge",
            "suite": "swe26",
            "suite_label": "swe26",
            "task": "swe26 (6 tasks)",
            "source": "imported",
            "status": "completed",
            "comparison_key": "edge-swe26",
            "comparable": False,
            "mismatch_reasons": [],
            "deltas": [],
            "metrics": [{
                "key": "solve_rate",
                "label": "Solve rate",
                "value": 70.8,
                "ci_low": 50.8,
                "ci_high": 85.1,
                "passed": 17,
                "total": 24,
                "seeds": [4, 4, 4, 5],
                "seed_of": 6,
                "seed_count": 4,
                "unit": "%",
                "direction": "higher",
            }],
        }]
    branches = fam.get("branches") or []
    branches.append({
        "id": "b-edge-regression",
        "parent": steps[-1]["id"] if steps else "",
        "state": "pruned",
        "key": "kv",
        "old": "int8 (up to 352K max)",
        "new": "nvfp4 (4-bit keys and values)",
        "title": "Regression branch with long title and missing wall time",
        "date": "2026-12-26",
        "why": "Regressed coding score by 2 bugs while saving 632 MiB VRAM.",
        "metrics": [["KLD vs BF16", "0.0633", "+29.9% KLD regression"]],
        "subsystems": ["Context & modalities"],
    })
    branches.append({
        "id": "b-edge-settled",
        "parent": steps[-1]["id"] if steps else "",
        "state": "settled",
        "key": "kv",
        "old": "int8 (up to 352K max)",
        "new": "bf16 reference measurement",
        "title": "Settled BF16 reference measurement",
        "date": "2026-12-26",
        "why": "Confirmed int8 KV matches BF16 with zero quality loss.",
        "metrics": [["KLD vs BF16", "0.0", "0.0002"]],
        "subsystems": ["Context & modalities"],
    })
    fam["branches"] = branches
    return out


class StaticHandler(http.server.SimpleHTTPRequestHandler):
    def log_message(self, format, *args):  # noqa: A002
        pass


def serve_dir(directory: pathlib.Path) -> tuple[socketserver.TCPServer, int]:
    class BoundHandler(StaticHandler):
        def __init__(self, *a, **kw):
            super().__init__(*a, directory=str(directory), **kw)

    srv = socketserver.TCPServer(("127.0.0.1", 0), BoundHandler)
    port = srv.server_address[1]
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return srv, port


def run_chromium(browser: str, url: str, width: int, height: int, shot: pathlib.Path | None) -> str:
    cmd = [
        browser,
        "--headless=new",
        "--disable-gpu",
        "--no-sandbox",
        f"--window-size={width},{height}",
        "--virtual-time-budget=2500",
    ]
    if shot is not None:
        cmd.append(f"--screenshot={shot}")
        cmd.append(url)
        subprocess.run(cmd, check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        return ""
    cmd.append("--dump-dom")
    cmd.append(url)
    p = subprocess.run(cmd, check=True, capture_output=True, text=True)
    return p.stdout


def main() -> int:
    ap = argparse.ArgumentParser(description="Verify Azimuth UI rendering against examples/.")
    ap.add_argument("--out-dir", type=pathlib.Path, default=None, help="Directory to save rendered PNG screenshots")
    ap.add_argument("--binary", type=pathlib.Path, default=None, help="Existing azimuth binary (otherwise builds one)")
    args = ap.parse_args()

    browser = find_browser()
    if not browser:
        print("check-ui.py: ERROR: chromium or google-chrome is required", file=sys.stderr)
        return 2

    if args.out_dir:
        args.out_dir.mkdir(parents=True, exist_ok=True)

    with tempfile.TemporaryDirectory(prefix="azimuth-ui-check-") as tmp:
        tmp_path = pathlib.Path(tmp)
        binary = args.binary
        if binary is None:
            binary = tmp_path / "azimuth"
            env = dict(os.environ)
            env.setdefault("GOCACHE", str(tmp_path / "gocache"))
            subprocess.run(
                ["go", "build", "-o", str(binary), "./cmd/azimuth"],
                cwd=str(ROOT),
                env=env,
                check=True,
            )

        site_dir = tmp_path / "site"
        subprocess.run(
            [
                str(binary),
                "export",
                str(ROOT / "examples"),
                "--repo-root",
                str(ROOT / "examples"),
                "--format",
                "site",
                "--out",
                str(site_dir),
            ],
            cwd=str(ROOT),
            check=True,
            stdout=subprocess.DEVNULL,
        )

        # Copy site for edge-case stress checks (long name, missing result, regression, unchecked drift)
        edge_dir = tmp_path / "site-edge"
        shutil.copytree(site_dir, edge_dir)
        tree_path = edge_dir / "api" / "tree.json"
        tree_data = json.loads(tree_path.read_text(encoding="utf-8"))
        edge_tree = make_edge_case_tree(tree_data)
        tree_path.write_text(json.dumps(edge_tree, indent=2), encoding="utf-8")
        first_fam = (tree_data.get("families") or [{}])[0].get("id", "")

        checks = [
            ("examples-overview", site_dir, "#overview", 1440, 900),
            ("examples-desktop", site_dir, f"#{first_fam}", 1440, 900),
            ("examples-ultrawide", site_dir, f"#{first_fam}", 2560, 1080),
            ("examples-phone", site_dir, f"#{first_fam}", 390, 844),
            ("examples-export", site_dir, f"#{first_fam}/export", 1440, 900),
            ("edge-overview", edge_dir, "#overview", 1440, 900),
            ("edge-desktop", edge_dir, f"#{first_fam}", 1440, 900),
            ("edge-phone", edge_dir, f"#{first_fam}", 390, 844),
        ]

        servers: dict[pathlib.Path, tuple[socketserver.TCPServer, int]] = {}
        try:
            for label, d, frag, w, h in checks:
                if d not in servers:
                    servers[d] = serve_dir(d)
                _, port = servers[d]
                url = f"http://127.0.0.1:{port}/{frag}"
                dom = run_chromium(browser, url, w, h, None)
                if "error-panel" in dom:
                    print(f"FAIL {label}: rendered error-panel", file=sys.stderr)
                    return 1
                if "overview" in label:
                    if 'class="needs-you"' not in dom:
                        print(f"FAIL {label}: missing needs-you section on Overview", file=sys.stderr)
                        return 1
                elif 'id="inspector-pane"' not in dom and "export" not in label:
                    print(f"FAIL {label}: missing inspector-pane", file=sys.stderr)
                    return 1
                if dom.count('data-action="open-health"') > 1 and "impact-banner danger" not in dom:
                    print(f"FAIL {label}: found duplicate open-health triggers in chrome", file=sys.stderr)
                    return 1
                if 'data-action="open-benchmarks"' in dom:
                    print(f"FAIL {label}: found stale topbar/status open-benchmarks trigger", file=sys.stderr)
                    return 1
                if label.startswith("edge-") and ">-25%<" in dom:
                    print(f"FAIL {label}: prose regex scraped '-25%' from '21-25%'", file=sys.stderr)
                    return 1
                if label == "edge-desktop" and "✓ SETTLED" not in dom:
                    print(f"FAIL {label}: settled branch badge did not render", file=sys.stderr)
                    return 1
                if label == "edge-desktop" and '<span class="nav-name">Qwen4-35B Long</span>' not in dom:
                    print(f"FAIL {label}: rail did not use short_name", file=sys.stderr)
                    return 1
                if label == "edge-desktop" and "13/18" not in dom:
                    print(f"FAIL {label}: imported run 13/18 did not render", file=sys.stderr)
                    return 1
                if label == "edge-desktop" and "can't tell apart yet" not in dom:
                    print(f"FAIL {label}: within_noise wording did not render", file=sys.stderr)
                    return 1
                if label == "edge-desktop" and "suite-chart" not in dom:
                    print(f"FAIL {label}: imported suite chart did not render", file=sys.stderr)
                    return 1
                if label == "edge-desktop":
                    # One setup has a time and a token count, and the other has neither.
                    for time, speed in ((r"37\.3 min", "88"), ("—", "—")):
                        if not re.search(rf'<span class="chart-val">{time}</span>\s*<span class="chart-val">{speed}</span>', dom):
                            print(f"FAIL {label}: suite chart lacks time {time} with speed {speed}", file=sys.stderr)
                            return 1
                if args.out_dir is not None:
                    shot = args.out_dir / f"{label}.png"
                    run_chromium(browser, url, w, h, shot)
                print(f"OK   {label} ({w}x{h})")
        finally:
            for srv, _ in servers.values():
                srv.shutdown()

    return 0


if __name__ == "__main__":
    sys.exit(main())
