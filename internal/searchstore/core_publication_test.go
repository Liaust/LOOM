package searchstore

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/testpg"
)

func TestCorePublicationWritesRanksAndWithdrawsExactKey(t *testing.T) {
	coreDB, request := testpg.New(t)
	coreDB.SetMaxOpenConns(1)
	core := knowledge.NewService(coreDB)
	search := fixtureRankingStore(t)
	key, fixture := fixtureRankableCoreSource(t, coreDB, request)
	input := knowledge.NotesSearchPublicationRequest{
		Target: fixtureAdmissionTarget(key), Source: fixture.Candidate(key), Generation: 1,
	}
	want := fixture
	want.Title, want.RelativePath = "Current Core title", "current.md"
	for i := range want.Chunks {
		want.Chunks[i].Locator = "Core heading"
	}
	otherKey := key
	otherKey.ScopeID = fixtureKey().ScopeID
	assertPassageWrite(t, search, mustPrepare(t, otherKey, 1, want), PublicationApplied)

	allow := func(_ context.Context, req requestctx.Context, assignment knowledge.NotesSearchPublicationRequest) (bool, error) {
		if req != request || assignment != input {
			t.Fatal("publication authority received a different assignment")
		}
		return true, nil
	}
	write := func(ctx context.Context, got ObjectKey, gen int64, projection Projection) (PublicationOutcome, error) {
		if got != key || gen != input.Generation || coreDB.Stats().InUse != 0 {
			t.Fatal("writer received the wrong key or ran with a Core connection held")
		}
		return writeCorePublicationFixture(ctx, search, got, gen, projection)
	}
	publish := func(want PublicationOutcome, wantErr error) {
		t.Helper()
		outcome, err := publishCorePassages(t.Context(), core, request, input, allow, write)
		assertCorePublicationOutcome(t, outcome, err, want, wantErr)
	}
	publish(PublicationApplied, nil)
	assertPassageRead(t, search, key, &want)
	publish(PublicationReplay, nil)

	query := RankedPassageQuery{Target: input.Target, RootIDs: []string{key.RootID}, Text: "orchid", Limit: 2}
	allowRead := func(_ context.Context, req requestctx.Context, target knowledge.NotesSearchAdmissionTarget, _ []string) (map[string]bool, error) {
		if req != request || target != query.Target {
			t.Fatal("rank admission received a different request")
		}
		return map[string]bool{key.RootID: true}, nil
	}
	rank := func(wantHits int) {
		t.Helper()
		page, err := searchRankedPassages(t.Context(), core, request, query, allowRead, fixtureRanker(search, ""))
		if err != nil || page.State != knowledge.NotesSearchAdmissionChecked || len(page.Hits) != wantHits {
			t.Fatalf("rank returned %q with %d citations: %v", page.State, len(page.Hits), err)
		}
		for _, hit := range page.Hits {
			if hit.Title != want.Title || hit.RelativePath != want.RelativePath || hit.Citation == nil ||
				hit.Citation.Label != "current.md > Core heading" || hit.Reference.KnowledgeObjectVersionID != want.VersionID {
				t.Fatal("rank did not return the exact admitted Core citation")
			}
		}
	}
	rank(2)

	setScope := func(status string) {
		t.Helper()
		if _, err := coreDB.ExecContext(t.Context(), "UPDATE scopes.scopes SET status=$2 WHERE scope_id=$1", key.ScopeID, status); err != nil {
			t.Fatal(err)
		}
	}
	setScope("archived")
	input.Generation = 2
	publish("", knowledge.ErrNotesSearchPublicationIneligible)
	rank(0)
	assertPassageRead(t, search, key, &want)
	withdrawal := CorePassageWithdrawal{Key: key, Generation: 2}
	withdraw := func(want PublicationOutcome, wantErr error, allow CorePassageWithdrawalAuthorizer) {
		t.Helper()
		outcome, err := withdrawCorePassages(t.Context(), request, withdrawal, allow, func(ctx context.Context, got ObjectKey, gen int64) (PublicationOutcome, error) {
			return fixtureWritePassages(ctx, search, publication{key: got, generation: gen})
		})
		assertCorePublicationOutcome(t, outcome, err, want, wantErr)
	}
	withdraw("", knowledge.ErrNotesSearchPublicationDenied, nil)
	withdraw("", knowledge.ErrNotesSearchPublicationDenied, func(context.Context, requestctx.Context, CorePassageWithdrawal) (bool, error) {
		return false, nil
	})
	assertPassageRead(t, search, key, &want)
	allowWithdrawal := func(_ context.Context, req requestctx.Context, assignment CorePassageWithdrawal) (bool, error) {
		if req != request || assignment != withdrawal {
			t.Fatal("withdrawal authority received a different assignment")
		}
		return true, nil
	}
	withdrawal.Generation = 1
	withdraw("", ErrGenerationConflict, allowWithdrawal)
	withdrawal.Generation = 2
	withdraw(PublicationApplied, nil, allowWithdrawal)
	withdraw(PublicationReplay, nil, allowWithdrawal)
	setScope("active")
	input.Generation = 1
	publish(PublicationStale, nil)
	input.Generation = 2
	publish("", ErrGenerationConflict)
	rank(0)
	assertPassageRead(t, search, key, nil)
	assertPassageRead(t, search, otherKey, &want)
}

