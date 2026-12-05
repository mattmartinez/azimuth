#!/usr/bin/env bash
# Compile the sanitized example dataset and serve Azimuth locally on port 8080.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PORT="${1:-8080}"

python3 -m azimuth.collector \
  --repo-root "$ROOT/examples" \
  --config-dir "$ROOT/examples" \
  --db "${TMPDIR:-/tmp}/azimuth-preview.db" \
  --out-dir "$ROOT/web/api" \
  --seed \
  --skip-network \
  --strict

echo "==> Serving Azimuth at http://127.0.0.1:${PORT} (Ctrl+C to stop)"
exec python3 -m http.server "$PORT" --bind 127.0.0.1 --directory "$ROOT/web"
