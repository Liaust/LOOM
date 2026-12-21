package loommcp

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/health"
	"loom.local/loom/internal/httpapi"
	"loom.local/loom/internal/identity"
	"loom.local/loom/internal/loomcli"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/testpg"
)

func TestServiceHealthCLIHTTPAndMCPScope(t *testing.T) {
	db, req := testpg.New(t)
	reports := health.NewServiceReports(db, req.OriginNodeID)
	base := health.ServiceObservation{Service: "documents", Check: "recent_writes", ObservedAt: time.Now().UTC().Add(-time.Minute), State: "failed", Summary: "A write failed"}
	catalog := &boxregistry.Catalog{DefaultBox: "personal", Boxes: []boxregistry.Box{
		{Key: "personal", ID: testBox, Available: true},
		{Key: "other", ID: "fixture_other_box", Available: true},
	}}
	for _, box := range []string{"", testBox, "fixture_other_box"} {
		o := base
		if box == "fixture_other_box" {
			o.Summary, o.ObservedAt = "Other Box evidence", o.ObservedAt.Add(30*time.Second)
		}
		if err := reports.Record(t.Context(), health.ServiceSource{Service: o.Service, BoxID: box}, o); err != nil {
			t.Fatal(err)
		}
	}
	api := httpapi.NewServer(httpapi.Services{Identity: identity.NewService(db), ServiceHealth: reports, Boxes: catalog}, slog.New(slog.DiscardHandler)).Handler()
	client := unixFixture(t, api)
	for _, tc := range []struct {
		name, box string
		connect   func(*testing.T) *mcp.ClientSession
	}{
		{"host", "", func(t *testing.T) *mcp.ClientSession {
			server, err := newHostActivityServer(client, client, func() (hostBinding, error) {
				return hostBinding{nodeID: req.OriginNodeID}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			return connectFixture(t, server)
		}},
		{"box", testBox, func(t *testing.T) *mcp.ClientSession {
			return activitySession(t, client, func() (binding, error) {
				return binding{actorID: req.ActorID, boxID: testBox}, nil
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			httpResult, err := client.WithBoxContext(tc.box, false).ServiceHealth(t.Context(), "", health.ServiceQuery{Limit: 1})
			if err != nil || len(httpResult.Data.Items) != 1 || httpResult.Data.Items[0].BoxID != tc.box || httpResult.Data.More {
				t.Fatalf("HTTP read did not scope before limit: %+v %v", httpResult.Data, err)
			}
			var cliOut bytes.Buffer
			root := loomcli.NewRootCommand()
			root.SetOut(&cliOut)
			args := []string{"--socket", client.SocketPath, "health", "show", "documents", "recent_writes", "--json"}
			if tc.box == "" {
				args = append(args, "--host")
			} else {
				args = append(args, "--box", tc.box)
			}
			root.SetArgs(args)
			if err := root.ExecuteContext(t.Context()); err != nil {
				t.Fatal(err)
			}
			var cliResult response.Envelope[health.ServiceResults]
			if err := json.Unmarshal(cliOut.Bytes(), &cliResult); err != nil || !reflect.DeepEqual(httpResult.Data, cliResult.Data) {
				t.Fatalf("CLI and HTTP Health differed: %v", err)
			}
			mcpResult, err := tc.connect(t).CallTool(t.Context(), &mcp.CallToolParams{Name: serviceHealthTool, Arguments: json.RawMessage(`{"limit":1}`)})
			if err != nil || mcpResult.IsError {
				t.Fatalf("MCP read failed: %+v %v", mcpResult, err)
			}
			payload, err := json.Marshal(mcpResult.StructuredContent)
			if err != nil {
				t.Fatal(err)
			}
			var mcpData health.ServiceResults
			if err := json.Unmarshal(payload, &mcpData); err != nil || !reflect.DeepEqual(httpResult.Data, mcpData) {
				t.Fatalf("MCP and HTTP Health differed: %v", err)
			}
		})
	}
	untrusted := httptest.NewRecorder()
	api.ServeHTTP(untrusted, httptest.NewRequest(http.MethodGet, "/v1/system/health", nil))
	if untrusted.Code != http.StatusForbidden {
		t.Fatalf("Health read without trusted transport: %d", untrusted.Code)
	}
}
