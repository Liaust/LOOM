package projectapply

import (
	"encoding/json"
	"strings"
	"testing"

	pc "loom.local/loom/internal/projectcontracts"
)

func TestApplicationPreflightPublicMessagesAreReconstructed(t *testing.T) {
	f := &Failure{Code: pc.DeclarationTargetUnavailable, Cause: "application_preflight_blocked", Preflight: []pc.DeclarationPreflightIssue{applicationPreflightIssue("application_grant_required", "server", "grant")}}
	f.Preflight[0].Message, f.Preflight[0].State = "SECRET /private/host/path", "automatically_provisionable"
	raw, _ := json.Marshal(f.PublicPreflight())
	if strings.Contains(string(raw), "SECRET") || strings.Contains(string(raw), "automatically_provisionable") {
		t.Fatal(string(raw))
	}
	f.Preflight[0].Field = "/private/host/path"
	if f.PublicPreflight() != nil {
		t.Fatal("unsafe field published")
	}
}
