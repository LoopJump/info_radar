#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
if [[ ! -f .env ]]; then echo 'Create .env using .env.example first.' >&2; exit 1; fi
set -a
source .env
set +a
mkdir -p bin
GOCACHE="${GOCACHE:-/tmp/info-radar-go-cache}" go build -o bin/radar ./cmd/radar
if [[ ! -f web/dist/index.html ]]; then echo 'Build the web app first: cd web && npm ci && npm run build' >&2;exit 1;fi
bin/radar api &
api_pid=$!
bin/radar worker &
worker_pid=$!
cleanup(){ kill "$api_pid" "$worker_pid" 2>/dev/null || true; wait "$api_pid" "$worker_pid" 2>/dev/null || true; }
trap cleanup EXIT INT TERM
wait -n "$api_pid" "$worker_pid"
