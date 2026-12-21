package searchstore

import (
	"context"
	"database/sql"
	"time"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/requestctx"
)

const MaxCorePassageChanges = 16

// CorePassageChange is one exact managed-file publication or one explicit
// withdrawal of an old key. The approved producer assigns and retains each
// generation before dispatch. Watch positions alone confer neither generation
// ownership nor permission to copy a source.
type CorePassageChange struct {
	Publish  *knowledge.NotesSearchPublicationRequest
	Withdraw *CorePassageWithdrawal
}

// PublishCorePassagePage applies one bounded page for an approved source.
// The return value contains only the confirmed prefix, in input order. On
// interruption, the source owner resumes with the same unconfirmed assignment
// and generation. Search's existing frontier handles replay and late work.
func PublishCorePassagePage(ctx context.Context, db *sql.DB, core *knowledge.Service, req requestctx.Context,
	target knowledge.NotesSearchAdmissionTarget, rootID string, changes []CorePassageChange,
	authorizePublish knowledge.NotesSearchPublicationAuthorizer, authorizeWithdrawal CorePassageWithdrawalAuthorizer,
) ([]PublicationOutcome, error) {
	return publishCorePassagePage(ctx, core, req, target, rootID, changes, authorizePublish, authorizeWithdrawal,
		func(ctx context.Context, key ObjectKey, gen int64, projection Projection) (PublicationOutcome, error) {
			return Publish(ctx, db, key, gen, projection)
		},
		func(ctx context.Context, key ObjectKey, gen int64) (PublicationOutcome, error) {
			return Withdraw(ctx, db, key, gen)
		})
}

func publishCorePassagePage(ctx context.Context, core *knowledge.Service, req requestctx.Context,
	target knowledge.NotesSearchAdmissionTarget, rootID string, changes []CorePassageChange,
	authorizePublish knowledge.NotesSearchPublicationAuthorizer, authorizeWithdrawal CorePassageWithdrawalAuthorizer,
	write func(context.Context, ObjectKey, int64, Projection) (PublicationOutcome, error),
	withdraw func(context.Context, ObjectKey, int64) (PublicationOutcome, error),
) ([]PublicationOutcome, error) {
	if !validPassageTarget(target) || req.ScopeID != target.ScopeID ||
		!typedID(ids.NotesSourceRootPrefix, rootID) || len(changes) > MaxCorePassageChanges {
		return nil, ErrInvalid
	}
	for _, change := range changes {
		switch {
		case change.Publish != nil && change.Withdraw == nil:
			p := change.Publish
			if p.Target != target || p.Source.NotesSourceRootID != rootID ||
				p.Generation <= 0 || !typedID(ids.ObjectPrefix, p.FileID) {
				return nil, ErrInvalid
			}
		case change.Withdraw != nil && change.Publish == nil:
			w := change.Withdraw
			key := w.Key
			if !key.valid() || w.Generation <= 0 || key.BoxID != target.BoxID ||
				key.ScopeID != target.ScopeID || key.ProjectID != target.ProjectID || key.RootID != rootID {
				return nil, ErrInvalid
			}
		default:
			return nil, ErrInvalid
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	confirmed := make([]PublicationOutcome, 0, len(changes))
	for _, change := range changes {
		var outcome PublicationOutcome
		var err error
		if change.Publish != nil {
			outcome, err = publishCorePassages(ctx, core, req, *change.Publish, authorizePublish, write)
		} else {
			outcome, err = withdrawCorePassages(ctx, req, *change.Withdraw, authorizeWithdrawal, withdraw)
		}
		if err != nil {
			return confirmed, err
		}
		confirmed = append(confirmed, outcome)
	}
	return confirmed, nil
}
