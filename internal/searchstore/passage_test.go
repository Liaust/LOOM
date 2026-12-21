package searchstore

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/knowledge"
)

func TestSearchStorePassageExactReadAndReplacement(t *testing.T) {
	db := fixturePassageStore(t)
	key := fixtureKey()
	p := fixtureProjection()
	p.Chunks = append(p.Chunks, Chunk{ID: ids.NewKnowledgeChunkID(), Locator: "Section 2", Text: "Synthetic café\nSecond line."})
	slices.SortFunc(p.Chunks, func(a, b Chunk) int { return strings.Compare(a.ID, b.ID) })
	reversed := p
	reversed.Chunks = slices.Clone(p.Chunks)
	slices.Reverse(reversed.Chunks)
	assertPassageWrite(t, db, mustPrepare(t, key, 1, reversed), PublicationApplied)
	assertPassageRead(t, db, key, &p)
	priorRows := fixturePassageRows(t, db, key)
	if len(priorRows) != 2 || priorRows[0][0] == priorRows[1][0] {
		t.Fatal("expected one uniquely keyed row per chunk")
	}

	if err := fixtureUpgradePassages(t.Context(), db); err != nil {
		t.Fatalf("repeat on a populated v2 schema: %v", err)
	}
	if !reflect.DeepEqual(fixturePassageRows(t, db, key), priorRows) {
		t.Fatal("repeat maintenance rewrote passage rows")
	}
	assertPassageWrite(t, db, mustPrepare(t, key, 1, p), PublicationReplay)
	if !reflect.DeepEqual(fixturePassageRows(t, db, key), priorRows) {
		t.Fatal("replay rewrote passage rows")
	}
	old := fixtureCandidate(key, p, p.Chunks[0].ID)
	next := p
	next.VersionID = ids.NewKnowledgeObjectVersionID()
	next.SourceRevision = "synthetic:next"
	next.Chunks = slices.Clone(p.Chunks[:1])
	next.Chunks[0].Text = "Synthetic replacement."
	change := mustPrepare(t, key, 2, next)
	if got, err := fixtureWritePassages(t.Context(), db, mustPrepare(t, key, 1, next)); got != "" || !errors.Is(err, ErrGenerationConflict) {
		t.Fatalf("divergent equal generation = %v, %v", got, err)
	}
	assertPassageWrite(t, db, change, PublicationApplied)
	assertPassageWrite(t, db, mustPrepare(t, key, 1, p), PublicationStale)
	assertPassageRead(t, db, key, &next)
	rows := fixturePassageRows(t, db, key)
	if len(rows) != 1 || rows[0][0] == priorRows[0][0] {
		t.Fatal("revision replacement did not retire the old keys")
	}
	current := fixtureCandidate(key, next, next.Chunks[0].ID)
	assertPassageCandidates(t, db, key, []knowledge.NotesSearchCandidate{old, current}, []knowledge.NotesSearchCandidate{current})

	meta := next
	meta.Chunks = nil
	assertPassageWrite(t, db, mustPrepare(t, key, 3, meta), PublicationApplied)
	assertPassageRead(t, db, key, &meta)
	if len(fixturePassageRows(t, db, key)) != 0 {
		t.Fatal("a metadata-only projection retained passages")
	}
	assertPassageCandidates(t, db, key, []knowledge.NotesSearchCandidate{current}, nil)
}

