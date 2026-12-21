package searchstore

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/testpg"
)

func TestSearchStorePublishScopeAndExactCandidate(t *testing.T) {
	db := fixtureStore(t)
	key := fixtureKey()
	p := fixtureProjection()

	if _, err := Publish(t.Context(), db, key, 1, p); !errors.Is(err, ErrTarget) {
		t.Fatalf("public publish on fixture: %v", err)
	}
	if _, err := Withdraw(t.Context(), db, key, 1); !errors.Is(err, ErrTarget) {
		t.Fatalf("public withdrawal on fixture: %v", err)
	}
	assertReadTitle(t, db, key, "")

	baseChange := mustPrepare(t, key, 1, p)
	assertFixtureWrite(t, db, baseChange, PublicationApplied)
	got := fixtureRead(t, db, key)
	if got == nil || got.Title != p.Title || got.RelativePath != p.RelativePath || !slices.Equal(got.Chunks, p.Chunks) {
		t.Fatalf("projection round trip: %+v", got)
	}
	ref := got.Candidate(key)
	ref.KnowledgeChunkID = got.Chunks[0].ID
	if ref.KnowledgeObjectID != key.ObjectID || ref.NotesSourceRootID != key.RootID ||
		ref.KnowledgeObjectVersionID != p.VersionID || ref.KnowledgeChunkID != p.Chunks[0].ID ||
		ref.SourceRevision != p.SourceRevision || ref.SourceHash != p.SourceHash {
		t.Fatal("candidate lost exact admission evidence")
	}

	differingKeys := map[string]ObjectKey{
		"box":     {BoxID: ids.NewBoxID(), ScopeID: key.ScopeID, RootID: key.RootID, ObjectID: key.ObjectID},
		"scope":   {BoxID: key.BoxID, ScopeID: ids.NewScopeID(), RootID: key.RootID, ObjectID: key.ObjectID},
		"project": {BoxID: key.BoxID, ScopeID: key.ScopeID, ProjectID: ids.NewProjectID(), RootID: key.RootID, ObjectID: key.ObjectID},
		"root":    {BoxID: key.BoxID, ScopeID: key.ScopeID, RootID: ids.NewNotesSourceRootID(), ObjectID: key.ObjectID},
		"object":  {BoxID: key.BoxID, ScopeID: key.ScopeID, RootID: key.RootID, ObjectID: ids.NewKnowledgeObjectID()},
	}
	for difference, other := range differingKeys {
		assertReadTitle(t, db, other, "")
		p.Title = "Synthetic " + difference
		assertFixtureWrite(t, db, mustPrepare(t, other, 1, p), PublicationApplied)
		assertReadTitle(t, db, other, p.Title)
	}
	assertFixtureWrite(t, db, publication{key: key, generation: 2}, PublicationApplied)
	assertReadTitle(t, db, key, "")
	for difference, other := range differingKeys {
		assertReadTitle(t, db, other, "Synthetic "+difference)
	}
}

func TestSearchStoreReplayAndWithdrawal(t *testing.T) {
	db := fixtureStore(t)
	key := fixtureKey()
	p := fixtureProjection()
	p.Chunks = append(p.Chunks, Chunk{ID: ids.NewKnowledgeChunkID(), Locator: "Second", Text: "Second synthetic passage."})
	original := mustPrepare(t, key, 4, p)

	// Discard the first result as if the acknowledgement was lost.
	_, err := fixtureWrite(t.Context(), db, original)
	if err != nil {
		t.Fatal(err)
	}
	xmin := rowVersions(t, db, key)
	slices.Reverse(p.Chunks)
	assertFixtureWrite(t, db, mustPrepare(t, key, 4, p), PublicationReplay)
	if got := rowVersions(t, db, key); got != xmin {
		t.Fatal("replay rewrote the frontier or payload")
	}
	assertFixtureWrite(t, db, publication{key: key, generation: 3}, PublicationStale)
	assertReadTitle(t, db, key, p.Title)

	p.Chunks[0].Text = "Divergent synthetic text."
	assertConflict(t, db, mustPrepare(t, key, 4, p))
	assertConflict(t, db, publication{key: key, generation: 4})
	tombstone := publication{key: key, generation: 5}
	assertFixtureWrite(t, db, tombstone, PublicationApplied)
	assertFixtureWrite(t, db, tombstone, PublicationReplay)
	assertFixtureWrite(t, db, original, PublicationStale)
	assertConflict(t, db, mustPrepare(t, key, 5, p))
	assertReadTitle(t, db, key, "")

	unseen := fixtureKey()
	assertFixtureWrite(t, db, publication{key: unseen, generation: 5}, PublicationApplied)
	assertFixtureWrite(t, db, mustPrepare(t, unseen, 4, p), PublicationStale)
	assertReadTitle(t, db, unseen, "")

	// A later independently authorized generation can publish again.
	assertFixtureWrite(t, db, mustPrepare(t, key, 6, p), PublicationApplied)
	assertReadTitle(t, db, key, p.Title)
}

