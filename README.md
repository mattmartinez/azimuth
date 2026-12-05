# Azimuth

[![CI](https://github.com/mattmartinez/azimuth/actions/workflows/ci.yml/badge.svg)](https://github.com/mattmartinez/azimuth/actions/workflows/ci.yml)
[![Agent Security](https://github.com/mattmartinez/azimuth/actions/workflows/agent-security.yml/badge.svg)](https://github.com/mattmartinez/azimuth/actions/workflows/agent-security.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

**Everything is a hypothesis.**

Azimuth is a local-first model lineage dashboard and experiment tracker for running local LLMs. It tracks what you're running, what changed at each step, what you already tested and rejected, and watches GitHub and Hugging Face for updates that fit your hardware. Ships as a single static Go binary with zero runtime dependencies.

<p align="center">
  <img src="assets/azimuth-preview-desktop.png" alt="Azimuth UI preview" width="100%">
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

> **Audit before running:** Your agent reads ~150 lines of plain markdown ([AGENTS.md](AGENTS.md) + [skills/azimuth/SKILL.md](skills/azimuth/SKILL.md)), with no remote install scripts and no hidden Unicode. Scanned on every push by [Cisco AI Defense `skill-scanner`](https://github.com/cisco-ai-defense/skill-scanner) and [scripts/check-unicode.py](scripts/check-unicode.py).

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

Download the binary for your OS/arch from [Releases](https://github.com/mattmartinez/azimuth/releases) (or build from source with `go build -o azimuth ./cmd/azimuth`):

```bash
chmod +x azimuth-* && mv azimuth-* azimuth
./azimuth init --write my-rig
./azimuth serve my-rig --open
```

## What It Tracks

- **Lineage & knob diffs:** Declare `base_config` once and record only what changed (`set:`) at each step, with plain-English explanations for every knob.
- **Hugging Face provenance:** Add `hf_repo: "owner/repo"` to trace derived checkpoints back to their root model, weight format, quant scheme, and model card summary.
- **Verified benchmark receipts (`azimuth import`):** Import real outputs from `llama-bench`, `llama-perplexity --kl-divergence`, `inspect-ai` (IFEval, BFCL, LiveCodeBench), or custom JSON into immutable `runs/` receipts with `±` error bars, `IMPORTED` / `CUSTOM` / `DECLARED` badges, and mechanical apples-to-apples comparability checks. Keep rejected experiments (`pruned`) as receipts so you don't re-test them.
- **Live config drift:** Optionally compares your declared live settings against your inference router config and flags mismatches.
- **Upstream release watch:** Polls allowlisted GitHub repos and Hugging Face orgs hourly with ETag caching and 3-strike health checks.

## Docs & Deployment

- Schema reference: [docs/schema.md](docs/schema.md)
- Kubernetes manifest: [examples/k8s/azimuth.yaml](examples/k8s/azimuth.yaml)
- Run tests: `go test -race ./...`

## License

[MIT](LICENSE)
