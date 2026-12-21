package projectplanning

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"reflect"
	"slices"
	"testing"

	"loom.local/loom/internal/events"
	"loom.local/loom/internal/requestctx"
)

func TestComparisonContentAcrossStoredRevisions(t *testing.T) {
	db, ctx, req, project := comparisonFixture(t)
	store := NewComparisonStore(db, allowComparisonFixture)
	source := snapshotFixture()
	legacyInput := comparisonInput(t, "legacy", "source-legacy", "", source)
	legacy := mustCaptureComparison(t, store, ctx, req, project, legacyInput)
	old, err := store.ReadComparisonRevision(ctx, req, project, legacy.SourceRevision)
	if err != nil {
		t.Fatal(err)
	}
	assertComparisonPreview(t, old, readFixture(t, source))

	task, otherTask := Ref{"task", "1"}, Ref{"task", "12"}
	card, comment := Ref{"card", "6"}, Ref{"comment", "2"}
	removed, added := Ref{"comment", "20"}, Ref{"comment", "21"}
	texts := []string{"Fixture task", "fixture task", "Fixture body that was covered", "Fixture newly covered title",
		"Fixture card title", "Fixture card body\n", "Fixture card body", "Fixture old comment", "Fixture revised comment",
		"Fixture removed comment", "Fixture added comment"}

	source.SchemaVersion = ContentSnapshotSchema
	source.Records[1].Content = contentFixture(t, &texts[0], nil)
	source.Records[2].Content = contentFixture(t, nil, &texts[2])
	source.Records[3].Content = contentFixture(t, nil, &texts[7])
	source.Records[7].Content = contentFixture(t, &texts[4], &texts[5])
	source.Records = append(source.Records, record{
		Item: Item{Ref: removed, Parent: &card, Position: pointer(0)}, AccountID: source.Scope.AccountID, ProjectID: source.Scope.ProjectID,
		Content: contentFixture(t, nil, &texts[9]),
	})
	firstInput := comparisonInput(t, "first-content", "source-content-one", legacy.ID, source)
	first := mustCaptureComparison(t, store, ctx, req, project, firstInput)
	firstView, err := store.ReadCurrentComparison(ctx, req, project)
	if err != nil || firstView.Receipt != first {
		t.Fatalf("initial content view: %v", err)
	}
	assertComparisonPreview(t, firstView, readFixture(t, source))
	firstFields := contentComparisonsByRef(t, firstView)
	if firstFields[task].Title != ContentCoverageGained || firstFields[task].Body != ContentUnknown ||
		firstFields[comment].Body != ContentCoverageGained || firstFields[removed].Body != ContentNoPreviousRecord ||
		len(old.Changes) != 0 || contentComparisonsByRef(t, old)[task].Title != ContentNoPreviousRecord {
		t.Fatal("legacy gaps or new rows were treated as matches")
	}

	source.Records[1].Content = contentFixture(t, &texts[1], nil)
	source.Records[2].Content = contentFixture(t, &texts[3], nil)
	source.Records[3].Content = contentFixture(t, nil, &texts[8])
	source.Records[7].Content = contentFixture(t, &texts[4], &texts[6])
	source.Records[len(source.Records)-1] = record{
		Item: Item{Ref: added, Parent: &card, Position: pointer(0)}, AccountID: source.Scope.AccountID, ProjectID: source.Scope.ProjectID,
		Content: contentFixture(t, nil, &texts[10]),
	}
	secondInput := comparisonInput(t, "second-content", "source-content-two", first.ID, source)
	second := mustCaptureComparison(t, store, ctx, req, project, secondInput)
	current, err := store.ReadCurrentComparison(ctx, req, project)
	if err != nil || current.Receipt != second {
		t.Fatalf("latest content view: %v", err)
	}
	assertComparisonPreview(t, current, readFixture(t, source))
	assertComparisonChanges(t, current, map[Ref]ComparisonChangeKind{added: ComparisonNowObserved, removed: ComparisonAbsent})
	fields := contentComparisonsByRef(t, current)
	want := map[Ref]ComparisonContent{
		task:      {Title: ContentChanged, Body: ContentUnknown},
		otherTask: {Title: ContentCoverageGained, Body: ContentCoverageLost},
		card:      {Title: ContentEqual, Body: ContentChanged},
		comment:   {Body: ContentChanged},
		removed:   {Body: ContentNoCurrentRecord},
		added:     {Body: ContentNoPreviousRecord},
	}
	if len(fields) != len(want) {
		t.Fatal("unexpected content comparison rows, including unsupported kinds")
	}
	for ref, expected := range want {
		actual := fields[ref]
		if actual.Title != expected.Title || actual.Body != expected.Body {
			t.Errorf("unexpected content result for %v: title=%s body=%s", ref, actual.Title, actual.Body)
		}
	}
	for ref, older := range firstFields {
		if fields[ref].LocalID != older.LocalID {
			t.Fatalf("content observations lost the stable reference for %v", ref)
		}
	}
	if historical, err := store.ReadComparison(ctx, req, project, first.ID); err != nil || !reflect.DeepEqual(historical, firstView) {
		t.Fatalf("exact historical content comparison changed: %v", err)
	}
	if historical, err := store.ReadComparisonRevision(ctx, req, project, legacy.SourceRevision); err != nil || !reflect.DeepEqual(historical, old) {
		t.Fatalf("legacy comparison changed: %v", err)
	}
	if byRevision, err := store.ReadComparisonRevision(ctx, req, project, second.SourceRevision); err != nil || !reflect.DeepEqual(byRevision, current) {
		t.Fatalf("source revision lookup lost content comparisons: %v", err)
	}
	if replay := mustCaptureComparison(t, store, ctx, req, project, legacyInput); replay != legacy {
		t.Fatal("legacy replay changed its receipt")
	}
	if replay := mustCaptureComparison(t, store, ctx, req, project, firstInput); replay != first {
		t.Fatal("v2 replay changed its receipt")
	}
	changed := firstInput
	changed.Snapshot = bytes.Replace(firstInput.Snapshot, contentFixture(t, &texts[0], nil), contentFixture(t, &texts[1], nil), 1)
	requireCaptureError(t, store, ctx, req, project, changed, ErrComparisonKeyReuse)
	assertComparisonCounts(t, db, ctx, 1, len(source.Records)+1, 3)

	assertContentProjectionPrivacy(t, db, ctx, current, firstView, texts)
}

