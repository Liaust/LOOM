package loommcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/httpapi"
	"loom.local/loom/internal/identity"
	"loom.local/loom/internal/localclient"
	"loom.local/loom/internal/loomcli"
	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/observation/activity"
	"loom.local/loom/internal/response"
)

const (
	testActor     = "fixture-actor"
	testBox       = "fixture_box"
	testNode      = "fixture-node"
	testFrom      = "2026-01-02T06:00:00Z"
	testUntil     = "2026-01-02T06:01:00Z"
	testArgs      = `{"from":"` + testFrom + `","until":"` + testUntil + `"}`
	privateMarker = "fixture-private-marker"
)

func TestActivityRejectsInvalidArgumentsBeforeBackendAccess(t *testing.T) {
	var requests atomic.Int32
	api := unixFixture(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	client := activitySession(t, api, fixedTestBinding)
	for _, tc := range []struct {
		name, args string
	}{
		{"actor", withArgument(`"actor_id":"` + privateMarker + `"`)},
		{"case folded", withArgument(`"From":"` + testFrom + `"`)},
		{"Box", withArgument(`"box_id":"` + privateMarker + `"`)},
		{"all Boxes", withArgument(`"all_boxes":true`)},
		{"host", withArgument(`"host_only":true`)},
		{"endpoint", withArgument(`"socket":"` + privateMarker + `"`)},
		{"duplicate", withArgument(`"from":"` + testFrom + `"`)},
		{"unsupported field", withArgument(`"` + privateMarker + `":true`)},
		{"wrong type", `{"from":false,"until":"` + testUntil + `"}`},
		{"null", `{"from":null,"until":"` + testUntil + `"}`},
		{"missing bound", `{"from":"` + testFrom + `"}`},
		{"zero span", strings.Replace(testArgs, testUntil, testFrom, 1)},
		{"too long", strings.Replace(testArgs, testUntil, "2026-01-10T06:00:01Z", 1)},
		{"zero limit", withArgument(`"limit":0`)},
		{"negative limit", withArgument(`"limit":-1`)},
		{"excess limit", withArgument(`"limit":101`)},
		{"empty ID", withArgument(`"node_id":""`)},
		{"null ID", withArgument(`"node_id":null`)},
		{"overlong ID", withArgument(`"node_id":"` + strings.Repeat("x", observation.MaxIDBytes+1) + `"`)},
		{"invalid ID", withArgument(`"node_id":"` + privateMarker + `/child"`)},
		{"oversize arguments", withArgument(`"job_id":"` + strings.Repeat("x", maxActivityArgs) + `"`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := callActivity(t, client, tc.args)
			checkToolError(t, result, invalidActivityCode)
		})
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("invalid input reached the Unix API %d times", got)
	}
	if _, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: privateMarker}); err == nil ||
		strings.Contains(err.Error(), privateMarker) {
		t.Fatal("unknown tool name was accepted or echoed")
	}
}

