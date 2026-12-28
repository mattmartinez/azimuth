# Agent Instructions for Azimuth

Before changing any UI, user-facing copy, demo, chart, export or visual asset, **read and follow [DESIGN.md](DESIGN.md)**. It defines Azimuth's Signal Industrial / Research Intelligence style and review checklist.

When a user asks you to install, set up, configure, update, or scout with Azimuth on their machine, **read and follow [`skills/azimuth/SKILL.md`](skills/azimuth/SKILL.md)** end-to-end.

Key rules:
- Default install location is `~/azimuth` (unless already inside a cloned `azimuth` repo or the user specified another folder).
- Inspect the user's real hardware and local LLM setup (via `azimuth init --write my-rig` if `azimuth` or `go` is available, or read-only OS checks like `nvidia-smi` / `sysctl` / `ps`) and populate `my-rig/tuneables.yaml` and `my-rig/lineage.yaml` with real values and real Hugging Face `hf_repo` IDs. Never invent benchmark numbers.
- **Docker-first (or native Go binary):** If Docker/Colima is running (`docker info`), write `.env` (`AZIMUTH_CONFIG_DIR=./my-rig`, `AZIMUTH_PORT=8045`) and launch with `docker compose up --build -d` (single ~11 MB static Go container: auto-restarts, refreshes upstream hourly, and auto-recompiles within 2s on YAML edits). If Docker isn't available and `go` (or a compiled `./azimuth` binary) is present, run `./azimuth serve my-rig --open` detached.
- Verify `http://127.0.0.1:8045/api/health.json` returns `ok: true`, open `http://127.0.0.1:8045` in the user's browser, and **reply in short, plain English** (no jargon, no file-path dumps, plus everyday next-step examples like *"Would this model work on my machine?"*, *"Read this tweet, can we do this here?"*, and *"Try this model"* as specified in Step 5 of `skills/azimuth/SKILL.md`).
