#!/usr/bin/env bash
set -euo pipefail

# Use a trusted plugin checkout and Python with its requirements + pytest.
# The plugin's own tests can create ignored output; use a disposable checkout to avoid that.
: "${BDON_CONTRACT_PLUGIN_DIR:?set BDON_CONTRACT_PLUGIN_DIR to an absolute path to the plugin checkout}"
if command -v cygpath >/dev/null && [[ "$BDON_CONTRACT_PLUGIN_DIR" == /* ]]; then
  BDON_CONTRACT_PLUGIN_DIR="$(cygpath -am -- "$BDON_CONTRACT_PLUGIN_DIR")"
fi
export BDON_CONTRACT_PLUGIN_DIR GOTOOLCHAIN=local

repo_root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)"
go_bin=go
if [[ -x "$repo_root/.toolchain/go/bin/go.exe" ]]; then
  go_bin="$repo_root/.toolchain/go/bin/go.exe"
fi
"$go_bin" -C "$repo_root" test -count=1 -timeout=3m -v -run '^TestPluginCloudContract$' ./integration
