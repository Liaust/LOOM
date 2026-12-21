package loommcp

import (
	"bytes"
	"context"
	"encoding/json"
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

	"loom.local/loom/internal/localclient"
	"loom.local/loom/internal/loomcli"
	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/observation/activity"
	"loom.local/loom/internal/response"
)

func TestHostActivityStdioMatchesCLIAndPreservesPartialCoverage(t *testing.T) {
	bounds := observation.TimeRange{From: hostTestTime(t, testFrom), Until: hostTestTime(t, testUntil)}
	covered := observation.TimeRange{From: bounds.From, Until: bounds.From.Add(15 * time.Second)}
	scope := observation.HostScope(fixtureHostNode)
	node := observation.ScopeRef{NodeID: fixtureHostNode}
	cpu := uint64(34)
	sample := observation.Observation{
		Key: observation.EvidenceRef{Source: observation.SourceService, ID: "fixture-sample"}, Scope: node,
		Kind: observation.KindServiceSample, Window: &covered, ServiceID: "fixture-service",
		Counters: &observation.Counters{CPUNanoseconds: &cpu},
	}
	hostCPU := uint64(90)
	host := observation.Observation{
		Key: observation.EvidenceRef{Source: observation.SourceHost, ID: "fixture-host"}, Scope: node,
		Kind: observation.KindHostSample, Window: &covered, Counters: &observation.Counters{CPUNanoseconds: &hostCPU},
	}
	foreign := sample
	foreign.Scope.BoxID, foreign.Key.ID = testBox, privateMarker
	start, end := bounds.From.Add(time.Second), bounds.From.Add(1500*time.Millisecond)
	run := observation.ServiceRunRef{BootID: "fixture-boot", InvocationID: "fixture-invocation", StartMonoUSec: 1000000}
	launch := observation.Observation{Scope: node, Kind: observation.KindLaunch, At: &start,
		ServiceID: sample.ServiceID, ServiceRun: &run, Key: observation.EvidenceRef{Source: observation.SourceProcess, ID: "fixture-launch"}}
	exit := launch
	exit.At, exit.Kind, exit.Key.ID, exit.ExitState = &end, observation.KindExit, "fixture-exit", observation.OutcomeFailed
	reader := activity.Reader{StandaloneHost: true, Records: fixtureReadRecords(func(_ context.Context, gotScope observation.Scope, q observation.Query, cursor string) (observation.RecordPage, error) {
		if gotScope != scope || q.TimeRange != bounds {
			t.Error("reader received different scope or bounds")
		}
		if cursor != "" {
			return observation.RecordPage{}, observation.ErrHistoryUnavailable
		}
		return observation.RecordPage{Records: []observation.Observation{sample, host, foreign, launch, exit}, NextCursor: "fixture-next"}, nil
	})}
	var requests atomic.Int32
	api := unixFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		params := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/v1/activity/interval" || len(params) != 4 ||
			params.Get("from") != testFrom || params.Get("until") != testUntil ||
			params.Get("host_only") != "true" || params.Get("limit") != "20" || r.Header.Get("X-Loom-Box") != "" {
			t.Error("expected only the normalized host interval read")
		}
		result, err := reader.Explain(r.Context(), scope, observation.Query{TimeRange: bounds})
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		response.WriteJSON(w, http.StatusOK, response.Success(privateMarker, result))
	}))
	dir := t.TempDir()
	path := filepath.Join(dir, hostBindingName)
	writeHostBindingFixture(t, path, fixtureHostNode+"\n")
	cmd := hostActivityStdioChild(t.Context(), dir, api.SocketPath)
	var diagnostics bytes.Buffer
	cmd.Stderr = &diagnostics
	transport := &mcp.CommandTransport{Command: cmd, TerminateDuration: time.Second}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil).Connect(ctx, transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })

	if init := client.InitializeResult(); init == nil || init.ServerInfo == nil || init.ServerInfo.Name != "loom-activity-mcp" {
		t.Fatal("unexpected server identity")
	}
	list, err := client.ListTools(ctx, nil)
	if err != nil || len(list.Tools) != 2 || list.Tools[0].Name != hostActivityTool || list.Tools[1].Name != serviceHealthTool ||
		list.Tools[0].Annotations == nil || !list.Tools[0].Annotations.ReadOnlyHint {
		t.Fatal("stdio did not discover the two read-only host tools")
	}
	var schema struct {
		Properties           map[string]json.RawMessage `json:"properties"`
		Required             []string                   `json:"required"`
		AdditionalProperties *bool                      `json:"additionalProperties"`
	}
	raw, err := json.Marshal(list.Tools[0].InputSchema)
	if err != nil || json.Unmarshal(raw, &schema) != nil ||
		len(schema.Properties) != 3 || schema.Properties["from"] == nil ||
		schema.Properties["until"] == nil || schema.Properties["limit"] == nil ||
		!slices.Equal(schema.Required, []string{"from", "until"}) ||
		schema.AdditionalProperties == nil || *schema.AdditionalProperties {
		t.Fatal("unexpected host tool schema")
	}
	if _, err := client.CallTool(ctx, &mcp.CallToolParams{Name: activityToolName}); err == nil ||
		strings.Contains(err.Error(), activityToolName) {
		t.Fatal("Box tool was accepted or echoed")
	}
	for _, args := range []string{
		withArgument(`"node_id":"` + privateMarker + `"`),
		withArgument(`"job_id":"` + privateMarker + `"`),
		withArgument(`"service_id":"` + privateMarker + `"`),
		withArgument(`"box_id":"` + privateMarker + `"`),
		withArgument(`"host_only":true`),
		withArgument(`"socket":"` + privateMarker + `"`),
		withArgument(`"from":"` + testFrom + `"`),
		withArgument(`"limit":null`),
		withArgument(`"limit":0`),
		withArgument(`"limit":101`),
		`{"from":"` + testFrom + `"}`,
		strings.Replace(testArgs, testUntil, testFrom, 1),
		strings.Replace(testArgs, testUntil, "2026-01-10T06:01:00Z", 1),
		strings.Replace(testArgs, testFrom, strings.Repeat("x", maxActivityArgs), 1),
	} {
		checkToolError(t, callHostActivity(t, client, args), invalidActivityCode)
	}
	if requests.Load() != 0 {
		t.Fatal("invalid input reached the Unix API")
	}

	want, err := reader.Explain(ctx, scope, observation.Query{TimeRange: bounds})
	if err != nil || len(want.Work) != 2 || len(want.Trend) != 2 || want.HostCPU == nil || want.HostCPU.UnknownMaxNanoseconds != 56 || !want.Truncated || want.Work[1].ServiceRun == nil ||
		!slices.ContainsFunc(want.Gaps, func(g observation.Gap) bool { return g.Reason == observation.GapHistoryUnavailable }) {
		t.Fatal("fixture did not produce the expected partial interval")
	}
	cli := loomcli.NewRootCommand()
	var out bytes.Buffer
	cli.SetOut(&out)
	cli.SetErr(&out)
	cli.SetArgs([]string{"activity", "explain", "--from", testFrom, "--until", testUntil,
		"--host-only", "--socket", api.SocketPath, "--json"})
	var envelope response.Envelope[observation.Interval]
	if err := cli.Execute(); err != nil || json.Unmarshal(out.Bytes(), &envelope) != nil ||
		!envelope.OK || !reflect.DeepEqual(want, envelope.Data) {
		t.Fatal("CLI and interval reader returned different evidence")
	}
	offsetArgs := `{"from":"2026-01-02T07:00:00+01:00","until":"2026-01-02T07:01:00+01:00"}`
	result := callHostActivity(t, client, offsetArgs)
	if result.IsError || len(result.Content) != 1 {
		t.Fatal("stdio did not return the interval")
	}
	payload, ok := result.Content[0].(*mcp.TextContent)
	expected, marshalErr := json.Marshal(envelope.Data)
	structured, err := json.Marshal(result.StructuredContent)
	var decoded, actual any
	if !ok || marshalErr != nil || json.Unmarshal(expected, &decoded) != nil ||
		err != nil || json.Unmarshal(structured, &actual) != nil ||
		!reflect.DeepEqual(actual, decoded) || payload.Text != string(expected) {
		t.Fatal("stdio representations differ from the CLI interval data")
	}
	fixture, err := os.ReadFile("testdata/activity-host-run.json")
	var desktop any
	if err != nil || json.Unmarshal(fixture, &desktop) != nil || !reflect.DeepEqual(decoded, desktop) {
		t.Fatalf("desktop fixture differs from CLI and MCP evidence: %s", expected)
	}
	writeHostBindingFixture(t, path+".replacement", fixtureHostNode+"\n")
	mustChangeFixture(t, os.Rename(path+".replacement", path))
	checkToolError(t, callHostActivity(t, client, testArgs), scopeDeniedCode)
	if requests.Load() != 2 {
		t.Fatal("changed binding reached the Unix API")
	}
	if err := client.Close(); err != nil || diagnostics.Len() != 0 {
		t.Fatal("stdio did not close quietly")
	}
}

