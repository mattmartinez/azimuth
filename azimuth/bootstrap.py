#!/usr/bin/env python3
"""Read-only hardware & local-LLM detector and starter config scaffolder for Azimuth.

Designed so both `python3 -m azimuth.bootstrap` and `--write` work with zero
third-party packages right after `git clone`.
"""

from __future__ import annotations

import argparse
import datetime as dt
import json
import os
import platform
import shutil
import socket
import subprocess
from pathlib import Path
from typing import Any

ENGINE_BINARIES = (
    "ninfer-serve",
    "llama-server",
    "tensorfold-native",
    "tensorfold",
    "vllm",
    "ollama",
    "mlx_lm.server",
    "mlx-serve",
    "omlx",
    "sushi",
    "lms",
    "exllamav2",
    "tabby",
)


def _run_text(cmd: list[str], timeout: int = 5) -> str | None:
    try:
        res = subprocess.run(
            cmd,
            capture_output=True,
            text=True,
            timeout=timeout,
            check=False,
        )
        if res.returncode == 0 and res.stdout.strip():
            return res.stdout.strip()
    except (OSError, subprocess.SubprocessError):
        return None
    return None


def detect_hostname() -> str:
    if platform.system() == "Darwin":
        local = _run_text(["scutil", "--get", "LocalHostName"])
        if local:
            return local
    return socket.gethostname().split(".")[0] or "workstation"


def detect_ram_gib() -> int | None:
    try:
        if hasattr(os, "sysconf") and "SC_PAGE_SIZE" in os.sysconf_names and "SC_PHYS_PAGES" in os.sysconf_names:
            total = os.sysconf("SC_PAGE_SIZE") * os.sysconf("SC_PHYS_PAGES")
            if total > 0:
                return max(1, round(total / (1024**3)))
    except (OSError, ValueError):
        pass
    out = _run_text(["sysctl", "-n", "hw.memsize"])
    if out and out.isdigit():
        return max(1, round(int(out) / (1024**3)))
    return None


def detect_nvidia_gpus() -> list[dict[str, Any]]:
    out = _run_text(
        [
            "nvidia-smi",
            "--query-gpu=index,name,memory.total,compute_cap",
            "--format=csv,noheader,nounits",
        ]
    )
    if not out:
        return []
    gpus: list[dict[str, Any]] = []
    for line in out.splitlines():
        parts = [p.strip() for p in line.split(",")]
        if len(parts) < 4:
            continue
        idx, name, mem_mib, cc = parts[0], parts[1], parts[2], parts[3]
        try:
            vram_gib = max(1, round(float(mem_mib) / 1024.0))
        except ValueError:
            vram_gib = None
        cuda_arch = f"sm{cc.replace('.', '')}" if cc and cc[0].isdigit() else None
        gpus.append(
            {
                "vendor": "nvidia",
                "index": int(idx) if idx.isdigit() else len(gpus),
                "name": name,
                "vram_gib": vram_gib,
                "compute_cap": cc,
                "cuda_arch": cuda_arch,
            }
        )
    return gpus


def detect_apple_silicon() -> dict[str, Any] | None:
    if platform.system() != "Darwin":
        return None
    chip = _run_text(["sysctl", "-n", "machdep.cpu.brand_string"]) or platform.processor() or "Apple Silicon"
    ram_gib = detect_ram_gib()
    return {
        "vendor": "apple",
        "chip": chip,
        "unified_memory_gib": ram_gib,
    }


def detect_engines() -> list[str]:
    found: list[str] = []

    def add(name: str) -> None:
        if name not in found:
            found.append(name)

    for name in ENGINE_BINARIES:
        if shutil.which(name):
            add(name)

    # Scan common user/Homebrew/local bin directories for versioned or non-PATH binaries
    extra_dirs = [
        Path("/usr/local/bin"),
        Path("/opt/homebrew/bin"),
        Path.home() / ".local/bin",
    ]
    for d in extra_dirs:
        if not d.is_dir():
            continue
        for name in ENGINE_BINARIES:
            if (d / name).exists() or any(d.glob(f"{name}-*")):
                add(name)

    # Also check running processes so active LaunchAgents / daemons are caught
    ps_out = _run_text(["ps", "-Ao", "comm="])
    if ps_out:
        running_lines = [Path(line.strip()).name for line in ps_out.splitlines() if line.strip()]
        for proc in running_lines:
            for name in ENGINE_BINARIES:
                if proc == name or proc.startswith(f"{name}-"):
                    add(name)

    return found


