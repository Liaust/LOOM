package projectplanning

import (
	"context"
	"database/sql"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/events"
	"loom.local/loom/internal/projects"
	"loom.local/loom/internal/requestctx"
	"loom.local/loom/internal/testpg"
)

func TestComparisonCaptureAndReplay(t *testing.T) {
	db, ctx, req, project := comparisonFixture(t)
	store := NewComparisonStore(db, allowComparisonFixture)
	source := snapshotFixture()
	first := comparisonInput(t, "first", "snapshot-1", "", source)
	one := mustCaptureComparison(t, store, ctx, req, project, first)
	source.Records[1].Archived = pointer(false)
	second := comparisonInput(t, "second", "snapshot-2", one.ID, source)
	two := mustCaptureComparison(t, store, ctx, req, project, second)
	if one.ID == two.ID || one.EventID != "" || two.EventID != "" || two.PreviousID != one.ID || two.CapturedAt.Before(one.CapturedAt) {
		t.Fatalf("bad receipts: %+v %+v", one, two)
	}
	if replay := mustCaptureComparison(t, store, ctx, req, project, first); replay != one {
		t.Fatalf("replay changed the original receipt: %+v", replay)
	}
	changed := first
	changed.Snapshot = second.Snapshot
	requireCaptureError(t, store, ctx, req, project, changed, ErrComparisonKeyReuse)
	changed = first
	changed.ExpectedHead = two.ID
	requireCaptureError(t, store, ctx, req, project, changed, ErrComparisonKeyReuse)
	requireCaptureError(t, store, ctx, req, project, comparisonInput(t, "duplicate", "snapshot-1", two.ID, source), ErrComparisonRevisionUsed)
	requireCaptureError(t, store, ctx, req, project, comparisonInput(t, "stale", "snapshot-3", one.ID, source), ErrComparisonStaleHead)

	var head string
	if err := db.QueryRowContext(ctx, `SELECT comparison_id FROM projects.planning_comparisons ORDER BY ordinal DESC LIMIT 1`).Scan(&head); err != nil || head != two.ID {
		t.Fatalf("replay or conflict moved the head: %s %v", head, err)
	}
	assertComparisonCounts(t, db, ctx, 1, len(source.Records), 2)
	var captureTime time.Time
	var actor, node string
	if err := db.QueryRowContext(ctx, `SELECT actor_id, node_id, captured_at FROM projects.planning_comparisons WHERE comparison_id=$1`, two.ID).
		Scan(&actor, &node, &captureTime); err != nil || actor != req.ActorID || node != req.OriginNodeID || !captureTime.Equal(two.CapturedAt) {
		t.Fatalf("unexpected owner evidence: %v", err)
	}
	for _, stmt := range []string{
		`UPDATE projects.planning_comparisons SET captured_at=clock_timestamp()`,
		`DELETE FROM projects.planning_comparison_refs`,
		`TRUNCATE projects.planning_comparisons`,
		`UPDATE projects.planning_comparison_sources SET source_project_id='99'`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err == nil {
			t.Fatalf("immutable history accepted %q", stmt)
		}
	}
}

func TestComparisonDeniesScopeAndUnverifiedCoverage(t *testing.T) {
	db, ctx, req, project := comparisonFixture(t)
	store := NewComparisonStore(db, allowComparisonFixture)
	source := snapshotFixture()
	in := comparisonInput(t, "scoped", "snapshot-1", "", source)

	wrong := req
	wrong.ScopeKey = "fixture-outside-scope"
	requireCaptureError(t, store, ctx, wrong, project, in, ErrComparisonDenied)
	requireCaptureError(t, store, t.Context(), req, project, in, ErrComparisonDenied)
	otherReq, otherProject := createComparisonProject(t, db, req, "Second fixture project")
	requireCaptureError(t, store, ctx, req, otherProject, in, ErrComparisonDenied)
	requireCaptureError(t, store, ctx, otherReq, project, in, ErrComparisonDenied)

	for _, alter := range []func(*ComparisonPermission){
		func(p *ComparisonPermission) { p.Source.AccountKind = "company" },
		func(p *ComparisonPermission) { p.Source.BoxID = "box_other" },
		func(p *ComparisonPermission) { p.Source.Provider = "other" },
	} {
		mismatch := NewComparisonStore(db, func(ctx context.Context, tx *sql.Tx, req requestctx.Context, target ComparisonProject, action ComparisonAccess, evidence ComparisonEvidence) (ComparisonPermission, error) {
			p, err := allowComparisonFixture(ctx, tx, req, target, action, evidence)
			alter(&p)
			return p, err
		})
		requireCaptureError(t, mismatch, ctx, req, project, in, ErrComparisonDenied)
	}
	source.Scope.ProjectID = "987"
	requireCaptureError(t, store, ctx, req, project, comparisonInput(t, "foreign", "snapshot-1", "", source), ErrInconsistent)

	unverified := NewComparisonStore(db, func(ctx context.Context, tx *sql.Tx, req requestctx.Context, target ComparisonProject, action ComparisonAccess, evidence ComparisonEvidence) (ComparisonPermission, error) {
		p, err := allowComparisonFixture(ctx, tx, req, target, action, evidence)
		p.CoverageVerified = false
		return p, err
	})
	requireCaptureError(t, unverified, ctx, req, project, in, ErrComparisonCoverage)
	source = snapshotFixture()
	source.Inventory = "partial"
	requireCaptureError(t, unverified, ctx, req, project, comparisonInput(t, "partial", "snapshot-1", "", source), ErrComparisonCoverage)
	source.Inventory = "unavailable"
	requireCaptureError(t, store, ctx, req, project, comparisonInput(t, "unavailable", "snapshot-1", "", source), ErrComparisonCoverage)
	assertComparisonCounts(t, db, ctx, 0, 0, 0)

	mustCaptureComparison(t, store, ctx, req, project, in)
	execComparisonSQL(t, db, ctx, `UPDATE projects.project_memberships SET status='revoked' WHERE project_id=$1 AND actor_id=$2`, project, req.ActorID)
	requireCaptureError(t, store, ctx, req, project, in, ErrComparisonDenied)
}

