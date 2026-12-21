#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/loom-v2-service-registry.XXXXXX")"
trap 'rm -rf "$TMP_DIR"' EXIT

cd "$ROOT"
go run ./cmd/loom project scaffold "Native Service Smoke" \
  --slug service-registry-smoke --owner-node macbook --facets services \
  --directory "$TMP_DIR" >"$TMP_DIR/scaffold.out"

PROJECT_ROOT="$TMP_DIR/service-registry-smoke"
mkdir -p "$PROJECT_ROOT/.loom/contracts/services"
cat > "$PROJECT_ROOT/.loom/contracts/services/example.yaml" <<'EOF'
kind: service_registration
schema_version: loom.service.v0.1
service:
  key: example
  name: Native fixture
  target_node: macbook
  class: project
runtime:
  manager: launchd
  unit: com.example.fixture
EOF
go run ./cmd/loom project validate "$PROJECT_ROOT" >"$TMP_DIR/validate.out"
grep -Fq 'Project contract: ok' "$TMP_DIR/validate.out"
go run ./cmd/loom project plan "$PROJECT_ROOT" --json >"$TMP_DIR/plan.json"
grep -Fq 'native owner' "$TMP_DIR/plan.json"
if grep -Fq 'would_register_service_provider' "$TMP_DIR/plan.json"; then
  printf '[fail] project plan still offers service publication\n' >&2
  exit 1
fi

go test ./internal/loomcli ./internal/httpapi -run 'TestServiceCLIProvidesOnlyObservedStatusAndInventory|TestOldServiceRoutesRefuseActionsBeforeResolvingAProvider' -count=1
printf '[ok] project declares its native service owner and LOOM exposes observation reads\n'