func TestActivityUsesOnlyTheBoundScopeAndTypedResult(t *testing.T) {
	mismatches := []struct {
		name string
		edit func(*observation.Interval)
	}{
		{"other Box", func(i *observation.Interval) { i.Work[0].Scope.BoxID = privateMarker }},
		{"host-only", func(i *observation.Interval) { i.Work[0].Scope.BoxID = "" }},
		{"other node", func(i *observation.Interval) { i.Work[0].Scope.NodeID = privateMarker }},
		{"other job", func(i *observation.Interval) { i.Work[0].Ref.JobID = privateMarker }},
		{"other service", func(i *observation.Interval) { i.Work[0].ServiceID = privateMarker }},
		{"gap scope", func(i *observation.Interval) {
			i.Gaps = []observation.Gap{{Reason: observation.GapPartialCoverage, Scope: &observation.ScopeRef{NodeID: testNode, BoxID: privateMarker}}}
		}},
		{"gap count outside filters", func(i *observation.Interval) {
			lost := uint64(34)
			i.Gaps = []observation.Gap{{Reason: observation.GapLostSamples,
				Scope: &observation.ScopeRef{NodeID: testNode, BoxID: testBox}, LostRecords: &lost}}
		}},
		{"trend scope", func(i *observation.Interval) {
			i.Trend = []observation.TrendBucket{{Scope: observation.ScopeRef{NodeID: testNode, BoxID: privateMarker}}}
		}},
	}
	for _, tc := range append([]struct {
		name string
		edit func(*observation.Interval)
	}{{"matching scope", nil}}, mismatches...) {
		t.Run(tc.name, func(t *testing.T) {
			api := unixFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/activity/interval" {
					writeFixtureActor(t, w, r, testActor, "active")
					return
				}
				params := r.URL.Query()
				if r.Method != http.MethodGet || len(params) != 7 || params.Get("box_id") != testBox ||
					params.Get("from") != testFrom || params.Get("until") != testUntil ||
					params.Get("node_id") != testNode || params.Get("job_id") != "fixture-job" ||
					params.Get("service_id") != "fixture-service" || params.Get("limit") != "100" ||
					r.Header.Get("X-Loom-Box") != "" {
					t.Error("API request did not use the exact bound scope and narrowing filters")
				}
				interval := observation.Interval{Version: observation.IntervalVersion, Work: []observation.Work{{
					Kind: observation.WorkJob, Scope: observation.ScopeRef{NodeID: testNode, BoxID: testBox},
					Ref: observation.WorkRef{JobID: "fixture-job"}, ServiceID: "fixture-service",
				}}}
				if tc.edit != nil {
					tc.edit(&interval)
				}
				response.WriteJSON(w, http.StatusOK, response.Success(privateMarker, interval))
			}))
			client := activitySession(t, api, fixedTestBinding)
			result := callActivity(t, client, withArgument(`"node_id":"`+testNode+`","job_id":"fixture-job","service_id":"fixture-service","limit":100`))
			if tc.edit != nil {
				checkToolError(t, result, scopeDeniedCode)
				return
			}
			raw, err := json.Marshal(result)
			if err != nil || result.IsError || !strings.Contains(string(raw), "fixture-job") ||
				strings.Contains(string(raw), privateMarker) || strings.Contains(string(raw), testActor) {
				t.Fatal("successful response did not contain just the typed scoped evidence")
			}
		})
	}
}

func TestActivityCancellationReachesUnixRead(t *testing.T) {
	started, cancelled := make(chan struct{}), make(chan struct{})
	api := unixFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/activity/interval" {
			writeFixtureActor(t, w, r, testActor, "active")
			return
		}
		close(started)
		<-r.Context().Done()
		close(cancelled)
	}))
	client := activitySession(t, api, fixedTestBinding)
	cancelActivityCall(t, client, started, cancelled)
}

func cancelActivityCall(t *testing.T, client *mcp.ClientSession, started, cancelled <-chan struct{}) {
	t.Helper()
	callCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := client.CallTool(callCtx, &mcp.CallToolParams{Name: activityToolName, Arguments: json.RawMessage(testArgs)})
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("Unix read did not start")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("call cancellation: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("MCP call did not cancel")
	}
	select {
	case <-cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("Unix read did not observe cancellation")
	}
}

func TestActivityErrorDoesNotForwardBackendData(t *testing.T) {
	for _, code := range []string{scopeDeniedCode, historyUnavailableCode, privateMarker} {
		t.Run(code, func(t *testing.T) {
			api := unixFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/activity/interval" {
					writeFixtureActor(t, w, r, testActor, "active")
					return
				}
				response.WriteJSON(w, http.StatusServiceUnavailable, response.ErrorEnvelope{Error: response.ErrorBody{
					Code: code, Summary: privateMarker, Target: privateMarker, CorrelationID: privateMarker,
				}})
			}))
			client := activitySession(t, api, fixedTestBinding)
			want := code
			if code == privateMarker {
				want = historyUnavailableCode
			}
			checkToolError(t, callActivity(t, client, testArgs), want)
		})
	}
}

func withArgument(arg string) string {
	return strings.TrimSuffix(testArgs, "}") + "," + arg + "}"
}