func TestSearchStoreRejectsIncompletePublication(t *testing.T) {
	key, p := fixtureKey(), fixtureProjection()
	noBox := key
	noBox.BoxID = ""
	if _, err := Publish(t.Context(), nil, noBox, 1, p); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing box: %v", err)
	}
	if _, err := Publish(t.Context(), nil, key, 0, p); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing generation: %v", err)
	}
	if _, err := Withdraw(t.Context(), nil, key, -1); !errors.Is(err, ErrInvalid) {
		t.Fatalf("negative withdrawal generation: %v", err)
	}

	cases := map[string]func(*Projection){
		"no version":       func(p *Projection) { p.VersionID = "" },
		"no revision":      func(p *Projection) { p.SourceRevision = "" },
		"revision control": func(p *Projection) { p.SourceRevision += "\n" },
		"bad hash":         func(p *Projection) { p.SourceHash = "ab" },
		"no title":         func(p *Projection) { p.Title = "" },
		"nonrelative path": func(p *Projection) { p.RelativePath = "/synthetic.md" },
		"no locator":       func(p *Projection) { p.Chunks[0].Locator = "" },
		"no chunk ID":      func(p *Projection) { p.Chunks[0].ID = "" },
		"duplicate ID":     func(p *Projection) { p.Chunks = append(p.Chunks, p.Chunks[0]) },
		"unbounded text":   func(p *Projection) { p.Chunks[0].Text = strings.Repeat("x", maxChunkText+1) },
		"unbounded chunks": func(p *Projection) { p.Chunks = make([]Chunk, maxChunks+1) },
	}
	for name, damage := range cases {
		t.Run(name, func(t *testing.T) {
			p := fixtureProjection()
			damage(&p)
			if _, err := Publish(t.Context(), nil, key, 1, p); !errors.Is(err, ErrInvalid) {
				t.Fatalf("incomplete projection: %v", err)
			}
		})
	}
}

