#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT"

if [[ "$(uname -s)" != "Darwin" ]]; then
  printf '[skip] disposable user LaunchAgent acceptance requires macOS\n'
  exit 0
fi

LOOM_RUN_SERVICE_MAC_ACCEPTANCE=1 \
  go test ./internal/nodeagent -run '^TestDisposableMacNativeServiceLifecycle$' -count=1 -v
go test ./internal/serviceregistry -run '^TestRedactManagerResult' -count=1
go test ./internal/loomcli/portal -run '^TestServicesExposeNoActionsForHistoricalActiveEndpoints$' -count=1

printf '[ok] disposable native LaunchAgent lifecycle and cleanup passed\n'
