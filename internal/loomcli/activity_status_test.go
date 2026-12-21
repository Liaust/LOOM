package loomcli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/response"
)

func TestActivityRecorderStatusCLIPreservesOlderResponses(t *testing.T) {
	var status observation.RecorderStatus
	if err := json.Unmarshal([]byte(`{"state":"failed","store_lifetime_counters":{"write_failures":1}}`), &status); err != nil {
		t.Fatal(err)
	}
	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := renderActivityRecorderStatus(cmd, status); err != nil {
		t.Fatal(err)
	}
	if status.SamplingCoverage != nil || !strings.Contains(out.String(), "Sampling inputs       unknown") ||
		!strings.Contains(out.String(), "Activity recorder     failed") || !strings.Contains(out.String(), "1 failed writes") {
		t.Fatalf("older recorder failure lost diagnostics: %s", &out)
	}
}

func TestActivityRecorderStatusCLIRejectsExplicitSelectors(t *testing.T) {
	for _, flag := range []string{"--box=box-fixture", "--box=", "--all-boxes", "--all-boxes=false"} {
		out, _, err := executeRootCommand("activity", "status", "--json", flag)
		var got response.ErrorEnvelope
		if err == nil || json.Unmarshal([]byte(out), &got) != nil ||
			got.Error.Code != "request.invalid_query" || strings.Contains(out, "box-fixture") {
			t.Fatalf("flag %s returned %v %q", flag, err, out)
		}
	}
}

func TestActivityRecorderStatusCLIExplicitSocketOmitsInferredBox(t *testing.T) {
	t.Setenv("LOOM_BOX_ID", "box-default")
	socket, closeServer := startStorageCommandServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/activity/status" || r.URL.RawQuery != "" || r.Header.Get("X-Loom-Box") != "" {
			t.Errorf("unexpected status request: %s", r.URL)
		}
		response.WriteJSON(w, http.StatusOK, response.Success("test", observation.RecorderStatus{State: observation.RecorderRunning}))
	})
	t.Cleanup(closeServer)
	stdout, _, err := executeRootCommand("activity", "status", "--json", "--socket", socket)
	var got response.Envelope[observation.RecorderStatus]
	if err != nil || json.Unmarshal([]byte(stdout), &got) != nil || !got.OK || got.Data.State != observation.RecorderRunning {
		t.Fatalf("bad status output: %v %q", err, stdout)
	}
}

func TestActivityRecorderStatusCLIConfigErrorOmitsPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "synthetic-config.env")
	_, stderr, err := executeRootCommand("activity", "status", "--config", path, "--verbose")
	if err == nil || !strings.Contains(stderr, "config.invalid") || strings.Contains(stderr, path) ||
		strings.Contains(err.Error(), path) {
		t.Fatalf("configuration error returned %v %q", err, stderr)
	}
}
