package localclient

import (
	"context"
	"net/http"

	pc "loom.local/loom/internal/projectcontracts"
	"loom.local/loom/internal/response"
)

func (c Client) ImportProjectCredential(ctx context.Context, cid string, request pc.ProjectCredentialImportRequest) (response.Envelope[pc.ProjectCredentialImportResult], error) {
	return declarationJSON[pc.ProjectCredentialImportResult](c, ctx, http.MethodPost, "/v1/project-credential-import", cid, request)
}
