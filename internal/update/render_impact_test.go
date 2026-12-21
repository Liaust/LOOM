package update

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestRenderPlanImpactSignals(t *testing.T) {
	tests := []struct {
		name string
		plan UpdatePlan
		want string
	}{
		{
			name: "rebuild and daemon restart",
			plan: UpdatePlan{
				Nix: NixPlan{RebuildExpected: true},
				ServiceImpact: ServiceImpact{
					LoomdRestartExpected:      true,
					SchedulerPauseRecommended: true,
				},
			},
			want: `  Nix rebuild: expected
  loomd restart: expected
  PostgreSQL stays up: not indicated
  scheduler pause: recommended
  direct event endpoint pause: not indicated
  optional worker pause: not indicated`,
		},
		{
			name: "postgres continuity and direct events",
			plan: UpdatePlan{
				Nix: NixPlan{RebuildExpected: true},
				ServiceImpact: ServiceImpact{
					PostgresRemainUpExpected:    true,
					DirectEventPauseRecommended: true,
				},
			},
			want: `  Nix rebuild: expected
  loomd restart: not indicated
  PostgreSQL stays up: expected
  scheduler pause: not indicated
  direct event endpoint pause: recommended
  optional worker pause: not indicated`,
		},
		{
			name: "pause recommendations",
			plan: UpdatePlan{
				ServiceImpact: ServiceImpact{
					SchedulerPauseRecommended:      true,
					DirectEventPauseRecommended:    true,
					OptionalWorkerPauseRecommended: true,
				},
			},
			want: `  Nix rebuild: not indicated
  loomd restart: not indicated
  PostgreSQL stays up: not indicated
  scheduler pause: recommended
  direct event endpoint pause: recommended
  optional worker pause: recommended
  The built-in maintenance coordinator reports optional worker pauses as unsupported.`,
		},
		{
			name: "no signals",
			want: `  Nix rebuild: not indicated
  loomd restart: not indicated
  PostgreSQL stays up: not indicated
  scheduler pause: not indicated
  direct event endpoint pause: not indicated
  optional worker pause: not indicated`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var output bytes.Buffer
			RenderPlan(&output, tt.plan)

			_, afterHeading, hasHeading := strings.Cut(output.String(), "\nPredicted impact\n")
			got, _, hasBackup := strings.Cut(afterHeading, "\n\nBackup\n")
			if !hasHeading || !hasBackup || got != tt.want {
				t.Fatalf("predicted impact =\n%s\nwant:\n%s\nfull plan:\n%s", got, tt.want, output.String())
			}
		})
	}
}

func TestRenderPlanImpactPreservesPlan(t *testing.T) {
	tests := []UpdatePlan{
		{
			Status: PlanStatusBlocked,
			Rollback: RollbackPlan{
				Class:           RollbackClassRestoreRequired,
				RestoreRequired: true,
			},
			Diagnostics: []UpdateDiagnostic{{
				Severity: DiagnosticBlocking,
				Code:     "update.fixture_blocked",
				Message:  "Backup verification is required.",
			}},
		},
		{
			Status: PlanStatusReady,
			Rollback: RollbackPlan{
				Class:               RollbackClassServiceOnly,
				ServiceOnlyPossible: true,
			},
		},
	}

	for _, plan := range tests {
		t.Run(plan.Status, func(t *testing.T) {
			plan.Spec.DBURL = "synthetic-database-value"
			plan.Nix = NixPlan{RebuildExpected: true, CurrentGeneration: "synthetic-generation-value"}
			plan.ServiceImpact = ServiceImpact{SchedulerPauseRecommended: true}
			plan.Steps = []UpdateStep{
				{ID: "verify_backup", Status: StepStatusPending, Title: "Verify backup"},
				{ID: "switch_release", Status: StepStatusPending, Title: "Switch release", Description: "synthetic-command-body"},
			}
			plan.PlanHash = HashPlan(plan)

			before, err := json.Marshal(plan)
			if err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			RenderPlan(&output, plan)
			after, err := json.Marshal(plan)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatal("rendering changed plan JSON")
			}
			if got := HashPlan(plan); got != plan.PlanHash {
				t.Fatalf("rendering changed plan hash: got %s, want %s", got, plan.PlanHash)
			}

			rendered := output.String()
			wantInOrder := []string{
				"LOOM update plan: " + plan.Status + "\n",
				"\nRollback\n  class: " + plan.Rollback.Class + "\n",
				fmt.Sprintf("  restore required: %t\n", plan.Rollback.RestoreRequired),
			}
			if plan.Status == PlanStatusBlocked {
				wantInOrder = append(wantInOrder, "\nDiagnostics\n  blocking update.fixture_blocked: Backup verification is required.\n")
			}
			wantInOrder = append(wantInOrder, "\nSteps\n", "verify_backup", "switch_release", "\nPlan hash: "+plan.PlanHash+"\n")
			remaining := rendered
			for _, want := range wantInOrder {
				_, afterMatch, found := strings.Cut(remaining, want)
				if !found {
					t.Fatalf("missing or out-of-order %q in plan:\n%s", want, rendered)
				}
				remaining = afterMatch
			}
			for _, value := range []string{plan.Spec.DBURL, plan.Nix.CurrentGeneration, plan.Steps[1].Description} {
				if strings.Contains(rendered, value) {
					t.Fatalf("plan output exposed %q", value)
				}
			}
		})
	}
}