func TestComparisonContentRequiresScopedFieldAttestation(t *testing.T) {
	db, ctx, req, project := comparisonFixture(t)
	source := snapshotFixture()
	source.SchemaVersion = ContentSnapshotSchema
	source.Inventory = "partial"
	source.Records[7].History = "partial"
	store := NewComparisonStore(db, allowComparisonFixture)
	withoutContent := comparisonInput(t, "no-content", "source-1", "", source)
	withoutAttestation := NewComparisonStore(db, func(ctx context.Context, tx *sql.Tx, req requestctx.Context, target ComparisonProject, action ComparisonAccess, evidence ComparisonEvidence) (ComparisonPermission, error) {
		permission, err := allowComparisonFixture(ctx, tx, req, target, action, evidence)
		permission.CoverageVerified = false
		return permission, err
	})
	first := mustCaptureComparison(t, withoutAttestation, ctx, req, project, withoutContent)
	source.Records[1].Content = contentFixture(t, pointer("Synthetic scoped title"), nil)
	in := comparisonInput(t, "with-content", "source-2", first.ID, source)
	requireCaptureError(t, withoutAttestation, ctx, req, project, in, ErrComparisonCoverage)

	captureChecks := 0
	revokeAtCommit := NewComparisonStore(db, func(ctx context.Context, tx *sql.Tx, req requestctx.Context, target ComparisonProject, action ComparisonAccess, evidence ComparisonEvidence) (ComparisonPermission, error) {
		captureChecks++
		if action != CaptureComparisonAccess || target.ProjectID != project ||
			evidence != (ComparisonEvidence{SourceRevision: in.SourceRevision, SnapshotSHA256: sha256.Sum256(in.Snapshot)}) {
			t.Error("content authorization was not bound to the exact source revision and input")
		}
		permission, err := allowComparisonFixture(ctx, tx, req, target, action, evidence)
		permission.CoverageVerified = captureChecks < 4
		return permission, err
	})
	requireCaptureError(t, revokeAtCommit, ctx, req, project, in, ErrComparisonCoverage)
	if captureChecks != 4 {
		t.Fatalf("expected the last coverage check after staging the capture, got %d checks", captureChecks)
	}
	assertComparisonCounts(t, db, ctx, 1, len(source.Records), 1)
	var auditCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM events.events WHERE event_type=$1`,
		events.TypeProjectComparisonCaptured).Scan(&auditCount); err != nil || auditCount != 0 {
		t.Fatalf("failed attestation left audit effects: count=%d error=%v", auditCount, err)
	}
	second := mustCaptureComparison(t, store, ctx, req, project, in)

	readChecks := 0
	changedAccount := NewComparisonStore(db, func(ctx context.Context, tx *sql.Tx, req requestctx.Context, target ComparisonProject, action ComparisonAccess, evidence ComparisonEvidence) (ComparisonPermission, error) {
		readChecks++
		permission, err := allowComparisonFixture(ctx, tx, req, target, action, evidence)
		if readChecks == 2 {
			permission.Source.AccountID = "98"
		}
		return permission, err
	})
	if view, err := changedAccount.ReadCurrentComparison(ctx, req, project); !errors.Is(err, ErrComparisonDenied) ||
		!reflect.DeepEqual(view, ComparisonView{}) || readChecks != 2 {
		t.Fatalf("source changed before disclosure: %v, checks=%d", err, readChecks)
	}
	otherAccount := NewComparisonStore(db, func(ctx context.Context, tx *sql.Tx, req requestctx.Context, target ComparisonProject, action ComparisonAccess, evidence ComparisonEvidence) (ComparisonPermission, error) {
		permission, err := allowComparisonFixture(ctx, tx, req, target, action, evidence)
		permission.Source.AccountID = "98"
		return permission, err
	})
	assertComparisonReadError(t, otherAccount, ctx, req, project, second.ID, ErrComparisonNotFound)
}

func contentComparisonsByRef(t *testing.T, view ComparisonView) map[Ref]ComparisonContent {
	t.Helper()
	byRef := make(map[Ref]ComparisonContent, len(view.ContentComparisons))
	if !slices.IsSortedFunc(view.ContentComparisons, func(a, b ComparisonContent) int { return compareRef(a.Record, b.Record) }) {
		t.Fatal("content comparisons are out of stable reference order")
	}
	for _, fields := range view.ContentComparisons {
		if _, exists := byRef[fields.Record]; exists || !comparisonIDPattern.MatchString(fields.LocalID) {
			t.Fatal("content comparison lacks a unique stable reference")
		}
		byRef[fields.Record] = fields
	}
	return byRef
}

func assertContentProjectionPrivacy(t *testing.T, db *sql.DB, ctx context.Context, current, first ComparisonView, texts []string) {
	t.Helper()
	var privateProjection, receipt []byte
	if err := db.QueryRowContext(ctx, `SELECT c.projection, to_jsonb(c)-'projection'
		FROM projects.planning_comparisons c WHERE c.comparison_id=$1`,
		current.Receipt.ID).Scan(&privateProjection, &receipt); err != nil {
		t.Fatal(err)
	}
	public := append(jsonFixture(t, current), jsonFixture(t, first)...)
	public = append(public, receipt...)
	if bytes.Contains(public, []byte(`"title_digest"`)) || bytes.Contains(public, []byte(`"body_digest"`)) {
		t.Fatal("a digest field leaked into a view or receipt")
	}
	for _, text := range texts {
		evidence, err := NewContentEvidence(&text, nil)
		if err != nil || bytes.Contains(public, []byte(text)) || bytes.Contains(public, []byte(evidence.TitleSHA256)) ||
			bytes.Contains(privateProjection, []byte(text)) {
			t.Fatal("content text or a private digest leaked")
		}
	}
	if !bytes.Contains(privateProjection, []byte(`"title_digest"`)) || !bytes.Contains(privateProjection, []byte(`"body_digest"`)) {
		t.Fatal("comparison digests were not retained in the private projection")
	}
}