func TestSearchStoreRollbackOnCommitFailure(t *testing.T) {
	db := fixtureStore(t)
	key, prior := fixtureKey(), fixtureProjection()
	assertFixtureWrite(t, db, mustPrepare(t, key, 1, prior), PublicationApplied)
	before := rowVersions(t, db, key)
	execFixture(t, db, `
CREATE FUNCTION search_projection.fixture_reject() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.document->>'title' = 'Synthetic rejected' THEN
        RAISE EXCEPTION 'synthetic diagnostic could contain private data';
    END IF;
    RETURN NEW;
END $$;
CREATE CONSTRAINT TRIGGER fixture_reject
    AFTER INSERT OR UPDATE ON search_projection.payload DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION search_projection.fixture_reject();`)

	next := fixtureProjection()
	next.Title = "Synthetic rejected"
	change := mustPrepare(t, key, 2, next)
	// Exercise the real commit path with the extra fixture-only trigger.
	tx, err := begin(t.Context(), db, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	got, err := commitPublication(t.Context(), tx, change)
	if got != "" || err != ErrUnavailable {
		t.Fatalf("failed commit should expose only the operation error: %v %v", got, err)
	}
	execFixture(t, db, "DROP TRIGGER fixture_reject ON search_projection.payload")
	assertReadTitle(t, db, key, prior.Title)
	if got := rowVersions(t, db, key); got != before {
		t.Fatal("failed commit changed the frontier or payload")
	}
	next.Title = "Synthetic replacement"
	assertFixtureWrite(t, db, mustPrepare(t, key, 2, next), PublicationApplied)
	assertReadTitle(t, db, key, next.Title)
}

func TestSearchStoreConcurrentReplacement(t *testing.T) {
	db := fixtureStore(t)
	key := fixtureKey()
	a, b := fixtureProjection(), fixtureProjection()
	b.Title = "Synthetic concurrent difference"
	equal := concurrentWrites(t, db, []publication{mustPrepare(t, key, 1, a), mustPrepare(t, key, 1, b)})
	applied, conflicts := 0, 0
	for _, r := range equal {
		switch {
		case r.outcome == PublicationApplied && r.err == nil:
			applied++
		case r.outcome == "" && errors.Is(r.err, ErrGenerationConflict):
			conflicts++
		default:
			t.Fatalf("same-generation race: %+v", r)
		}
	}
	if applied != 1 || conflicts != 1 {
		t.Fatalf("same-generation race applied=%d conflicts=%d", applied, conflicts)
	}
	changes := []publication{}
	for generation := int64(2); generation <= 6; generation++ {
		p := fixtureProjection()
		p.Title = "Synthetic generation " + strconv.FormatInt(generation, 10)
		changes = append(changes, mustPrepare(t, key, generation, p))
	}
	assertConcurrentUpdates(t, concurrentWrites(t, db, changes))
	assertReadTitle(t, db, key, "Synthetic generation 6")

	changes = []publication{mustPrepare(t, key, 7, a), publication{key: key, generation: 8}}
	assertConcurrentUpdates(t, concurrentWrites(t, db, changes))
	assertReadTitle(t, db, key, "")
	assertFixtureWrite(t, db, changes[0], PublicationStale)
}

func fixtureProjection() Projection {
	return Projection{
		VersionID:      ids.NewKnowledgeObjectVersionID(),
		SourceRevision: "synthetic:source-revision",
		SourceHash:     "sha256:" + strings.Repeat("a", 64),
		Title:          "Synthetic note",
		RelativePath:   "synthetic/note.md",
		Chunks:         []Chunk{{ID: ids.NewKnowledgeChunkID(), Locator: "Heading", Text: "Synthetic text."}},
	}
}

func fixtureStore(t *testing.T) *sql.DB {
	t.Helper()
	db, _ := testpg.NewEmpty(t)
	if _, err := fixtureInstall(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	return db
}

func mustPrepare(t *testing.T, key ObjectKey, gen int64, p Projection) publication {
	t.Helper()
	change, err := preparePublication(key, gen, p)
	if err != nil {
		t.Fatal(err)
	}
	return change
}

func fixtureWrite(ctx context.Context, db *sql.DB, change publication) (PublicationOutcome, error) {
	tx, err := begin(ctx, db, false)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := checkLayout(ctx, tx, ""); err != nil {
		return "", err
	}
	return commitPublication(ctx, tx, change)
}

func assertFixtureWrite(t *testing.T, db *sql.DB, change publication, want PublicationOutcome) {
	t.Helper()
	got, err := fixtureWrite(t.Context(), db, change)
	if err != nil || got != want {
		t.Fatalf("publication=%v, want %v; error=%v", got, want, err)
	}
}

func assertConflict(t *testing.T, db *sql.DB, change publication) {
	t.Helper()
	got, err := fixtureWrite(t.Context(), db, change)
	if got != "" || !errors.Is(err, ErrGenerationConflict) {
		t.Fatalf("divergent equal generation: %v %v", got, err)
	}
}

func assertReadTitle(t *testing.T, db *sql.DB, key ObjectKey, want string) {
	t.Helper()
	p := fixtureRead(t, db, key)
	if want == "" {
		if p != nil {
			t.Fatal("expected no publication")
		}
	} else if p == nil || p.Title != want {
		t.Fatalf("expected %q; got %+v", want, p)
	}
}

func rowVersions(t *testing.T, db *sql.DB, key ObjectKey) [2]string {
	t.Helper()
	var xmin [2]string
	err := db.QueryRowContext(t.Context(), `SELECT f.xmin::text, p.xmin::text
FROM search_projection.frontier f JOIN search_projection.payload p USING (box_id, scope_id, project_id, root_id, object_id)
WHERE (f.box_id, f.scope_id, f.project_id, f.root_id, f.object_id) = ($1, $2, $3, $4, $5)`, key.args()...).Scan(&xmin[0], &xmin[1])
	if err != nil {
		t.Fatal(err)
	}
	return xmin
}

type publicationResult struct {
	outcome PublicationOutcome
	err     error
}

func concurrentWrites(t *testing.T, db *sql.DB, changes []publication) []publicationResult {
	t.Helper()
	start := make(chan struct{})
	results := make(chan publicationResult, len(changes))
	for _, change := range changes {
		go func() {
			<-start
			outcome, err := fixtureWrite(t.Context(), db, change)
			results <- publicationResult{outcome: outcome, err: err}
		}()
	}
	close(start)
	got := make([]publicationResult, 0, len(changes))
	for range changes {
		got = append(got, <-results)
	}
	return got
}

func assertConcurrentUpdates(t *testing.T, results []publicationResult) {
	t.Helper()
	for _, r := range results {
		if r.err != nil || (r.outcome != PublicationApplied && r.outcome != PublicationStale) {
			t.Fatalf("concurrent update: %+v", r)
		}
	}
}