func unixFixture(t *testing.T, handler http.Handler) localclient.Client {
	t.Helper()
	// Keep the socket short enough for Darwin's sockaddr_un.
	dir, err := os.MkdirTemp("/tmp", "loom-mcp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "api")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	var serveErr error
	go func() {
		defer close(done)
		serveErr = httpapi.ServeUnix(ctx, socket, handler, slog.New(slog.DiscardHandler))
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		if serveErr != nil {
			t.Error(serveErr)
		}
	})
	for deadline := time.Now().Add(2 * time.Second); ; {
		conn, err := net.DialTimeout("unix", socket, 20*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Unix API fixture did not start")
		}
		select {
		case <-done:
			t.Fatal("Unix API fixture stopped before starting")
		case <-time.After(5 * time.Millisecond):
		}
	}
	return localclient.New(socket)
}

func fixedTestBinding() (binding, error) {
	return binding{actorID: testActor, boxID: testBox}, nil
}

func activitySession(t *testing.T, api localclient.Client, load func() (binding, error)) *mcp.ClientSession {
	t.Helper()
	server, err := newServer(t.Context(), api, load, nil)
	if err != nil {
		t.Fatal(err)
	}
	return connectFixture(t, server)
}

func connectFixture(t *testing.T, server *mcp.Server) *mcp.ClientSession {
	t.Helper()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	session, err := server.Connect(t.Context(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	client, err := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil).Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func callActivity(t *testing.T, client *mcp.ClientSession, args string) *mcp.CallToolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: activityToolName, Arguments: json.RawMessage(args)})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func checkToolError(t *testing.T, result *mcp.CallToolResult, code string) {
	t.Helper()
	raw, err := json.Marshal(result)
	if err != nil || !result.IsError || result.StructuredContent != nil || !strings.Contains(string(raw), code) ||
		strings.Contains(string(raw), privateMarker) || strings.Contains(string(raw), testActor) || strings.Contains(string(raw), testBox) {
		t.Fatalf("expected redacted %s tool error", code)
	}
}

func writeFixtureActor(t *testing.T, w http.ResponseWriter, r *http.Request, actor, status string) {
	t.Helper()
	if r.Method != http.MethodGet || r.URL.Path != "/v1/actors/"+testActor || r.URL.RawQuery != "" ||
		r.Header.Get("X-Loom-Box") != "" {
		t.Error("actor lookup did not use the exact prebound identity")
	}
	response.WriteJSON(w, http.StatusOK, response.Success(privateMarker, identity.Actor{
		ActorID: actor, Status: status, DisplayName: privateMarker,
	}))
}

