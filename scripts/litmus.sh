#!/usr/bin/env bash
set -euo pipefail

# Runs WebDAV Litmus conformance suite against a running Cubby instance.
# Install litmus on Debian/Ubuntu: apt-get install litmus
URL="${1:-http://127.0.0.1:8080/dav/home/}"
USER="${2:-admin}"
PASS="${3:-adminpass}"

if ! command -v litmus >/dev/null 2>&1; then
  echo "litmus not found. Install via: apt-get install -y litmus"
  exit 1
fi

litmus "$URL" "$USER" "$PASS"
