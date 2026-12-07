# Azimuth Roadmap

Azimuth is a local-first **model lineage dashboard, experiment receipt store, and upstream release inbox** for people tuning local LLMs. Every item below is ranked by **ecosystem impact** (value to existing local-LLM workflows) while keeping the single Go binary small and focused.

## What Azimuth Will NOT Become (Anti-Bloat Guardrails)

- **Not an inference server or model runner.** Use `llama.cpp`, `ninfer-serve`, `vLLM`, `SGLang`, `MLX`, `ExLlamaV3`, or `llama-swap` to serve models; Azimuth watches and tracks them.
- **Not a heavy MLops platform.** No external database, no accounts, no telemetry, no Node/Python runtime dependencies.
- **Not a synthetic benchmark runner.** Azimuth imports real receipts from trusted harnesses instead of inventing toy scores.

---

## Tier 1: High-Signal Ecosystem Bridges (Now)

1. **`llama-swap` `config.yaml` live drift detection** *(Shipping in v0.6.0)*
   - Parse `llama-swap` YAML configs (including global/model `macros:` and multi-line `cmd:` CLI flags) alongside `ninfer-serve` and `llama-server` INI presets.
   - Unlocks automatic 2-second drift detection for the `llama-swap` community with zero config changes.

2. **Import `inference-optimisation-skill` `ledger.jsonl` receipts** *(Shipping in v0.6.0)*
   - Native `azimuth import ledger.jsonl` support (`--run <name>` to select any row or default to the latest run) with `c1_decode` median + standard error from `c1_all`, `cN_aggregate`, cold `prefill_<L>`, `ttft_short_ms`, `startup_s`, `mem_peak_gib`, and `long` retrieval checks.
   - Turns raw hill-climb ledgers into clickable, apples-to-apples Lineage Tree receipts.

---

## Tier 2: Sharing & Discovery Loops (Next)

3. **Live interactive GitHub Pages demo (`mattmartinez.github.io/azimuth`)**
   - Build `examples/` via `azimuth compile --skip-network` on every push so visitors can click through the Lineage Tree, Inspector, Benchmarks, and Inbox in one second before installing.
   - Pair with a short `demo.gif` and a real before/after tuning table in `README.md`.

4. **`azimuth export` (Shareable Rig Card + `local-ai-registry` Recipe)**
   - `azimuth export <family> --format markdown`: clean before/after tuning receipt ready to paste into `r/LocalLLaMA`, X, or Discord.
   - `azimuth export <family> --format recipe`: ~400-byte pinned recipe JSON (`weights`, `engine`, non-default `set:` knobs, measured proof) compatible with community registries.

5. **1-line install channels**
   - Add `go install github.com/mattmartinez/azimuth/cmd/azimuth@latest` and a Homebrew tap (`brew install mattmartinez/tap/azimuth`) alongside Docker and GitHub Releases.

---

## Tier 3: High-Signal Product Craft (Later)

6. **6-Gate Qualification Strip (`load · chat · reason · tools · ctx · speed`)**
   - Optional pass/fail gates per step or branch so a fast quant that silently breaks tool calling or long-context recall never reads like a clean win.

7. **Hardware Physics Ceiling Indicator (`% of bandwidth ceiling`)**
   - Optional `mem_bw_gbs` on `rig.workstation` / `rig.laptop` (auto-detected where available in `azimuth init`) + active weight footprint -> calm readout in the Inspector showing how close live decode speed is to memory-bandwidth physics.

8. **Modular `skills/azimuth/references/` + engine-agnostic `PROMPT.md`**
   - Keep `SKILL.md` short and fast to audit while adding optional reference notes for interleaved A/B controls (`ctl -> cand -> ctl`), thermal-drift guards, and engine-specific gotchas.
