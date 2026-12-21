package loomcli

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	loomerrors "loom.local/loom/internal/errors"
	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/response"
)

func TestActivitySocketPath(t *testing.T) {
	for _, tc := range []struct {
		name      string
		socket    string
		hostOnly  bool
		goos      string
		uid, euid int
		want      string
	}{
		{"Linux root host read", "", true, "linux", 0, 0, "/run/loom-activity-v2/activity.sock"},
		{"explicit socket", "/tmp/operator.sock", true, "linux", 0, 0, "/tmp/operator.sock"},
		{"Box read", "", false, "linux", 0, 0, ""},
		{"non-Linux root", "", true, "darwin", 0, 0, ""},
		{"ordinary user", "", true, "linux", 1000, 1000, ""},
		{"only effective root", "", true, "linux", 1000, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := activitySocketPath(tc.socket, tc.hostOnly, tc.goos, tc.uid, tc.euid); got != tc.want {
				t.Errorf("socket override = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestActivityCLIRequiresExplicitScopeAndBounds(t *testing.T) {
	t.Setenv("LOOM_BOX_ID", "box-default")
	bounds := []string{"--from", "2026-01-02T06:00:00Z", "--until", "2026-01-02T06:01:00Z"}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{bounds, "exactly one explicit"},
		{append([]string{"--host-only", "--all-boxes"}, bounds...), "exactly one explicit"},
		{append([]string{"--host-only", "--box=box-a"}, bounds...), "exactly one explicit"},
		{append([]string{"--host-only", "--job=job-a"}, bounds...), "Use --job with --box."},
		{[]string{"--box=box-a", "--from", "now"}, "RFC3339"},
		{append([]string{"--box=box-a", "--limit=101"}, bounds...), "limit from 1 to 100"},
	} {
		stdout, _, err := executeRootCommand(append([]string{"activity", "explain", "--json"}, tc.args...)...)
		var failure response.ErrorEnvelope
		if err == nil || json.Unmarshal([]byte(stdout), &failure) != nil || !strings.Contains(failure.Error.Summary, tc.want) {
			t.Fatalf("bad query output: %v %q", err, stdout)
		}
	}
}

func TestActivityCLIBoxJobUsesConfiguredSocket(t *testing.T) {
	socket, closeServer := startStorageCommandServer(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/v1/activity/interval" || q.Has("host_only") ||
			q.Get("job_id") != "job-a" || q.Get("node_id") != "node-a" || q.Get("limit") != "100" ||
			q.Get("from") != "2026-01-02T06:00:00Z" || q.Get("until") != "2026-01-02T06:01:00Z" ||
			q.Get("service_id") != "service-a" || r.Header.Get("X-Loom-Box") != "box-a" {
			t.Errorf("unexpected Box job request: %s", r.URL)
		}
		response.WriteJSON(w, http.StatusOK, response.Success("test", observation.Interval{Version: observation.IntervalVersion}))
	})
	t.Cleanup(closeServer)
	t.Setenv("LOOM_SOCKET_PATH", "")
	t.Setenv("LOOM_MAIN_URL", "")
	configFile := filepath.Join(t.TempDir(), "activity.env")
	if err := os.WriteFile(configFile, []byte("LOOM_SOCKET_PATH="+socket+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, _, err := executeRootCommand("--config", configFile, "--json", "activity", "explain", "--box=box-a",
		"--node=node-a", "--job=job-a", "--service=service-a", "--from", "2026-01-02T06:00:00Z", "--until", "2026-01-02T06:01:00Z", "--limit", "100")
	var got response.Envelope[observation.Interval]
	if err != nil || json.Unmarshal([]byte(stdout), &got) != nil || !got.OK || got.Data.Version != observation.IntervalVersion {
		t.Fatalf("bad Box job output: %v %q", err, stdout)
	}
}

func TestActivityCLIHostDenialUsesSelectedSocket(t *testing.T) {
	daemon, closeDaemon := startStorageCommandServer(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("host denial was retried against the configured daemon")
		w.WriteHeader(http.StatusBadRequest)
	})
	t.Cleanup(closeDaemon)
	t.Setenv("LOOM_SOCKET_PATH", daemon)
	socket, closeServer := startStorageCommandServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/activity/interval" || r.URL.Query().Get("host_only") != "true" {
			t.Errorf("unexpected host request: %s", r.URL)
		}
		response.WriteJSON(w, http.StatusForbidden,
			response.Failure("test", loomerrors.New("activity.scope_denied", "activity", "", "Activity scope denied.")))
	})
	t.Cleanup(closeServer)
	stdout, _, err := executeRootCommand("activity", "explain", "--json", "--socket", socket, "--host-only",
		"--from=2026-01-02T06:00:00Z", "--until=2026-01-02T06:01:00Z")
	var got response.ErrorEnvelope
	if err == nil || json.Unmarshal([]byte(stdout), &got) != nil || got.Error.Code != "activity.scope_denied" {
		t.Fatalf("unexpected result for a denied host read: %v %q", err, stdout)
	}
}

func TestActivityCLIHostScopeOmitsInferredBox(t *testing.T) {
	t.Setenv("LOOM_BOX_ID", "box-default")
	socket, closeServer := startStorageCommandServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/activity/interval" || r.URL.Query().Get("host_only") != "true" || r.Header.Get("X-Loom-Box") != "" {
			t.Errorf("unexpected host request: %s", r.URL)
		}
		response.WriteJSON(w, http.StatusOK, response.Success("test", observation.Interval{Version: observation.IntervalVersion}))
	})
	t.Cleanup(closeServer)
	stdout, _, err := executeRootCommand("activity", "explain", "--json", "--socket", socket, "--host-only",
		"--from", "2026-01-02T06:00:00Z", "--until", "2026-01-02T06:01:00Z")
	var got response.Envelope[observation.Interval]
	if err != nil || json.Unmarshal([]byte(stdout), &got) != nil || !got.OK || got.Data.Version != observation.IntervalVersion {
		t.Fatalf("bad host output: %v %q", err, stdout)
	}
}

func TestActivityHostHistoryUsesConfiguredDaemonSocket(t *testing.T) {
	t.Setenv("LOOM_BOX_ID", "box-default")
	socket, closeServer := startStorageCommandServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/system/host/history" || r.URL.Query().Get("from") != "2026-01-02T03:00:00Z" ||
			r.URL.Query().Get("until") != "2026-01-02T03:05:00Z" || r.Header.Get("X-Loom-Box") != "" {
			t.Errorf("unexpected host history request %+v", r.URL)
		}
		response.WriteJSON(w, http.StatusOK, response.Success("test", observation.HostHistory{StepSeconds: 300}))
	})
	t.Cleanup(closeServer)
	stdout, _, err := executeRootCommand("activity", "host-history", "--json", "--socket", socket,
		"--from", "2026-01-02T03:00:00Z", "--until", "2026-01-02T03:05:00Z")
	var got response.Envelope[observation.HostHistory]
	if err != nil || json.Unmarshal([]byte(stdout), &got) != nil || !got.OK || got.Data.StepSeconds != 300 {
		t.Fatalf("bad graph output: %v %q", err, stdout)
	}
}
