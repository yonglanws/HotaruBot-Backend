#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

export GOTOOLCHAIN=local
if [ -z "${GO:-}" ]; then
  GO=go
  for candidate in ./.toolchain/go/bin/go.exe ./.toolchain/go/bin/go; do
    if [ -x "$candidate" ]; then
      GO="$candidate"
      break
    fi
  done
fi
if ! command -v "$GO" >/dev/null 2>&1; then
  echo "go not found: set GO or install go on PATH" >&2
  exit 127
fi

# The test starts its own loopback services and temp databases. There is no
# target URL, credential, production gateway or t2i parameter to configure.
HOTARUBOT_LOCAL_LOAD=1 "$GO" test -count=1 -timeout=3m -v -run '^TestLocalCapacity$' ./internal/httpapi
