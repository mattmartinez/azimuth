# Azimuth

[![CI](https://github.com/mattmartinez/azimuth/actions/workflows/ci.yml/badge.svg)](https://github.com/mattmartinez/azimuth/actions/workflows/ci.yml)
[![Agent Security](https://github.com/mattmartinez/azimuth/actions/workflows/agent-security.yml/badge.svg)](https://github.com/mattmartinez/azimuth/actions/workflows/agent-security.yml)
[![Live Demo](https://img.shields.io/badge/Live_Demo-GitHub_Pages-ff6b1a)](https://mattmartinez.github.io/azimuth/)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

Azimuth is a model lineage dashboard and experiment tracker for local LLMs. It records each model configuration you run, the settings you change between steps, and the experiments you reject. The server also polls configured GitHub repositories and Hugging Face organizations for new releases, pull requests, and model uploads. Azimuth compiles into a single static Go binary with no runtime dependencies.

Explore the [live demo dashboard](https://mattmartinez.github.io/azimuth/) or open the [Telemetry Card export builder](https://mattmartinez.github.io/azimuth/#qwen4-moe/export) on the example dataset.

<p align="center">
	<img src="assets/azimuth-preview-desktop.png" alt="Azimuth dashboard with a model lineage tree, revision inspector, and benchmark chart" width="100%">
</p>

## Quick start

Choose one of these setup paths to start Azimuth on your machine.

### Set up with a coding agent

Before you run the prompt below, audit [`AGENTS.md`](AGENTS.md) and [`skills/azimuth/SKILL.md`](skills/azimuth/SKILL.md). Neither file downloads remote install scripts. On every push and pull request, the [Agent Security workflow](.github/workflows/agent-security.yml) scans `skills/` with [Cisco AI Defense `skill-scanner`](https://github.com/cisco-ai-defense/skill-scanner). That workflow also runs [`scripts/check-unicode.py`](scripts/check-unicode.py) to reject hidden Unicode characters across tracked text files.

Open a new coding agent session and paste this prompt:

```text
Clone https://github.com/mattmartinez/azimuth and set it up
for my machine. Inspect my GPU and local LLM setup, figure out
what I'm running (or what fits on my hardware), get Azimuth
running, and open the dashboard in my browser once it's done.
```

### Run with Docker

1. Clone the repository and start Azimuth with the example dataset:

```bash
git clone https://github.com/mattmartinez/azimuth.git ~/azimuth
cd ~/azimuth
docker compose up --build -d
```

2. Open `http://127.0.0.1:8045` in your browser. The dashboard loads the example models from `examples/`.

Azimuth runs in one distroless container that restarts after reboots and polls upstream sources every hour. When you edit `lineage.yaml` or `tuneables.yaml`, the server reloads within 2 seconds.

To use your own configuration directory instead of `examples/`, write a `.env` file and restart the container:

```bash
printf 'AZIMUTH_CONFIG_DIR=./my-rig\nAZIMUTH_PORT=8045\n' > .env
docker compose up --build -d
```

### Run as a single binary

Install Azimuth with Go 1.24 or later, or download a prebuilt binary from the [GitHub Releases page](https://github.com/mattmartinez/azimuth/releases).

1. Install Azimuth, create `my-rig`, and start the server:

```bash
go install github.com/mattmartinez/azimuth/cmd/azimuth@latest
azimuth init --write my-rig
azimuth serve my-rig --open
```

2. Confirm that `http://127.0.0.1:8045` opens in your default browser.

If you already use `llama-swap` or `inference-optimisation-skill`, generate `my-rig` from your current configuration and ledger files:

```bash
azimuth init --write my-rig --from-llama-swap /path/to/config.yaml --from-ledger /path/to/ledger.jsonl
```

## What Azimuth tracks

Azimuth compiles `tuneables.yaml`, `lineage.yaml`, and receipts in `runs/` into a read-only web dashboard.

| Area | Behavior |
| --- | --- |
| Configuration lineage | You declare `base_config` once per model family in `lineage.yaml`. Azimuth computes setting diffs from the `set` map on each step. Rejected branches with `state: pruned` remain visible in the tree. |
| Hugging Face provenance | You add `hf_repo` to a step or branch. Azimuth resolves up to four hops of upstream model ancestry along with weight formats, quantization schemes, and model card summaries. |
| Benchmark receipts | You import benchmark output into immutable JSON files under `runs/`. Azimuth labels each result `IMPORTED`, `CUSTOM`, or `DECLARED` and shows standard error intervals. It computes deltas only when the suite, task, context length, sample count, and rig match. |
| Live configuration drift | You set `router_config` in `tuneables.yaml` to a `ninfer-serve` preset, a `llama-server` INI preset, or a `llama-swap` `config.yaml` file. Azimuth checks that file every 2 seconds. When live settings diverge from `lineage.yaml`, the dashboard shows a `CONFIG DRIFT` banner. |
| Upstream updates | You list GitHub repositories, Hugging Face organizations, and base models under `sources` in `tuneables.yaml`. Azimuth polls each source every hour with ETag headers and sets a baseline on the first successful poll. After three consecutive poll failures, Azimuth marks the source as broken. |
| Live model updates | You add `hf_repo` to a live step. Azimuth watches that repo and its base models without a source entry. The Inbox lists the model when its weights or chat template change. |
| Engine commits | You set `engine`, `commit`, and `repo` for the build you run under `pinned` in `tuneables.yaml`. Azimuth lists the upstream commits since that build and groups them by the live models they name. |

## Import benchmark receipts

Run `azimuth import` from a terminal or a benchmark script to write a receipt under `runs/`:

```bash
azimuth import results.json --config-dir my-rig
```

The command reads eight input formats:

- `llama-bench` JSON output from `llama-bench -o json`
- `llama-perplexity --kl-divergence` text output
- Inspect AI `.eval` archives and `.json` exports for suites such as IFEval, BFCL, and LiveCodeBench
- `inference-optimisation-skill` `ledger.jsonl` logs
- KILN `run.json` records (pass multiple files to pool repeat seeds with Wilson 95% confidence ranges)
- `swe26` JSONL logs (pool seeds with `--run` or `--model`)
- `sregym` JSONL logs (mitigation pass rates only)
- Azimuth canonical JSON files for custom benchmark scripts

After `azimuth import` prints the `run_id`, add that value to the `runs` list on the target step or branch in `lineage.yaml`.

## Export benchmark cards and static sites

Open a model family in the dashboard and select **Export**, or press `e`, to open the export dialog. The dialog supports three output formats:

- **Telemetry Card** creates a 2x resolution PNG or SVG image in **Showdown Table** or **Single Model** layout. You can select the **Auto**, **16:9**, **1200×630**, or **1:1** aspect preset. Select **Public-safe filter** to redact private paths, local IP addresses, and `.lan` hostnames.
- **Markdown Rig Card** creates a Markdown summary of the open model family, its measured steps, and its rejected branches.
- **Recipe JSON** writes the model weights, engine, live settings, measured results, and rejected branches as JSON.

<p align="center">
	<a href="https://mattmartinez.github.io/azimuth/#qwen4-moe/export">
		<img src="assets/azimuth-telemetry-card.png" alt="Exported Azimuth Benchmark Showdown Telemetry Card with local model benchmark results" width="100%">
	</a>
</p>

You can also run Markdown, recipe, and static site exports from the command line:

```bash
azimuth export my-rig --format markdown --base-url https://example.com/rig/
azimuth export my-rig --format recipe
azimuth export my-rig --format site --out ./dist
```

Pass `--base-url` with `--format markdown` to include `#family/node` deep links in the Markdown output. Pass `--format site --out ./dist` to build a static dashboard in `./dist`.

To share a single step or branch from the dashboard, select **Copy link** in the inspector. Press `?` in any view to open the keyboard shortcuts dialog.

## Keep Azimuth current

Use these steps to reconcile manual edits and review upstream updates:

- To log changes from other agent sessions, add your absolute `my-rig` path to `~/.claude/CLAUDE.md` or `~/.codex/AGENTS.md`.
- To reconcile manual edits to a watched router file, select **Copy reconcile prompt** on the `CONFIG DRIFT` banner.
- To reconcile Ollama, LM Studio, vLLM, or standalone CLI servers, ask your coding agent to compare your live setup against `lineage.yaml`.
- To review upstream releases and pull requests, select **Inbox** in the top bar or press `i`. Inside that dialog, open **Scout and acknowledgment tools** to copy a triage prompt or an `azimuth ack` command.
- To mark upstream items as reviewed through a specific snapshot, run `azimuth ack my-rig --through <timestamp>`.
- To schedule a daily upstream check, empty the inbox, open **Inbox**, and select **Copy prompt**. Paste that prompt into Claude Code, Codex, or T3 Code.

## Reference and deployment

Use these references and commands to inspect the schema, deploy to Kubernetes, or run tests:

- Read the [schema and API reference](docs/schema.md) for `tuneables.yaml`, `lineage.yaml`, receipt formats, and `/api/*.json` endpoints.
- Check the [roadmap and non-goals](ROADMAP.md) for project scope and planned work.
- Deploy Azimuth on Kubernetes with the [Kubernetes manifest](examples/k8s/azimuth.yaml).
- Run the Go test suite with `go test -race ./...`.

## License

Azimuth uses the [MIT License](LICENSE).
