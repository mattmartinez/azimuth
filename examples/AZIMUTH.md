# Azimuth Research Brief

**Everything is a hypothesis.**

Define your hardware constraints, benchmark thresholds, and promotion rules here so every optimization proposal is evaluated against the same bar before touching live config.

## Hardware Envelope
- **Workstation:** 16 GB VRAM GPU, 64 GB host RAM (single loaded model at a time)
- **Companion:** 24 GB unified memory laptop (offline / portable profile)

## Promotion Rules
1. Never promote a model or runtime knob without a paired before/after benchmark measurement.
2. Keep pruned experiments permanently in `lineage.yaml` with the measured reason they lost so dead ends are never retried blindly.
3. Track on-radar ideas with their evidence stage (`heard_of` → `has_code` → `has_numbers` → `runs_on_hardware` → `tested`) and explicit blocker.
