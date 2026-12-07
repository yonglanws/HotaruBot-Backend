#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

export GOTOOLCHAIN=local
GO="${GO:-./.toolchain/go/bin/go.exe}"
if [ ! -x "$GO" ]; then
  GO=go
fi

"$GO" fmt ./...
"$GO" vet ./...
"$GO" test -count=1 ./...
python -m py_compile plugin/main.py plugin/deck_render.py plugin/test_deck_render.py plugin/test_deck_parser.py
python -m unittest discover -s plugin -p "test_*.py"
if command -v node >/dev/null 2>&1; then
  (cd worker && node --test "test/*.test.mjs")
else
  echo "node not found; skipping worker tests"
fi
echo "all checks passed"
