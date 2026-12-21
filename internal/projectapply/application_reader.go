package projectapply

import (
	"context"
	"strings"

	pc "loom.local/loom/internal/projectcontracts"
	sr "loom.local/loom/internal/serviceregistry"
)

type ApplicationPrerequisiteReader interface {
	QueryPrerequisites(context.Context, sr.ApplicationPrerequisiteQuery) (sr.ApplicationPrerequisiteSnapshot, error)
}

func applicationFailure(err error) error {
	if err != nil && strings.HasPrefix(err.Error(), "application.") && causePattern.MatchString(err.Error()) {
		return fail(pc.DeclarationOwnerFailed, err.Error())
	}
	return fail(pc.DeclarationTargetUnavailable, "application_runtime_unavailable")
}