def detect_environment() -> dict[str, Any]:
    gpus = detect_nvidia_gpus()
    apple = detect_apple_silicon()
    ram_gib = detect_ram_gib()
    engines = detect_engines()
    host = detect_hostname()

    # Prefer highest-VRAM GPU as primary compute card
    primary_gpu = max(gpus, key=lambda g: g.get("vram_gib") or 0) if gpus else None
    return {
        "hostname": host,
        "os": platform.system(),
        "arch": platform.machine(),
        "ram_gib": ram_gib,
        "gpus": gpus,
        "primary_gpu": primary_gpu,
        "apple_silicon": apple,
        "detected_engines": engines,
    }


def build_starter_configs(env: dict[str, Any]) -> tuple[dict[str, Any], dict[str, Any], str]:
    today = dt.date.today().isoformat()
    engines = env.get("detected_engines") or []
    primary_gpu = env.get("primary_gpu")
    apple = env.get("apple_silicon")

    is_mac = bool(apple and not primary_gpu)
    host_role = "laptop" if is_mac else "workstation"

    if primary_gpu:
        gpu_label = primary_gpu["name"]
        vram = primary_gpu.get("vram_gib") or 16
        arch = primary_gpu.get("cuda_arch") or "cuda"
        rig_block: dict[str, Any] = {
            "workstation": {
                "name": env.get("hostname") or "workstation",
                "gpu": gpu_label,
                "vram_gib": vram,
                "cuda_arch": arch,
                "ram_gib": env.get("ram_gib") or 32,
            }
        }
        gpu_knob = arch.upper()
    elif apple:
        chip = apple["chip"]
        mem = apple.get("unified_memory_gib") or 24
        rig_block = {
            "laptop": {
                "name": env.get("hostname") or "mac",
                "chip": chip,
                "unified_memory_gib": mem,
            }
        }
        gpu_knob = chip
    else:
        rig_block = {
            "workstation": {
                "name": env.get("hostname") or "workstation",
                "gpu": "CPU / local accelerator",
                "vram_gib": 0,
                "ram_gib": env.get("ram_gib") or 32,
            }
        }
        gpu_knob = "CPU"

    engine_name = engines[0] if engines else ("mlx-serve" if is_mac else "llama.cpp")

    sources: dict[str, Any] = {
        "hf_orgs": [
            {
                "id": "hf_qwen",
                "author": "Qwen",
                "why": "Upstream Qwen base checkpoints",
                "quiet_after_days": 30,
                "limit": 10,
            }
        ],
    }
    gh_releases: list[dict[str, Any]] = []
    gh_tags: list[dict[str, Any]] = []

    if not is_mac or "llama-server" in engines:
        gh_releases.append(
            {
                "id": "gh_llamacpp_releases",
                "repo": "ggml-org/llama.cpp",
                "why": "Upstream llama.cpp releases and quant/kernel updates",
                "quiet_after_days": 7,
                "limit": 5,
            }
        )
    if "ninfer-serve" in engines:
        gh_tags.append(
            {
                "id": "gh_ninfer_tags",
                "repo": "iamwavecut/ninfer-all",
                "why": "ninfer-all point tags",
                "quiet_after_days": 7,
                "limit": 15,
            }
        )
    if "mlx_lm.server" in engines or "mlx-serve" in engines or is_mac:
        gh_tags.append(
            {
                "id": "gh_mlxlm_tags",
                "repo": "ml-explore/mlx-lm",
                "why": "Apple Silicon MLX inference runtime tags",
                "quiet_after_days": 30,
                "limit": 10,
            }
        )
    if "vllm" in engines:
        gh_releases.append(
            {
                "id": "gh_vllm_releases",
                "repo": "vllm-project/vllm",
                "why": "vLLM releases",
                "quiet_after_days": 14,
                "limit": 5,
            }
        )
    if gh_releases:
        sources["github_releases"] = gh_releases
    if gh_tags:
        sources["github_tags"] = gh_tags

    tuneables = {
        "version": 1,
        "rig": rig_block,
        "priority_keywords": [
            "qwen",
            "mlx" if is_mac else "gguf",
            "speculative",
            "mtp",
            "min_p",
        ],
        "sources": sources,
    }

    if is_mac:
        base_config = {
            "base": "Replace with model name",
            "quant": "4-bit MLX",
            "format": "MLX / Metal",
            "build": engine_name,
            "gpu": gpu_knob,
            "lora": "none",
            "vector": "none",
            "adapter": "none",
            "passes": "1",
            "omega": "off",
            "context": "65,536",
            "kv": "fp8",
            "hostkv": "0 MiB",
            "vision": "off",
            "draft": "none",
            "tokens": "0",
            "temp": "0.8",
            "topk": "20",
            "topp": "0.95",
            "minp": "0.05",
            "reason": "conclude",
        }
        na_knobs = ["residency", "cache", "adaptive", "ngram", "gdn"]
    else:
        base_config = {
            "base": "Replace with model name",
            "quant": "Q4_K_M",
            "format": "GGUF",
            "build": engine_name,
            "gpu": gpu_knob,
            "lora": "none",
            "vector": "none",
            "adapter": "none",
            "passes": "1",
            "omega": "off",
            "context": "65,536",
            "kv": "q8_0",
            "hostkv": "0 MiB",
            "vision": "off",
            "residency": "vram",
            "cache": "auto",
            "adaptive": "off",
            "ngram": "none",
            "draft": "none",
            "tokens": "0",
            "temp": "0.8",
            "topk": "20",
            "topp": "0.95",
            "minp": "0.05",
            "reason": "conclude",
        }
        na_knobs = []

    family: dict[str, Any] = {
        "id": "primary",
        "name": "Primary Local Model",
        "short_name": "Primary",
        "host_role": host_role,
        "tier": "active",
        "desc": "Replace with your active daily-driver model",
        "summary": f"{engine_name} · {gpu_knob}",
        "overview_keys": ["base", "quant", "build", "context", "temp"],
        "hero": "—",
        "unit": "s",
        "delta": "Initial baseline captured by azimuth-init",
        "base_config": base_config,
        "steps": [
            {
                "id": "s1",
                "title": "Initial baseline",
                "state": "live",
                "date": today,
                "why": (
                    "Starter baseline generated by azimuth-init. Replace base_config and "
                    "add hf_repo: 'owner/repo' to enable automatic Hugging Face lineage."
                ),
            }
        ],
        "branches": [],
    }
    if na_knobs:
        family["na"] = na_knobs

    lineage = {
        "version": 1,
        "scorecard": {
            "started_on": today,
            "pitches_made": 0,
            "pitches_accepted": 0,
            "shipped_live": 0,
            "pruned_after_test": 0,
        },
        "families": [family],
    }

    brief = f"""# Azimuth Research Brief

Everything is a hypothesis. Never assume an upstream release is faster or better on this machine until it is measured.

## Hardware Envelope
- Host: `{env.get('hostname', 'workstation')}` ({env.get('os')} / {env.get('arch')})
- Detected engines: `{', '.join(engines) if engines else 'none detected'}`
- System RAM: `{env.get('ram_gib') or 'unknown'} GiB`

## Ground Rules
1. Only pitch upgrades that fit inside the hardware envelope declared in `tuneables.yaml`.
2. Record every kept change as a minimal `set:` delta in `lineage.yaml` — never invent benchmark numbers.
3. Keep rejected experiments (`state: pruned`) as receipts so dead ends are never re-tested blindly.
"""
    return tuneables, lineage, brief


