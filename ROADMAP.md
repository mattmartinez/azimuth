# Azimuth Roadmap

Azimuth is a local-first **model lineage dashboard, experiment receipt store, and upstream release inbox** for people tuning local LLMs. Every item below is ranked by **ecosystem impact** (value to existing local-LLM workflows) while keeping the single Go binary small and focused.

## What Azimuth Will NOT Become (Anti-Bloat Guardrails)

- **Not an inference server or model runner.** Use `llama.cpp`, `ninfer-serve`, `vLLM`, `SGLang`, `MLX`, `ExLlamaV3`, or `llama-swap` to serve models; Azimuth watches and tracks them.
- **Not a heavy MLops platform.** No external database, no accounts, no telemetry, no Node/Python runtime dependencies.
- **Not a synthetic benchmark runner or bandwidth estimator.** Azimuth imports real receipts from trusted harnesses instead of inventing toy scores or single-number bandwidth ceilings that break down across MoE, offload, and speculative decoding.

---

## Tier 1: High-Signal Ecosystem Bridges (Shipped in v0.6.0)

1. **`llama-swap` `config.yaml` live drift detection** *(Shipped)*
   - Parse `llama-swap` YAML configs (including global/model `macros:`, aliases, and multi-line `cmd:` CLI flags) alongside `ninfer-serve` and `llama-server` INI presets.
   - Set `router_config` on your rig and match `model_id` on a family to unlock automatic 2-second drift detection for `llama-swap` setups.

2. **Import `inference-optimisation-skill` `ledger.jsonl` receipts** *(Shipped)*
   - Native `azimuth import ledger.jsonl` support (`--run <name>` to select any row or default to the latest run) with `c1_decode` median + standard error from `c1_all`, `cN_aggregate`, cold `prefill_<L>`, `ttft_short_ms`, `startup_s`, `mem_peak_gib`, and `long` retrieval checks.
   - Turns raw hill-climb ledgers into clickable, apples-to-apples Lineage Tree receipts.

---

## Tier 2: Sharing & Discovery Loops (Shipped in v0.7.0)

3. **Live interactive GitHub Pages demo (`mattmartinez.github.io/azimuth`)** *(Shipped)*
   - Builds `examples/` via `azimuth compile --skip-network --strict` on every push so visitors can click through the Lineage Tree, Inspector, Benchmarks, and Inbox before installing.

4. **`azimuth export` (Markdown Rig Card + Azimuth Recipe JSON)** *(Shipped)*
   - `azimuth export <config-dir> [family-id] --format markdown`: shareable tuning receipt with hardware envelope, selected live knobs, evidence-labeled evolution with paired deltas, drift warning, and rejected dead ends for GitHub issues, PRs, and `r/LocalLLaMA`.
   - `azimuth export <config-dir> [family-id] --format recipe`: Azimuth recipe JSON (`weights`, `engine`, active `set` knobs, measured `proof`, and `rejected` dead ends).

5. **1-line Go install** *(Shipped)*
   - `go install github.com/mattmartinez/azimuth/cmd/azimuth@latest` alongside Docker and GitHub Releases. (Homebrew tap deferred until users ask.)

---

## Tier 3: Zero-Friction Onboarding & Permalinks (Shipped in v0.8.0)

6. **Zero-YAML first run (`azimuth init --from-llama-swap` / `--from-ledger`)** *(Shipped)*
   - Point `azimuth init --write my-rig` at an existing `llama-swap` `config.yaml` and/or a multi-row `ledger.jsonl` hill-climb to generate families, live drift wiring, kept steps, attached receipts, and rejected branches in a single command.

7. **Shareable permalinks + static rig export (`#family/node` & `azimuth export --format site`)** *(Shipped)*
   - Deep-link URL fragments (`#<family>/<node>`) plus one-click **Copy link** in the Inspector and optional `--base-url` on Markdown Rig Cards so every shared receipt opens the exact step or rejected branch.
   - `azimuth export <dir> --format site --out <dist>` emits a self-contained static dashboard directly from Azimuth's embedded web assets without cloning the repo.

---

## Tier 4: Live Model Watch, Multi-Seed Receipts, and Evidence-First UI (Shipped in v0.9.15 and v0.9.16)

8. **Live-model ancestry watch, pinned engine commits, and source regex filters** *(Shipped)*
   - Automatically watch the Hugging Face repo and base-model ancestry behind every `live` step (`live_models`), alert when weights or chat templates change, list upstream commits since each `pinned` engine build (`since_build`), track quantized builds with `hf_derivatives`, and filter noisy sources with `include` and `exclude` regular expressions.

9. **KILN, `swe26`, and `sregym` multi-seed receipts with 95% confidence ranges** *(Shipped)*
   - Pool repeat seeds into one setup receipt with `passed/total`, Wilson 95% confidence intervals, Student-t timing intervals, per-seed marks, per-task breakdowns, and Newcombe-Wilson ranges on each difference (`can't tell apart yet` until the range excludes zero).

10. **Evidence-first UI, `settled` branch state, `/` search, and tree keyboard navigation** *(Shipped)*
    - Remove prose metric guessing, mark unlinked live setups `drift not checked`, reserve amber for open decisions via `state: settled`, replace overview counters with a compact `Needs you` list, flag Inbox items whose repo or pull request you already rejected, and navigate via `/` search and arrow keys.

---

## Tier 5: Quality Gates (Later)

11. **Optional evidence-backed Qualification Gates (`load · chat · reason · tools · ctx · speed`)**
    - Optional pass/fail/untested gate strip imported from real evals or harness results so a fast quant that silently breaks tool calling or long-context recall never reads like a clean win. Never run synthetic evals inside Azimuth.
