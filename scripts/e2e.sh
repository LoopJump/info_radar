#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
if [[ -f .env ]]; then
  set -a
  source .env
  set +a
fi
BASE_URL="${E2E_BASE_URL:-${PUBLIC_ORIGIN:-http://127.0.0.1:8080}}"
if ! curl -fsS --max-time 3 "$BASE_URL/healthz" >/dev/null; then
  echo "Service is not running at $BASE_URL. Start it first with ./scripts/dev.sh" >&2
  exit 1
fi
if [[ -z "${E2E_PASSWORD:-}" && -z "${E2E_PASSWORD_FILE:-}" && -f .local/admin-password ]]; then
  export E2E_PASSWORD_FILE="$PWD/.local/admin-password"
fi
if [[ -z "${E2E_PASSWORD:-}" && -z "${E2E_PASSWORD_FILE:-}" ]]; then
  echo "Set E2E_PASSWORD or E2E_PASSWORD_FILE, or create .local/admin-password" >&2
  exit 1
fi
if [[ -z "${PLAYWRIGHT_BROWSERS_PATH:-}" && -d /tmp/info-radar-browsers ]]; then
  export PLAYWRIGHT_BROWSERS_PATH=/tmp/info-radar-browsers
fi
export E2E_BASE_URL="$BASE_URL"
cd web
exec npx playwright test "$@"