func TestComparisonRollsBackWhenReceiptFails(t *testing.T) {
	db, ctx, req, project := comparisonFixture(t)
	store := NewComparisonStore(db, allowComparisonFixture)
	in := comparisonInput(t, "audit", "snapshot-1", "", snapshotFixture())
	execComparisonSQL(t, db, ctx, `ALTER TABLE projects.planning_comparisons ADD CONSTRAINT fixture_reject_comparison CHECK (ordinal > 1)`)
	requireCaptureError(t, store, ctx, req, project, in, ErrComparisonStore)
	assertComparisonCounts(t, db, ctx, 0, 0, 0)
	execComparisonSQL(t, db, ctx, `ALTER TABLE projects.planning_comparisons DROP CONSTRAINT fixture_reject_comparison`)
	mustCaptureComparison(t, store, ctx, req, project, in)
	assertComparisonCounts(t, db, ctx, 1, len(snapshotFixture().Records), 1)
}

func TestComparisonConcurrentCaptureAndRecheck(t *testing.T) {
	db, ctx, req, project := comparisonFixture(t)
	store := NewComparisonStore(db, allowComparisonFixture)
	source := snapshotFixture()
	first := comparisonInput(t, "concurrent-key", "snapshot-1", "", source)
	type result struct {
		receipt ComparisonReceipt
		err     error
	}
	run := func(store ComparisonStore, in CaptureComparisonInput) result {
		receipt, err := store.CaptureComparison(ctx, req, project, in)
		return result{receipt, err}
	}
	for _, same := range []bool{true, false} {
		left, right := first, first
		if !same {
			var head string
			if err := db.QueryRowContext(ctx, `SELECT comparison_id FROM projects.planning_comparisons WHERE ordinal=1`).Scan(&head); err != nil {
				t.Fatal(err)
			}
			left = comparisonInput(t, "left", "snapshot-2a", head, source)
			right = comparisonInput(t, "right", "snapshot-2b", head, source)
		}
		results := make(chan result, 2)
		go func() { results <- run(store, left) }()
		go func() { results <- run(store, right) }()
		a, b := <-results, <-results
		if same {
			if a.err != nil || b.err != nil || a.receipt.ID == "" || a.receipt != b.receipt {
				t.Fatalf("concurrent retry diverged: %+v %+v", a, b)
			}
		} else if !((a.err == nil && errors.Is(b.err, ErrComparisonStaleHead)) || (b.err == nil && errors.Is(a.err, ErrComparisonStaleHead))) {
			t.Fatalf("competing captures did not select one winner: %+v %+v", a, b)
		}
	}
	assertComparisonCounts(t, db, ctx, 1, len(source.Records), 2)

	// Hold the same source lock until the request reaches its first approved
	// decision. Withdraw the selection policy before releasing the waiter.
	gate, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback()
	key := string(jsonFixture(t, []any{fixtureSelection.BoxID, req.ScopeID, project, "basecamp", "personal", fixtureSelection.AccountID, fixtureSelection.ProjectID}))
	if _, err := gate.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('loom:planning-comparison:' || $1, 0))`, key); err != nil {
		t.Fatal(err)
	}
	entered := make(chan int, 1)
	var calls atomic.Int32
	var withdrawn atomic.Bool
	checked := NewComparisonStore(db, func(ctx context.Context, tx *sql.Tx, req requestctx.Context, target ComparisonProject, action ComparisonAccess, evidence ComparisonEvidence) (ComparisonPermission, error) {
		if calls.Add(1) == 1 {
			var pid int
			if err := tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
				return ComparisonPermission{}, err
			}
			entered <- pid
			return allowComparisonFixture(ctx, tx, req, target, action, evidence)
		}
		if withdrawn.Load() {
			return ComparisonPermission{}, ErrComparisonDenied
		}
		return allowComparisonFixture(ctx, tx, req, target, action, evidence)
	})
	waiter := make(chan result, 1)
	go func() { waiter <- run(checked, first) }()
	var pid int
	select {
	case pid = <-entered:
	case early := <-waiter:
		t.Fatalf("capture never reached the authorization check: %v", early.err)
	case <-time.After(5 * time.Second):
		t.Fatal("capture never reached the authorization check")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		var waiting bool
		if err := gate.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE pid=$1 AND locktype='advisory' AND NOT granted)`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("capture did not wait for the comparison lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
	withdrawn.Store(true)
	if err := gate.Commit(); err != nil {
		t.Fatal(err)
	}
	out := <-waiter
	if !errors.Is(out.err, ErrComparisonDenied) || out.receipt != (ComparisonReceipt{}) || calls.Load() < 2 {
		t.Fatalf("replay exposed a receipt after policy withdrawal: %+v", out)
	}
	assertComparisonCounts(t, db, ctx, 1, len(source.Records), 2)
}