func TestActivityStdioMatchesCLIAndReaderThroughUnix(t *testing.T) {
	query, err := activityQuery([]byte(testArgs), testBox)
	if err != nil {
		t.Fatal(err)
	}
	scope := observation.BoxScope(testBox)
	covered := observation.TimeRange{From: query.From, Until: query.From.Add(15 * time.Second)}
	cpu := uint64(34)
	sample := observation.Observation{
		Key:   observation.EvidenceRef{Source: observation.SourceService, ID: "fixture-sample"},
		Scope: observation.ScopeRef{NodeID: testNode, BoxID: testBox}, Kind: observation.KindServiceSample,
		Window: &covered, ServiceID: "fixture-service", Counters: &observation.Counters{CPUNanoseconds: &cpu},
	}
	foreign := sample
	foreign.Scope.BoxID, foreign.Key.ID = "other_box", privateMarker
	var mode atomic.Int32
	cancelStarted, cancelObserved := make(chan struct{}), make(chan struct{})
	reader := activity.Reader{Records: fixtureReadRecords(func(ctx context.Context, gotScope observation.Scope, gotQuery observation.Query, cursor string) (observation.RecordPage, error) {
		if gotScope != scope || gotQuery.TimeRange != query.TimeRange {
			t.Error("reader received different scope or bounds")
		}
		switch mode.Load() {
		case 1:
			return observation.RecordPage{}, observation.ErrHistoryUnavailable
		case 2:
			return observation.RecordPage{}, observation.ErrScopeDenied
		case 3:
			close(cancelStarted)
			<-ctx.Done()
			close(cancelObserved)
			return observation.RecordPage{}, ctx.Err()
		}
		if cursor != "" {
			return observation.RecordPage{}, observation.ErrHistoryUnavailable
		}
		return observation.RecordPage{Records: []observation.Observation{sample, foreign}, NextCursor: "fixture-next"}, nil
	})}

	var actorMode atomic.Int32
	catalog := boxregistry.Catalog{DefaultBox: "fixture-box", Boxes: []boxregistry.Box{
		{ID: testBox, Key: "fixture-box", RootRef: "box", Primary: true, Available: true},
	}}
	api := httpapi.NewServer(httpapi.Services{Boxes: &catalog, Activity: reader}, slog.New(slog.DiscardHandler)).Handler()
	socket := unixFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/actors/"+testActor {
			actor, status := testActor, "active"
			switch actorMode.Load() {
			case 1:
				status = "revoked"
			case 2:
				actor = privateMarker
			}
			writeFixtureActor(t, w, r, actor, status)
			return
		}
		api.ServeHTTP(w, r)
	})).SocketPath
	parent, file := bindingFixture(t)
	client, diagnostics := stdioActivitySession(t, parent, socket)

	t.Run("discovery", func(t *testing.T) {
		if initialized := client.InitializeResult(); initialized == nil || initialized.ServerInfo == nil || initialized.ServerInfo.Name != "loom-mcp" {
			t.Fatal("SDK stdio initialize did not identify server")
		}
		list, err := client.ListTools(t.Context(), nil)
		if err != nil || len(list.Tools) != 2 || list.Tools[0].Name != activityToolName || list.Tools[1].Name != serviceHealthTool ||
			list.Tools[0].Annotations == nil || !list.Tools[0].Annotations.ReadOnlyHint {
			t.Fatal("stdio did not discover the two read-only tools")
		}
		if _, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: skillToolName}); err == nil ||
			strings.Contains(err.Error(), skillToolName) {
			t.Fatal("unconfigured stdio exposed the optional skill tool")
		}
		raw, err := json.Marshal(list.Tools[0].InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var schema struct {
			Properties           map[string]json.RawMessage `json:"properties"`
			Required             []string                   `json:"required"`
			AdditionalProperties *bool                      `json:"additionalProperties"`
		}
		if err := json.Unmarshal(raw, &schema); err != nil || len(schema.Properties) != 6 ||
			!reflect.DeepEqual(schema.Required, []string{"from", "until"}) || schema.AdditionalProperties == nil ||
			*schema.AdditionalProperties {
			t.Fatal("tool schema did not restrict the input to the expected query")
		}
	})
	t.Run("scoped evidence and partial history gap", func(t *testing.T) {
		want, err := reader.Explain(t.Context(), scope, query)
		if err != nil || len(want.Work) != 1 || len(want.Trend) != 1 || !want.Truncated ||
			!slices.ContainsFunc(want.Gaps, func(g observation.Gap) bool { return g.Reason == observation.GapHistoryUnavailable }) {
			t.Fatal("fixture did not produce evidence with a partial history gap")
		}
		var cli response.Envelope[observation.Interval]
		out, err := fixtureCLI(t, socket)
		if err != nil || json.Unmarshal(out, &cli) != nil || !cli.OK || !reflect.DeepEqual(want, cli.Data) {
			t.Fatal("CLI and interval reader returned different evidence")
		}
		// The desktop consumes the same partial result, including why it ended.
		fixture, err := os.ReadFile("testdata/activity-partial.json")
		var desktop observation.Interval
		if err != nil || json.Unmarshal(fixture, &desktop) != nil || !reflect.DeepEqual(desktop, cli.Data) {
			t.Fatal("desktop interval fixture differs from CLI and reader")
		}
		result := callActivity(t, client, testArgs)
		structured, err := json.Marshal(result.StructuredContent)
		if err != nil || result.IsError || len(result.Content) != 1 || strings.Contains(string(structured), privateMarker) {
			t.Fatal("stdio did not return the scoped Activity result")
		}
		text, ok := result.Content[0].(*mcp.TextContent)
		if !ok {
			t.Fatal("stdio result lacks the text representation")
		}
		for _, raw := range [][]byte{structured, []byte(text.Text)} {
			var got observation.Interval
			if json.Unmarshal(raw, &got) != nil || !reflect.DeepEqual(want, got) {
				t.Fatal("stdio result differs from the CLI and interval reader")
			}
		}
	})
	t.Run("unavailable and denied reader", func(t *testing.T) {
		for _, tc := range []struct {
			mode int32
			code string
		}{{1, historyUnavailableCode}, {2, scopeDeniedCode}} {
			mode.Store(tc.mode)
			out, err := fixtureCLI(t, socket)
			var cli response.ErrorEnvelope
			if err == nil || json.Unmarshal(out, &cli) != nil || cli.OK || cli.Error.Code != tc.code {
				t.Fatalf("CLI did not report %s", tc.code)
			}
			checkToolError(t, callActivity(t, client, testArgs), tc.code)
		}
		mode.Store(0)
	})
	t.Run("malformed call", func(t *testing.T) {
		checkToolError(t, callActivity(t, client, withArgument(`"actor_id":"`+privateMarker+`"`)), invalidActivityCode)
	})
	t.Run("cancelled call", func(t *testing.T) {
		mode.Store(3)
		cancelActivityCall(t, client, cancelStarted, cancelObserved)
		mode.Store(0)
	})
	t.Run("actor revoked or mismatched after connect", func(t *testing.T) {
		actorMode.Store(1)
		checkToolError(t, callActivity(t, client, testArgs), scopeDeniedCode)
		actorMode.Store(2)
		checkToolError(t, callActivity(t, client, testArgs), scopeDeniedCode)
		actorMode.Store(0)
	})
	t.Run("binding replaced after connect", func(t *testing.T) {
		replacement := file + "-replacement"
		writeTestBinding(t, replacement, fixtureBinding)
		mustChangeFixture(t, os.Rename(replacement, file))
		checkToolError(t, callActivity(t, client, testArgs), scopeDeniedCode)
		mustChangeFixture(t, os.Remove(file))
		checkToolError(t, callActivity(t, client, testArgs), scopeDeniedCode)
	})

	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	if diagnostics.Len() != 0 {
		t.Fatal("stdio process emitted unexpected diagnostics")
	}
}

