package loomcli

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"loom.local/loom/internal/serviceregistry"
)

func TestServiceCLIProvidesOnlyObservedStatusAndInventory(t *testing.T) {
	root := ownerTestRoot(newServicesCommand, newServiceCommand)
	for _, retired := range []string{"register", "start", "stop", "restart", "logs"} {
		if _, rest, err := root.Find([]string{"service", retired}); err == nil && len(rest) == 0 {
			t.Fatalf("retired command %s still resolves", retired)
		}
	}
	status, rest, err := root.Find([]string{"service", "status", "fixture"})
	if err != nil || len(rest) != 1 || status.Name() != "inspect" {
		t.Fatalf("status does not use observation reader: command=%v args=%v err=%v", status, rest, err)
	}
}

func TestServiceHumanRenderingSeparatesStates(t *testing.T) {
	var output bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&output)
	now := time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC)
	item := serviceregistry.ServiceInspection{
		ServiceListItem: serviceregistry.ServiceListItem{
			DisplayName: "Example", ProviderAddress: "main@example", Provisioning: "external",
			RegistryState: serviceregistry.ProviderStateActive, LastObservedAt: &now,
			ProcessState: serviceregistry.ProcessStateStopped, HealthStatus: "degraded", AvailabilityStatus: "unavailable",
		},
		RuntimeProfile: serviceregistry.RuntimeProfile{
			Manager: serviceregistry.ManagerSystemd, Unit: "example.service", Operations: []serviceregistry.Operation{serviceregistry.OperationStatus},
		},
	}
	renderServiceInspection(cmd, item, now)
	text := output.String()
	for _, want := range []string{
		"Registry state: active", "Observed process state: stopped", "Last observed process health: degraded",
		"Last observed process availability: unavailable", "Provisioning authority: external", "Historical operations: status",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("output missing %q: %s", want, text)
		}
	}
}
