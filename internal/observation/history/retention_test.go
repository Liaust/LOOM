package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/observation"
)

func limitsAt(now time.Time) storeLimits {
	limits := defaultLimits()
	limits.now = func() time.Time { return now }
	return limits
}

func openWithLimits(t *testing.T, directory string, limits storeLimits) *Store {
	t.Helper()
	s, err := open(context.Background(), directory, limits)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func measured(id, box string, start, end time.Time, cpu uint64) observation.Observation {
	record := sample(id, "node-a", box, "service-a", start, end)
	record.Counters.CPUNanoseconds = &cpu
	return record
}

func jobResult(at time.Time) observation.Observation {
	key := observation.EvidenceRef{ID: "job-receipt", Source: observation.SourceJobReceipt}
	return observation.Observation{
		Key: key, Kind: observation.KindOutcome, Scope: observation.ScopeRef{NodeID: "node-a", BoxID: "box-a"},
		At: &at, Work: &observation.WorkRef{JobID: "job-a", AttemptID: "attempt-a"},
		Outcome: &observation.Outcome{Kind: observation.OutcomeJobResult, State: observation.OutcomeSucceeded, Evidence: key},
	}
}

func TestRotateSevenDaysKeepsReceiptsAndScopedClosedRollups(t *testing.T) {
	directory := privateDirectory(t)
	s := openTest(t, directory)
	from := exampleAt
	at := func(seconds int) time.Time { return from.Add(time.Duration(seconds) * time.Second) }
	left := measured("left", "box-a", at(0), at(10), 12)
	right := measured("right", "box-a", at(20), at(30), 7)
	cross := measured("cross-minute", "box-a", at(55), at(65), 5)
	boundary := measured("next-minute", "box-a", at(70), at(80), 9)
	other := measured("left", "box-b", at(0), at(10), 1000)
	gap := observation.Observation{
		Key: observation.EvidenceRef{Source: observation.SourceService, ID: "missing"}, Kind: observation.KindGap,
		Scope: left.Scope, ServiceID: left.ServiceID, Window: &observation.TimeRange{From: at(10), Until: at(20)},
		Gap: &observation.Gap{Reason: observation.GapCounterReset, Source: observation.SourceService},
	}
	admit(t, s, right, boundary, left, cross, left, other, jobResult(at(9)), gap)
	finish(t, s)
	s = openTest(t, directory)
	scope := observation.BoxScope("box-a")
	minute := fixtureQuery(1)
	first := readIDs(t, s, scope, minute, "", "left")
	if first.NextCursor == "" {
		t.Fatal("expected continuation before rotation")
	}
	hour := minute
	hour.Limit, hour.Until = 10, from.Add(time.Hour)
	before, err := s.ReadRollups(context.Background(), scope, hour, time.Hour)
	if err != nil || len(before.Buckets) != 0 {
		t.Fatalf("open bucket leaked into closed rollups: %+v, %v", before, err)
	}
	finish(t, s)

	// Lay the clock exactly on the hour close, seven days later, without
	// modifying host time. The cross-minute delta belongs to its hour only.
	limits := limitsAt(hour.Until.Add(observation.MaxSpan))
	s = openWithLimits(t, directory, limits)
	finish(t, s)
	s = openWithLimits(t, directory, limits)
	page := readIDs(t, s, scope, hour, "", "job-receipt", "missing")
	if !page.Truncated || len(page.Gaps) == 0 || page.Records[0].Outcome == nil || page.Records[1].Gap == nil {
		t.Fatalf("rotation lost coverage or typed evidence: %+v", page)
	}
	continued := readIDs(t, s, scope, minute, first.NextCursor, "job-receipt")
	if !continued.Truncated {
		t.Fatal("continuation hid detail expired since page one")
	}
	minutes, err := s.ReadRollups(context.Background(), scope, hour, time.Minute)
	if err != nil || len(minutes.Buckets) != 2 || !minutes.Truncated || len(minutes.Gaps) != 2 {
		t.Fatalf("expected two minute buckets, the input gap and an omitted straddler: %+v, %v", minutes, err)
	}
	assertBucket(t, minutes.Buckets[0], from, at(60), 19)
	assertBucket(t, minutes.Buckets[1], at(60), at(120), 9)
	coverage := minutes.Buckets[0]
	if coverage.Covered == nil || !coverage.Covered.Until.Equal(at(30)) || len(coverage.Gaps) != 2 ||
		!coverage.Gaps[0].Window.From.Equal(at(10)) || !coverage.Gaps[0].Window.Until.Equal(at(20)) {
		t.Fatalf("out-of-order data invented coverage: %+v", coverage)
	}
	hours, err := s.ReadRollups(context.Background(), scope, hour, time.Hour)
	if err != nil || len(hours.Buckets) != 1 || !hours.Truncated || len(hours.Gaps) != 1 ||
		!hours.Gaps[0].Window.From.Equal(at(10)) || !hours.Gaps[0].Window.Until.Equal(at(20)) {
		t.Fatalf("hour rollup: %+v, %v", hours, err)
	}
	assertBucket(t, hours.Buckets[0], from, hour.Until, 33)
	otherHour, err := s.ReadRollups(context.Background(), observation.BoxScope("box-b"), hour, time.Hour)
	if err != nil || len(otherHour.Buckets) != 1 {
		t.Fatalf("other Box rollup: %+v, %v", otherHour, err)
	}
	assertBucket(t, otherHour.Buckets[0], from, hour.Until, 1000)
	filtered := hour
	filtered.ServiceID = "other-service"
	service, err := s.ReadRollups(context.Background(), scope, filtered, time.Minute)
	if err != nil || len(service.Buckets)+len(service.Gaps) != 0 || service.Truncated {
		t.Fatalf("service filter affected completeness: %+v, %v", service, err)
	}
	cut := hour
	cut.From = cut.From.Add(time.Second)
	boundaryPage, err := s.ReadRollups(context.Background(), scope, cut, time.Hour)
	if err != nil || len(boundaryPage.Buckets) != 0 || !boundaryPage.Truncated {
		t.Fatalf("straddling aggregate returned counters beyond the query: %+v, %v", boundaryPage, err)
	}

	late := measured("late-new", "box-a", at(40), at(50), 999)
	admit(t, s, right, late, right)
	finish(t, s)
	// Roll the supplied clock backwards. The persisted cutoff still seals the
	// bucket, so old arrivals cannot recreate detail or alter the rollup.
	s = openWithLimits(t, directory, limitsAt(hour.Until))
	admit(t, s, right)
	finish(t, s)
	s = openWithLimits(t, directory, limits)
	hours, err = s.ReadRollups(context.Background(), scope, hour, time.Hour)
	if err != nil || len(hours.Buckets) != 1 {
		t.Fatalf("closed bucket disappeared: %+v, %v", hours, err)
	}
	assertBucket(t, hours.Buckets[0], from, hour.Until, 33)
	readIDs(t, s, scope, hour, "", "job-receipt", "missing")
}

func assertBucket(t *testing.T, bucket observation.TrendBucket, from, until time.Time, value uint64) {
	t.Helper()
	if !bucket.Window.From.Equal(from) || !bucket.Window.Until.Equal(until) || bucket.Counters == nil ||
		bucket.Counters.CPUNanoseconds == nil || *bucket.Counters.CPUNanoseconds != value {
		t.Fatalf("bucket = %+v, want window %s to %s with CPU %d", bucket, from, until, value)
	}
}

func TestRollupConservesUnknownAndRejectsOverlappingDeltas(t *testing.T) {
	from := exampleAt
	a := measured("a", "box-a", from, from.Add(time.Second), 42)
	b := measured("b", "box-a", from.Add(time.Second), from.Add(2*time.Second), 0)
	zero := uint64(0)
	a.Counters.ReadBytes = &zero
	var data rollupData
	data.add(locate(a), a.Counters)
	data.add(locate(b), b.Counters)
	if data.Counters == nil || data.Counters.ReadBytes != nil || *data.Counters.CPUNanoseconds != 42 ||
		len(data.Runs) != 1 || !data.Incomplete {
		t.Fatalf("deltas or coverage changed: %+v", data)
	}
	b.Window.From = from.Add(time.Second / 2)
	data.add(locate(b), b.Counters)
	if !data.Ambiguous || data.Counters != nil {
		t.Fatalf("overlapping deltas produced a total: %+v", data)
	}
}

func TestQueueLossSurvivesReopenAndCannotCrossBoxOrTime(t *testing.T) {
	directory := privateDirectory(t)
	limits := limitsAt(exampleAt.Add(time.Minute))
	limits.queue = 1
	s := openWithLimits(t, directory, limits)
	conn, err := s.writer.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	var dropped uint64
	for i := 0; i < 512; i++ {
		record := exampleSample("refused", "box-a", time.Second)
		if !s.TryRecord(record) {
			dropped++
		}
	}
	if dropped == 0 || s.Stats().Dropped != dropped {
		t.Fatalf("expected bounded refusal, got %d and %+v", dropped, s.Stats())
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	finish(t, s)
	s = openWithLimits(t, directory, limits)
	q := fixtureQuery(0)
	box := observation.BoxScope("box-a")
	page := readIDs(t, s, box, q, "", "refused")
	if len(page.Gaps) != 1 || page.Gaps[0].LostRecords == nil || *page.Gaps[0].LostRecords != dropped {
		t.Fatalf("scoped losses after reopen: %+v", page.Gaps)
	}
	other := readIDs(t, s, observation.BoxScope("box-b"), q, "")
	if len(other.Gaps) != 0 || other.Truncated {
		t.Fatalf("excluded losses affected an empty Box: %+v", other)
	}
	q.From = exampleAt.Add(1500 * time.Millisecond)
	narrow := readIDs(t, s, box, q, "", "refused")
	if len(narrow.Gaps) != 1 || narrow.Gaps[0].LostRecords != nil || !narrow.Gaps[0].Window.From.Equal(q.From) {
		t.Fatalf("narrow time cannot claim full loss count: %+v", narrow.Gaps)
	}
	finish(t, s)
	q = fixtureQuery(0)
	s = openWithLimits(t, directory, limitsAt(q.Until.Add(observation.MaxSpan)))
	finish(t, s)
	s = openWithLimits(t, directory, limitsAt(q.Until.Add(observation.MaxSpan)))
	for _, resolution := range []time.Duration{time.Minute, time.Hour} {
		rollups, err := s.ReadRollups(context.Background(), box, q, resolution)
		if err != nil || !rollups.Truncated || len(rollups.Gaps) != 1 ||
			rollups.Gaps[0].LostRecords == nil || *rollups.Gaps[0].LostRecords != dropped {
			t.Fatalf("%v rollups lost the scoped queue loss: %+v, %v", resolution, rollups, err)
		}
		excluded, err := s.ReadRollups(context.Background(), observation.BoxScope("box-b"), q, resolution)
		if err != nil || len(excluded.Gaps) != 0 || excluded.Truncated {
			t.Fatalf("%v rollups leaked queue loss across Boxes: %+v, %v", resolution, excluded, err)
		}
	}
}

func waitFor(t *testing.T, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for the history writer")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestWALStalledReaderOnlyDegradesHistoryAndRecovers(t *testing.T) {
	ctx := context.Background()
	directory := privateDirectory(t)
	limits := limitsAt(exampleAt.Add(time.Minute))
	limits.walBytes = 1
	s := openWithLimits(t, directory, limits)
	box := observation.BoxScope("box-a")
	q := fixtureQuery(0)
	admit(t, s, exampleSample("before", "box-a", 0))
	waitFor(t, func() bool {
		page, err := s.ReadRecords(ctx, box, q, "")
		return err == nil && len(page.Records) == 1
	})
	var busy, frames, checkpointed int
	if err := s.writer.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &frames, &checkpointed); err != nil || busy != 0 {
		t.Fatalf("could not establish empty WAL: %v", err)
	}
	reader, err := s.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Rollback()
	var count int
	if err := reader.QueryRow(`SELECT count(*) FROM records`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	admit(t, s, exampleSample("first-write", "box-a", time.Second))
	waitFor(t, func() bool {
		page, err := s.ReadRecords(ctx, box, q, "")
		return err == nil && len(page.Records) == 2
	})
	wal := filepath.Join(directory, databaseName+"-wal")
	before, err := os.Stat(wal)
	if err != nil || before.Size() == 0 {
		t.Fatalf("expected pinned WAL: %v", err)
	}
	admit(t, s, exampleSample("unwritten", "box-a", 2*time.Second))
	waitFor(t, func() bool { return s.Stats().WriteFailures > 0 && s.Stats().Dropped > 0 })
	after, err := os.Stat(wal)
	if err != nil || after.Size() != before.Size() {
		t.Fatalf("WAL grew behind a stalled reader: %v", err)
	}
	stalled := readIDs(t, s, box, q, "", "before", "first-write")
	if len(stalled.Gaps) != 1 || stalled.Gaps[0].Reason != observation.GapHistoryUnavailable {
		t.Fatalf("stalled checkpoint hid scoped loss: %+v", stalled.Gaps)
	}
	if err := reader.Rollback(); err != nil {
		t.Fatal(err)
	}
	admit(t, s, exampleSample("recovered", "box-a", 3*time.Second))
	finish(t, s)
	s = openWithLimits(t, directory, limits)
	recovered := readIDs(t, s, box, q, "", "before", "first-write", "recovered")
	if len(recovered.Gaps) != 1 || recovered.Gaps[0].LostRecords == nil || *recovered.Gaps[0].LostRecords != 1 {
		t.Fatalf("recovery lost the persisted count: %+v", recovered.Gaps)
	}
}

func TestQuotaAndMissingDirectoryDoNotCreateReplacementData(t *testing.T) {
	ctx := context.Background()
	directory := privateDirectory(t)
	limits := limitsAt(exampleAt.Add(time.Minute))
	limits.databaseBytes = 160 * sqlitePageSize
	s := openWithLimits(t, directory, limits)
	var pages int64
	if err := s.writer.QueryRow(`PRAGMA max_page_count`).Scan(&pages); err != nil || pages != 160 {
		t.Fatalf("SQLite page cap = %d, %v", pages, err)
	}
	for batch := 0; batch < 24 && s.Stats().WriteFailures == 0; batch++ {
		for record := range batchSize {
			id := fmt.Sprintf("record-%d-%d", batch, record)
			admit(t, s, measured(id+strings.Repeat("x", 220), "box-a", exampleAt, exampleAt.Add(time.Second), 1))
		}
		want := (batch + 1) * batchSize
		waitFor(t, func() bool {
			var have int
			return s.Stats().WriteFailures > 0 ||
				(s.reader.QueryRow(`SELECT count(*) FROM records`).Scan(&have) == nil && have == want)
		})
	}
	waitFor(t, func() bool { return s.Stats().WriteFailures > 0 })
	page, err := s.ReadRecords(ctx, observation.BoxScope("box-a"), fixtureQuery(0), "")
	if err != nil || len(page.Records) == 0 {
		t.Fatalf("quota refusal damaged readable history: %+v, %v", page, err)
	}
	if info, err := os.Stat(filepath.Join(directory, databaseName)); err != nil || info.Size() > limits.databaseBytes {
		t.Fatalf("database exceeded quota: %v", err)
	}
	moved := directory + "-moved"
	if err := os.Rename(directory, moved); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadRecords(ctx, observation.BoxScope("box-a"), fixtureQuery(0), ""); !errors.Is(err, observation.ErrHistoryUnavailable) {
		t.Fatalf("missing store: %v", err)
	}
	if _, err := Open(ctx, directory); !errors.Is(err, observation.ErrHistoryUnavailable) {
		t.Fatalf("missing directory: %v", err)
	}
	if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing directory was recreated: %v", err)
	}
}

func TestMigrateV1KeepsEvidenceAndKey(t *testing.T) {
	ctx := context.Background()
	directory := privateDirectory(t)
	file, err := lockDatabase(directory)
	if err != nil {
		t.Fatal(err)
	}
	db, err := openPool(file.path, 1, false, databaseBudget)
	if err != nil {
		file.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close(); file.Close() })
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	key := []byte(strings.Repeat("k", 32))
	if _, err := db.Exec(fmt.Sprintf(`INSERT INTO history_meta (id,cursor_key) VALUES (1,?); PRAGMA application_id=%d; PRAGMA user_version=1`, applicationID), key); err != nil {
		t.Fatal(err)
	}
	record := exampleSample("already-stored", "box-a", 0)
	payload, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO records (node,box,source,evidence,kind,job,service,start_ns,end_ns,payload) VALUES (?,?,?,?,?,?,?,?,?,?)`,
		record.Scope.NodeID, record.Scope.BoxID, record.Key.Source, record.Key.ID, record.Kind, "", record.ServiceID,
		record.Window.From.UnixNano(), record.Window.Until.UnixNano(), payload); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(db.Close(), file.Close()); err != nil {
		t.Fatal(err)
	}
	s := openTest(t, directory)
	readIDs(t, s, observation.BoxScope("box-a"), fixtureQuery(0), "", "already-stored")
	var got []byte
	var retires int64
	if err := s.reader.QueryRowContext(ctx, `SELECT cursor_key, retire_ns FROM history_meta JOIN records`).Scan(&got, &retires); err != nil ||
		string(got) != string(key) || retires != record.Window.Until.Add(observation.MaxSpan).UnixNano() {
		t.Fatalf("migration changed the cursor key or expiry: %v", err)
	}
}
