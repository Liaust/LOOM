package projectplanning

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/pressly/goose/v3"

	"loom.local/loom/internal/requestctx"
)

func TestComparisonReadMatchesPreviewAndRetainsHistory(t *testing.T) {
	db, ctx, req, project := comparisonFixture(t)
	store := NewComparisonStore(db, allowComparisonFixture)
	var empty ComparisonView
	if got, err := store.ReadCurrentComparison(ctx, req, project); !errors.Is(err, ErrComparisonNotFound) || !reflect.DeepEqual(got, empty) {
		t.Fatalf("empty project view: %+v %v", got, err)
	}

	source := snapshotFixture()
	one := mustCaptureComparison(t, store, ctx, req, project, comparisonInput(t, "initial", "snapshot-1", "", source))
	old, err := store.ReadComparisonRevision(ctx, req, project, one.SourceRevision)
	if err != nil || old.Receipt != one || len(old.Changes) != 0 {
		t.Fatalf("first view: %+v %v", old.Receipt, err)
	}
	assertComparisonPreview(t, old, readFixture(t, source))

	task := Ref{"task", "1"}
	list := Ref{"task_list", "1"}
	card := Ref{"card", "6"}
	comment := Ref{"comment", "2"}
	otherTask := Ref{"task", "12"}
	newMove := Ref{"card_move", "8"}
	newTask := Ref{"task", "13"}
	newComment := Ref{"comment", "14"}
	oldRecords := comparisonRecordsByRef(old)
	if oldRecords[task].LocalID == oldRecords[list].LocalID {
		t.Fatal("same external ID across kinds shared a local ID")
	}
	if oldRecords[task].Visibility != "private" || !*oldRecords[task].Archived || oldRecords[task].Due.Recurrence != "present" ||
		oldRecords[card].Due.TimeZone != "America/New_York" || oldRecords[card].Due.At != "2030-01-03T11:00:00-05:00" ||
		oldRecords[comment].OccurredAt != "2030-01-02T09:30:00Z" || oldRecords[task].Links[1].URL != "" {
		t.Fatal("view lost archive, visibility, calendar, comment, or link evidence")
	}

	source.Inventory = "partial"
	source.Records[7].Parent = pointer(Ref{"card_column", "4"})
	source.Records = slices.DeleteFunc(source.Records, func(r record) bool { return r.Ref == otherTask || r.Ref == comment })
	source.Records = append(source.Records,
		record{Item: Item{Ref: newTask, Parent: &list, Position: pointer(0)}, AccountID: source.Scope.AccountID, ProjectID: source.Scope.ProjectID},
		record{Item: Item{Ref: newComment, Parent: &task, Position: pointer(0)}, AccountID: source.Scope.AccountID, ProjectID: source.Scope.ProjectID},
		record{Item: Item{Ref: newMove, Parent: &card, Position: pointer(1), OccurredAt: "2030-01-03T10:30:00Z",
			Move: &Move{Ref{"card_column", "5"}, Ref{"card_column", "4"}}}, AccountID: source.Scope.AccountID, ProjectID: source.Scope.ProjectID},
	)
	two := mustCaptureComparison(t, store, ctx, req, project, comparisonInput(t, "follow-up", "snapshot-2", one.ID, source))
	current, err := store.ReadCurrentComparison(ctx, req, project)
	if err != nil || current.Receipt != two || current.Inventory != "partial" {
		t.Fatalf("current view: %+v %v", current.Receipt, err)
	}
	assertComparisonPreview(t, current, readFixture(t, source))
	currentRecords := comparisonRecordsByRef(current)
	if currentRecords[card].LocalID != oldRecords[card].LocalID || *currentRecords[card].Parent != (Ref{"card_column", "4"}) ||
		currentRecords[newMove].Move.From != (Ref{"card_column", "5"}) || currentRecords[task].LocalID != oldRecords[task].LocalID {
		t.Fatal("move or source identity did not round-trip")
	}
	expected := map[Ref]ComparisonChangeKind{
		card: ComparisonEvidenceChanged, comment: ComparisonNotObserved, otherTask: ComparisonNotObserved,
		newMove: ComparisonNowObserved, newTask: ComparisonNowObserved, newComment: ComparisonNowObserved,
	}
	assertComparisonChanges(t, current, expected)
	for _, change := range current.Changes {
		if change.Record == comment && change.LocalID != oldRecords[comment].LocalID {
			t.Fatal("unobserved history entry lost its stable reference")
		}
	}
	if bytes.Contains(jsonFixture(t, current), []byte("fixture-link")) {
		t.Fatal("unsupported historical URL leaked from the stored projection")
	}
	if earlier, err := store.ReadComparison(ctx, req, project, current.Receipt.PreviousID); err != nil || !reflect.DeepEqual(earlier, old) {
		t.Fatalf("older evidence changed after incomplete follow-up: %v", err)
	}

	// A complete inventory supports absence for the task. That alone does
	// not establish absence for a comment under a task with partial history.
	source.Inventory = "complete"
	source.Records = slices.DeleteFunc(source.Records, func(r record) bool { return r.Ref == newTask || r.Ref == newComment })
	three := mustCaptureComparison(t, store, ctx, req, project, comparisonInput(t, "complete", "snapshot-3", two.ID, source))
	latest, err := store.ReadComparison(ctx, req, project, three.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertComparisonChanges(t, latest, map[Ref]ComparisonChangeKind{newTask: ComparisonAbsent, newComment: ComparisonNotObserved})
	assertComparisonCounts(t, db, ctx, 1, len(old.Records)+3, 3)
}

func TestComparisonReadRejectsRevokedAndCrossScopeAccess(t *testing.T) {
	db, ctx, req, project := comparisonFixture(t)
	store := NewComparisonStore(db, allowComparisonFixture)
	source := snapshotFixture()
	in := comparisonInput(t, "scoped", "snapshot-1", "", source)
	one := mustCaptureComparison(t, store, ctx, req, project, in)
	original, err := store.ReadCurrentComparison(ctx, req, project)
	if err != nil {
		t.Fatal(err)
	}
	otherReq, otherProject := createComparisonProject(t, db, req, "Second fixture project")
	assertComparisonReadError(t, store, ctx, otherReq, otherProject, one.ID, ErrComparisonNotFound)
	assertComparisonReadError(t, store, ctx, otherReq, project, one.ID, ErrComparisonDenied)
	two := mustCaptureComparison(t, store, ctx, otherReq, otherProject, in)
	other, err := store.ReadComparison(ctx, otherReq, otherProject, two.ID)
	if err != nil || comparisonRecordsByRef(other)[Ref{"task", "1"}].LocalID == comparisonRecordsByRef(original)[Ref{"task", "1"}].LocalID {
		t.Fatalf("independent LOOM project reused the local reference: %v", err)
	}
	differentSource := NewComparisonStore(db, func(ctx context.Context, tx *sql.Tx, req requestctx.Context, target ComparisonProject, action ComparisonAccess, evidence ComparisonEvidence) (ComparisonPermission, error) {
		permission, err := allowComparisonFixture(ctx, tx, req, target, action, evidence)
		permission.Source.ProjectID = "98"
		return permission, err
	})
	assertComparisonReadError(t, differentSource, ctx, req, project, one.ID, ErrComparisonNotFound)

	execComparisonSQL(t, db, ctx, `UPDATE projects.project_memberships SET role='viewer' WHERE project_id=$1 AND actor_id=$2`, project, req.ActorID)
	if got, err := store.ReadComparison(ctx, req, project, one.ID); err != nil || !reflect.DeepEqual(got, original) {
		t.Fatalf("authorized viewer read: %v", err)
	}
	requireCaptureError(t, store, ctx, req, project, in, ErrComparisonDenied)

	calls := 0
	withdrawn := NewComparisonStore(db, func(ctx context.Context, tx *sql.Tx, req requestctx.Context, target ComparisonProject, action ComparisonAccess, evidence ComparisonEvidence) (ComparisonPermission, error) {
		calls++
		if calls > 1 {
			return ComparisonPermission{}, ErrComparisonDenied
		}
		return allowComparisonFixture(ctx, tx, req, target, action, evidence)
	})
	assertComparisonReadError(t, withdrawn, ctx, req, project, one.ID, ErrComparisonDenied)
	if calls != 2 {
		t.Fatalf("expected a fresh decision before disclosing the view, got %d checks", calls)
	}

	execComparisonSQL(t, db, ctx, `UPDATE projects.project_memberships SET expires_at=clock_timestamp() WHERE project_id=$1 AND actor_id=$2`, project, req.ActorID)
	assertComparisonReadError(t, store, ctx, req, project, one.ID, ErrComparisonDenied)
	execComparisonSQL(t, db, ctx, `UPDATE projects.project_memberships SET expires_at=NULL, status='revoked' WHERE project_id=$1 AND actor_id=$2`, project, req.ActorID)
	assertComparisonReadError(t, store, ctx, req, project, one.ID, ErrComparisonDenied)
}

func TestComparisonRefusesDestructiveDowngrade(t *testing.T) {
	db, ctx, req, project := comparisonFixture(t)
	store := NewComparisonStore(db, allowComparisonFixture)
	one := mustCaptureComparison(t, store, ctx, req, project, comparisonInput(t, "initial", "snapshot-1", "", snapshotFixture()))
	versionBefore, err := goose.GetDBVersionContext(ctx, db)
	if err != nil || versionBefore < 126 {
		t.Fatalf("comparison migration missing from fixture: %d %v", versionBefore, err)
	}
	migrations, err := goose.CollectMigrations("../../migrations", 126, 125)
	if err != nil || len(migrations) != 1 || migrations[0].Version != 126 {
		t.Fatalf("cannot identify comparison migration: %v", err)
	}
	if err := migrations[0].DownContext(ctx, db); err == nil || !strings.Contains(err.Error(), "down migration refused") {
		t.Fatalf("migration did not explicitly refuse downgrade: %v", err)
	}
	if version, err := goose.GetDBVersionContext(ctx, db); err != nil || version != versionBefore {
		t.Fatalf("migration version after refused downgrade: %d %v", version, err)
	}
	if got, err := store.ReadCurrentComparison(ctx, req, project); err != nil || got.Receipt != one {
		t.Fatalf("comparison lost after refused downgrade: %v", err)
	}
}

func comparisonRecordsByRef(view ComparisonView) map[Ref]ComparisonRecord {
	records := make(map[Ref]ComparisonRecord, len(view.Records))
	for _, row := range view.Records {
		records[row.Ref] = row
	}
	return records
}

func assertComparisonPreview(t *testing.T, view ComparisonView, expected Preview) {
	t.Helper()
	rows := make([]RecordPreview, 0, len(view.Records))
	for _, row := range view.Records {
		if !comparisonIDPattern.MatchString(row.LocalID) {
			t.Fatal("view row lacks a stable local reference")
		}
		rows = append(rows, row.RecordPreview)
	}
	if !reflect.DeepEqual(rows, expected.Records) || !reflect.DeepEqual(view.Gaps, expected.Gaps) || view.SchemaVersion != expected.SchemaVersion ||
		view.Inventory != expected.Inventory || view.Source.Selection != expected.Scope.Selection {
		t.Fatal("durable projection differs from the original preview")
	}
}

func assertComparisonChanges(t *testing.T, view ComparisonView, expected map[Ref]ComparisonChangeKind) {
	t.Helper()
	changes := make(map[Ref]ComparisonChangeKind, len(view.Changes))
	for _, change := range view.Changes {
		if !comparisonIDPattern.MatchString(change.LocalID) {
			t.Fatal("change lacks its stable local reference")
		}
		changes[change.Record] = change.Kind
	}
	if len(view.Changes) != len(expected) || !reflect.DeepEqual(changes, expected) {
		t.Fatalf("changes = %+v, want %+v", changes, expected)
	}
}

func assertComparisonReadError(t *testing.T, store ComparisonStore, ctx context.Context, req requestctx.Context, project, id string, want error) {
	t.Helper()
	view, err := store.ReadComparison(ctx, req, project, id)
	if !errors.Is(err, want) || !reflect.DeepEqual(view, ComparisonView{}) {
		t.Fatalf("read disclosed a view or gave the wrong error: %v, want %v", err, want)
	}
}