def _yaml_scalar(value: Any) -> str:
    if value is None:
        return "null"
    if isinstance(value, bool):
        return "true" if value else "false"
    if isinstance(value, (int, float)):
        return str(value)
    text = str(value)
    if (
        text
        and not any(ch in text for ch in ':#{}[]&*!|>\'"%@`,\n\r\t')
        and text == text.strip()
        and text.lower() not in ("true", "false", "null", "yes", "no", "on", "off", "~")
        and not text.startswith(("-", "?", "0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "."))
    ):
        return text
    return json.dumps(text, ensure_ascii=False)


def _dump_yaml_fallback(data: Any, indent: int = 0) -> str:
    pad = " " * indent
    if isinstance(data, dict):
        if not data:
            return "{}"
        lines: list[str] = []
        for k, v in data.items():
            key = _yaml_scalar(k)
            if isinstance(v, (dict, list)) and v:
                lines.append(f"{pad}{key}:")
                lines.append(_dump_yaml_fallback(v, indent + 2))
            else:
                lines.append(f"{pad}{key}: {_yaml_scalar(v) if not isinstance(v, (dict, list)) else ('[]' if isinstance(v, list) else '{}')}")
        return "\n".join(lines)
    if isinstance(data, list):
        if not data:
            return "[]"
        lines = []
        for item in data:
            if isinstance(item, dict) and item:
                first = True
                for k, v in item.items():
                    key = _yaml_scalar(k)
                    prefix = f"{pad}- " if first else f"{pad}  "
                    first = False
                    if isinstance(v, (dict, list)) and v:
                        lines.append(f"{prefix}{key}:")
                        lines.append(_dump_yaml_fallback(v, indent + 4))
                    else:
                        val_str = _yaml_scalar(v) if not isinstance(v, (dict, list)) else ("[]" if isinstance(v, list) else "{}")
                        lines.append(f"{prefix}{key}: {val_str}")
            elif isinstance(item, list) and item:
                lines.append(f"{pad}-")
                lines.append(_dump_yaml_fallback(item, indent + 2))
            else:
                val_str = _yaml_scalar(item) if not isinstance(item, (dict, list)) else ("[]" if isinstance(item, list) else "{}")
                lines.append(f"{pad}- {val_str}")
        return "\n".join(lines)
    return f"{pad}{_yaml_scalar(data)}"


def _dump_yaml(data: Any) -> str:
    try:
        import yaml  # type: ignore

        return yaml.safe_dump(data, sort_keys=False)
    except ImportError:
        return _dump_yaml_fallback(data) + "\n"


def write_starter_dir(out_dir: Path, env: dict[str, Any], force: bool = False) -> list[Path]:
    out_dir.mkdir(parents=True, exist_ok=True)
    tuneables, lineage, brief = build_starter_configs(env)
    targets = {
        out_dir / "tuneables.yaml": _dump_yaml(tuneables),
        out_dir / "lineage.yaml": _dump_yaml(lineage),
        out_dir / "AZIMUTH.md": brief,
    }
    existing = [p for p in targets if p.exists()]
    if existing and not force:
        joined = ", ".join(str(p) for p in existing)
        raise FileExistsError(f"Refusing to overwrite existing files without --force: {joined}")
    written: list[Path] = []
    for path, content in targets.items():
        path.write_text(content, encoding="utf-8")
        written.append(path)
    return written


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        prog="azimuth-init",
        description="Inspect local GPU/LLM environment and optionally scaffold a starter Azimuth config directory.",
    )
    parser.add_argument(
        "--write",
        type=Path,
        default=None,
        help="Scaffold tuneables.yaml, lineage.yaml, and AZIMUTH.md into this directory",
    )
    parser.add_argument(
        "--force",
        action="store_true",
        help="Overwrite existing files when used with --write",
    )
    args = parser.parse_args(argv)

    env = detect_environment()
    if args.write is not None:
        written = write_starter_dir(args.write, env, force=args.force)
        print(json.dumps({"environment": env, "written": [str(p) for p in written]}, indent=2))
    else:
        print(json.dumps(env, indent=2))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
