# Azimuth Schema & API Reference

Azimuth uses **schema version `1`** across both its declarative YAML inputs and compiled read-only JSON outputs.

---

## Input Files

### 1. `tuneables.yaml`

Defines hardware envelopes, optional paths to live router / benchmark files, priority keywords, and allowlisted upstream sources.

```yaml
version: 1

rig:
  workstation:
    name: workstation
    gpu: "NVIDIA RTX 5070 Ti"
    vram_gib: 16
    cuda_arch: sm120a
    ram_gib: 64
    router_config: profile-router.conf      # optional, relative to --repo-root
    workbench_results: results.jsonl        # optional, relative to --repo-root
    pinned:                                 # optional, the engine build you run
      engine: engine-name
      commit: a1b2c3d4e5                    # full or short commit SHA
      repo: owner/repo                      # optional if a GitHub source has the engine's name
  laptop:
    name: laptop
    chip: "Apple Silicon"
    unified_memory_gib: 24

priority_keywords:
  - qwen4
  - dflash2

sources:
  github_tags:
    - id: gh_engine_tags
      repo: owner/repo
      quiet_after_days: 7
      limit: 15
  github_releases:
    - id: gh_engine_releases
      repo: owner/repo
      quiet_after_days: 14
      limit: 5
  github_prs:
    - id: gh_engine_prs
      repo: owner/repo
      state: all
      quiet_after_days: 7
      limit: 15
  hf_orgs:
    - id: hf_org
      author: OrgName
      include: ["(?i)qwen|muse"]            # optional regex or list of regexes
      exclude: ["(?i)image|flux|diffusion"] # optional regex or list of regexes
      quiet_after_days: 30
      limit: 10
  hf_derivatives:
    - id: hf_builds
      base: owner/base-model
      formats: [gguf, basalt]               # optional, keeps only these formats
      max_gib: 16                           # optional, defaults to VRAM plus RAM
      quiet_after_days: 30
      limit: 100
```

#### How Azimuth reads sources

- Azimuth reads `github_prs`, `hf_orgs`, and `hf_derivatives` back to the newest update it has already seen. `limit` sets the page size. One poll reads at most 10 pages per source.
- Each pull request has one row in the Inbox. Azimuth updates its state in place. A cleared pull request stays cleared.
- A model returns to the Inbox when its weights or chat template change. Model card edits do not count.
- `hf_derivatives` lists new quantized builds of the model in `base`. Azimuth checks the file sizes and skips a repo when its smallest build is larger than `max_gib`.
- Any source accepts optional `include` and `exclude` Go regular expressions (a string or list of strings) matched against the item title, identifier, and summary. Repos behind a live model bypass source filters.
- Azimuth keeps the items a pattern hides. When you edit a pattern, the hidden items that now match appear in the Inbox. Items you cleared stay cleared, and `azimuth ack` skips hidden items.
- `live_models` is a built-in source. It watches the Hugging Face repo behind each `live` step and every model in its ancestry. The step needs `hf_repo`.
- `engine_workstation` and `engine_laptop` are built-in sources. They list the commits on the default branch after the build in `pinned`. Azimuth keeps up to 1,000 commits.
- An unauthenticated client gets 60 GitHub requests per hour. Set `GITHUB_TOKEN` to raise that limit.

### 2. `lineage.yaml`

Defines model families, their chronological evolution spines (`steps`), and rejected/queued/benchmarked experiments (`branches`).