type fixtureReadRecords func(context.Context, observation.Scope, observation.Query, string) (observation.RecordPage, error)

func (f fixtureReadRecords) ReadRecords(ctx context.Context, scope observation.Scope, query observation.Query, cursor string) (observation.RecordPage, error) {
	return f(ctx, scope, query, cursor)
}

func fixtureCLI(t *testing.T, socket string) ([]byte, error) {
	t.Helper()
	var output bytes.Buffer
	cmd := loomcli.NewRootCommand()
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	cmd.SetArgs([]string{"activity", "explain", "--from", testFrom, "--until", testUntil, "--box", "fixture-box", "--socket", socket, "--json"})
	err := cmd.Execute()
	return output.Bytes(), err
}

func stdioActivitySession(t *testing.T, parent, socket string) (*mcp.ClientSession, *bytes.Buffer) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestActivityStdioChild$", "--", parent, socket)
	cmd.Env = append(os.Environ(), "LOOM_MCP_TEST_CHILD=1")
	diagnostics := new(bytes.Buffer)
	cmd.Stderr = diagnostics
	transport := &mcp.CommandTransport{Command: cmd, TerminateDuration: time.Second}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil).Connect(ctx, transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client, diagnostics
}

func TestActivityStdioChild(t *testing.T) {
	if os.Getenv("LOOM_MCP_TEST_CHILD") != "1" {
		t.Skip("stdio child runs only under the SDK command transport")
	}
	parent, socket := os.Args[len(os.Args)-2], os.Args[len(os.Args)-1]
	if err := serveStdio(t.Context(), localclient.New(socket), func() (binding, error) {
		return loadFixtureBinding(parent)
	}, nil); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}
