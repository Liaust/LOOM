package searchstore

import (
	"context"
	"database/sql"
	"errors"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/requestctx"
)

// ErrCorePublicationUncertain means Search did not confirm the write outcome.
// The producer must reconcile the effect before deciding to retry.
var ErrCorePublicationUncertain = errors.New("Core passage publication outcome is uncertain")

// PublishCorePassages replicates one exact Core lexical document through the
// private Search writer. The request and replication policy come from the
// authenticated owner. Core releases its snapshot and rechecks policy before
// dispatch. Core may change before Search commits, so reads still require
// fresh Core admission, including ranked body verification.
func PublishCorePassages(ctx context.Context, db *sql.DB, core *knowledge.Service, request requestctx.Context, input knowledge.NotesSearchPublicationRequest, authorize knowledge.NotesSearchPublicationAuthorizer) (PublicationOutcome, error) {
	return publishCorePassages(ctx, core, request, input, authorize, func(ctx context.Context, key ObjectKey, generation int64, projection Projection) (PublicationOutcome, error) {
		return Publish(ctx, db, key, generation, projection)
	})
}

func publishCorePassages(ctx context.Context, core *knowledge.Service, request requestctx.Context, input knowledge.NotesSearchPublicationRequest, authorize knowledge.NotesSearchPublicationAuthorizer,
	write func(context.Context, ObjectKey, int64, Projection) (PublicationOutcome, error)) (PublicationOutcome, error) {
	body, err := core.ReadNotesSearchPublication(ctx, request, input, authorize)
	if err != nil {
		return "", err
	}
	key := ObjectKey{
		BoxID: input.Target.BoxID, ScopeID: input.Target.ScopeID, ProjectID: input.Target.ProjectID,
		RootID: input.Source.NotesSourceRootID, ObjectID: input.Source.KnowledgeObjectID,
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return corePublicationOutcome(write(ctx, key, input.Generation, corePassageProjection(input, body)))
}

func corePassageProjection(input knowledge.NotesSearchPublicationRequest, body knowledge.NotesSearchPublicationBody) Projection {
	projection := Projection{
		VersionID: input.Source.KnowledgeObjectVersionID, SourceRevision: input.Source.SourceRevision, SourceHash: input.Source.SourceHash,
		Title: body.Title, RelativePath: body.RelativePath, Chunks: make([]Chunk, len(body.Chunks)),
	}
	for i, chunk := range body.Chunks {
		projection.Chunks[i] = Chunk{ID: chunk.ID, Locator: chunk.Locator, Text: chunk.Text}
	}
	return projection
}

// CorePassageWithdrawal is an explicit assignment for one old key. The owner
// supplies a generation greater than the last change for that key. The writer
// preserves same-generation replays and rejects a conflicting change.
type CorePassageWithdrawal struct {
	Key        ObjectKey
	Generation int64
}

// CorePassageWithdrawalAuthorizer checks current ownership of the old key and
// withdrawal authority for this exact assignment.
type CorePassageWithdrawalAuthorizer func(context.Context, requestctx.Context, CorePassageWithdrawal) (bool, error)

// WithdrawCorePassages removes the old payload and retains its frontier.
// Withdrawal has its own authorization and works after Core loses the source.
func WithdrawCorePassages(ctx context.Context, db *sql.DB, request requestctx.Context, input CorePassageWithdrawal, authorize CorePassageWithdrawalAuthorizer) (PublicationOutcome, error) {
	return withdrawCorePassages(ctx, request, input, authorize, func(ctx context.Context, key ObjectKey, generation int64) (PublicationOutcome, error) {
		return Withdraw(ctx, db, key, generation)
	})
}

func withdrawCorePassages(ctx context.Context, request requestctx.Context, input CorePassageWithdrawal, authorize CorePassageWithdrawalAuthorizer,
	write func(context.Context, ObjectKey, int64) (PublicationOutcome, error)) (PublicationOutcome, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !input.Key.valid() || input.Generation <= 0 ||
		!typedID(ids.ActorPrefix, request.ActorID) || !typedID(ids.NodePrefix, request.OriginNodeID) || !typedID(ids.ScopePrefix, request.ScopeID) {
		return "", ErrInvalid
	}
	if authorize == nil {
		return "", knowledge.ErrNotesSearchPublicationDenied
	}
	allowed, err := authorize(ctx, request, input)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", knowledge.ErrNotesSearchPublicationUnavailable
	}
	if !allowed {
		return "", knowledge.ErrNotesSearchPublicationDenied
	}
	return corePublicationOutcome(write(ctx, input.Key, input.Generation))
}

func corePublicationOutcome(outcome PublicationOutcome, err error) (PublicationOutcome, error) {
	switch err {
	case nil:
		switch outcome {
		case PublicationApplied, PublicationReplay, PublicationStale:
			return outcome, nil
		}
	case ErrInvalid, ErrSchema, ErrTarget, ErrGenerationConflict:
		return "", err
	}
	// The writer's bounded operational and context errors can arise during
	// commit. Keep a single attempt and never report a successful retry here.
	return "", ErrCorePublicationUncertain
}
