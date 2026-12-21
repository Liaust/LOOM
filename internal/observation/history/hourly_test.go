package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"loom.local/loom/internal/observation"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

func TestHourlyRetentionKeepsOnlyStableHostSeries(t *testing.T) {
	dir := privateDirectory(t)
	from, until := exampleAt, exampleAt.Add(time.Hour)
	host := sample("host", "node-a", "", "", from, until)
	service := sample("daemon", "node-a", "", daemonHourlyService, from, until)
	unregistered := sample("other-service", "node-a", "", "session-example", from, until)
	boxed := sample("boxed-service", "node-a", "box-a", daemonHourlyService, from, until)
	other := sample("other-host", "node-b", "", "", from, until)
	process := sample("process", "node-a", "", daemonHourlyService, from, until)
	process.Kind, process.Key.Source = observation.KindProcessSample, observation.SourceProcess
	process.Process = &observation.ProcessRef{
		NodeID: "node-a", BootID: "boot-example", PID: 234, StartTicks: 7, ServiceInvocationID: "invocation-example",
	}
	lifetime := sample("lifetime", "node-a", "box-a", "", from, until)
	lifetime.Kind, lifetime.Key.Source = observation.KindProcessLifetime, observation.SourceProcess
	lifetime.Work = &observation.WorkRef{JobID: "job-a", AttemptID: "attempt-a", SessionID: "session-example"}
	for i, record := range []*observation.Observation{&host, &service, &unregistered, &boxed, &other, &process, &lifetime} {
		value := uint64(i + 1)
		record.Counters.CPUNanoseconds = &value
	}

	s := openWithLimits(t, dir, limitsAt(until))
	admit(t, s, host, service, unregistered, boxed, other, process, lifetime, jobResult(from))
	finish(t, s)
	s = openWithLimits(t, dir, limitsAt(until.Add(observation.MaxSpan)))
	finish(t, s)
	s = openWithLimits(t, dir, limitsAt(until.Add(30*24*time.Hour)))
	node := observation.HostScope("node-a")
	box := observation.BoxScope("box-a")
	q := observation.Query{TimeRange: observation.TimeRange{From: from, Until: until}}
	short := hourlyPage(t, s, node, q)
	if len(short.Buckets) != 4 {
		t.Fatalf("short history lost a series: %+v", short.Buckets)
	}
	job := q
	job.JobID = "job-a"
	shortJob := hourlyPage(t, s, box, job)
	if len(shortJob.Buckets) != 1 || shortJob.Buckets[0].Work == nil || shortJob.Buckets[0].Work.AttemptID != "attempt-a" {
		t.Fatalf("short job filter lost owned evidence: %+v", shortJob)
	}
	readIDs(t, s, box, job, "", "job-receipt")
	finish(t, s)

	s = openWithLimits(t, dir, limitsAt(until.Add(longRetention+time.Minute)))
	finish(t, s)
	s = openWithLimits(t, dir, limitsAt(until.Add(longRetention+time.Minute)))
	page := hourlyPage(t, s, node, q)
	if len(page.Buckets) != 2 {
		t.Fatalf("expected separate host and service buckets: %+v", page)
	}
	assertPastCoverageUnknown(t, page, from, until)
	assertBucket(t, page.Buckets[0], from, until, 1)
	assertBucket(t, page.Buckets[1], from, until, 2)
	if page.Buckets[0].Kind != observation.KindHostSample || page.Buckets[1].Kind != observation.KindServiceSample ||
		page.Buckets[1].ServiceID != daemonHourlyService || page.Buckets[1].Work != nil || page.Buckets[1].Process != nil {
		t.Fatalf("long-term evidence carried the wrong dimensions: %+v", page.Buckets)
	}
	if found := hourlyPage(t, s, box, q); len(found.Buckets) != 0 {
		t.Fatalf("host trends escaped to a Box: %+v", found)
	}
	filtered := q
	filtered.ServiceID = daemonHourlyService
	if found := hourlyPage(t, s, node, filtered); len(found.Buckets) != 1 || found.Buckets[0].ServiceID != daemonHourlyService {
		t.Fatalf("service filter leaked unrelated trends: %+v", found)
	}
	if found := hourlyPage(t, s, node, job); len(found.Buckets) != 0 {
		t.Fatalf("long-term data acquired a job association: %+v", found)
	}
	var stable, old int
	if err := s.reader.QueryRow(`SELECT (SELECT count(*) FROM hourly_rollups), (SELECT count(*) FROM rollups)`).Scan(&stable, &old); err != nil ||
		stable != 3 || old != 0 {
		t.Fatalf("stable/short physical row counts = %d/%d, %v", stable, old, err)
	}
}

