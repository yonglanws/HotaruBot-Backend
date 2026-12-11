#!/usr/bin/env bash
set -euo pipefail
# Resolve the repo root with bash built-ins: some CI shells have no dirname.
script_dir=${BASH_SOURCE[0]%/*}
if [ "$script_dir" = "${BASH_SOURCE[0]}" ]; then
  script_dir=.
fi
cd "$script_dir/.."

export GOTOOLCHAIN=local
GO="${GO:-./.toolchain/go/bin/go.exe}"
if [ ! -x "$GO" ]; then
  if command -v go >/dev/null 2>&1; then
    GO=go
  else
    echo "go not found: expected ./.toolchain/go/bin/go.exe or go on PATH" >&2
    exit 127
  fi
fi

"$GO" fmt ./...
"$GO" vet ./...
"$GO" test -count=1 ./...
if command -v node >/dev/null 2>&1; then
  (cd worker && node --test "test/*.test.mjs")
else
  echo "node not found; skipping worker tests"
fi
echo "all checks passed"