func comparisonFixture(t *testing.T) (*sql.DB, context.Context, requestctx.Context, string) {
	t.Helper()
	db, req := testpg.New(t)
	ctx := boxregistry.WithSelection(t.Context(), boxregistry.ResolvedSelection{Origin: "explicit", BoxIDs: []string{fixtureSelection.BoxID}})
	req, project := createComparisonProject(t, db, req, "Synthetic planning comparison")
	return db, ctx, req, project
}

func createComparisonProject(t *testing.T, db *sql.DB, req requestctx.Context, name string) (requestctx.Context, string) {
	t.Helper()
	owner, err := requestctx.ResolveBootstrap(t.Context(), db, "fixture-correlation")
	if err != nil {
		t.Fatal(err)
	}
	created, err := projects.NewService(db).CreateProject(t.Context(), owner, projects.CreateInput{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	project := created.Project.Project
	execComparisonSQL(t, db, t.Context(), `UPDATE projects.projects SET metadata=metadata||jsonb_build_object('home_box_id',$1::text) WHERE project_id=$2`, fixtureSelection.BoxID, project.ProjectID)
	req.ScopeID, req.ScopeKey = project.ProjectScopeID, ""
	return req, project.ProjectID
}

func allowComparisonFixture(_ context.Context, _ *sql.Tx, _ requestctx.Context, _ ComparisonProject, _ ComparisonAccess, _ ComparisonEvidence) (ComparisonPermission, error) {
	return ComparisonPermission{Source: ComparisonSource{fixtureSelection, "basecamp", "personal"}, CoverageVerified: true}, nil
}

func comparisonInput(t *testing.T, key, revision, head string, source snapshot) CaptureComparisonInput {
	t.Helper()
	return CaptureComparisonInput{RequestKey: key, SourceRevision: revision, ExpectedHead: head, Snapshot: jsonFixture(t, source)}
}

func mustCaptureComparison(t *testing.T, store ComparisonStore, ctx context.Context, req requestctx.Context, project string, in CaptureComparisonInput) ComparisonReceipt {
	t.Helper()
	receipt, err := store.CaptureComparison(ctx, req, project, in)
	if err != nil || receipt.ID == "" || receipt.CapturedAt.IsZero() {
		t.Fatalf("capture=%+v error=%v", receipt, err)
	}
	return receipt
}

func requireCaptureError(t *testing.T, store ComparisonStore, ctx context.Context, req requestctx.Context, project string, in CaptureComparisonInput, want error) {
	t.Helper()
	receipt, err := store.CaptureComparison(ctx, req, project, in)
	if receipt != (ComparisonReceipt{}) || !errors.Is(err, want) {
		t.Fatalf("capture=%+v error=%v, want %v", receipt, err, want)
	}
}

func execComparisonSQL(t *testing.T, db *sql.DB, ctx context.Context, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(ctx, query, args...); err != nil {
		t.Fatal(err)
	}
}

func assertComparisonCounts(t *testing.T, db *sql.DB, ctx context.Context, sources, refs, comparisons int) {
	t.Helper()
	var counts [4]int
	if err := db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM projects.planning_comparison_sources),
		(SELECT count(*) FROM projects.planning_comparison_refs),
		(SELECT count(*) FROM projects.planning_comparisons),
		(SELECT count(*) FROM events.events WHERE event_type=$1)`, events.TypeProjectComparisonCaptured).
		Scan(&counts[0], &counts[1], &counts[2], &counts[3]); err != nil {
		t.Fatal(err)
	}
	if want := [4]int{sources, refs, comparisons, 0}; counts != want {
		t.Fatalf("sources, refs, receipts and events = %v, want %v", counts, want)
	}
}
