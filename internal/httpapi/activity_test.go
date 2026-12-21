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
	"reflect"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/localclient"
	"loom.local/loom/internal/loomcli"
	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/response"
)

type explainFunc func(context.Context, observation.Scope, observation.Query) (observation.Interval, error)

func (f explainFunc) Explain(ctx context.Context, scope observation.Scope, q observation.Query) (observation.Interval, error) {
	return f(ctx, scope, q)
}

const activityURL = "/v1/activity/interval?from=2026-01-02T06:00:00Z&until=2026-01-02T06:01:00Z"

func activityCatalog() boxregistry.Catalog {
	return boxregistry.Catalog{DefaultBox: "workspace-a", Boxes: []boxregistry.Box{
		{ID: "box_a", Key: "workspace-a", RootRef: "box", Primary: true, Available: true},
		{ID: "box_b", Key: "workspace-b", RootRef: "box:box_b", Available: true},
	}}
}

func TestActivityRequiresOneExplicitScopeOnOperatorUnix(t *testing.T) {
	catalog := activityCatalog()
	catalog.Boxes = append(catalog.Boxes, boxregistry.Box{ID: "box_disabled", Key: "disabled"})
	for _, tc := range []struct {
		name, query string
		header      []string
		tcp         bool
		want        observation.Scope
		status      int
	}{
		{name: "box ID", query: "&box_id=box_b", want: observation.BoxScope("box_b"), status: 200},
		{name: "Box header", header: []string{"workspace-b"}, want: observation.BoxScope("box_b"), status: 200},
		{name: "host", query: "&host_only=true", want: observation.HostScope("node-a"), status: 200},
		{name: "ordinary TCP", query: "&box_id=box_b", tcp: true, status: 403},
		{name: "missing selector", status: 400},
		{name: "unknown Box", query: "&box_id=box_unknown", status: 400},
		{name: "unavailable Box", query: "&box_id=box_disabled", status: 503},
		{name: "no all Boxes", query: "&all_boxes=true", status: 400},
		{name: "repeated Box", query: "&box_id=box_b&box_id=box_b", status: 400},
		{name: "duplicate headers", header: []string{"workspace-b", "workspace-b"}, status: 400},
		{name: "empty header", header: []string{""}, status: 400},
		{name: "mixed matching", query: "&box_id=box_b", header: []string{"workspace-b"}, status: 400},
		{name: "mixed conflicting", query: "&box_id=box_b", header: []string{"workspace-a"}, status: 400},
		{name: "mixed host and Box", query: "&host_only=true", header: []string{"workspace-b"}, status: 400},
		{name: "host with different node", query: "&host_only=true&node_id=node-b", status: 403},
		{name: "duplicate limit", query: "&box_id=box_b&limit=2&limit=3", status: 400},
		{name: "zero limit", query: "&box_id=box_b&limit=0", status: 400},
		{name: "client actor", query: "&box_id=box_b&actor=operator", status: 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := 0
			s := NewServer(Services{Boxes: &catalog, ActivityHostNodeID: "node-a", Activity: explainFunc(
				func(ctx context.Context, scope observation.Scope, q observation.Query) (observation.Interval, error) {
					called++
					if scope != tc.want || q.Limit != observation.DefaultLimit || q.From.Location() != time.UTC {
						t.Errorf("unexpected scope or query: %+v %+v", scope, q)
					}
					if d, ok := ctx.Deadline(); !ok || time.Until(d) > 2*time.Second {
						t.Error("missing the read deadline")
					}
					return observation.Interval{Version: observation.IntervalVersion}, nil
				}),
			}, slog.Default())
			r := httptest.NewRequest(http.MethodGet, activityURL+tc.query, nil)
			for _, value := range tc.header {
				r.Header.Add("X-Loom-Box", value)
			}
			w := httptest.NewRecorder()
			handler := s.Handler()
			if tc.tcp {
				handler = markTCPTransport(handler)
				r.Header.Set("X-Loom-Transport", "unix")
			} else {
				r = r.WithContext(context.WithValue(r.Context(), localFileTransportKey{}, true))
			}
			handler.ServeHTTP(w, r)
			if w.Code != tc.status || (called == 1) != (tc.status == 200) {
				t.Fatalf("status %d, reader calls %d, response %s", w.Code, called, w.Body)
			}
		})
	}
}

func TestActivityJobOnlyRequiresVerifiedRootAndOneExplicitBox(t *testing.T) {
	catalog := activityCatalog()
	for _, tc := range []struct {
		name, query, header, bound, wantBox string
		unverified, tcp                     bool
		status                              int
	}{
		{name: "explicit Box ID", query: "&box_id=box_b", wantBox: "box_b", status: 200},
		{name: "explicit primary Box header", header: "workspace-a", wantBox: "box_a", status: 200},
		{name: "matching bound Box", query: "&box_id=box_b", bound: "box_b", wantBox: "box_b", status: 200},
		{name: "different bound Box", query: "&box_id=box_b", bound: "box_a", status: 403},
		{name: "unverified Unix peer", query: "&box_id=box_b", unverified: true, status: 403},
		{name: "TCP", query: "&box_id=box_b", tcp: true, status: 403},
		{name: "host scope", query: "&host_only=true", status: 403},
		{name: "missing Box", status: 400},
		{name: "bound Box without explicit selector", bound: "box_b", status: 400},
		{name: "unknown Box", query: "&box_id=box_unknown", status: 400},
		{name: "multiple selectors", query: "&box_id=box_b", header: "workspace-b", status: 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			server := NewServer(Services{
				Boxes: &catalog, ActivityJobOnly: true, ActivityHostNodeID: "node-a",
				Activity: explainFunc(func(_ context.Context, scope observation.Scope, _ observation.Query) (observation.Interval, error) {
					reads++
					if scope != observation.BoxScope(tc.wantBox) {
						t.Errorf("unexpected reader scope: %+v", scope)
					}
					return observation.Interval{Version: observation.IntervalVersion}, nil
				}),
			}, slog.Default())
			req := httptest.NewRequest(http.MethodGet, activityURL+tc.query, nil)
			if tc.header != "" {
				req.Header.Set("X-Loom-Box", tc.header)
			}
			handler := server.Handler()
			ctx := req.Context()
			if tc.tcp {
				handler = markTCPTransport(handler)
				req.Header.Set("X-Loom-Transport", "unix")
			} else {
				ctx = context.WithValue(ctx, localFileTransportKey{}, true)
				ctx = context.WithValue(ctx, localRootTransportKey{}, !tc.unverified)
			}
			if tc.unverified {
				req.Header.Set("X-Loom-Actor-ID", "root")
			}
			if tc.bound != "" {
				ctx = boxregistry.WithSelection(ctx, boxregistry.ResolvedSelection{BoxIDs: []string{tc.bound}})
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req.WithContext(ctx))
			if response.Code != tc.status || (reads == 1) != (tc.status == http.StatusOK) {
				t.Fatalf("status %d, reader calls %d, response %s", response.Code, reads, response.Body)
			}
		})
	}
}

