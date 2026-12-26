#!/usr/bin/env bash
set -euo pipefail

# Use a trusted plugin checkout and Python with its requirements + pytest.
# The plugin's own tests can create ignored output; use a disposable checkout to avoid that.
: "${BDON_CONTRACT_PLUGIN_DIR:?set BDON_CONTRACT_PLUGIN_DIR to an absolute path to the plugin checkout}"
if command -v cygpath >/dev/null && [[ "$BDON_CONTRACT_PLUGIN_DIR" == /* ]]; then
  BDON_CONTRACT_PLUGIN_DIR="$(cygpath -am -- "$BDON_CONTRACT_PLUGIN_DIR")"
fi
case "$BDON_CONTRACT_PLUGIN_DIR" in
  /*|[A-Za-z]:[\\/]*) ;;
  *) printf '%s\n' 'BDON_CONTRACT_PLUGIN_DIR must be an absolute path' >&2; exit 2 ;;
esac
export BDON_CONTRACT_PLUGIN_DIR GOTOOLCHAIN=local

repo_root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)"
go_bin=go
for candidate in "$repo_root/.toolchain/go/bin/go.exe" "$repo_root/.toolchain/go/bin/go"; do
  if [[ -x "$candidate" ]]; then
    go_bin="$candidate"
    break
  fi
done
"$go_bin" -C "$repo_root" test -count=1 -timeout=8m -v -run '^TestPluginCloudContract$' ./integration