func TestCorePublicationFailsClosedAndReportsUnconfirmedWrite(t *testing.T) {
	coreDB, request := testpg.New(t)
	core := knowledge.NewService(coreDB)
	search := fixturePassageStore(t)
	key, fixture := fixtureRankableCoreSource(t, coreDB, request)
	input := knowledge.NotesSearchPublicationRequest{
		Target: fixtureAdmissionTarget(key), Source: fixture.Candidate(key), Generation: 1,
	}
	allow := func(context.Context, requestctx.Context, knowledge.NotesSearchPublicationRequest) (bool, error) {
		return true, nil
	}
	outcome, err := PublishCorePassages(t.Context(), search, core, request, input, allow)
	assertCorePublicationOutcome(t, outcome, err, "", ErrTarget)
	outcome, err = WithdrawCorePassages(t.Context(), search, request, CorePassageWithdrawal{Key: key, Generation: 1},
		func(context.Context, requestctx.Context, CorePassageWithdrawal) (bool, error) { return true, nil })
	assertCorePublicationOutcome(t, outcome, err, "", ErrTarget)
	assertPassageRead(t, search, key, nil)

	calls := 0
	revoke := func(context.Context, requestctx.Context, knowledge.NotesSearchPublicationRequest) (bool, error) {
		calls++
		return calls == 1, nil
	}
	outcome, err = publishCorePassages(t.Context(), core, request, input, revoke,
		func(context.Context, ObjectKey, int64, Projection) (PublicationOutcome, error) {
			t.Fatal("Search writer dispatched after revocation")
			return "", nil
		})
	assertCorePublicationOutcome(t, outcome, err, "", knowledge.ErrNotesSearchPublicationDenied)

	attempts := 0
	lostAcknowledgment := func(ctx context.Context, key ObjectKey, gen int64, p Projection) (PublicationOutcome, error) {
		attempts++
		outcome, err := writeCorePublicationFixture(ctx, search, key, gen, p)
		assertCorePublicationOutcome(t, outcome, err, PublicationApplied, nil)
		return "", ErrUnavailable
	}
	outcome, err = publishCorePassages(t.Context(), core, request, input, allow, lostAcknowledgment)
	assertCorePublicationOutcome(t, outcome, err, "", ErrCorePublicationUncertain)
	if attempts != 1 {
		t.Fatalf("an unconfirmed write was dispatched %d times", attempts)
	}
	actual, err := fixtureReadPassages(t.Context(), search, key)
	if err != nil || actual == nil || actual.VersionID != input.Source.KnowledgeObjectVersionID {
		t.Fatal("expected the unconfirmed write to have committed in the fixture")
	}
}

func writeCorePublicationFixture(ctx context.Context, db *sql.DB, key ObjectKey, generation int64, projection Projection) (PublicationOutcome, error) {
	change, err := preparePublication(key, generation, projection)
	if err != nil {
		return "", err
	}
	return fixtureWritePassages(ctx, db, change)
}

func assertCorePublicationOutcome(t *testing.T, got PublicationOutcome, err error, want PublicationOutcome, wantErr error) {
	t.Helper()
	if got != want || !errors.Is(err, wantErr) {
		t.Fatalf("publication returned %q and %v, want %q and %v", got, err, want, wantErr)
	}
}
