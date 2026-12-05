---
name: azimuth
description: Install, configure, and maintain Azimuth — a local-LLM model lineage, configuration tree, and experiment tracker. Use when asked to set up Azimuth for a machine, log a new model/config/benchmark result, promote or reject an experiment branch, or run a daily upstream release scout against /api/intake.json.
---

# Azimuth Agent Skill

Azimuth is a read-only local-LLM model lineage dashboard, deterministic YAML compiler, and upstream release watcher. It does **not** run inference itself — it tracks how each local model family on the user's rig was assembled, tuned, benchmarked, promoted, or rejected.

**Core rule:** Everything is a hypothesis. Never invent benchmark numbers, never overwrite live inference server configs without explicit user approval, and always validate `lineage.yaml` with `--strict` before finishing.

---

## Workflow 1: One-Shot Onboarding (New User / New Machine)

Use this when the user asks you to install or set up Azimuth for their machine.

1. **Inspect hardware first (zero dependencies)** right after cloning:
   ```bash
   python3 -m azimuth.bootstrap
   ```
   Also inspect whatever local LLM server configs, LaunchAgents, systemd units, or model directories exist on the machine (`llama-server`, `ninfer-serve`, `tensorfold-native`, `vllm`, `ollama`, `mlx-serve`, `sushi`, `~/.omp/agent/models.yml`, etc.) so you capture their **real** active models and flags instead of placeholder text.
2. **Create a local virtualenv and install Azimuth** (avoids PEP 668 system-Python errors on macOS Homebrew, Arch, Ubuntu 24+):
   ```bash
   python3 -m venv .venv
   .venv/bin/pip install -e .
   ```
3. **Scaffold a config directory** (default `my-rig/`, gitignored):
   ```bash
   .venv/bin/azimuth-init --write my-rig
   ```
   Then edit `my-rig/tuneables.yaml` and `my-rig/lineage.yaml` to match the user's real rig:
   - Set exact GPU/Apple Silicon specs, RAM, and upstream GitHub/Hugging Face sources in `my-rig/tuneables.yaml`.
   - If the user has an INI-style router preset (e.g. `profile-router.conf`) or benchmark JSONL log, set `router_config` / `workbench_results` under `rig.workstation` or `rig.laptop`.
   - In `my-rig/lineage.yaml`, create one `families[]` entry per active model (`tier: active`) and standby model (`tier: standby`). For models the user wants to track that are not downloaded or running yet, use `state: planned` on the baseline step.
   - Always set `hf_repo: "owner/repo"` on steps/branches that come from Hugging Face so Azimuth automatically walks `base_model` provenance and quant metadata.
   - Put only genuinely measured metrics in `metrics:` — leave `hero: "—"` if no benchmark has been run yet.
4. **Compile, validate strictly, start the UI, and open it for the user:**
   - Local Python (auto-uses `.venv` and auto-seeds a fresh DB):
     ```bash
     ./scripts/run.sh my-rig 8045
     ```
     (Run in background/daemon mode so the terminal returns, verify `http://127.0.0.1:8045/api/tree.json` and `http://127.0.0.1:8045/api/health.json` return HTTP 200 with `ok: true`, and open `http://127.0.0.1:8045` in the user's browser — e.g. `open http://127.0.0.1:8045` on macOS, `xdg-open http://127.0.0.1:8045` on Linux, or your IDE preview panel — and print the clickable URL.)
   - Or Docker Compose: `AZIMUTH_CONFIG_DIR=./my-rig docker compose up --build -d` (serves on `http://localhost:8045`).

---

## Workflow 2: Log a Change, Experiment, Promotion, or Rejection

Use this whenever the user tunes a knob, upgrades an engine, tests an adapter/quant/drafter, or finishes a benchmark.

### Schema rules (read `docs/schema.md` for full details)
- **Parent inheritance:** Every family starts from `base_config` and evolves through `steps[]`. List **only changed knobs** under `set:` at each step.
- **Step states (`steps[].state`):**
  - `sup` — earlier kept step in the chain (`KEPT` in UI)
  - `live` — currently running configuration (`LIVE ◆` in UI; only one step per family should be `live`)
  - `testing` — staged or benchmarked revision, not live yet (`TESTING` in UI)
  - `planned` — planned baseline for a model not downloaded or run yet (`PLANNED` in UI)
- **Branch states (`branches[].state`):**
  - `queued` — upstream idea or release **not tested yet** (`◇ UNTESTED` if `idea_stage: runs_on_hardware` and no `block:`, otherwise `◇ BLOCKED`)
  - `testing` — **already benchmarked** on this rig, awaiting user decision (`● BENCHMARKED`)
  - `pruned` — **tested and rejected**, kept as a receipt (`× REJECTED`)
- **Valid knob keys:** `base`, `quant`, `format`, `build`, `gpu`, `lora`, `vector`, `adapter`, `passes`, `omega`, `context`, `kv`, `hostkv`, `vision`, `gdn`, `residency`, `cache`, `adaptive`, `ngram`, `draft`, `tokens`, `temp`, `topk`, `topp`, `minp`, `reason`.

### Common operations
- **Add an untested idea:** Append to `branches[]` with `state: queued`, `parent: <live_step_id>`, `key: <knob>`, `new: <proposed_value>`, `idea_stage: runs_on_hardware` (or add `block: "..."` if blocked), `why`, and `evidence[]` URLs.
- **Record a benchmarked experiment:** Set `state: testing` on the branch, attach `workbench_id` (if logged in `results.jsonl`) and/or exact measured `metrics: [[label, before, after], ...]`, and summarize real findings in `why:`.
- **Promote a winner to live:** Change the previous live step's `state` from `live` → `sup`, append a new step with `state: live` and minimal `set:` deltas + measured `metrics`, and remove (or reparent) the promoted branch.
- **Reject a dead end:** Set `state: pruned` on the branch, record the exact measured numbers that caused the rejection, and write a clear verdict in `why:`.

After any edit, re-run the collector with `--strict` (using `--skip-network` for instant offline recompiles) and verify `drifts=0` (or report any real drift to the user).

---

## Workflow 3: Daily Upstream Scout (Read-Only)

If the user schedules a daily agent task to check upstream releases:

1. Read `<out_dir>/intake.json`, `<out_dir>/status.json`, `<config_dir>/tuneables.yaml`, `<config_dir>/lineage.yaml`, and `<config_dir>/AZIMUTH.md`.
2. Flag any degraded/quiet sources from `status.json` or live router drifts from `tree.json`.
3. Filter new `intake.json` items strictly against the user's hardware envelope (`vram_gib`, `ram_gib`, `cuda_arch` / `chip`) and active model families. Ignore anything that won't fit or duplicates an already `pruned` branch.
4. Pitch at most **1–2 concrete, testable upgrades** with links and why they matter on this hardware. Never compile binaries, download weights, or change live configs during the scout pass — wait for user approval.
