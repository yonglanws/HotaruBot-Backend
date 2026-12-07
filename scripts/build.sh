#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

export GOTOOLCHAIN=local
GO="${GO:-./.toolchain/go/bin/go.exe}"
if [ ! -x "$GO" ]; then
  GO=go
fi

OUT="bin/ournotes-cloud"
case "$(uname -s)" in
  MINGW*|MSYS*|CYGWIN*) OUT="$OUT.exe" ;;
esac

mkdir -p bin
CGO_ENABLED=0 "$GO" build -trimpath -ldflags="-s -w" -o "$OUT" ./cmd/ournotes-cloud
echo "built $OUT"
