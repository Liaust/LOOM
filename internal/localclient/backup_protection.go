package localclient

import (
	"context"
	"net/http"

	"loom.local/loom/internal/backupcoverage"
	"loom.local/loom/internal/response"
)

func (c Client) BackupProtection(ctx context.Context, correlationID string, preflight bool) (response.Envelope[backupcoverage.ProtectionReport], error) {
	view := "protection"
	if preflight {
		view = "preflight"
	}
	return c.backupProtectionView(ctx, correlationID, view)
}

func (c Client) PreviewWholeRootProtection(ctx context.Context, correlationID string) (response.Envelope[backupcoverage.ProtectionReport], error) {
	return c.backupProtectionView(ctx, correlationID, "whole_root_preview")
}

func (c Client) backupProtectionView(ctx context.Context, correlationID, view string) (response.Envelope[backupcoverage.ProtectionReport], error) {
	return doJSON[backupcoverage.ProtectionReport](c, ctx, http.MethodGet, "/v1/backup/coverage?view="+view, correlationID, nil)
}
