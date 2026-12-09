#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

export GOTOOLCHAIN=local
GO="${GO:-./.toolchain/go/bin/go.exe}"
if [ ! -x "$GO" ]; then
  GO=go
fi

# The test starts its own loopback services and temp databases. There is no
# target URL, credential, production gateway or t2i parameter to configure.
HOTARUBOT_LOCAL_LOAD=1 "$GO" test -count=1 -timeout=3m -v -run '^TestLocalCapacity$' ./internal/httpapi
