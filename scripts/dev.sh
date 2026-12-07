#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

export GOTOOLCHAIN=local
GO="${GO:-./.toolchain/go/bin/go.exe}"
if [ ! -x "$GO" ]; then
  GO=go
fi

exec "$GO" run ./cmd/ournotes-cloud
