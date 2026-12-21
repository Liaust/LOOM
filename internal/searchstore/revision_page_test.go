package searchstore

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/testpg"
)

func TestCorePassagePageResumesAndReusesExactRevision(t *testing.T) {
	coreDB, request := testpg.New(t)
	core := knowledge.NewService(coreDB)
	search := fixturePassageStore(t)
	key, fixture := fixtureRankableCoreSource(t, coreDB, request)
	target := fixtureAdmissionTarget(key)
	request.ScopeID = target.ScopeID
	var fileID string
	if err := coreDB.QueryRowContext(t.Context(), `
		SELECT canonical_file_id FROM knowledge.knowledge_objects WHERE knowledge_object_id=$1
	`, key.ObjectID).Scan(&fileID); err != nil {
		t.Fatal(err)
	}
	input := knowledge.NotesSearchPublicationRequest{Target: target, Source: fixture.Candidate(key), FileID: fileID, Generation: 1}
	allow := func(_ context.Context, req requestctx.Context, in knowledge.NotesSearchPublicationRequest) (bool, error) {
		return req == request && in.Target == target, nil
	}
	allowWithdrawal := func(_ context.Context, req requestctx.Context, in CorePassageWithdrawal) (bool, error) {
		return req == request && in.Key == key, nil
	}
	loseWithdrawalReply := true
	apply := func(changes ...CorePassageChange) ([]PublicationOutcome, error) {
		return publishCorePassagePage(t.Context(), core, request, target, key.RootID, changes, allow, allowWithdrawal,
			func(ctx context.Context, key ObjectKey, gen int64, p Projection) (PublicationOutcome, error) {
				if coreDB.Stats().InUse != 0 {
					t.Fatal("Search write reused a busy Core transaction")
				}
				return writeCorePublicationFixture(ctx, search, key, gen, p)
			}, func(ctx context.Context, key ObjectKey, gen int64) (PublicationOutcome, error) {
				outcome, err := fixtureWritePassages(ctx, search, publication{key: key, generation: gen})
				if err == nil && loseWithdrawalReply {
					loseWithdrawalReply = false
					return "", ErrUnavailable
				}
				return outcome, err
			})
	}
	wrong := input
	wrong.FileID = ids.NewObjectID()
	if confirmed, err := apply(CorePassageChange{Publish: &wrong}); len(confirmed) != 0 || !errors.Is(err, knowledge.ErrNotesSearchPublicationIneligible) {
		t.Fatalf("mismatched source file confirmed %v (%v)", confirmed, err)
	}
	wrongRoot := input
	wrongRoot.Source.NotesSourceRootID = ids.NewNotesSourceRootID()
	if confirmed, err := apply(CorePassageChange{Publish: &input}, CorePassageChange{Publish: &wrongRoot}); len(confirmed) != 0 || !errors.Is(err, ErrInvalid) {
		t.Fatalf("cross-root page confirmed %v (%v)", confirmed, err)
	}
	assertPassageRead(t, search, key, nil)
	confirmed, err := apply(CorePassageChange{Publish: &input})
	if err != nil || !slices.Equal(confirmed, []PublicationOutcome{PublicationApplied}) {
		t.Fatalf("initial page confirmed %v (%v)", confirmed, err)
	}
	before := indexedTupleVersions(t, search, key)
	p, err := fixtureReadPassages(t.Context(), search, key)
	if err != nil || p == nil {
		t.Fatalf("read applied projection: %v", err)
	}
	p.RelativePath, p.Title = "renamed.md", "Renamed"
	start := time.Now()
	assertPassageWrite(t, search, mustPrepare(t, key, 2, *p), PublicationApplied)
	t.Logf("changed placement for %d existing passages in %v", len(before), time.Since(start))
	assertPassageRead(t, search, key, p)
	if !slices.Equal(before, indexedTupleVersions(t, search, key)) {
		t.Fatal("rename rewrote identical indexed passages")
	}

	// A confirmed older generation cannot undo a rename, and losing the
	// reply for the next change leaves exactly the unconfirmed suffix.
	removal := CorePassageChange{Withdraw: &CorePassageWithdrawal{Key: key, Generation: 3}}
	confirmed, err = apply(CorePassageChange{Publish: &input}, removal)
	if !slices.Equal(confirmed, []PublicationOutcome{PublicationStale}) || !errors.Is(err, ErrCorePublicationUncertain) {
		t.Fatalf("interrupted page confirmed %v (%v)", confirmed, err)
	}
	confirmed, err = apply(removal, CorePassageChange{Publish: &input})
	if err != nil || !slices.Equal(confirmed, []PublicationOutcome{PublicationReplay, PublicationStale}) {
		t.Fatalf("resumed page confirmed %v (%v)", confirmed, err)
	}
	assertPassageRead(t, search, key, nil)
}

func TestSearchDeliveryRankedQueriesPreserveCoreLocator(t *testing.T) {
	search := fixtureRankingStore(t)
	coreDB, request := testpg.New(t)
	core := knowledge.NewService(coreDB)
	key, fixture := fixtureRankableCoreSource(t, coreDB, request)
	// Native PDF extraction has its own fixture. This corpus checks that
	// ranking returns the authoritative page locator rather than replica text.
	if _, err := coreDB.ExecContext(t.Context(), `
		UPDATE knowledge.knowledge_chunks SET structural_path='Page 3' WHERE knowledge_object_id=$1
	`, key.ObjectID); err != nil {
		t.Fatal(err)
	}
	assertPassageWrite(t, search, mustPrepare(t, key, 1, fixture), PublicationApplied)
	query := RankedPassageQuery{Target: fixtureAdmissionTarget(key), RootIDs: []string{key.RootID}, Limit: 5}
	allow := func(context.Context, requestctx.Context, knowledge.NotesSearchAdmissionTarget, []string) (map[string]bool, error) {
		return map[string]bool{key.RootID: true}, nil
	}
	for _, trial := range []struct {
		query string
		hits  int
	}{
		{"orchid", len(fixture.Chunks)},
		{"botanical coffeehouse", 0},
		{"volcanogenic", 0},
	} {
		query.Text = trial.query
		start := time.Now()
		result, err := searchRankedPassages(t.Context(), core, request, query, allow, fixtureRanker(search, ""))
		t.Logf("%q: %d checked citations in %v", trial.query, len(result.Hits), time.Since(start))
		if err != nil || result.State != knowledge.NotesSearchAdmissionChecked || len(result.Hits) != trial.hits {
			t.Fatalf("unexpected bounded ranked result for %q: %q, %d hits (%v)", trial.query, result.State, len(result.Hits), err)
		}
		for _, hit := range result.Hits {
			if hit.Citation == nil || !strings.HasSuffix(hit.Citation.Label, " > Page 3") ||
				hit.Reference.KnowledgeObjectVersionID != fixture.VersionID {
				t.Fatal("ranked result lost the Core page locator or revision")
			}
		}
	}
}

func indexedTupleVersions(t *testing.T, db *sql.DB, key ObjectKey) []string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), `SELECT xmin::text FROM search_projection.passage
		WHERE (box_id, scope_id, project_id, root_id, object_id) = ($1,$2,$3,$4,$5) ORDER BY chunk_position`, key.args()...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var versions []string
	for rows.Next() {
		var version string
		if err := rows.Scan(&version); err != nil {
			t.Fatal(err)
		}
		versions = append(versions, version)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return versions
}
