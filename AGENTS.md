# Agent Instructions for Azimuth

When a user asks you to install, set up, configure, update, or scout with Azimuth on their machine, **read and follow [`skills/azimuth/SKILL.md`](skills/azimuth/SKILL.md)** end-to-end.

Key rules:
- Run `python3 -m azimuth.bootstrap` first (zero dependencies) to detect GPU, VRAM/RAM, hostname, and installed/running local LLM engines.
- Use a local `.venv` (`python3 -m venv .venv && .venv/bin/pip install -e .`) so setup works cleanly on PEP 668 Python environments (macOS Homebrew, Arch, Ubuntu 24+).
- Inspect the user's real local LLM setup and populate `my-rig/tuneables.yaml` and `my-rig/lineage.yaml` with real values and real Hugging Face `hf_repo` IDs — never invent benchmark numbers.
- Validate strictly with `--strict` and serve cleanly with `./scripts/run.sh my-rig 8045` (or `AZIMUTH_CONFIG_DIR=./my-rig docker compose up --build`), then open `http://127.0.0.1:8045` for the user.
