#!/usr/bin/env bash
# Compile the sanitized example dataset and serve Azimuth locally on port 8045.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PORT="${1:-8045}"

PYTHON="python3"
if [[ -x "$ROOT/.venv/bin/python3" ]]; then
  PYTHON="$ROOT/.venv/bin/python3"
fi

mkdir -p "$ROOT/web/api"
"$PYTHON" -m azimuth.collector \
  --repo-root "$ROOT/examples" \
  --config-dir "$ROOT/examples" \
  --db "${TMPDIR:-/tmp}/azimuth-preview.db" \
  --out-dir "$ROOT/web/api" \
  --seed \
  --skip-network \
  --strict

echo "==> Serving Azimuth at http://127.0.0.1:${PORT} (Ctrl+C to stop)"
exec "$PYTHON" -m http.server "$PORT" --bind 127.0.0.1 --directory "$ROOT/web"