- **`version`**: must be `1`.
- **`groups`** *(optional)*: custom `[[groupTitle, [[knobKey, knobLabel], ...]], ...]`. Omit to use the built-in 7-group / 26-knob catalog (`base`, `quant`, `format`, `build`, `gpu`, `lora`, `vector`, `adapter`, `passes`, `omega`, `context`, `kv`, `hostkv`, `vision`, `gdn`, `residency`, `cache`, `adaptive`, `ngram`, `draft`, `tokens`, `temp`, `topk`, `topp`, `minp`, `reason`).
- **`scorecard`**: `{started_on, pitches_made, pitches_accepted, shipped_live, pruned_after_test}`.
- **`families[]`**:
  - `id` (unique string), `name`, `short_name`, `host_role` (`workstation` | `laptop`), `tier` *(optional: `active` | `standby`; defaults to first 2 workstation + laptop families as `active`)*, `desc`, `summary`
  - `model_id` *(optional)*: matches a `[section]` in `router_config` for automatic live drift detection
  - `hf_repo` *(optional)*: Hugging Face repo ID (`owner/repo`). Azimuth fetches `/api/models/<repo>` and `README.md` (ETag-cached in the local JSON state file), recursively walks `base_model` ancestry up to 4 hops, extracts weight formats/quant schemes/license/model-card summary, and flags `config_drift` if a derived `hf_repo` is still labeled with only its upstream root name.
  - `na` *(optional)*: list of inapplicable knob keys hidden for this architecture
  - `overview_keys` *(optional)*: up to 5 knob keys previewed on the `Overview` card
  - `base_config`: initial knob map for step 1
  - `steps[]`:
    - `id`, `title`, `state` (`sup` | `live` | `testing` | `planned`), `date`, `hf_repo` *(optional, inherited by subsequent steps)*
    - `set`: only the knobs changed at this revision (parent values inherit automatically; diffs are computed automatically)
    - `workbench_id` *(optional)*: hydrates legacy custom benchmark timing, pass rate, and avg decode from `results.jsonl`
    - `runs` *(optional)*: list of imported `run_id` strings resolved from `<config-dir>/runs/<run-id>.json` (created via `azimuth import`)
    - `baseline_run_id` *(optional)*: explicitly pin which prior `run_id` to compare against
    - `metrics`: list of `[measurement, before, after]` rows (displayed as `DECLARED` unless hydrated)
    - `why`, `evidence: [{url, note}]`, `thread_url`
  - `branches[]`:
    - `id`, `key` (target knob), `title`, `state` (`queued`, `pruned`, `testing`, or `settled`). Use `testing` for open promote or reject decisions and `settled` for finished reference runs or standby variants.
    - `parent` *(optional)*: step `id` where this experiment forked
    - `idea_stage` *(optional)*: `heard_of` | `has_code` | `has_numbers` | `runs_on_hardware` | `tested`
    - `stage`, `block`, `date`, `old`, `new`, `workbench_id`, `runs`, `baseline_run_id`, `metrics`, `why`, `evidence`, `thread_url`

### 3. Imported Benchmark Receipts (`runs/<run-id>.json`)

Run `azimuth import <artifact> --config-dir my-rig` to import native outputs from:
- **`llama-bench -o json`** (prefill `pp`, decode `tg`, and combined `pg` sweeps across occupied context depths; converts `stddev_ts` to standard error of the mean `stddev / sqrt(n)`)
- **`llama-perplexity --kl-divergence`** (mean/median/p99 KLD, same-top-1 %, PPL)
- **`inspect-ai` logs** (`.eval` zip or `.json`: IFEval, BFCL, LiveCodeBench, etc. with exact `*_stderr` pairing or binomial `±` error bars)
- **`inference-optimisation-skill` `ledger.jsonl`** (pass `--run <name>` to pick a specific hill-climb run or omit for the latest row; imports `c1_decode` with SEM from `c1_all`, `cN_aggregate`, cold `prefill_<L>`, `ttft_short_ms`, `startup_s`, `mem_peak_gib`, `long` retrieval, and `LOOP`/`MEM_CAP`/`ON_BATTERY` flags)
- **`kiln-run` (`run.json`), `swe26` JSONL, and `sregym` JSONL**: pass one or more files to `azimuth import` to pool repeat seeds into one setup receipt with `passed/total`, Wilson 95% confidence ranges, per-seed scores, per-task pass counts, run times, and output tokens. SREGym receipts hold the mitigation pass rate and the mean time to mitigate fixed incidents.
- **Canonical JSON** (any custom runner like `llama-benchy`, `RULER`, or private agent evals; always badged `CUSTOM`)