func hourlyPage(t *testing.T, s *Store, scope observation.Scope, q observation.Query) RollupPage {
	t.Helper()
	page, err := s.ReadRollups(context.Background(), scope, q, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return page
}

func TestMigrateHourlyFromV2KeepsPartialLegacyHourShort(t *testing.T) {
	ctx := context.Background()
	dir := privateDirectory(t)
	from := exampleAt
	first := sample("old", "node-a", "", "", from, from.Add(30*time.Minute))
	second := sample("still-raw", "node-a", "", "", from.Add(30*time.Minute), from.Add(time.Hour))
	third := sample("next-hour", "node-a", "", "", from.Add(time.Hour), from.Add(2*time.Hour))
	cpu := uint64(7)
	for _, record := range []*observation.Observation{&first, &second, &third} {
		record.Counters.CPUNanoseconds = &cpu
	}
	key := seedV2History(t, dir, first, second, third)
	until := from.Add(2 * time.Hour)
	s := openWithLimits(t, dir, limitsAt(until.Add(observation.MaxSpan)))
	finish(t, s)
	s = openWithLimits(t, dir, limitsAt(until.Add(observation.MaxSpan)))
	q := observation.Query{TimeRange: observation.TimeRange{From: from, Until: until}}
	node := observation.HostScope("node-a")
	page := hourlyPage(t, s, node, q)
	if len(page.Buckets) != 2 {
		t.Fatalf("missing or duplicate migration buckets: %+v", page)
	}
	assertBucket(t, page.Buckets[0], from, from.Add(time.Hour), 14)
	assertBucket(t, page.Buckets[1], from.Add(time.Hour), until, 7)
	var gotKey []byte
	var hourlyFrom int64
	if err := s.reader.QueryRowContext(ctx, `SELECT cursor_key, hourly_from FROM history_meta`).Scan(&gotKey, &hourlyFrom); err != nil ||
		string(gotKey) != string(key) || hourlyFrom != from.Add(time.Hour).UnixNano() {
		t.Fatalf("migration lost cursor or hour boundary: %v", err)
	}
	finish(t, s)
	s = openWithLimits(t, dir, limitsAt(until.Add(longRetention+time.Minute)))
	page = hourlyPage(t, s, node, q)
	if len(page.Buckets) != 1 {
		t.Fatalf("legacy aggregate received extended retention: %+v", page)
	}
	assertBucket(t, page.Buckets[0], from.Add(time.Hour), until, 7)
	assertPastCoverageUnknown(t, page, from, until)
}

func TestMigrateHourlyRollsBackOnConflictingSchema(t *testing.T) {
	ctx := context.Background()
	dir := privateDirectory(t)
	from, until := exampleAt, exampleAt.Add(time.Hour)
	rolled := sample("already-rolled", "node-a", "", "", from, until)
	key := seedV2History(t, dir, rolled)
	path := filepath.Join(dir, databaseName)
	db, err := openPool(path, 1, false, databaseBudget)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE hourly_rollups (conflicting TEXT)`); err != nil {
		t.Fatal(err)
	}
	if s, err := open(ctx, dir, limitsAt(until)); !errors.Is(err, observation.ErrHistoryUnavailable) {
		if s != nil {
			_ = s.Close()
		}
		t.Fatalf("expected the incompatible upgrade to fail: %v", err)
	}
	var version, partialColumns, buckets int
	var gotKey []byte
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 2 {
		t.Fatalf("failed upgrade changed the v2 schema version: %d, %v", version, err)
	}
	if err := db.QueryRow(`SELECT cursor_key, (SELECT count(*) FROM rollups),
		(SELECT count(*) FROM pragma_table_info('history_meta') WHERE name='hourly_from') FROM history_meta`).
		Scan(&gotKey, &buckets, &partialColumns); err != nil || string(gotKey) != string(key) || buckets != 1 || partialColumns != 0 {
		t.Fatalf("failed upgrade mutated earlier history: %v", err)
	}
	if _, err := db.Exec(`DROP TABLE hourly_rollups`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s := openWithLimits(t, dir, limitsAt(until))
	q := observation.Query{TimeRange: observation.TimeRange{From: from, Until: until}}
	page := hourlyPage(t, s, observation.HostScope("node-a"), q)
	if len(page.Buckets) != 1 {
		t.Fatalf("retry lost the existing bucket: %+v", page)
	}
	assertBucket(t, page.Buckets[0], from, until, 0)
	if err := s.reader.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 3 {
		t.Fatalf("successful retry schema version = %d, %v", version, err)
	}
}

func seedV2History(t *testing.T, dir string, rolled observation.Observation, pending ...observation.Observation) []byte {
	t.Helper()
	ctx := context.Background()
	file, err := lockDatabase(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	db, err := openPool(filepath.Join(dir, databaseName), 1, false, databaseBudget)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(schema); err != nil {
		t.Fatal(err)
	}
	key := []byte(strings.Repeat("x", 32))
	if _, err := tx.Exec(fmt.Sprintf(`INSERT INTO history_meta (id,cursor_key) VALUES (1,?); PRAGMA application_id=%d`, applicationID), key); err != nil {
		t.Fatal(err)
	}
	if err := migrateRetention(ctx, tx); err != nil {
		t.Fatal(err)
	}
	sealed := rolled.Window.Until.UnixNano()
	if _, err := tx.Exec(`UPDATE history_meta SET detail_before=?, closed_before=?`, sealed, sealed); err != nil {
		t.Fatal(err)
	}
	start := rolled.Window.From.UnixNano()
	if err := mergeRollup(ctx, tx, rolled, locate(rolled), time.Hour, start, shiftTime(start, time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, sample := range pending {
		loc := locate(sample)
		payload, err := json.Marshal(sample)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(insertRecord, loc.scope.NodeID, loc.scope.BoxID, sample.Key.Source, sample.Key.ID, sample.Kind,
			loc.job, loc.service, loc.start, loc.end, payload, shiftTime(eventEdge(loc), observation.MaxSpan)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteAt([]byte{1}, 0); err != nil {
		t.Fatal(err)
	}
	return key
}

func assertPastCoverageUnknown(t *testing.T, page RollupPage, from, until time.Time) {
	t.Helper()
	if !page.Truncated || len(page.Gaps) != 1 || page.Gaps[0].Reason != observation.GapHistoryUnavailable ||
		!page.Gaps[0].Window.From.Equal(from) || !page.Gaps[0].Window.Until.Equal(until) {
		t.Fatalf("expired provenance appeared complete: %+v", page)
	}
}

func TestHourlyDelayedRotationAndIdleExpiry(t *testing.T) {
	dir := privateDirectory(t)
	from, until := exampleAt, exampleAt.Add(time.Hour)
	left := sample("left", "node-a", "", "", from, from.Add(15*time.Minute))
	right := sample("right", "node-a", "", "", from.Add(30*time.Minute), until)
	value := uint64(5)
	left.Counters.CPUNanoseconds, right.Counters.CPUNanoseconds = &value, &value
	s := openWithLimits(t, dir, limitsAt(until))
	admit(t, s, left, right, jobResult(from))
	finish(t, s)

	// No rotation occurred for months. The original host input still
	// supplies the eligible hour, including the hole between samples.
	muchLater := until.Add(200 * 24 * time.Hour)
	s = openWithLimits(t, dir, limitsAt(muchLater))
	finish(t, s)
	ctx := context.Background()
	q := observation.Query{TimeRange: observation.TimeRange{From: from, Until: until}}
	scope := observation.HostScope("node-a")
	cutoff := until.Add(hourlyRetention)
	var now atomic.Int64
	now.Store(cutoff.UnixNano())
	limits := defaultLimits()
	limits.now = func() time.Time { return utcNano(now.Load()) }
	s = openWithLimits(t, dir, limits)
	page := hourlyPage(t, s, scope, q)
	if len(page.Buckets) != 1 || len(page.Buckets[0].Gaps) != 1 {
		t.Fatalf("delayed rotation lost the remaining data or hid the hole: %+v", page)
	}
	assertBucket(t, page.Buckets[0], from, until, 10)
	hole := page.Buckets[0].Gaps[0].Window
	if !hole.From.Equal(from.Add(15*time.Minute)) || !hole.Until.Equal(from.Add(30*time.Minute)) {
		t.Fatalf("coverage filled a hole: %+v", hole)
	}
	assertPastCoverageUnknown(t, page, from, until)
	minute, err := s.ReadRollups(ctx, scope, q, time.Minute)
	if err != nil || len(minute.Buckets) != 0 {
		t.Fatalf("delayed rotation recreated expired minute data: %+v, %v", minute, err)
	}
	assertPastCoverageUnknown(t, minute, from, until)
	readIDs(t, s, observation.BoxScope("box-a"), q, "")

	// The existing idle writer tick prunes the hour without ingest or Close.
	now.Store(cutoff.Add(2 * time.Minute).UnixNano())
	waitFor(t, func() bool {
		var rows int
		return s.reader.QueryRow(`SELECT count(*) FROM hourly_rollups`).Scan(&rows) == nil && rows == 0
	})
	page = hourlyPage(t, s, scope, q)
	if len(page.Buckets) != 0 {
		t.Fatalf("expired hour was still readable: %+v", page)
	}
	assertPastCoverageUnknown(t, page, from, until)
}

func TestHourlyExpiryBatchesUseRangeIndex(t *testing.T) {
	ctx := context.Background()
	now := exampleAt.Add(hourlyRetention + time.Hour)
	s := openWithLimits(t, privateDirectory(t), limitsAt(now))
	// Put the write connection exclusively in this test through Commit.
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	const retained = 4000
	const expired = rotationBatch + 3
	if _, err := tx.Exec(`WITH RECURSIVE seq(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM seq WHERE i+1 < ?)
		INSERT INTO hourly_rollups (node,service,start_ns,end_ns,data) SELECT 'node-a','',?+i*?,?+(i+1)*?,'{}' FROM seq`,
		retained+expired, exampleAt.Add(-expired*time.Hour).UnixNano(), int64(time.Hour),
		exampleAt.Add(-expired*time.Hour).UnixNano(), int64(time.Hour)); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(`EXPLAIN QUERY PLAN `+expireHourly, now.Add(-hourlyRetention).UnixNano(), rotationBatch)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var indexed bool
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		indexed = indexed || (strings.Contains(detail, "SEARCH hourly_rollups") &&
			strings.Contains(detail, "hourly_rollups_retire (end_ns<?)"))
		if strings.Contains(detail, "SCAN hourly_rollups") {
			t.Fatalf("hourly expiry plan scans the retained history: %s", detail)
		}
	}
	if err := rows.Err(); err != nil || !indexed {
		t.Fatalf("hourly expiry failed to use an indexed range: %v", err)
	}
	for i, want := range []int{retained + expired - rotationBatch, retained} {
		more, err := pruneHourly(ctx, tx, now.Add(-hourlyRetention).UnixNano())
		var count int
		if err != nil || more != (i == 0) {
			t.Fatalf("expiry batch %d: more = %v, %v", i, more, err)
		}
		if err := tx.QueryRow(`SELECT count(*) FROM hourly_rollups`).Scan(&count); err != nil || count != want {
			t.Fatalf("expiry batch %d left %d rows, want %d: %v", i, count, want, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestHourlyQuotaFallbackReportsBothResolutions(t *testing.T) {
	ctx := context.Background()
	dir := privateDirectory(t)
	from, until := exampleAt, exampleAt.Add(time.Hour)
	s := openWithLimits(t, dir, limitsAt(until))
	admit(t, s, sample("full", "node-a", "", "", from, from.Add(time.Minute)))
	finish(t, s)
	s = openWithLimits(t, dir, limitsAt(until))
	// Force SQLite itself to report FULL on an hourly write. The reserved
	// pages can still record scoped omissions after the failed transaction.
	if _, err := s.writer.Exec(`CREATE TABLE pressure_fixture (data BLOB);
		CREATE TRIGGER pressure_on_hour BEFORE INSERT ON hourly_rollups BEGIN
			INSERT INTO pressure_fixture VALUES (zeroblob(65536));
		END`); err != nil {
		t.Fatal(err)
	}
	var pages int
	if err := s.writer.QueryRow(`PRAGMA page_count`).Scan(&pages); err != nil {
		t.Fatal(err)
	}
	if _, err := s.writer.Exec(fmt.Sprintf(`PRAGMA max_page_count=%d`, pages)); err != nil {
		t.Fatal(err)
	}
	cutoff := until.Add(observation.MaxSpan)
	_, err := s.rotateBatch(ctx, cutoff, true)
	var full *sqlite.Error
	if !errors.As(err, &full) || full.Code()&0xff != sqlite3.SQLITE_FULL {
		t.Fatalf("fixture failed to reach SQLite FULL: %v", err)
	}
	q := observation.Query{TimeRange: observation.TimeRange{From: from, Until: until}}
	node := observation.HostScope("node-a")
	readIDs(t, s, node, q, "", "full")
	if _, err := s.rotate(ctx, cutoff); err != nil {
		t.Fatal(err)
	}
	readIDs(t, s, node, q, "")
	for _, resolution := range []time.Duration{time.Minute, time.Hour} {
		page, err := s.ReadRollups(ctx, node, q, resolution)
		if err != nil || len(page.Buckets) != 0 || !page.Truncated || len(page.Gaps) != 1 ||
			page.Gaps[0].Reason != observation.GapPartialCoverage || !page.Gaps[0].Window.Until.Equal(from.Add(time.Minute)) {
			t.Fatalf("quota fallback hid %v coverage: %+v, %v", resolution, page, err)
		}
	}
}
