package httpapi

import (
	"net/http"

	pc "loom.local/loom/internal/projectcontracts"
)

func (s Server) handleProjectDeploy(w http.ResponseWriter, r *http.Request) {
	if !s.declarationAdmission(w, r, http.MethodPost, false) {
		return
	}
	var input pc.ProjectDeploymentRequest
	err := decodeDeclaration(r, &input, "project_ref", "node_ref", "resource", "check")
	if err == nil {
		err = validateDeclarationPlan(pc.DeclarationPlanRequest{SchemaVersion: pc.DeclarationRequestSchemaV05, ProjectRef: input.ProjectRef, NodeRef: input.NodeRef})
	}
	if input.Resource != "" {
		if _, valid := pc.ApplicationDeployResource([]pc.DeclarationEffect{pc.ApplicationDeployEffect(input.Resource)}); !valid {
			err = declarationFailure(pc.DeclarationInvalid, "application_resource_invalid")
		}
	}
	if err != nil {
		s.writeDeclarationError(w, r, err, nil, false)
		return
	}
	_, err = s.declarationPrincipal(r)
	if err != nil {
		s.writeDeclarationError(w, r, err, nil, false)
		return
	}
	s.writeDeclarationError(w, r, declarationFailure(pc.DeclarationUnsupported, "application_provisioning_retired"), nil, false)
}