KILN records carry the engine build, context, thinking level, and time limit. `swe26` and `sregym` rows do not, so pass what is missing with `--ctx`, `--thinking`, and `--time-limit`. A flag that contradicts a recorded value stops the import.

Azimuth refuses to pool runs that differ in suite, model, engine build, or settings. Pass `--label <name>` when the seeds of one setup use different model names, and `--engine <name>` when you pool two builds on purpose. `artifact.runs[]` lists each seed with its own model and engine.

Files with the same run name and model count as one seed when they cover different tasks. A run that KILN recorded twice counts once. A seed that graded fewer tasks than planned makes the receipt `partial`, and Azimuth never compares a partial receipt.

Example canonical JSON input for `azimuth import custom.json --config-dir my-rig`:

```json
{
  "suite": "ruler",
  "task": "niah_multikey_3@32k",
  "status": "completed",
  "rig": "RTX 5070 Ti",
  "subject": { "model": "qwen4-35b-q4", "engine": "ninfer-serve 2026-12-05.4" },
  "conditions": { "dataset": "ruler-32k", "context_len": 32768, "sample_count": 100 },
  "metrics": [
    { "key": "accuracy", "label": "Accuracy", "value": 94.0, "unit": "%", "direction": "higher", "sample_count": 100 }
  ]
}
```

Azimuth hashes the protocol fields (`suite`, `suite_version`, `task`, `rig`, `dataset`, `context_len`, `prompt_tokens`, `gen_tokens`, `depth`, `reference`, `scorer`, and `sample_count`) into a `comparison_key`. It also hashes `thinking`, `time_limit_s`, `profile`, and `agent` from `conditions.extra` when a receipt records them. Fixed task-set suites such as `swe26` and `sregym` hash `task_set` instead of `sample_count`, so runs with different repeat counts still compare.

Each entry in `run_results[]` compares a run with its parent's run, and `vs_live` holds the same comparison with the live step:

- `mismatch_reasons[]` says why two runs do not compare, such as `ctx 512 vs 4096`, `samples 541 vs 100`, `time limit 600 vs 1200`, or `candidate run status is partial`. These runs get no deltas.
- `deltas[]` holds each change. `within_noise: true` means that the receipts don't prove the change, and the page shows `can't tell apart yet`. That holds until the 95 percent range of the difference excludes zero. `before_count` and `after_count` say how many runs, tasks, or incidents stand behind each number.
- `caveats[]` says what to know before you trust the changes. When an exam receipt lacks its context, thinking level, or time limit, the numbers still show, but every delta has `within_noise: true`.

Azimuth computes that range with the Newcombe-Wilson method for pass rates and with Student-t for averages. One run on each side never proves a change in run time or output tokens. Time to mitigate compares only the incidents that both runs fixed.

### 4. `snapshot.json` *(optional)*

Stamps Git provenance into `tree.json` when the collector runs outside a `.git` checkout (for example inside a container or Kubernetes PVC):

```json
{"commit": "a1b2c3d", "date": "2026-12-05", "dirty": false}
```

### 5. Router Drift Checks

When `router_config` is configured under `rig.workstation` or `rig.laptop` (relative to `--repo-root`, or an absolute path) and a family declares a matching `model_id`, Azimuth parses either:

- `ninfer-serve` / `llama-server --models-preset` INI files (`[*]` defaults plus `[<model_id>]` overrides, including systemd drop-ins wrapping `echo "..."`), or
- `llama-swap` `config.yaml` files (`models.<id>.cmd` CLI flags, `aliases`, and global/model `macros:` expansion without reading host `${env.*}`).

Both `azimuth serve` and `azimuth compile --interval` watch the resolved `router_config` and `workbench_results` files every 2 seconds and recompile immediately on edits.

Checked keys:

- `context`: `max-context` or `ctx-size`
- `kv`: `kv-dtype`, or `cache-type-k` / `cache-type-v`
- `hostkv`: `host-kv-mib`
- `vision`: `vision`, `mmproj`, or `no-mmproj`
- `residency`: `expert-residency`
- `cache`: `expert-cache-mib`
- `adaptive`: `expert-cache-adaptive`
- `tokens`: `draft-tokens`, `spec-draft-n-max`, or `draft-max`
- `temp`: `temperature` or `temp`
- `topk`: `top-k`
- `topp`: `top-p`
- `minp`: `min-p`
- `reason`: `reasoning-loop` or `reasoning`

If `router_config` is configured but missing, unreadable, or has no `[model]` sections, Azimuth flags an explicit drift warning instead of reporting `0 DRIFT`. When no family is matched to `router_models` (for example on Ollama, LM Studio, vLLM, or CLI-only setups), Azimuth displays `DRIFT NOT CHECKED` in the footer and labels each live model `drift not checked`.

> **Docker note:** Keep `router_config` inside your mounted config directory (`my-rig/`) rather than bind-mounting a single file from the host, since editors that save via atomic rename can leave a single-file Docker mount pointing at the old inode. For host files outside `my-rig/`, run the native `azimuth serve` binary directly.

---

## Compiled Read-Only JSON API

| Endpoint | Contents |
|---|---|
| `GET /api/tree.json` | `schema_version`, `version`, `generated_at`, `snapshot`, `footnote`, `rig`, `router_models`, `counts` (including `settled`), `scorecard`, `groups`, `suites`, `runs`, `benchmarks`, and resolved `families[]` (with `values`, `config_drift`, per-step `effective_config`, `changes`, `run_results`, and `branches`). |
| `GET /api/status.json` | `schema_version`, `generated_at`, `collector_last_run`, `overall` (`ok` / `warning` / `degraded`), `validation_error`, `new_items_this_run`, `pending_intake_count`, and per-source status (`ok` / `degraded` / `broken` / `quiet` / `needs_auth` / `skipped`). An open page polls only this file and reads the others when it changes, so Azimuth writes it last. |
| `GET /api/intake.json` | Un-triaged upstream items queued from watched GitHub/HF sources (`count`, `priority_count`, `items[]` with `priority_hits`, `url`, `summary`). `state` is the state of a pull request. `reason` says what changed in a model, how large its files are, and whether they fit. `live_model` names the live model that comes from this repo. `items[]` holds up to 200 items, newest first. When more are pending, Azimuth keeps repos behind live models first, then priority keyword matches. `status.json` `pending_intake_count` reports the full pending total. `since_build[]` lists the commits after each `pinned` build (`host`, `engine`, `repo`, `build`, `url`, `checked_at`, `count`, `complete`, and `mentions[]` grouped by the live models they name). `complete: false` means that Azimuth did not reach the build, so `count` is a minimum. |
| `GET /api/health.json` | Compact probe endpoint (`schema_version`, `ok`, `overall`, `validation_error`, `collector_last_run`, `pending_intake_count`, `live_families`, `queued_ideas`, `config_drifts`). |

## Upstream Inbox, Auto-Baseline & `azimuth ack`

- **Per-source auto-baseline:** In `azimuth serve` (and `azimuth compile --auto-seed`), each watched source in `tuneables.yaml` automatically marks its initial historical backlog as already triaged on its first successful poll (`last_ok == null`). Only genuinely new releases, commits, and uploads after that baseline enter `/api/intake.json` and the UI **Inbox** dialog (which displays split release/model and PR counts on the top bar button). Adding a new source later baselines only that new source; removing a source hides its orphaned items immediately.
- **State file resolution & locking:** `serve`, `compile`, and `ack` resolve the state JSON path in order: `--state` (or `--db`), `AZIMUTH_STATE` environment variable (set in Docker and Kubernetes manifests), then `<config-dir>/.state/azimuth-state.json`. All load-modify-save cycles acquire an exclusive advisory flock on `<state>.lock` and write via `os.CreateTemp` + atomic rename.
- **State file upgrades:** The state file has its own version number. Azimuth upgrades an older file on the first run. Copy the file first if you may go back to v0.9.14 or earlier, because those releases list every recent pull request as new after the upgrade. If the file is not valid JSON, Azimuth keeps it as `<state>.corrupt`, logs the error, and starts with an empty state.
- **Acknowledging triaged items (`azimuth ack`):**
  - `azimuth ack my-rig` prints pending counts (`acked`, `pending`, `priority_pending`, `state_path`) without mutating state.
  - `azimuth ack my-rig --through <RFC3339>` marks all active pending items with `first_seen <= timestamp` as triaged (recommended: pass `intake.json`'s `generated_at` so items arriving mid-triage are not cleared).
  - `azimuth ack my-rig --id <item_id>` (repeatable) marks specific items as triaged and errors on unknown IDs.
  - `azimuth ack my-rig --all` marks all active pending items as triaged.
  - Running `azimuth serve` watches the state file's mtime/size and updates `/api/intake.json`, `/api/status.json`, and `/api/health.json` in memory within ~2 seconds. For static `--out-dir` deployments, pass `--out-dir` and `--config-dir` to `azimuth ack` to recompile static JSON immediately.

## Validation & Failure Behavior

- If `lineage.yaml` or `tuneables.yaml` fails YAML parsing or schema validation (unknown knob, duplicate ID, dangling `parent` step ID, invalid state), Azimuth **preserves the last good `tree.json`** (on disk in `compile` mode, in memory in `serve` mode), writes the exact error into `status.json` (`validation_error`) and `health.json`, and sets `overall: "degraded"`.
- Pass `--strict` in CI or pre-deploy scripts to exit with code `2` on validation errors.

## Zero-YAML Onboarding (`azimuth init`)

`azimuth init --write my-rig` detects local GPUs, Apple Silicon, RAM, and installed engines and writes starter `tuneables.yaml`, `lineage.yaml`, and `AZIMUTH.md`. Pass one or both bridge flags to skip manual YAML editing:

- `--from-llama-swap <config.yaml>`: Parses primary models (expanding global/model `macros:` without reading host `${env.*}`), maps launch flags into `base_config`, sets `model_id`, and wires `router_config` for automatic 2-second drift detection.
- `--from-ledger <ledger.jsonl>`: Imports every row into `runs/` as immutable receipts and builds a hill-climb tree automatically (baseline -> kept improvements ending in `live`; failed checks or slower candidates attached as `pruned` branches).
- `--family <id>`: Optional target family when attaching `--from-ledger` to a multi-model `llama-swap` config (or naming a ledger-only family).

## Exporting Rig Cards, Recipes & Static Sites (`azimuth export`)

Run `azimuth export <config-dir> [family-id]` (or `azimuth export <family-id> --config-dir my-rig`) offline with zero network calls to share a proven configuration:

- `--format markdown` *(default)*: Outputs a Markdown Rig Card with hardware envelope, selected step's effective knobs (preferring `live` over staged `testing` steps), evidence-labeled evolution table (`[llama-bench]`, `[IFEval]`, `[bench]`, `[note]`, paired deltas, `can't tell apart yet` marks, and mismatch reasons), drift warning if present, and rejected dead-end receipts. Pass `--base-url https://.../` to turn every step and rejected dead end into a clickable `#family/node` permalink.
- `--format recipe`: Outputs an Azimuth recipe JSON (`schema_version`, `format: "azimuth-recipe"`, `model`, `state`, `weights`, `engine`, `hardware`, active `set` knobs, `proof` when evidence exists, and `rejected` dead ends).
- `--format site --out <dir>`: Compiles a self-contained static dashboard (`index.html`, `app.js`, `app.css`, `tokens.css`, `favicon.svg`, `.nojekyll`, and `/api/*.json`) using Azimuth's embedded web UI so any `go install` user can host their rig on GitHub Pages, Cloudflare Pages, Netlify, or S3 without cloning the repo.
- Pass `--out <file>` to write `markdown` or `recipe` output to a file instead of stdout.

### Deep-Link Permalinks

The web UI keeps the URL hash in sync with the active view (`#overview`, `#<family-id>`, or `#<family-id>/<node-id>`). Opening a permalink jumps straight to that family (active or standby), selects the exact revision or rejected branch, and opens its Inspector. Use **Copy link** in the Inspector actions to copy the exact URL.
