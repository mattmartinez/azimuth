# Azimuth design guide

**Signal Industrial / Research Intelligence**

Azimuth is a research terminal for local model experiments. A reader should be able to answer **What changed? Why does it matter? What evidence supports it?** Keep the lineage, the measurement and its source connected.

Apply this guide to the web app, demo, benchmark tables, Telemetry Card builder, exports and screenshots. Use [web/tokens.css](web/tokens.css) for exact UI values and the [brand guide](assets/brand-guide.md) for the compass mark, lockups and state glyphs.

## Design around the evidence

- Make the lineage tree the main workspace. Use the rail for navigation and the inspector for the selected experiment. Keep the parent, branch and current selection visible when inspecting a change. Selection is not the same as the live model.
- Lead with the difference from the parent. Show inherited settings, full configuration and raw identifiers on demand. Preserve the user's place when opening details or refreshing data.
- Put comparable results in aligned rows under plain-English headers. Show the baseline, units, direction of improvement and relevant test conditions. Separate measured results from hypotheses; label missing or untested values rather than rendering zero.
- Explain tradeoffs. Prefer `Faster generation, higher memory use` to `Best model` when the evidence supports only those two observations. Don't rank unlike hardware or workloads as a fair comparison.
- Keep model, quantization, engine, hardware and benchmark provenance near the result. A shared card must stand on its own without the inspector. Preserve public-safe redaction in every export format.
- Give the inbox a clear reason each idea matters. Distinguish a quiet source from a failed or stale one. Put configuration drift beside the affected setting, not just in a global warning.

## Signal Industrial visual rules

Azimuth and KILN share a warm, flat instrument panel. Azimuth emphasizes inspection and comparison; KILN emphasizes the active process.

| Role | Treatment |
| --- | --- |
| Canvas, surface, overlay | Warm obsidian `--bg`, carbon `--surface`, raised surface `--popover` |
| Text | Warm ivory `--text` for findings, `--muted` for context. Keep essential labels legible. |
| Focus and action | Signal orange `--accent` for selection, focus and primary action. Use `--accent-ink` on orange. |
| State | `--green` for live or passing, `--warn` for testing or partial, `--danger` for pruned or regressed. Pair with distinct glyphs and accessible labels. |
| Geometry | Square corners, 1px `--line-hair` or `--line` dividers, shared edges and compact spacing in 4px increments. Reserve stronger rules for hierarchy. |
| Type | `--mono` throughout, tabular numerals, right-aligned measurements. Short uppercase section labels; sentence case for actions and explanations. |

Use one continuous grid, not floating cards for each metric. Give the strongest contrast to the finding and the selected path. Use color sparingly. Avoid gradients, glow, shadows, glass, pill clusters, decorative radar sweeps and fake terminal effects. Keep motion functional and respect reduced motion.

## Before shipping a visual change

- Check the affected view at desktop and narrow widths. Keep the selection and path understandable when the inspector moves or collapses. Contain wide comparison tables within their own scroll areas.
- Check keyboard navigation, visible focus and status recognition without color. Try long model names, missing results and a regression as applicable.
- For export changes, inspect the rendered output at the affected aspect ratios, not just the editor. Check labels, units, provenance and redaction for clipping or accidental disclosure.
