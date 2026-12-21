package loomcli

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"loom.local/loom/internal/capabilities"
	"loom.local/loom/internal/serviceregistry"
)

func TestServiceFreshnessHumanRendering(t *testing.T) {
	now := time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC)
	boundary := now.Add(-5 * time.Minute)
	stale := boundary.Add(-time.Second)
	future := now.Add(time.Second)
	zero := time.Time{}
	tests := []struct {
		name       string
		observedAt *time.Time
		process    serviceregistry.ObservedProcessState
		health     string
		available  string
		timestamp  string
		freshness  string
	}{
		{"boundary", &boundary, "running", "ok", "available", "2026-08-17T11:55:00Z", "fresh"},
		{"older", &stale, "running", "ok", "available", "2026-08-17T11:54:59Z", "stale"},
		{"future", &future, "running", "ok", "available", "2026-08-17T12:00:01Z", "future"},
		{"missing", nil, "unknown", "unknown", "unknown", "-", "missing"},
		{"zero", &zero, "running", "ok", "available", "-", "missing"},
		{"stopped", &now, "stopped", "degraded", "unavailable", "2026-08-17T12:00:00Z", "fresh"},
		{"failed", &stale, "failed", "unhealthy", "unavailable", "2026-08-17T11:54:59Z", "stale"},
	}

	var output bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&output)
	items := make([]serviceregistry.ServiceListItem, 0, len(tests))
	for _, test := range tests {
		items = append(items, serviceregistry.ServiceListItem{
			ProviderAddress: "main@" + test.name, NodeID: "main", Provisioning: "external",
			RegistryState: serviceregistry.ProviderStateActive, LastObservedAt: test.observedAt,
			ProcessState: test.process, HealthStatus: test.health, AvailabilityStatus: test.available,
		})
	}
	renderServiceList(cmd, items, now)
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != len(items)+1 {
		t.Fatalf("expected a header and %d service rows, got:\n%s", len(items), output.String())
	}
	for _, heading := range []string{"LAST PROCESS HEALTH", "PROCESS OBSERVED AT", "FRESHNESS"} {
		if !strings.Contains(lines[0], heading) {
			t.Errorf("list heading %q missing from %q", heading, lines[0])
		}
	}

	for i, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			wantRow := strings.Join([]string{items[i].ProviderAddress, "active", string(test.process), test.health, "external", "main", test.timestamp, test.freshness}, " ")
			if got := strings.Join(strings.Fields(lines[i+1]), " "); got != wantRow {
				t.Errorf("service list row = %q, want %q", got, wantRow)
			}

			output.Reset()
			const diagnostic = "synthetic manager diagnostic"
			renderServiceInspection(cmd, serviceregistry.ServiceInspection{
				ServiceListItem: items[i],
				Health:          &capabilities.ProviderHealth{Message: diagnostic},
			}, now)
			for _, want := range []string{
				"Registry state: active",
				"Observed process state: " + string(test.process),
				"Last observed process health: " + test.health,
				"Last observed process availability: " + test.available,
				"Last observation: " + test.timestamp,
				"Observation freshness: " + test.freshness,
			} {
				if !strings.Contains(output.String(), "\n"+want+"\n") {
					t.Errorf("service inspection missing %q in:\n%s", want, output.String())
				}
			}
			if strings.Contains(output.String(), diagnostic) {
				t.Errorf("service inspection included a manager diagnostic")
			}
		})
	}
}
