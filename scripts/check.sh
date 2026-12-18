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

GOFMT="${GOFMT:-}"
if [ -z "$GOFMT" ]; then
  if command -v gofmt >/dev/null 2>&1; then
    GOFMT=gofmt
  else
    goroot="$("$GO" env GOROOT)"
    if [ -x "$goroot/bin/gofmt.exe" ]; then
      GOFMT="$goroot/bin/gofmt.exe"
    elif [ -x "$goroot/bin/gofmt" ]; then
      GOFMT="$goroot/bin/gofmt"
    else
      echo "gofmt not found: install Go or set GOFMT" >&2
      exit 127
    fi
  fi
fi

unformatted="$("$GOFMT" -l cmd internal integration 2>&1)" || {
  printf '%s\n' "$unformatted" >&2
  exit 1
}
if [ -n "$unformatted" ]; then
  echo "gofmt needed for:"
  echo "$unformatted"
  exit 1
fi
"$GO" vet ./...
"$GO" test -count=1 ./...
if command -v node >/dev/null 2>&1; then
  (cd worker && node --test "test/*.test.mjs")
else
  echo "node not found; skipping worker tests"
fi
echo "all checks passed"
