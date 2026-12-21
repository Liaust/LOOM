#!/usr/bin/env bash
set -euo pipefail

# The Go fixture creates and cleans up its own database on this local socket.
: "${LOOM_TEST_DB_URL:?Supply a disposable local PostgreSQL 17 socket with pgvector for internal/testpg}"
cd "$(dirname "${BASH_SOURCE[0]}")/../.."

go test -count=1 ./internal/httpapi -run '^(TestWorkspaceArchiveRetirementPostgres|TestWorkspaceArchiveOwnerWithoutRegistryPostgres|TestProtectedStorageDesktopFilingPostgres|TestNativeFilingOfflineReconnectPostgres)$'
go test -count=1 ./internal/storagearchive -run '^TestWorkspacePathRetiredReviewPostgres$'
go test -count=1 ./internal/loomcli ./internal/localclient -run '^TestStorageWorkspace|^TestWorkspaceArchiveClient'
