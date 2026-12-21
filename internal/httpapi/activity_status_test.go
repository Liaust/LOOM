package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/correlation"
	"loom.local/loom/internal/localclient"
	"loom.local/loom/internal/loomcli"
	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/observation/history"
	"loom.local/loom/internal/response"
)

const recorderStatusURL = "/v1/activity/status"

func TestActivityRecorderStatusRejectsScopeAndUntrustedPeers(t *testing.T) {
	const private = "private-subject/not-for-output"
	for _, tt := range []struct {
		name       string
		status     int
		query      string
		header     string
		method     string
		body       string
		denyUnix   bool
		denyRoot   bool
		tcp        bool
		scoped     bool
		noProvider bool
	}{
		{name: "verified root Unix", status: 200},
		{name: "absent local peer", status: 403, denyUnix: true, denyRoot: true, header: "X-Loom-Transport"},
		{name: "UID not verified as root", status: 403, denyRoot: true, header: "X-Loom-Actor-ID"},
		{name: "loopback TCP", status: 403, tcp: true, header: "X-Loom-Transport"},
		{name: "selected Box context", status: 400, scoped: true},
		{name: "authority header", status: 400, header: "X-Loom-Actor-ID"},
		{name: "Box header", status: 400, header: "X-Loom-Box"},
		{name: "forwarded header", status: 400, header: "X-Forwarded-User"},
		{name: "authorization header", status: 400, header: "Authorization"},
		{name: "filter", status: 400, query: "?job_id=" + private},
		{name: "malformed query", status: 400, query: "?box_id=%a"},
		{name: "empty query marker", status: 400, query: "?"},
		{name: "request body", status: 400, body: private},
		{name: "method", status: 405, method: http.MethodPost},
		{name: "unconfigured service", status: 503, noProvider: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			touched := false
			services := Services{ActivityRecorderStatus: func() observation.RecorderStatus {
				touched = true
				return observation.RecorderStatus{State: observation.RecorderDisabled}
			}}
			if tt.noProvider {
				services.ActivityRecorderStatus = nil
			}
			s := NewServer(services, slog.Default())
			method := tt.method
			if method == "" {
				method = http.MethodGet
			}
			req := httptest.NewRequest(method, recorderStatusURL+tt.query, strings.NewReader(tt.body))
			if !tt.tcp {
				req.Header.Set(correlation.Header, private)
			}
			if tt.header != "" {
				req.Header.Set(tt.header, private)
			}
			ctx := context.WithValue(req.Context(), localFileTransportKey{}, !tt.denyUnix)
			ctx = context.WithValue(ctx, localRootTransportKey{}, !tt.denyRoot)
			if tt.scoped {
				ctx = boxregistry.WithSelection(ctx, boxregistry.ResolvedSelection{BoxIDs: []string{private}})
			}
			handler := s.Handler()
			if tt.tcp {
				handler = markTCPTransport(handler)
			}
			got := httptest.NewRecorder()
			handler.ServeHTTP(got, req.WithContext(ctx))
			if got.Code != tt.status || touched != (tt.status == http.StatusOK) ||
				strings.Contains(got.Body.String(), private) || !strings.Contains(got.Header().Get("Cache-Control"), "no-store") {
				t.Fatalf("status %d, recorder called %t, response %s", got.Code, touched, got.Body)
			}
			if tt.status == http.StatusOK {
				var result response.Envelope[observation.RecorderStatus]
				if err := json.Unmarshal(got.Body.Bytes(), &result); err != nil || !result.OK ||
					result.Data.State != observation.RecorderDisabled || result.Data.Counters != nil ||
					result.Data.WALBytes != nil || result.Meta.Freshness != "" {
					t.Fatalf("disabled response %s", got.Body)
				}
			}
		})
	}
}

