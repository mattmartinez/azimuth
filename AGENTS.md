# Agent Instructions for Azimuth

When a user asks you to install, set up, configure, update, or scout with Azimuth on their machine, **read and follow [`skills/azimuth/SKILL.md`](skills/azimuth/SKILL.md)** end-to-end.

Key rules:
- Default install location is `~/azimuth` (unless already inside a cloned `azimuth` repo or the user specified another folder).
- Run `python3 -m azimuth.bootstrap --write my-rig` first (zero dependencies — works with stock `python3`), then inspect the user's real local LLM setup and populate `my-rig/tuneables.yaml` and `my-rig/lineage.yaml` with real values and real Hugging Face `hf_repo` IDs — never invent benchmark numbers.
- **Docker-first:** If Docker/Colima is running (`docker info`), write `.env` (`AZIMUTH_CONFIG_DIR=./my-rig`, `AZIMUTH_PORT=8045`) and launch with `docker compose up --build -d` (auto-restarts, refreshes upstream hourly, and auto-recompiles on YAML edits). Fall back to `.venv` + `./scripts/run.sh my-rig 8045` only if Docker isn't available.
- Verify `http://127.0.0.1:8045/api/health.json` returns `ok: true`, open `http://127.0.0.1:8045` in the user's browser, and **reply in short, plain English** (no jargon, no file-path dumps, plus everyday next-step examples like *"Would this model work on my machine?"*, *"Read this tweet — can we do this here?"*, and *"Try this model"* as specified in Step 5 of `skills/azimuth/SKILL.md`).
