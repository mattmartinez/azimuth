# Azimuth

[![CI](https://github.com/mattmartinez/azimuth/actions/workflows/ci.yml/badge.svg)](https://github.com/mattmartinez/azimuth/actions/workflows/ci.yml)
[![Agent Security](https://github.com/mattmartinez/azimuth/actions/workflows/agent-security.yml/badge.svg)](https://github.com/mattmartinez/azimuth/actions/workflows/agent-security.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

**Everything is a hypothesis.**

Azimuth is an open-source local-LLM model lineage, configuration tree, and experiment tracker.

It is a read-only system for tracking how a local model family is assembled, tuned, measured, superseded, rejected, or queued for testing. Instead of flattening model history into a changelog, Azimuth shows the full active configuration, the exact knob diffs at every step, plain-English explanations of what each knob controls, the measured evidence behind each decision, and the dead ends you already tested so you don't retry them blindly.

<p align="center">
  <img src="assets/azimuth-preview-desktop.png" alt="Azimuth UI preview" width="100%">
</p>

## Why Azimuth

Running local LLMs seriously means juggling dozens of coupled knobs across engines, quants, KV dtypes, GPU expert caches, loop adapters, draft methods, and sampling schedules. Over a week of experiments, three things break down:

1. **You lose track of *why* a knob has its current value.**
2. **You forget what already failed** — and waste hours re-testing a quant or offload layout you already pruned.
3. **Your notes drift from the live router config** — and stale upstream watchers fail silently.

Azimuth solves all three with a deterministic compiler and a zero-dependency static UI:

- **Parent-inherited configuration trees:** Declare `base_config` once and list only changed knobs (`set:`) at each step. Azimuth resolves full historical snapshots (`effective_config`) and automatic before/after diffs (`changes`).
- **Automatic Hugging Face lineage & quant provenance:** Point any model, revision, or candidate at an `hf_repo` (`owner/repo`). Azimuth walks `base_model` recursively through the Hugging Face API (ETag-cached in SQLite), extracts weight formats, quant schemes, license, and the author's model-card summary, and flags stale `base` labels when a derived checkpoint is misattributed to its upstream root.
- **Measured evidence, never fake data:** Hydrates benchmark suites directly from JSONL logs, derives modal callouts by rule, and refuses to fall back to invented sample numbers if `/api/tree.json` fails to load.
- **Router drift detection:** Optionally compares declared live knobs against your active inference router preset (e.g., `profile-router.conf`) and flags mismatches directly in the UI.
- **Last-good preservation:** Validates `lineage.yaml` strictly before publishing; a broken edit never blanks the live site — Azimuth keeps the last good `tree.json` and surfaces the exact validation error in `status.json`.
- **Upstream release watcher:** Deterministically polls allowlisted GitHub tags/releases/PRs and Hugging Face orgs with ETag caching, SQLite dedupe, silent-source detection, and 3-strike fault tracking — zero LLMs or secrets required in the collector container.
- **Hardened zero-framework web UI:** Split `index.html`, `tokens.css`, `app.css`, and `app.js` with zero inline scripts, zero inline event handlers, strict URL scheme filtering, and a locked-down `Content-Security-Policy` (`default-src 'none'; script-src 'self'; style-src 'self'`).

## Quick Start

### Option 1: One-Shot Setup with Your Coding Agent (Recommended)

Open a **blank session** with your coding agent (Claude Code, Codex, T3 Code, OpenCode, Cursor, etc.) and paste this:

```text
Clone https://github.com/mattmartinez/azimuth and set it up for my machine. Inspect my GPU and local LLM setup, figure out what I'm running (or what fits on my hardware), get Azimuth running, and open the dashboard in my browser once it's done.
```

That's it. The repo includes [AGENTS.md](AGENTS.md), [CLAUDE.md](CLAUDE.md), [skills/azimuth/SKILL.md](skills/azimuth/SKILL.md), and a zero-dependency hardware/engine detector (`python3 -m azimuth.bootstrap`), so your agent clones Azimuth to `~/azimuth`, detects your GPU/RAM and running models, launches it via Docker Compose on `http://127.0.0.1:8045` (with automatic restarts, hourly upstream refreshes, and live reload on config edits — falling back to a local `.venv` if Docker isn't running), opens your browser, and walks you through what to do next in plain English.

> **Audit before running:** Your agent reads ~120 lines of plain markdown ([AGENTS.md](AGENTS.md) + [skills/azimuth/SKILL.md](skills/azimuth/SKILL.md)) — no remote `curl | sh` scripts, no hidden/bidi Unicode, and continuously scanned on every push by [Cisco AI Defense `skill-scanner`](https://github.com/cisco-ai-defense/skill-scanner) + [scripts/check-unicode.py](scripts/check-unicode.py) in [Agent Security](https://github.com/mattmartinez/azimuth/actions/workflows/agent-security.yml).

To let your agent maintain Azimuth across future sessions too (logging benchmarks, promoting winners, rejecting dead ends, and running a daily upstream scout), install the bundled skill once:

```bash
mkdir -p ~/.claude/skills/azimuth
cp skills/azimuth/SKILL.md ~/.claude/skills/azimuth/SKILL.md
```

From then on, whenever you tune a knob or run a benchmark, just tell your agent: *"Log this run in Azimuth."*

### Option 2: Docker Compose (Instant Demo or Custom Rig)

```bash
git clone https://github.com/mattmartinez/azimuth.git ~/azimuth
cd ~/azimuth
docker compose up --build -d
```

Open **http://127.0.0.1:8045** to inspect the example lineage tree. Both containers auto-restart (`restart: unless-stopped`), the collector polls GitHub and Hugging Face hourly (pass `AZIMUTH_SKIP_NETWORK=1` for offline mode), and edits to `lineage.yaml` or `tuneables.yaml` recompile automatically within ~2 seconds.

Once you have your own config directory (e.g. `my-rig/`), save it in `.env` (gitignored) or pass `AZIMUTH_CONFIG_DIR`:

```bash
printf 'AZIMUTH_CONFIG_DIR=./my-rig\nAZIMUTH_PORT=8045\n' > .env
docker compose up --build -d
```

### Option 3: Local Python CLI (3.11+)

```bash
python3 -m venv .venv
.venv/bin/pip install -e .

# Preview the included example dataset
./scripts/preview.sh

# Or auto-detect your GPU/engines and scaffold ./my-rig/
.venv/bin/azimuth-init --write my-rig
./scripts/run.sh my-rig 8045
```

Or invoke the compiler directly:

```bash
azimuth \
  --repo-root my-rig \
  --config-dir my-rig \
  --db my-rig/.state/azimuth.db \
  --out-dir web/api \
  --strict

python3 -m http.server 8045 --directory web
```

Add `--skip-network` for instant offline recompiles, or export `GITHUB_TOKEN` when polling live GitHub/HF sources to raise API rate limits.

See [docs/schema.md](docs/schema.md) for the complete `lineage.yaml`, `tuneables.yaml`, router drift, and `/api/*.json` specification.

## Repository Layout

```text
azimuth/
├── azimuth/
│   ├── collector.py         # Deterministic YAML validator, tree compiler & source poller
│   └── bootstrap.py         # Read-only GPU/engine detector & starter scaffolder (azimuth-init)
├── skills/azimuth/
│   └── SKILL.md             # Agent skill for one-shot install, logging runs & daily scout
├── web/
│   ├── index.html           # Minimal strict-CSP document shell
│   ├── tokens.css           # Brand & state design tokens
│   ├── app.css              # Responsive desktop/drawer/mobile layout styles
│   ├── app.js               # Zero-framework UI with inline plain-English knob guides
│   ├── azimuth-mark.svg     # 045° bearing dial mark
│   └── favicon.{svg,ico}    # Icons
├── scripts/
│   ├── preview.sh           # One-command offline example preview
│   └── run.sh               # Compile & serve ./my-rig (or ./examples) locally
├── nginx/
│   └── default.conf         # Strict CSP + security headers
├── examples/
│   ├── tuneables.yaml       # Hardware envelope & watched GitHub/HF sources
│   ├── lineage.yaml         # Parent-inherited model lineage example
│   ├── AZIMUTH.md           # Research brief template
│   └── k8s/azimuth.yaml     # Hardened Kubernetes Deployment + CronJob example
├── tests/
│   └── test_azimuth.py      # Unit, validation, bootstrap, drift, and CSP/security tests
├── assets/                  # Brand guide, lockup, and preview imagery
├── Dockerfile               # Multi-target collector + unprivileged web images
└── docker-compose.yml       # Local one-command stack (supports AZIMUTH_CONFIG_DIR)
```

## Schema Overview

### `lineage.yaml`

- `version: 1`
- `groups` *(optional)* — override the default 7-group / 26-knob catalog with your own knob keys and labels.
- `scorecard` — running counts (`started_on`, `pitches_made`, `pitches_accepted`, `shipped_live`, `pruned_after_test`).
- `families[]` — each model family defines:
  - `id`, `name`, `short_name`, `host_role` (`workstation` | `laptop`), `desc`, `summary`
  - `base_config` — starting knob map
  - `steps[]` — chronological spine (`state`: `sup` | `live` | `testing`) with `set:` deltas, optional `workbench_id`, `metrics`, `why`, `evidence`, and `thread_url`
  - `branches[]` — rejected experiments (`pruned`), benchmarked candidates (`testing`), and queued ideas (`queued`) attached to a knob (`key`) and optional `parent` step
  - `model_id` *(optional)* — links the family to a section in your inference router preset for automatic live drift detection

### Provenance (`snapshot.json`)

Place a `snapshot.json` next to `lineage.yaml` (or run the collector inside a Git checkout):

```json
{"commit": "a1b2c3d", "date": "2026-12-05", "dirty": false}
```

Azimuth embeds this provenance into `tree.json` and displays `Data as of <commit> (<date>)` in the footer so stale or dirty deployments are always visible.

## Running Tests

```bash
python3 -m unittest discover -s tests -v
```

## Ethos

*Man's deadliest weapon is his mind.*

## License

[MIT](LICENSE)
