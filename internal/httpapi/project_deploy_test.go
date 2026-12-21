package httpapi

import (
	"context"
	"strings"
	"testing"

	"loom.local/loom/internal/projectapply"
	pc "loom.local/loom/internal/projectcontracts"
)

type deploymentServiceStub struct {
	declarationServiceStub
}

func (s *deploymentServiceStub) Deploy(_ context.Context, p projectapply.Principal, r pc.ProjectDeploymentRequest) (pc.ProjectDeploymentResult, error) {
	s.calls++
	s.principal = p
	return pc.ProjectDeploymentResult{ProjectID: "project", NodeID: "main", Resource: r.Resource, State: "checked"}, nil
}

func TestLegacyProjectDeployEndpointRejectsDispatch(t *testing.T) {
	for _, test := range []struct{ path, payload string }{
		{"/v1/project-deploy", `{"project_ref":"fixture","resource":"app","check":true}`},
		{"/v1/project-deploy", `{"project_ref":"fixture","resource":"app","check":false}`},
	} {
		s := &deploymentServiceStub{}
		h, _ := declarationTestHandler(s)
		w := declarationHTTP(t, h, "POST", test.path, test.payload)
		if w.Code < 400 || !strings.Contains(w.Body.String(), "application_provisioning_retired") || s.calls != 0 {
			t.Fatalf("%s: %d %s, calls %d", test.path, w.Code, w.Body, s.calls)
		}
	}
}

func TestProjectDeployHTTPRejectsIdentityAndEffectInjection(t *testing.T) {
	for _, field := range []string{`"actor_id":"someone"`, `"effects":["reconcile"]`, `"command":"sh"`, `"credential_value":"not-accepted"`, `"check":false,"check":true`} {
		s := &deploymentServiceStub{}
		h, _ := declarationTestHandler(s)
		w := declarationHTTP(t, h, "POST", "/v1/project-deploy", `{"project_ref":"housing",`+field+`}`)
		if w.Code < 400 || s.calls != 0 {
			t.Fatalf("accepted %s: %d", field, w.Code)
		}
	}
}

func TestProjectApplicationTargetEffectIsRetired(t *testing.T) {
	request := pc.DeclarationPlanRequest{SchemaVersion: pc.DeclarationRequestSchemaV05, ProjectRef: "fixture", Effects: []pc.DeclarationEffect{pc.ApplicationDeployEffect("app")}}
	if err := validateDeclarationPlan(request); err == nil {
		t.Fatal("targeted deployment plan accepted")
	}
	request.Effects = append(request.Effects, pc.DeclarationReconcile)
	if err := validateDeclarationPlan(request); err == nil {
		t.Fatal("targeted deployment silently widened to full reconcile")
	}
}
