package routing

import (
	"testing"

	"loom.local/loom/internal/capabilities"
)

func TestRetiredExecutionMatchesAddressAndRuntimeKind(t *testing.T) {
	tests := []struct {
		address string
		kind    string
		code    string
	}{
		{"main@script-runner.script.run", "", "script_execution.retired"},
		{"main@script-runner.script.run", capabilities.RuntimeKindCommand, "script_execution.retired"},
		{"main@example.needs_script", capabilities.RuntimeKindScript, "script_execution.retired"},
		{"main@example.workflow", capabilities.RuntimeKindWorkflow, "workflow_execution.retired"},
		{"main@example.command", capabilities.RuntimeKindCommand, "generic_execution.retired"},
		{"main@example.read", capabilities.RuntimeKindHTTP, "generic_execution.retired"},
		{"main@example.service.status", capabilities.RuntimeKindServiceManager, "service_operation.retired"},
	}
	for _, tt := range tests {
		failure := retiredExecution(tt.address, tt.kind)
		if (failure == nil) != (tt.code == "") || failure != nil && failure.Code != tt.code {
			t.Errorf("%s (%s) returned %v", tt.address, tt.kind, failure)
		}
	}
}
