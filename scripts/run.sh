#!/usr/bin/env bash
# Compile a user config directory (default: ./my-rig, falling back to ./examples)
# and serve Azimuth locally.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CFG_DIR="${1:-}"
PORT="${2:-8080}"

if [[ -z "$CFG_DIR" ]]; then
  if [[ -f "$ROOT/my-rig/lineage.yaml" ]]; then
    CFG_DIR="$ROOT/my-rig"
  else
    CFG_DIR="$ROOT/examples"
  fi
fi

CFG_DIR="$(cd "$CFG_DIR" && pwd)"
STATE_DIR="${AZIMUTH_STATE_DIR:-$CFG_DIR/.state}"
mkdir -p "$STATE_DIR" "$ROOT/web/api"

EXTRA_ARGS=()
if [[ "${AZIMUTH_SKIP_NETWORK:-0}" == "1" ]]; then
  EXTRA_ARGS+=(--skip-network)
fi

python3 -m azimuth.collector \
  --repo-root "$CFG_DIR" \
  --config-dir "$CFG_DIR" \
  --db "$STATE_DIR/azimuth.db" \
  --out-dir "$ROOT/web/api" \
  --strict \
  "${EXTRA_ARGS[@]}"

echo "==> Serving Azimuth ($CFG_DIR) at http://127.0.0.1:${PORT} (Ctrl+C to stop)"
exec python3 -m http.server "$PORT" --bind 127.0.0.1 --directory "$ROOT/web"
