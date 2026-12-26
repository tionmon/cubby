#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BIN="${BIN:-$ROOT/cubby}"
PORT="${PORT:-18089}"
SIZE_MB="${SIZE_MB:-16}"
CONCUR="${CONCUR:-20}"

if [ ! -x "$BIN" ]; then
  echo "Binary not found at $BIN — run ./scripts/build.sh first"
  exit 1
fi

TMPDIR="$(mktemp -d)"
trap 'kill ${PID:-0} 2>/dev/null || true; rm -rf "$TMPDIR"' EXIT

mkdir -p "$TMPDIR/files" "$TMPDIR/data"
"$BIN" serve "$TMPDIR/files" --listen "127.0.0.1:$PORT" --data-dir "$TMPDIR/data" --memory-limit 64MiB -a "admin:benchpass@/:rw" >"$TMPDIR/cubby.log" 2>&1 &
PID=$!

# Wait for HTTP ready
for _ in $(seq 1 40); do
  if curl -fsS "http://127.0.0.1:$PORT/api/auth/me" >/dev/null 2>&1; then
    break
  fi
  sleep 0.1
done

read_rss_kb() {
  awk '/^VmRSS:/ {print $2}' "/proc/$PID/status" 2>/dev/null || echo 0
}
read_hwm_kb() {
  awk '/^VmHWM:/ {print $2}' "/proc/$PID/status" 2>/dev/null || echo 0
}

sleep 0.5
IDLE_RSS_KB="$(read_rss_kb)"
echo "=== Cubby Linux Memory & Throughput Benchmark ==="
echo "Binary size: $(ls -lh "$BIN" | awk '{print $5}')"
echo "Idle VmRSS:  $(awk "BEGIN {printf \"%.2f MiB\", $IDLE_RSS_KB/1024}")"
curl -fsS -u admin:benchpass "http://127.0.0.1:$PORT/api/admin/metrics" | sed 's/^/Idle metrics: /'
echo ""

go run -C "$ROOT" ./tools/loadgen \
  -url "http://127.0.0.1:$PORT" \
  -user admin -pass benchpass -mount files \
  -c "$CONCUR" -size-mb "$SIZE_MB" -zip-c 5 -enum-n 25

LOAD_RSS_KB="$(read_rss_kb)"
PEAK_RSS_KB="$(read_hwm_kb)"
echo ""
echo "Post-load VmRSS: $(awk "BEGIN {printf \"%.2f MiB\", $LOAD_RSS_KB/1024}")"
echo "Peak VmHWM:      $(awk "BEGIN {printf \"%.2f MiB\", $PEAK_RSS_KB/1024}")"
curl -fsS -u admin:benchpass "http://127.0.0.1:$PORT/api/admin/metrics" | sed 's/^/Final metrics: /'
echo ""
