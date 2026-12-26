#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
if ! command -v pnpm >/dev/null 2>&1; then
  echo "Error: pnpm not found in PATH (install Node.js 22+ and pnpm first)." >&2
  exit 1
fi

VERSION="${VERSION:-0.1.0}"
COMMIT="$(git -C "$ROOT" rev-parse --short HEAD 2>/dev/null || echo dev)"
BUILD_TIME="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
LDFLAGS="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.buildTime=${BUILD_TIME}"

echo "==> Building frontend (Vite + Brotli/Gzip + size budget check)"
pnpm -C "$ROOT/web" build

mkdir -p "$ROOT/dist"

build_target() {
  local goos="$1"
  local goarch="$2"
  local ext="$3"
  local out="$ROOT/dist/cubby_${goos}_${goarch}${ext}"
  echo "==> Building ${goos}/${goarch} -> ${out}"
  CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go build -C "$ROOT" -trimpath -ldflags "$LDFLAGS" -o "$out" ./cmd/cubby
  ls -lh "$out"
}

build_target linux amd64 ""
build_target linux arm64 ""
build_target windows amd64 ".exe"

cp "$ROOT/dist/cubby_linux_amd64" "$ROOT/cubby"
echo "==> Done! Local binary copied to $ROOT/cubby"
