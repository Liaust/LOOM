package jobs

import "testing"

func TestProgressSourceKindUsesSpecificRunKinds(t *testing.T) {
	if got := progressSourceKind(TypeScriptRun); got != "script_run" {
		t.Fatalf("script progress source = %q", got)
	}
	if got := progressSourceKind(TypeWorkflowRun); got != "workflow_run" {
		t.Fatalf("workflow progress source = %q", got)
	}
}
