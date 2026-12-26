#!/usr/bin/env bash
set -euo pipefail
# Resolve the repo root with bash built-ins: some CI shells have no dirname.
script_dir=${BASH_SOURCE[0]%/*}
if [ "$script_dir" = "${BASH_SOURCE[0]}" ]; then
  script_dir=.
fi
cd "$script_dir/.."

export GOTOOLCHAIN=local
if [ -z "${GO:-}" ]; then
  GO=""
  for candidate in ./.toolchain/go/bin/go.exe ./.toolchain/go/bin/go; do
    if [ -x "$candidate" ]; then
      GO="$candidate"
      break
    fi
  done
  if [ -z "$GO" ]; then
    if command -v go >/dev/null 2>&1; then
      GO=go
    else
      echo "go not found: expected .toolchain/go/bin/go or go on PATH" >&2
      exit 127
    fi
  fi
fi

OUT="bin/ournotes-cloud"
case "$(uname -s)" in
  MINGW*|MSYS*|CYGWIN*) OUT="$OUT.exe" ;;
esac

mkdir -p bin
CGO_ENABLED=0 "$GO" build -trimpath -ldflags="-s -w" -o "$OUT" ./cmd/ournotes-cloud
echo "built $OUT"