func TestActivityRecorderStatusFromSQLiteThroughUnixAndCLI(t *testing.T) {
	t.Setenv("LOOM_BOX_ID", "box-default")
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := history.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	coverage := observation.RecorderSamplingCoverage{
		Active: true, HostCPU: observation.RecorderInputSelected, ProcessCPU: observation.RecorderInputSelected,
		HostNetwork: observation.RecorderInputUnselected, HostTemperature: observation.RecorderInputUnselected,
		ServiceCPU: observation.RecorderInputSelected, ServiceIO: observation.RecorderInputUnselected,
		ProcessIO: observation.RecorderInputReaderOnly,
	}
	s := NewServer(Services{ActivityRecorderStatus: func() observation.RecorderStatus {
		status := store.RecorderStatus()
		if status.State == observation.RecorderStopped {
			status.SamplingCoverage = &observation.RecorderSamplingCoverage{}
		} else {
			status.SamplingCoverage = &coverage
		}
		return status
	}}, slog.Default())
	socket := serveRecorderStatusSocket(t, s.Handler(), true)
	client := localclient.New(socket)
	before, err := client.ActivityRecorderStatus(t.Context(), "test")
	if err != nil || before.Data.State != observation.RecorderRunning || before.Data.Counters == nil ||
		before.Data.Counters.Persisted != 0 || before.Data.DatabaseBytes == nil || before.Data.Queue == nil ||
		before.Data.SamplingCoverage == nil || *before.Data.SamplingCoverage != coverage {
		t.Fatalf("empty status %+v, error %v", before, err)
	}

	const evidence = "private-fixture-evidence"
	now := time.Now().UTC()
	var counter uint64
	if !store.TryRecord(observation.Observation{
		Kind: observation.KindHostSample, Key: observation.EvidenceRef{Source: observation.SourceHost, ID: evidence},
		Scope:    observation.ScopeRef{NodeID: "node-fixture"},
		Window:   &observation.TimeRange{From: now.Add(-time.Second), Until: now},
		Counters: &observation.Counters{CPUNanoseconds: &counter},
	}) {
		t.Fatal("SQLite fixture refused the observation")
	}
	deadline := time.Now().Add(4 * time.Second)
	for store.RecorderStatus().Counters.Persisted == 0 {
		if time.Now().After(deadline) {
			t.Fatal("SQLite fixture did not persist the observation")
		}
		time.Sleep(10 * time.Millisecond)
	}
	config := filepath.Join(t.TempDir(), "fixture.env")
	if err := os.WriteFile(config, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(extra ...string) string {
		t.Helper()
		cmd := loomcli.NewRootCommand()
		var stdout bytes.Buffer
		cmd.SetOut(&stdout)
		cmd.SetArgs(append([]string{"activity", "status", "--socket", socket, "--config", config}, extra...))
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		text := stdout.String()
		for _, private := range []string{dir, socket, evidence, "node-fixture", "box-default", "cpu_nanoseconds"} {
			if strings.Contains(text, private) {
				t.Fatalf("status contained private or unrelated detail: %s", text)
			}
		}
		return text
	}
	output := run("--json")
	var got response.Envelope[observation.RecorderStatus]
	if err := json.Unmarshal([]byte(output), &got); err != nil || !got.OK ||
		got.Data.State != observation.RecorderRunning || got.Data.Counters == nil ||
		got.Data.Counters.Accepted != 1 || got.Data.Counters.Persisted != 1 ||
		got.Data.SamplingCoverage == nil || *got.Data.SamplingCoverage != coverage {
		t.Fatalf("CLI status %s", output)
	}
	if output := run(); !strings.Contains(output, "CPU host=selected, service=selected, process=selected") ||
		!strings.Contains(output, "Host network=unselected, thermal=unselected") ||
		!strings.Contains(output, "I/O service=unselected, process=reader only (includes waited-for children)") {
		t.Fatalf("wrong human coverage %s", output)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if output := run(); !strings.Contains(output, "stopped") || !strings.Contains(output, "1 accepted, 1 persisted") ||
		!strings.Contains(output, "Database (bytes)      unknown") || !strings.Contains(output, "Sampling inputs       inactive") {
		t.Fatalf("human stopped status %s", output)
	}
}

func TestActivityRecorderStatusDeniedOnUnverifiedUnixSocket(t *testing.T) {
	if runtime.GOOS == "linux" && os.Geteuid() == 0 {
		t.Skip("the native Linux socket would authenticate this process as root")
	}
	s := NewServer(Services{ActivityRecorderStatus: func() observation.RecorderStatus {
		t.Error("unverified Unix peer reached the status provider")
		return observation.RecorderStatus{}
	}}, slog.Default())
	socket := serveRecorderStatusSocket(t, s.Handler(), false)
	client := localclient.New(socket)
	_, err := client.ActivityRecorderStatus(t.Context(), "test")
	if err == nil || !strings.Contains(err.Error(), "activity.recorder_local_required") ||
		strings.Contains(err.Error(), socket) {
		t.Fatalf("unverified Unix request returned %v", err)
	}
}

func TestActivityRecorderStatusClientRejectsMalformedStatus(t *testing.T) {
	s := NewServer(Services{ActivityRecorderStatus: func() observation.RecorderStatus {
		return observation.RecorderStatus{}
	}}, slog.Default())
	socket := serveRecorderStatusSocket(t, s.Handler(), true)
	_, err := localclient.New(socket).ActivityRecorderStatus(t.Context(), "test")
	if err == nil || !strings.Contains(err.Error(), "activity.recorder_unavailable") || strings.Contains(err.Error(), socket) {
		t.Fatalf("malformed status returned %v", err)
	}
}

func serveRecorderStatusSocket(t *testing.T, handler http.Handler, syntheticRoot bool) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "loom-recorder-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler,
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			ctx = unixFileTransportContext(ctx, conn)
			if syntheticRoot {
				// Mac has no native root credential for this Linux-only
				// check. Substitute just the peer decision in this test.
				ctx = context.WithValue(ctx, localRootTransportKey{}, true)
			}
			return ctx
		},
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		if err := <-done; err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})
	return socket
}
