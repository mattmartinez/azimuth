# Azimuth

[![CI](https://github.com/mattmartinez/azimuth/actions/workflows/ci.yml/badge.svg)](https://github.com/mattmartinez/azimuth/actions/workflows/ci.yml)
[![Agent Security](https://github.com/mattmartinez/azimuth/actions/workflows/agent-security.yml/badge.svg)](https://github.com/mattmartinez/azimuth/actions/workflows/agent-security.yml)
[![Live Demo](https://img.shields.io/badge/Live_Demo-GitHub_Pages-ff6b1a)](https://mattmartinez.github.io/azimuth/)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

**Everything is a hypothesis.**

Azimuth is a local-first model lineage dashboard and experiment tracker for running local LLMs. It tracks what you're running, what changed at each step, what you already tested and rejected, and watches GitHub and Hugging Face for updates that fit your hardware. Ships as a single static Go binary with zero runtime dependencies.

### [Try the live demo (example snapshot) ->](https://mattmartinez.github.io/azimuth/) · [Open the Telemetry Card export builder ->](https://mattmartinez.github.io/azimuth/#qwen4-moe/export)

<p align="center">
  <img src="assets/azimuth-preview-desktop.png" alt="Azimuth UI preview" width="100%">
</p>

## Export & Share Your Local Benchmarks (< 60 Seconds)

Run `azimuth init --write my-rig && azimuth serve my-rig --open`, import your `llama-bench`, KLD, Inspect AI, or custom JSON results, and hit **Export (`e`)** to generate a zero-dependency **2× retina Telemetry Card PNG/SVG** (Showdown Table or Single Model, with `Auto` / `16:9` / `1200×630` / `1:1` presets and one-click public-safe redaction), a **Markdown Rig Card**, or **Recipe JSON** directly in your browser.

<p align="center">
  <a href="https://mattmartinez.github.io/azimuth/#qwen4-moe/export">
    <img src="assets/azimuth-telemetry-card.png" alt="Azimuth exported Benchmark Showdown Telemetry Card" width="100%">
  </a>
</p>

## Quick Start

### With Your Coding Agent (Recommended)

Open a blank session with any coding agent chat and paste:

```text
Clone https://github.com/mattmartinez/azimuth and set it up
for my machine. Inspect my GPU and local LLM setup, figure out
what I'm running (or what fits on my hardware), get Azimuth
running, and open the dashboard in my browser once it's done.
```

> **Audit before running:** Your agent reads two small plain-markdown files ([AGENTS.md](AGENTS.md) + [skills/azimuth/SKILL.md](skills/azimuth/SKILL.md)), with no remote install scripts and no hidden Unicode. Scanned on every push by [Cisco AI Defense `skill-scanner`](https://github.com/cisco-ai-defense/skill-scanner) and [scripts/check-unicode.py](scripts/check-unicode.py).

### With Docker

```bash
git clone https://github.com/mattmartinez/azimuth.git ~/azimuth
cd ~/azimuth
docker compose up --build -d
```

Open **http://127.0.0.1:8045**. Runs in one distroless container (~11 MB), auto-restarts, refreshes GitHub/Hugging Face hourly, and reloads within 2 seconds when you edit your YAML. Point it at your own config folder via `.env`:

```bash
printf 'AZIMUTH_CONFIG_DIR=./my-rig\nAZIMUTH_PORT=8045\n' > .env
docker compose up --build -d
```

### Single Binary (No Docker)

Install with Go (`go 1.24+`) or download a prebuilt binary from [Releases](https://github.com/mattmartinez/azimuth/releases):

```bash
go install github.com/mattmartinez/azimuth/cmd/azimuth@latest
azimuth init --write my-rig
azimuth serve my-rig --open
```

Already use `llama-swap` or `inference-optimisation-skill`? Bootstrap directly with zero manual YAML:

```bash
azimuth init --write my-rig --from-llama-swap /path/to/config.yaml --from-ledger /path/to/ledger.jsonl
```

## What It Tracks

- **Lineage & knob diffs:** Declare `base_config` once and record only what changed (`set:`) at each step, with plain-English explanations for every knob.
- **Hugging Face provenance:** Add `hf_repo: "owner/repo"` to trace derived checkpoints back to their root model, weight format, quant scheme, and model card summary.
- **Verified benchmark receipts (`azimuth import`):** Import real outputs from `llama-bench`, `llama-perplexity --kl-divergence`, `inspect-ai` (IFEval, BFCL, LiveCodeBench), `inference-optimisation-skill` (`ledger.jsonl`), or custom JSON into immutable `runs/` receipts with `±` error bars, `IMPORTED` / `CUSTOM` / `DECLARED` badges, and mechanical apples-to-apples comparability checks. Keep rejected experiments (`pruned`) as receipts so you don't re-test them.
- **Live config drift:** Watches `ninfer-serve`, `llama-server` INI presets, and `llama-swap` `config.yaml` (`router_config`) every 2 seconds and flashes an amber `CONFIG DRIFT` banner with a one-click reconcile prompt whenever a manual edit diverges from `lineage.yaml`.
- **Upstream release watch & Inbox:** Polls allowlisted GitHub repos and Hugging Face orgs hourly with ETag caching, per-source auto-baselining, and 3-strike health checks. Click **Inbox (N)** in the topbar (or press `i`) to inspect new releases, copy a safe agent triage prompt, or clear triaged items with `./azimuth ack my-rig --through <timestamp>`.

### Keeping It Fresh (Outside One Chat)

- **Point any future chat at Azimuth:** During setup, let your agent add a 2-line pointer (with your absolute `~/azimuth/my-rig` path) to your global `~/.claude/CLAUDE.md` or `~/.codex/AGENTS.md` so edits made in other threads get logged too.
- **Reconcile manual tweaks:** Edit your INI preset directly and Azimuth flags drift within 2 seconds; for Ollama, LM Studio, vLLM, or CLI flags, ask any agent to *"Reconcile Azimuth with what I'm actually running right now."*
- **Optional morning scout:** Want an automated daily brief? Copy the 1-line schedule prompt from the **Inbox** pop-up into Claude Code, Codex, or T3 Code to review `/api/intake.json` against your hardware every morning and clear triaged items with `azimuth ack`.
- **Shareable exports & permalinks:** Click **Export** (or press `e`) in any model view to generate a **Telemetry Card PNG/SVG** (Showdown Table or Single Model, auto-discovered columns from your own test suites, `16:9` / `1200×630` / `1:1` presets, and built-in public-safe redaction), **Markdown Rig Card**, or **Recipe JSON** straight from your browser, or click **Copy link** in any Inspector pane for a `#family/node` deep link. Press `?` anywhere for keyboard shortcuts. From the CLI or an agent, `azimuth export my-rig --format markdown|recipe|site` supports `--base-url` permalinks and self-contained static site builds (`--format site --out ./dist`).
- **Import receipts from anywhere:** `./azimuth import <file> --config-dir ~/azimuth/my-rig` works straight from any terminal or benchmark script with no chat required.

## Docs & Deployment

- Schema reference: [docs/schema.md](docs/schema.md)
- Roadmap & non-goals: [ROADMAP.md](ROADMAP.md)
- Kubernetes manifest: [examples/k8s/azimuth.yaml](examples/k8s/azimuth.yaml)
- Run tests: `go test -race ./...`

## License

[MIT](LICENSE)
