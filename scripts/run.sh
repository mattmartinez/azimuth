#!/usr/bin/env bash
# Compile a user config directory (default: ./my-rig, falling back to ./examples)
# and serve Azimuth locally. Auto-uses .venv if present and auto-seeds a fresh DB.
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
DB_PATH="$STATE_DIR/azimuth.db"
mkdir -p "$STATE_DIR" "$ROOT/web/api"

PYTHON="python3"
if [[ -x "$ROOT/.venv/bin/python3" ]]; then
  PYTHON="$ROOT/.venv/bin/python3"
fi

EXTRA_ARGS=()
if [[ ! -f "$DB_PATH" ]]; then
  EXTRA_ARGS+=(--seed)
fi
if [[ "${AZIMUTH_SKIP_NETWORK:-0}" == "1" ]]; then
  EXTRA_ARGS+=(--skip-network)
fi

"$PYTHON" -m azimuth.collector \
  --repo-root "$CFG_DIR" \
  --config-dir "$CFG_DIR" \
  --db "$DB_PATH" \
  --out-dir "$ROOT/web/api" \
  --strict \
  "${EXTRA_ARGS[@]}"

echo "==> Serving Azimuth ($CFG_DIR) at http://127.0.0.1:${PORT} (Ctrl+C to stop)"
exec "$PYTHON" -m http.server "$PORT" --bind 127.0.0.1 --directory "$ROOT/web"