func TestActivityInvalidBoundsAndUnavailableProvider(t *testing.T) {
	catalog := activityCatalog()
	s := NewServer(Services{Boxes: &catalog}, slog.Default())
	for _, tc := range []struct {
		query string
		want  int
	}{
		{activityURL + "&box_id=box_b", 503},
		{"/v1/activity/interval?box_id=box_b&from=2026-01-02T06:00:00Z", 400},
		{strings.Replace(activityURL, "06:01:00Z", "06:00:00Z", 1) + "&box_id=box_b", 400},
		{strings.Replace(activityURL, "2026-01-02T06:01", "2026-01-30T06:01", 1) + "&box_id=box_b", 400},
	} {
		r := httptest.NewRequest(http.MethodGet, tc.query, nil)
		r = r.WithContext(context.WithValue(r.Context(), localFileTransportKey{}, true))
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Fatalf("got %d for %s: %s", w.Code, tc.query, w.Body)
		}
	}
}

func TestActivityResponseRetainsUsefulDataAtDesktopSizeLimit(t *testing.T) {
	work := observation.Work{Kind: observation.WorkJob}
	evidence := observation.EvidenceRef{Source: observation.SourceProcess, ID: "retained-key"}
	work.Evidence = []observation.EvidenceRef{{ID: strings.Repeat("x", maxActivityResponse)}}
	interval := observation.Interval{Version: observation.IntervalVersion, Work: []observation.Work{work}, Evidence: []observation.EvidenceRef{evidence}}
	payload, err := activityResponse("test", interval)
	var got response.Envelope[observation.Interval]
	if err != nil || len(payload) > maxActivityResponse || json.Unmarshal(payload, &got) != nil ||
		!got.Data.Truncated || len(got.Data.Work) != 1 || got.Data.Evidence[0] != evidence || len(interval.Work[0].Evidence) != 1 {
		t.Fatalf("bounded payload failed: length %d, error %v", len(payload), err)
	}
}

func TestActivityUnixAPIAndCLIExplainTheSameInterval(t *testing.T) {
	from := time.Date(2026, 1, 2, 6, 0, 0, 0, time.UTC)
	query := observation.Query{TimeRange: observation.TimeRange{From: from, Until: from.Add(time.Minute)}}
	cpu := uint64(34)
	last := from.Add(5 * time.Second)
	interval := observation.Interval{
		Version: observation.IntervalVersion, LastObservedAt: &last, Truncated: true,
		Work: []observation.Work{{Kind: observation.WorkJob, Scope: observation.ScopeRef{NodeID: "node-a", BoxID: "box_b"},
			Ref: observation.WorkRef{JobID: "job-a"}, Cost: &observation.Counters{CPUNanoseconds: &cpu}}},
		Gaps: []observation.Gap{{Reason: observation.GapPartialCoverage, Window: &query.TimeRange}},
	}
	catalog := activityCatalog()
	s := NewServer(Services{Boxes: &catalog, Activity: explainFunc(func(ctx context.Context, scope observation.Scope, q observation.Query) (observation.Interval, error) {
		if scope != observation.BoxScope("box_b") || q.TimeRange != query.TimeRange || q.Limit != observation.DefaultLimit {
			t.Error("unexpected normalized bounds or Box")
		}
		return interval, nil
	})}, slog.Default())
	directory, err := os.MkdirTemp("/tmp", "loom-activity-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	socket := filepath.Join(directory, "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: s.Handler(), ConnContext: unixFileTransportContext}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		if err := <-done; err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})
	query.BoxID = "box_b"
	api, err := localclient.New(socket).ExplainActivity(context.Background(), "test", query, false)
	if err != nil {
		t.Fatal(err)
	}
	cmd := loomcli.NewRootCommand()
	var stdout bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetArgs([]string{"activity", "explain", "--from", from.Format(time.RFC3339), "--until", query.Until.Format(time.RFC3339),
		"--box", "workspace-b", "--socket", socket, "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var cli response.Envelope[observation.Interval]
	if err := json.Unmarshal(stdout.Bytes(), &cli); err != nil || !cli.OK || !api.OK ||
		!reflect.DeepEqual(cli.Data, api.Data) || !reflect.DeepEqual(cli.Data, interval) {
		t.Fatalf("API-CLI parity failed: %v, %s", err, stdout.String())
	}
}
