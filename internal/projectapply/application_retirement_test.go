package projectapply

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	pc "loom.local/loom/internal/projectcontracts"
)

func TestRetiredApplicationEffectFailsBeforeResolution(t *testing.T) {
	p := testPrincipal()
	x := testResolution(p, 0)
	x.Plan.Basis.Bindings["app"] = pc.DeclarationBinding{Kind: pc.DeclarationApplication}
	s := NewService(nil, &staticResolver{x: x}, allowAuth{}, nil)
	req := testRequest(x)
	req.Effects = []pc.DeclarationEffect{pc.ApplicationDeployEffect("app")}
	_, err := s.Plan(t.Context(), p, req)
	requireRetiredApplication(t, err)

	req.Effects = []pc.DeclarationEffect{pc.DeclarationReconcile}
	plan, err := s.Plan(t.Context(), p, req)
	if err != nil || len(plan.Basis.Actions) != 0 || plan.Basis.Bindings["app"].Kind != pc.DeclarationApplication {
		t.Fatalf("ordinary plan lost the declaration binding: %+v %v", plan, err)
	}
}

func TestMixedLegacyOperationCannotResumeAnyAction(t *testing.T) {
	p := testPrincipal()
	x := testResolution(p, 1)
	const actionID = "apply_application:app"
	x.Plan.Basis.Actions = append(x.Plan.Basis.Actions, pc.DeclarationAction{ID: actionID, Kind: pc.DeclarationApplyApplication, Owner: pc.DeclarationOwnerApplication})
	o := &operation{Resolution: x, State: pc.DeclarationOperationPartial, Actions: map[string]*actionRecord{
		actionID: {Receipt: &Receipt{EffectRef: "application-receipt:fixture"}},
	}}
	// No fence, database or dispatch owner is available. The operation has to
	// stop before touching any of them, including the first registration action.
	_, err := (&Service{}).run(t.Context(), nil, p, o)
	requireRetiredApplication(t, err)
	if got := result(o); got.State != pc.DeclarationOperationPartial || len(got.Actions) != 1 || got.Actions[0].EffectRef != "application-receipt:fixture" {
		t.Fatalf("historical receipt changed: %+v", got)
	}
}

func TestRetainedApplicationDeclarationRegistrationPostgres(t *testing.T) {
	service, _, principal, root, _ := realOwnerFixture(t, 1)
	path := filepath.Join(root, pc.CanonicalRootContractPath)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var declaration pc.ProjectDeclaration
	if err := json.Unmarshal(raw, &declaration); err != nil {
		t.Fatal(err)
	}
	declaration.Resources["app"] = pc.ResourceDeclaration{
		Kind: pc.DeclarationApplication, Application: &pc.ApplicationDeclaration{Repository: "repo0", Manifest: "application.json"},
	}
	raw, err = json.Marshal(declaration)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "application.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	plan, err := service.Plan(t.Context(), principal, pc.DeclarationPlanRequest{SchemaVersion: pc.DeclarationRequestSchemaV05, ProjectRef: root})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Basis.Actions) != 1 || plan.Basis.Actions[0].Kind != pc.DeclarationRegisterProject || plan.Basis.Bindings["app"].Kind != pc.DeclarationApplication {
		t.Fatalf("retained application suppressed ordinary registration or produced an effect: %+v", plan.Basis)
	}
	result, err := service.Apply(t.Context(), principal, realApplyRequest(plan, root))
	requireSucceeded(t, result, err)
}

func requireRetiredApplication(t *testing.T, err error) {
	t.Helper()
	var failure *Failure
	if !errors.As(err, &failure) || failure.Code != pc.DeclarationUnsupported || failure.Cause != "application_provisioning_retired" {
		t.Fatalf("expected retired application rejection, got %v", err)
	}
}
