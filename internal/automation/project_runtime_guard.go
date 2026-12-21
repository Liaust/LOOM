package automation

import (
	"context"
	"database/sql"

	"loom.local/loom/internal/projects"
)

func ensureAutomationRuntimeActive(ctx context.Context, q projects.RuntimeStatusQuerier, automation Automation, resourceKind, resourceRef string) error {
	return projects.EnsureRuntimeActive(ctx, q, projects.RuntimeRef{
		ProjectID:    stringPointerValue(automation.ProjectID),
		ScopeID:      stringPointerValue(automation.ScopeID),
		ResourceKind: resourceKind,
		ResourceRef:  resourceRef,
	})
}

func stringPointerValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

var _ projects.RuntimeStatusQuerier = (*sql.DB)(nil)
var _ projects.RuntimeStatusQuerier = (*sql.Tx)(nil)