func TestHostActivityStdioRejectsOversizedFrame(t *testing.T) {
	dir := t.TempDir()
	writeHostBindingFixture(t, filepath.Join(dir, hostBindingName), fixtureHostNode+"\n")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := hostActivityStdioChild(ctx, dir, filepath.Join(dir, "unused.sock"))
	cmd.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"` +
		strings.Repeat("x", maxRequestFrame) + `","version":"1"}}}` + "\n")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, _ := cmd.Output()
	if cmd.ProcessState == nil || ctx.Err() != nil || len(out) != 0 || stderr.Len() != 0 {
		t.Fatal("oversized stdio frame was accepted or produced diagnostics")
	}
}

func hostActivityStdioChild(ctx context.Context, dir, socket string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestHostActivityStdioChild$", "--", dir, socket)
	cmd.Env = append(os.Environ(), "LOOM_HOST_MCP_TEST_CHILD=1")
	return cmd
}

func TestHostActivityStdioChild(t *testing.T) {
	if os.Getenv("LOOM_HOST_MCP_TEST_CHILD") != "1" {
		return
	}
	args := os.Args[len(os.Args)-2:]
	dir, err := os.Open(args[0])
	if err != nil {
		os.Exit(1)
	}
	err = serveHostActivity(context.Background(), localclient.New(args[1]), localclient.New(args[1]), func() (hostBinding, error) {
		return readHostBindingAt(int(dir.Fd()), uint32(os.Geteuid()))
	})
	_ = dir.Close()
	if err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func TestHostActivityFailsClosedAfterTheRead(t *testing.T) {
	bounds := observation.TimeRange{From: hostTestTime(t, testFrom), Until: hostTestTime(t, testUntil)}
	for _, tt := range []struct {
		name, code string
		edit       func(*observation.Interval)
		status     int
		replace    bool
	}{
		{name: "binding replaced during read", code: scopeDeniedCode, replace: true},
		{name: "denied by recorder", code: scopeDeniedCode, status: http.StatusForbidden},
		{name: "unrecognized error details", code: historyUnavailableCode, status: http.StatusServiceUnavailable},
		{name: "unsupported interval version", code: historyUnavailableCode, edit: func(i *observation.Interval) { i.Version++ }},
		{name: "other node", code: scopeDeniedCode, edit: func(i *observation.Interval) { i.Trend[0].Scope.NodeID = privateMarker }},
		{name: "Box work", code: scopeDeniedCode, edit: func(i *observation.Interval) {
			i.Work = []observation.Work{{Scope: observation.ScopeRef{NodeID: fixtureHostNode, BoxID: testBox}}}
		}},
		{name: "foreign nested gap", code: scopeDeniedCode, edit: func(i *observation.Interval) {
			i.Trend[0].Gaps = []observation.Gap{{Scope: &observation.ScopeRef{NodeID: privateMarker}}}
		}},
		{name: "unscoped loss count", code: scopeDeniedCode, edit: func(i *observation.Interval) {
			lost := uint64(1)
			i.Gaps = []observation.Gap{{Reason: observation.GapLostSamples, LostRecords: &lost}}
		}},
		{name: "stale trend", code: historyUnavailableCode, edit: func(i *observation.Interval) {
			i.Trend[0].Window = observation.TimeRange{From: bounds.From.Add(-time.Hour), Until: bounds.Until.Add(-time.Hour)}
		}},
		{name: "last observation outside bounds", code: historyUnavailableCode, edit: func(i *observation.Interval) {
			stale := bounds.From.Add(-time.Hour)
			i.LastObservedAt = &stale
		}},
		{name: "missing trend bounds", code: historyUnavailableCode, edit: func(i *observation.Interval) {
			i.Trend[0].Window = observation.TimeRange{}
		}},
		{name: "invalid trend kind", code: historyUnavailableCode, edit: func(i *observation.Interval) {
			i.Trend[0].Kind = observation.KindOutcome
		}},
		{name: "trend exceeds query limit", code: historyUnavailableCode, edit: func(i *observation.Interval) {
			i.Trend = append(i.Trend, i.Trend[0])
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := openHostFixtureDir(t, t.TempDir())
			path := filepath.Join(dir.Name(), hostBindingName)
			writeHostBindingFixture(t, path, fixtureHostNode+"\n")
			if tt.replace {
				writeHostBindingFixture(t, path+".new", fixtureHostNode+"\n")
			}
			load := func() (hostBinding, error) { return readHostBindingAt(int(dir.Fd()), uint32(os.Geteuid())) }
			api := unixFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("limit") != "1" {
					t.Error("recorder did not receive the explicit limit")
				}
				if tt.replace {
					if err := os.Rename(path+".new", path); err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
				}
				if tt.status != 0 {
					code := privateMarker
					if tt.status == http.StatusForbidden {
						code = scopeDeniedCode
					}
					response.WriteJSON(w, tt.status, response.ErrorEnvelope{Error: response.ErrorBody{Code: code, Summary: privateMarker}})
					return
				}
				interval := observation.Interval{Version: observation.IntervalVersion, Trend: []observation.TrendBucket{{
					Scope: observation.ScopeRef{NodeID: fixtureHostNode}, Window: bounds, Kind: observation.KindHostSample,
				}}}
				if tt.edit != nil {
					tt.edit(&interval)
				}
				response.WriteJSON(w, http.StatusOK, response.Success(privateMarker, interval))
			}))
			server, err := newHostActivityServer(api, api, load)
			if err != nil {
				t.Fatal(err)
			}
			result := callHostActivity(t, connectFixture(t, server), withArgument(`"limit":1`))
			checkToolError(t, result, tt.code)
		})
	}
}

func callHostActivity(t *testing.T, client *mcp.ClientSession, args string) *mcp.CallToolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: hostActivityTool, Arguments: json.RawMessage(args)})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func hostTestTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}
