package searchstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/requestctx"
)

func fixtureRankingStore(t *testing.T) *sql.DB {
	t.Helper()
	db := fixtureRankingV2(t)
	if err := fixtureUpgradeRanking(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	return db
}

func fixtureRanker(db *sql.DB, settings string) passageRanker {
	return func(ctx context.Context, query RankedPassageQuery) ([]knowledge.RankedNotesSearchCandidate, error) {
		tx, err := begin(ctx, db, true)
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		if settings != "" {
			if _, err := tx.ExecContext(ctx, settings); err != nil {
				return nil, err
			}
		}
		var owner string
		if err := tx.QueryRowContext(ctx, "SELECT session_user").Scan(&owner); err != nil {
			return nil, err
		}
		refs, err := readRankedPassagePage(ctx, tx, owner, query)
		if err != nil {
			return nil, err
		}
		if settings == "SET LOCAL plan_cache_mode = force_generic_plan" {
			var generic bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
SELECT FROM pg_prepared_statements WHERE statement = $1 AND generic_plans > 0
)`, rankPassageSQL).Scan(&generic); err != nil {
				return nil, err
			}
			if !generic {
				return nil, errors.New("ranking did not execute a generic prepared plan")
			}
		}
		return refs, nil
	}
}

func fixtureRankedCandidate(key ObjectKey, p Projection, chunk Chunk) knowledge.RankedNotesSearchCandidate {
	return knowledge.RankedNotesSearchCandidate{
		NotesSearchCandidate: fixtureCandidate(key, p, chunk.ID),
		PassageSHA256:        fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(chunk.Text))),
	}
}

func TestSearchStoreRankingUsesBoundedTopK(t *testing.T) {
	db := fixtureRankingStore(t)
	first := fixtureKey()
	second := first
	second.ObjectID = ids.NewKnowledgeObjectID()
	otherBox, otherScope, otherProject, deniedRoot := first, first, first, first
	otherBox.BoxID, otherScope.ScopeID = ids.NewBoxID(), ids.NewScopeID()
	otherProject.ProjectID, deniedRoot.RootID = ids.NewProjectID(), ids.NewNotesSourceRootID()
	for _, key := range []ObjectKey{otherBox, otherScope, otherProject, deniedRoot} {
		p := fixtureProjection()
		p.Chunks[0].Text = "orchid orchid orchid orchid orchid atlas"
		assertPassageWrite(t, db, mustPrepare(t, key, 1, p), PublicationApplied)
	}

	p, p2 := fixtureProjection(), fixtureProjection()
	p.Title = "titletoken"
	p.Chunks[0].Text, p2.Chunks[0].Text = "orchid atlas other words", "orchid atlas other words"
	assertPassageWrite(t, db, mustPrepare(t, first, 1, p), PublicationApplied)
	assertPassageWrite(t, db, mustPrepare(t, second, 1, p2), PublicationApplied)
	want := []knowledge.RankedNotesSearchCandidate{
		fixtureRankedCandidate(first, p, p.Chunks[0]),
		fixtureRankedCandidate(second, p2, p2.Chunks[0]),
	}
	if fixturePassageRows(t, db, first)[0][0] > fixturePassageRows(t, db, second)[0][0] {
		want[0], want[1] = want[1], want[0]
	}
	query := RankedPassageQuery{
		Target: fixtureAdmissionTarget(first), RootIDs: []string{first.RootID}, Text: `orchid:"atlas" OR '`, Limit: 2,
	}
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		t.Run(mode, func(t *testing.T) {
			rank := fixtureRanker(db, "SET LOCAL plan_cache_mode = "+mode)
			two, err := rank(t.Context(), query)
			if err != nil || !slices.Equal(two, want) {
				t.Fatalf("tied indexed ranking = %d refs, error %v", len(two), err)
			}
			limited := query
			limited.Limit = 1
			one, err := rank(t.Context(), limited)
			if err != nil || !slices.Equal(one, want[:1]) {
				t.Fatalf("prefiltered rank = %d refs, error %v", len(one), err)
			}
			limited.Target = fixtureAdmissionTarget(otherProject)
			project, err := rank(t.Context(), limited)
			if err != nil || len(project) != 1 || project[0].KnowledgeObjectID != otherProject.ObjectID {
				t.Fatalf("exact project rank = %d refs, error %v", len(project), err)
			}
			limited.Target, limited.Text = query.Target, "titletoken"
			byTitle, err := rank(t.Context(), limited)
			if err != nil || len(byTitle) != 0 {
				t.Fatalf("non-body text matched: %d refs, error %v", len(byTitle), err)
			}
		})
	}

	rank := fixtureRanker(db, "")
	if _, err := fixtureRanker(db, "SET LOCAL paradedb.enable_custom_scan = off")(t.Context(), query); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("fallback was not refused: %v", err)
	}

	updated := p
	updated.VersionID = ids.NewKnowledgeObjectVersionID()
	updated.SourceRevision = "synthetic:replacement"
	assertPassageWrite(t, db, mustPrepare(t, first, 2, updated), PublicationApplied)
	assertPassageWrite(t, db, mustPrepare(t, first, 1, p), PublicationStale)
	expectRanked := []knowledge.RankedNotesSearchCandidate{
		fixtureRankedCandidate(first, updated, updated.Chunks[0]),
		fixtureRankedCandidate(second, p2, p2.Chunks[0]),
	}
	if fixturePassageRows(t, db, first)[0][0] > fixturePassageRows(t, db, second)[0][0] {
		expectRanked[0], expectRanked[1] = expectRanked[1], expectRanked[0]
	}
	if got, err := rank(t.Context(), query); err != nil || !slices.Equal(got, expectRanked) {
		t.Fatalf("replacement ranked %d refs, error %v", len(got), err)
	}
	assertPassageWrite(t, db, publication{key: first, generation: 3}, PublicationApplied)
	if got, err := rank(t.Context(), query); err != nil || !slices.Equal(got, []knowledge.RankedNotesSearchCandidate{fixtureRankedCandidate(second, p2, p2.Chunks[0])}) {
		t.Fatalf("withdrawal ranked %d refs, error %v", len(got), err)
	}
	execFixture(t, db, "DROP INDEX search_projection.passage_search_idx")
	if _, err := rank(t.Context(), query); !errors.Is(err, ErrSchema) {
		t.Fatalf("ranking with a missing index: %v", err)
	}
}

