package loomcli

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"loom.local/loom/internal/automation"
	"loom.local/loom/internal/response"
)

func TestInvocationHistoryPreservesCallRefWithoutAdvertisingRetiredCommand(t *testing.T) {
	ref := "capability_call_echo"
	invocation := automation.Invocation{InvocationID: "invocation_echo", Status: "succeeded", CapabilityCallID: &ref}
	socket, stop := startStorageCommandServer(t, func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.URL.Path != "/v1/invocations/invocation_echo" {
			t.Errorf("unexpected request: %s %s", req.Method, req.URL.Path)
			http.NotFound(w, req)
			return
		}
		response.WriteJSON(w, http.StatusOK, response.Success("original", invocation))
	})
	defer stop()

	out, stderr, err := executeOwnerCommand(ownerTestRoot(newInvocationCommand), "--socket", socket, "invocation", "inspect", "invocation_echo")
	if err != nil || !strings.Contains(out, ref) || !strings.Contains(out, "status describes dispatch") || strings.Contains(out, "capability-call inspect") || strings.Contains(out, "job inspect") {
		t.Fatalf("invocation history lost its reference or gained a dead link: %v\n%s\n%s", err, out, stderr)
	}
	out, stderr, err = executeOwnerCommand(ownerTestRoot(newInvocationCommand), "--socket", socket, "--json", "invocation", "inspect", "invocation_echo")
	var full response.Envelope[automation.Invocation]
	decodeErr := json.Unmarshal([]byte(out), &full)
	if err != nil || decodeErr != nil || ptrOrDash(full.Data.CapabilityCallID) != ref || full.Meta.CorrelationID != "original" {
		t.Fatalf("invocation JSON lost its historical reference: %v, %v\n%s\n%s", err, decodeErr, out, stderr)
	}
}
