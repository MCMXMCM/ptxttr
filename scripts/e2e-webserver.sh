#!/usr/bin/env bash
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"
workdir="$(mktemp -d "${TMPDIR:-/tmp}/ptxt-e2e.XXXXXXXX")"
server_pid=""
cleanup() {
  if [[ -n "$server_pid" ]]; then
    kill "$server_pid" 2>/dev/null || true
    wait "$server_pid" 2>/dev/null || true
  fi
  rm -rf "$workdir"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
export PTXT_DB="$workdir/events.sqlite"
export PTXT_DEBUG=true
export PTXT_PPROF_ADDR=""
E2E_PORT="${PTXT_E2E_PORT:-18080}"
export PTXT_ADDR="127.0.0.1:${E2E_PORT}"
export PTXT_VIEWER_CRAWLER_ENABLED=false
export PTXT_HYDRATION_ENABLED=false
# Parallel browser workers share one loopback IP, so production traffic-shield
# defaults can make unrelated e2e cases throttle one another.
export PTXT_ANON_RATE_BURST=10000
export PTXT_ANON_RATE_PER_SEC=10000
export PTXT_BOT_RATE_BURST=10000
export PTXT_BOT_RATE_PER_SEC=10000
export PTXT_VIEWER_RATE_BURST=10000
export PTXT_VIEWER_RATE_PER_SEC=10000
# Keep the server from crawling real relays during e2e (empty env falls back to defaults).
export PTXT_RELAYS="wss://127.0.0.1:1"
export PTXT_METADATA_RELAYS="wss://127.0.0.1:1"
export PTXT_INDEXER_RELAYS="wss://127.0.0.1:1"
export PTXT_INDEXER_NIP50_RELAYS="wss://127.0.0.1:1"
export PTXT_TRENDING_SEARCH_RELAYS="wss://127.0.0.1:1"
BIN="${PTXT_E2E_SERVER:-$workdir/server}"
npm run build:web
go build -o "$BIN" ./cmd/server
"$BIN" &
server_pid=$!
wait "$server_pid"