func TestSearchStoreRankingRecheckRejectsSameIDReplacement(t *testing.T) {
	db := fixtureRankingStore(t)
	key, projection := fixtureKey(), fixtureProjection()
	projection.Chunks[0].Text = "Orchid café\nwith two  spaces"
	assertPassageWrite(t, db, mustPrepare(t, key, 1, projection), PublicationApplied)
	target := fixtureAdmissionTarget(key)
	tx, err := begin(t.Context(), db, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	refs, err := queryRankedPassages(t.Context(), tx, 1,
		[]any{key.BoxID, key.ScopeID, key.ProjectID, []string{key.RootID}, "orchid", 1})
	if err != nil || !slices.Equal(refs, []knowledge.RankedNotesSearchCandidate{fixtureRankedCandidate(key, projection, projection.Chunks[0])}) {
		t.Fatalf("initial rank returned %d refs: %v", len(refs), err)
	}
	if got, err := readRankedPassageCandidates(t.Context(), tx, target, refs); err != nil || !slices.Equal(got, refs) {
		t.Fatalf("unchanged passage rechecked as %d refs: %v", len(got), err)
	}
	missing := refs[0]
	missing.PassageSHA256 = ""
	if got, err := readRankedPassageCandidates(t.Context(), tx, target, []knowledge.RankedNotesSearchCandidate{missing}); err != nil || len(got) != 0 {
		t.Fatalf("missing body witness rechecked as %d refs: %v", len(got), err)
	}
	projection.Chunks[0].Text = "Unrelated replacement"
	assertPassageWrite(t, db, mustPrepare(t, key, 2, projection), PublicationApplied)
	if got, err := readRankedPassageCandidates(t.Context(), tx, target, refs); err != nil || len(got) != 0 {
		t.Fatalf("same-ID replacement rechecked as %d refs: %v", len(got), err)
	}
	plain := []knowledge.NotesSearchCandidate{refs[0].NotesSearchCandidate}
	if got, err := readPassageCandidates(t.Context(), tx, target, plain); err != nil || !slices.Equal(got, plain) {
		t.Fatalf("identity-only recheck returned %d refs: %v", len(got), err)
	}
}

func TestSearchStoreRankingValidatesBeforeAccess(t *testing.T) {
	key := fixtureKey()
	req := requestctx.Context{ActorID: ids.NewActorID(), OriginNodeID: ids.NewNodeID(), ScopeID: ids.NewScopeID()}
	query := RankedPassageQuery{Target: fixtureAdmissionTarget(key), RootIDs: []string{key.RootID}, Text: "orchid", Limit: 1}
	core := knowledge.NewService(nil)
	failAuth := func(context.Context, requestctx.Context, knowledge.NotesSearchAdmissionTarget, []string) (map[string]bool, error) {
		t.Fatal("invalid or cancelled request reached authority")
		return nil, nil
	}
	for _, update := range []func(*RankedPassageQuery){
		func(q *RankedPassageQuery) { q.Target.ScopeID = "untyped" },
		func(q *RankedPassageQuery) { q.Target.BoxID = key.ScopeID },
		func(q *RankedPassageQuery) { q.Target.ProjectID = key.RootID },
		func(q *RankedPassageQuery) { q.RootIDs = []string{key.ScopeID} },
		func(q *RankedPassageQuery) { q.RootIDs = make([]string, maxRankingRoots+1) },
		func(q *RankedPassageQuery) { q.Limit = 51 },
		func(q *RankedPassageQuery) { q.Limit = 0 },
		func(q *RankedPassageQuery) { q.Text = "xy\x00z" },
		func(q *RankedPassageQuery) { q.Text = "    " },
		func(q *RankedPassageQuery) { q.Text = strings.Repeat("x", maxRankingQueryBytes+1) },
	} {
		invalid := query
		update(&invalid)
		if _, err := SearchRankedPassages(t.Context(), nil, core, req, invalid, failAuth); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid search: %v", err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := SearchRankedPassages(ctx, nil, core, req, query, failAuth); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled search: %v", err)
	}
	allow := func(context.Context, requestctx.Context, knowledge.NotesSearchAdmissionTarget, []string) (map[string]bool, error) {
		return map[string]bool{key.RootID: true}, nil
	}
	if page, err := SearchRankedPassages(t.Context(), nil, core, req, query, allow); err != nil ||
		page.State != knowledge.NotesSearchAdmissionUnavailable || len(page.Hits) != 0 {
		t.Fatalf("unavailable Search server = %v, %v", page.State, err)
	}
	// The granted root was not proposed, so a nil store must never be reached.
	query.RootIDs = []string{ids.NewNotesSourceRootID()}
	if page, err := SearchRankedPassages(t.Context(), nil, core, req, query, allow); err != nil ||
		page.State != knowledge.NotesSearchAdmissionChecked || len(page.Hits) != 0 {
		t.Fatalf("unproposed grant = %v, %v", page.State, err)
	}
}

func TestSearchStoreRankingCatalogIsReaderAccessible(t *testing.T) {
	db := fixtureRankingStore(t)
	key := fixtureKey()
	p := fixtureProjection()
	assertPassageWrite(t, db, mustPrepare(t, key, 1, p), PublicationApplied)
	query := RankedPassageQuery{Target: fixtureAdmissionTarget(key), RootIDs: []string{key.RootID}, Text: "synthetic", Limit: 1}
	// This built-in role grants reads without privileged settings access. It
	// tests the query and catalog checks; integration checks the real peer.
	rank := fixtureRanker(db, "SET LOCAL ROLE pg_read_all_data")
	got, err := rank(t.Context(), query)
	if err != nil || !slices.Equal(got, []knowledge.RankedNotesSearchCandidate{fixtureRankedCandidate(key, p, p.Chunks[0])}) {
		t.Fatalf("read-only role ranked %d refs, error %v", len(got), err)
	}
}