func TestSearchStorePassageWithdrawalAndWatermark(t *testing.T) {
	db := fixtureStore(t)
	key, p := fixtureKey(), fixtureProjection()
	assertFixtureWrite(t, db, mustPrepare(t, key, 1, p), PublicationApplied)
	withdrawal := publication{key: key, generation: 2}
	assertFixtureWrite(t, db, withdrawal, PublicationApplied)
	if err := fixtureUpgradePassages(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	assertPassageWrite(t, db, mustPrepare(t, key, 1, p), PublicationStale)
	assertPassageWrite(t, db, withdrawal, PublicationReplay)
	if got, err := fixtureWritePassages(t.Context(), db, mustPrepare(t, key, 2, p)); got != "" || !errors.Is(err, ErrGenerationConflict) {
		t.Fatalf("publication at withdrawal generation = %v, %v", got, err)
	}
	assertPassageRead(t, db, key, nil)

	assertPassageWrite(t, db, mustPrepare(t, key, 3, p), PublicationApplied)
	first := fixturePassageRows(t, db, key)[0][0]
	assertPassageWrite(t, db, publication{key: key, generation: 4}, PublicationApplied)
	assertPassageRead(t, db, key, nil)
	if len(fixturePassageRows(t, db, key)) != 0 {
		t.Fatal("withdrawal left a passage row")
	}
	assertPassageCandidates(t, db, key, []knowledge.NotesSearchCandidate{fixtureCandidate(key, p, p.Chunks[0].ID)}, nil)
	assertPassageWrite(t, db, mustPrepare(t, key, 5, p), PublicationApplied)
	if got := fixturePassageRows(t, db, key)[0][0]; got != first {
		t.Fatal("the same exact passage received a different key")
	}
}

func TestSearchStorePassageCandidateExactScopeAndBounds(t *testing.T) {
	db := fixturePassageStore(t)
	key, p := fixtureKey(), fixtureProjection()
	p.Chunks = append(p.Chunks, Chunk{ID: ids.NewKnowledgeChunkID(), Locator: "Synthetic second", Text: "Another synthetic passage"})
	twin := key
	twin.ProjectID = ids.NewProjectID()
	assertPassageWrite(t, db, mustPrepare(t, key, 1, p), PublicationApplied)
	assertPassageWrite(t, db, mustPrepare(t, twin, 1, p), PublicationApplied)
	if fixturePassageRows(t, db, twin)[0][0] == fixturePassageRows(t, db, key)[0][0] {
		t.Fatal("project twins share a passage key")
	}
	assertPassageWrite(t, db, publication{key: twin, generation: 2}, PublicationApplied)
	first, second := fixtureCandidate(key, p, p.Chunks[0].ID), fixtureCandidate(key, p, p.Chunks[1].ID)
	notCurrent := first
	notCurrent.SourceHash = "sha256:" + strings.Repeat("b", 64)
	wrongRevision := first
	wrongRevision.SourceRevision = "synthetic:wrong"
	wrongRoot := first
	wrongRoot.NotesSourceRootID = ids.NewNotesSourceRootID()
	assertPassageCandidates(t, db, key, []knowledge.NotesSearchCandidate{second, notCurrent, wrongRevision, first, wrongRoot, second},
		[]knowledge.NotesSearchCandidate{second, first})
	wrongBox, wrongScope := key, key
	wrongBox.BoxID, wrongScope.ScopeID = ids.NewBoxID(), ids.NewScopeID()
	for _, other := range []ObjectKey{twin, wrongBox, wrongScope} {
		assertPassageCandidates(t, db, other, []knowledge.NotesSearchCandidate{first}, nil)
	}
	atLimit := make([]knowledge.NotesSearchCandidate, knowledge.MaxNotesSearchAdmissionCandidates)
	for i := range atLimit {
		atLimit[i] = first
	}
	assertPassageCandidates(t, db, key, atLimit, []knowledge.NotesSearchCandidate{first})
	assertPassageCandidates(t, db, key, nil, nil)
	if _, err := ReadPassageCandidates(t.Context(), nil, fixtureAdmissionTarget(key), append(atLimit, first)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversized candidate page = %v", err)
	}
	first.KnowledgeChunkID = ""
	if _, err := ReadPassageCandidates(t.Context(), nil, fixtureAdmissionTarget(key), []knowledge.NotesSearchCandidate{first}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("candidate without a chunk = %v", err)
	}
}

func TestSearchStorePassageRejectsBadShape(t *testing.T) {
	db := fixturePassageStore(t)
	key, p := fixtureKey(), fixtureProjection()
	malformed := p
	malformed.Chunks = append(slices.Clone(p.Chunks), p.Chunks[0])
	if _, err := Publish(t.Context(), db, key, 1, malformed); !errors.Is(err, ErrInvalid) {
		t.Fatalf("duplicate publication chunk = %v", err)
	}
	assertPassageWrite(t, db, mustPrepare(t, key, 1, p), PublicationApplied)
	execFixture(t, db, "UPDATE search_projection.passage SET chunk_position = 1")
	if _, err := fixtureReadPassages(t.Context(), db, key); !errors.Is(err, ErrSchema) {
		t.Fatalf("noncontiguous projection = %v", err)
	}
	execFixture(t, db, "DELETE FROM search_projection.passage")
	if _, err := fixtureReadPassages(t.Context(), db, key); !errors.Is(err, ErrSchema) {
		t.Fatalf("incomplete projection = %v", err)
	}
}

func TestSearchStorePassageRollbackOnCommitFailure(t *testing.T) {
	db := fixturePassageStore(t)
	key, prior := fixtureKey(), fixtureProjection()
	assertPassageWrite(t, db, mustPrepare(t, key, 1, prior), PublicationApplied)
	frontierBefore, rowsBefore := fixtureFrontier(t, db, key), fixturePassageRows(t, db, key)
	execFixture(t, db, `
CREATE FUNCTION search_projection.fixture_reject_passage() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'synthetic diagnostic could contain private data';
END $$;
CREATE CONSTRAINT TRIGGER fixture_reject_passage
    AFTER INSERT ON search_projection.passage DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION search_projection.fixture_reject_passage();`)
	tx, err := begin(t.Context(), db, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	next := fixtureProjection()
	got, err := commitPublicationVersion(t.Context(), tx, mustPrepare(t, key, 2, next), 2)
	if got != "" || err != ErrUnavailable {
		t.Fatalf("failed commit should expose only the operation error: %v %v", got, err)
	}
	execFixture(t, db, "DROP TRIGGER fixture_reject_passage ON search_projection.passage")
	assertPassageRead(t, db, key, &prior)
	if fixtureFrontier(t, db, key) != frontierBefore || !reflect.DeepEqual(fixturePassageRows(t, db, key), rowsBefore) {
		t.Fatal("failed commit changed the frontier or passages")
	}
	assertPassageWrite(t, db, mustPrepare(t, key, 2, next), PublicationApplied)
	assertPassageRead(t, db, key, &next)
}

func TestSearchStorePassageConcurrentPublicationVisibility(t *testing.T) {
	db := fixturePassageStore(t)
	ctx := t.Context()
	key, old := fixtureKey(), fixtureProjection()
	assertPassageWrite(t, db, mustPrepare(t, key, 1, old), PublicationApplied)
	tx, err := begin(ctx, db, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	version, err := openProjection(ctx, tx, "")
	if err != nil {
		t.Fatal(err)
	}
	next := fixtureProjection()
	if got, err := applyPublication(ctx, tx, mustPrepare(t, key, 3, next), version); err != nil || got != PublicationApplied {
		t.Fatalf("preparing replacement = %v, %v", got, err)
	}
	oldRef, newRef := fixtureCandidate(key, old, old.Chunks[0].ID), fixtureCandidate(key, next, next.Chunks[0].ID)
	proposals := []knowledge.NotesSearchCandidate{oldRef, newRef}
	assertPassageRead(t, db, key, &old)
	assertPassageCandidates(t, db, key, proposals, []knowledge.NotesSearchCandidate{oldRef})

	waiting := make(chan publicationResult, 1)
	change := mustPrepare(t, key, 2, fixtureProjection())
	go func() {
		outcome, err := fixtureWritePassages(ctx, db, change)
		waiting <- publicationResult{outcome: outcome, err: err}
	}()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if result := <-waiting; result.err != nil || result.outcome != PublicationStale {
		t.Fatalf("competing lower generation = %+v", result)
	}
	assertPassageRead(t, db, key, &next)
	assertPassageCandidates(t, db, key, proposals, []knowledge.NotesSearchCandidate{newRef})
}

func fixturePassageStore(t *testing.T) *sql.DB {
	t.Helper()
	db := fixtureStore(t)
	if err := fixtureUpgradePassages(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	return db
}

func fixtureWritePassages(ctx context.Context, db *sql.DB, change publication) (PublicationOutcome, error) {
	tx, err := begin(ctx, db, false)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	version, err := openProjection(ctx, tx, "")
	if err != nil {
		return "", err
	}
	return commitPublicationVersion(ctx, tx, change, version)
}

func assertPassageWrite(t *testing.T, db *sql.DB, change publication, want PublicationOutcome) {
	t.Helper()
	if got, err := fixtureWritePassages(t.Context(), db, change); err != nil || got != want {
		t.Fatalf("passage publication = %v, want %v; error = %v", got, want, err)
	}
}

func fixtureReadPassages(ctx context.Context, db *sql.DB, key ObjectKey) (*Projection, error) {
	tx, err := begin(ctx, db, true)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if version, err := openProjection(ctx, tx, ""); err != nil || version < 2 {
		return nil, errors.Join(err, ErrSchema)
	}
	return readPassageProjection(ctx, tx, key)
}

func assertPassageRead(t *testing.T, db *sql.DB, key ObjectKey, want *Projection) {
	t.Helper()
	got, err := fixtureReadPassages(t.Context(), db, key)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("exact passage projection differed; error = %v", err)
	}
}

func fixtureAdmissionTarget(key ObjectKey) knowledge.NotesSearchAdmissionTarget {
	return knowledge.NotesSearchAdmissionTarget{BoxID: key.BoxID, ScopeID: key.ScopeID, ProjectID: key.ProjectID}
}

func fixtureCandidate(key ObjectKey, p Projection, chunkID string) knowledge.NotesSearchCandidate {
	candidate := p.Candidate(key)
	candidate.KnowledgeChunkID = chunkID
	return candidate
}

func assertPassageCandidates(t *testing.T, db *sql.DB, key ObjectKey, refs, want []knowledge.NotesSearchCandidate) {
	t.Helper()
	ctx := t.Context()
	target := fixtureAdmissionTarget(key)
	proposals, err := passageProposals(target, refs)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := begin(ctx, db, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if version, err := openProjection(ctx, tx, ""); err != nil || version < 2 {
		t.Fatalf("candidate reader schema version = %v, %v", version, err)
	}
	got, err := readPassageCandidates(ctx, tx, target, proposals)
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("candidate results differed; found = %d, want = %d, error = %v", len(got), len(want), err)
	}
}

func fixturePassageRows(t *testing.T, db *sql.DB, key ObjectKey) [][2]string {
	t.Helper()
	const query = `SELECT passage_id, xmin::text FROM search_projection.passage
WHERE (box_id, scope_id, project_id, root_id, object_id) = ($1, $2, $3, $4, $5) ORDER BY chunk_position`
	rows, err := db.QueryContext(t.Context(), query, key.args()...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got [][2]string
	for rows.Next() {
		var row [2]string
		if err := rows.Scan(&row[0], &row[1]); err != nil {
			t.Fatal(err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}
