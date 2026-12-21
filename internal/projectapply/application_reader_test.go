package projectapply

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	pc "loom.local/loom/internal/projectcontracts"
)

func TestApplicationCredentialFailureRetainsPublicCause(t *testing.T) {
	for _, cause := range []string{"application.credential.session_unavailable", "application.credential.proton_failed", "private-fixture-value"} {
		t.Run(cause, func(t *testing.T) {
			err := fmt.Errorf("private wrapping detail: %w", applicationFailure(errors.New(cause)))
			got := publicError(safeError(err, pc.DeclarationOwnerFailed, "owner_apply_failed"), nil, "apply_application:webdav")
			want := cause
			if cause == "private-fixture-value" {
				want = "application_runtime_unavailable"
			}
			if got.CauseCode != want || !got.Retryable || got.ActionID != "apply_application:webdav" {
				t.Fatalf("lost application failure: %+v", got)
			}
			raw, _ := json.Marshal(got)
			if strings.Contains(string(raw), "private") {
				t.Fatal("private resolver detail escaped")
			}
		})
	}
}
