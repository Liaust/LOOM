package history

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/observation"
)

func TestHistoryActivityHostBoundarySeek(t *testing.T) {
	const period = 5 * time.Second
	const earlier = 6 * time.Hour
	const incident = 10 * time.Minute
	ctx := context.Background()
	dir := privateDirectory(t)
	s := openTest(t, dir)
	// Match a populated v3 store written before the additive index existed.
	if _, err := s.writer.Exec(`DROP INDEX ` + activityOverlapIndex); err != nil {
		t.Fatal(err)
	}

	left := exampleAt.Add(earlier)
	q := observation.Query{TimeRange: observation.TimeRange{From: left, Until: left.Add(incident)}}
	scope := observation.HostScope("node-a")
	services := []string{"", "core", "database", "portal", "runner", "search", "storage"}
	hole := left.Add(2 * period)
	var records, inside []observation.Observation
	for tick := range int((earlier+incident)/period) + 1 {
		at := exampleAt.Add(time.Duration(tick) * period)
		for i, service := range services {
			if at.Equal(hole) && service == "storage" {
				continue
			}
			record := sample(fmt.Sprintf("sample-%d-%d", tick, i), "node-a", "", service, at, at.Add(period))
			records = append(records, record)
			if q.Contains(at) {
				inside = append(inside, record)
			}
		}
	}
	oldest := sample("longest", "node-a", "", "storage", utcNano(math.MinInt64), left.Add(period))
	exactLong := sample("split-plus-one", "node-a", "", "storage", left.Add(-time.Minute), left.Add(time.Nanosecond))
	exactShort := sample("split", "node-a", "", "storage", left.Add(-time.Minute+time.Nanosecond), left.Add(time.Nanosecond))
	recentLong := sample("recent-long", "node-a", "", "storage", left.Add(-time.Second), left.Add(2*time.Minute))
	carryJob := sample("carry-job", "node-a", "", "", left.Add(-2*time.Hour), left.Add(time.Second))
	carryJob.Kind, carryJob.Key.Source = observation.KindProcessLifetime, observation.SourceProcess
	carryJob.Work = &observation.WorkRef{JobID: "job-a", AttemptID: "attempt-a"}
	records = append(records, recentLong, exactShort, exactLong, carryJob, oldest,
		sample("long-ending-at-left", "node-a", "", "storage", left.Add(-time.Hour), left),
		sample("short-ending-at-left", "node-a", "", "storage", left.Add(-time.Minute), left),
		sample("other-node", "node-b", "", "storage", left.Add(-time.Hour), left.Add(period)),
		sample("other-box", "node-a", "box-a", "storage", left.Add(-time.Hour), left.Add(period)),
		sample("other-box-short", "node-a", "box-a", "storage", left.Add(-time.Second), left.Add(period)))
	writeActivityFixture(t, s, records, q.Until)

	var schemaBefore, stored int
	if err := s.reader.QueryRow(`PRAGMA schema_version`).Scan(&schemaBefore); err != nil {
		t.Fatal(err)
	}
	if err := s.reader.QueryRow(`SELECT count(*) FROM records`).Scan(&stored); err != nil || stored != len(records) {
		t.Fatalf("v3 fixture rows=%d, wanted %d: %v", stored, len(records), err)
	}
	// Persist a scoped loss that began long before the request and a detail
	// omission inside it. The separate warning read must still find both.
	lossStart := left.Add(-time.Hour).UnixNano()
	losses := map[lossKey]lossCount{
		{scope: oldest.Scope, source: observation.SourceService, service: "storage", minute: timeFloor(lossStart, time.Minute)}: {start: lossStart, last: left.UnixNano(), count: 1},
	}
	if err := s.write(ctx, nil, losses, q.Until); err != nil {
		t.Fatal(err)
	}
	if _, err := s.writer.Exec(`INSERT INTO coverage (node,box,source,job,service,mode,start_ns,last_ns)
		VALUES ('node-a','','service','','storage',?,?,?), ('node-b','','service','','storage',?,?,?)`,
		coverageDetail, hole.UnixNano(), hole.Add(period).UnixNano()-1,
		coverageDetail, hole.UnixNano(), hole.Add(period).UnixNano()-1); err != nil {
		t.Fatal(err)
	}

	pageQuery := q
	pageQuery.Limit = 1
	legacyFirst := readIDs(t, s, scope, pageQuery, "", oldest.Key.ID)
	if legacyFirst.NextCursor == "" {
		t.Fatal("expected a v3 page cursor before index installation")
	}
	finish(t, s)
	started := time.Now()
	s = openTest(t, dir)
	buildTime := time.Since(started)
	var schemaAfter, version int
	if err := s.reader.QueryRow(`PRAGMA schema_version`).Scan(&schemaAfter); err != nil || schemaAfter != schemaBefore+1 {
		t.Fatalf("expected one schema addition, schema cookie %d -> %d: %v", schemaBefore, schemaAfter, err)
	}
	if err := s.reader.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 3 {
		t.Fatalf("file format version=%d: %v", version, err)
	}
	if err := s.reader.QueryRow(`SELECT count(*) FROM records`).Scan(&stored); err != nil || stored != len(records) {
		t.Fatalf("rows after additive index=%d, wanted %d: %v", stored, len(records), err)
	}
	readIDs(t, s, scope, pageQuery, legacyFirst.NextCursor, carryJob.Key.ID)

	want := append([]observation.Observation{oldest, carryJob, exactLong, exactShort, recentLong}, inside...)
	for _, window := range []time.Duration{5 * time.Minute, incident} {
		query := q
		query.Until = left.Add(window)
		page, err := s.ReadActivityRecords(ctx, scope, query)
		if err != nil || !page.Truncated || len(page.Gaps) != 2 {
			t.Fatalf("%s read: rows=%d, truncated=%t, gaps=%+v, err=%v",
				window, len(page.Records), page.Truncated, page.Gaps, err)
		}
		if page.Gaps[0].Reason != observation.GapLostSamples || page.Gaps[0].Scope == nil ||
			*page.Gaps[0].Scope != oldest.Scope || page.Gaps[0].LostRecords != nil ||
			page.Gaps[0].Window == nil ||
			*page.Gaps[0].Window != (observation.TimeRange{From: left, Until: left.Add(time.Nanosecond)}) ||
			page.Gaps[1].Reason != observation.GapHistoryUnavailable || page.Gaps[1].Scope == nil ||
			*page.Gaps[1].Scope != oldest.Scope || page.Gaps[1].Window == nil ||
			*page.Gaps[1].Window != (observation.TimeRange{From: hole, Until: hole.Add(period)}) {
			t.Fatalf("lost or leaked warning evidence: %+v", page.Gaps)
		}
		checkActivityRecordOrder(t, page.Records, slices.DeleteFunc(slices.Clone(want),
			func(record observation.Observation) bool { return !query.Overlaps(*record.Window) }))
	}
	serviceQuery := q
	serviceQuery.ServiceID, serviceQuery.NodeID = "storage", "node-a"
	page, err := s.ReadActivityRecords(ctx, scope, serviceQuery)
	if err != nil || len(page.Gaps) != 2 {
		t.Fatalf("narrow service read: gaps=%+v, err=%v", page.Gaps, err)
	}
	checkActivityRecordOrder(t, page.Records, slices.DeleteFunc(slices.Clone(want),
		func(record observation.Observation) bool { return record.ServiceID != serviceQuery.ServiceID }))
	assertActivityOverlapPlan(t, s, scope, q)
	assertActivityOverlapPlan(t, s, scope, serviceQuery)
	jobQuery := q
	jobQuery.JobID = "job-a"
	page, err = s.ReadActivityRecords(ctx, scope, jobQuery)
	if err != nil || page.Truncated || len(page.Gaps) != 0 {
		t.Fatalf("narrow job read: gaps=%+v, err=%v", page.Gaps, err)
	}
	checkActivityRecordOrder(t, page.Records, []observation.Observation{carryJob})

	finish(t, s)
	started = time.Now()
	s = openTest(t, dir)
	reopenTime := time.Since(started)
	var reopened int
	if err := s.reader.QueryRow(`PRAGMA schema_version`).Scan(&reopened); err != nil || reopened != schemaAfter {
		t.Fatalf("index DDL ran again on reopen, schema cookie %d -> %d: %v", schemaAfter, reopened, err)
	}
	t.Logf("%d v3 records across seven streams; index installation %s, steady reopen %s", stored, buildTime, reopenTime)
}

func assertActivityOverlapPlan(t *testing.T, s *Store, scope observation.Scope, q observation.Query) {
	t.Helper()
	where, args := predicates(scope, q)
	index := activityIndex(scope, q)
	from := ` FROM records INDEXED BY ` + index + ` WHERE ` + where
	left := q.From.UnixNano()
	query, seekArgs := hostActivityBoundaryQuery(from, where, args, left)
	rows, err := s.reader.Query(`EXPLAIN QUERY PLAN `+query, append(seekArgs, activityBoundaryRows+1)...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(plan, func(detail string) bool {
		return strings.Contains(detail, "SEARCH records USING INDEX "+index+" (") &&
			strings.Contains(detail, "start_ns>? AND start_ns<?")
	}) || !slices.ContainsFunc(plan, func(detail string) bool {
		return strings.Contains(detail, "SEARCH records USING ") &&
			strings.Contains(detail, "INDEX "+activityOverlapIndex+" (node=? AND end_ns>?)")
	}) {
		t.Fatalf("expected a two-sided short-window seek and a scoped sparse end seek: %v", plan)
	}
	t.Logf("boundary plan [%s]: %s", index, strings.Join(plan, " | "))
}

func checkActivityRecordOrder(t *testing.T, got, want []observation.Observation) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("record count=%d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].Key != want[i].Key || got[i].Scope != want[i].Scope {
			t.Fatalf("record %d=%+v in %+v, want %+v in %+v", i, got[i].Key, got[i].Scope, want[i].Key, want[i].Scope)
		}
	}
}

func TestHistoryActivityHostBoundaryLimit(t *testing.T) {
	s := openTest(t, privateDirectory(t))
	q := fixtureQuery(0)
	left := q.From.Add(-time.Second)
	var records, own []observation.Observation
	for i := range activityBoundaryRows + 2 {
		end := q.From.Add(time.Second)
		if i%2 == 0 {
			end = q.From.Add(2 * time.Minute)
		}
		visible := sample(fmt.Sprintf("overlap-%d", i), "node-a", "", "storage", left, end)
		foreign := sample(fmt.Sprintf("other-%d", i), "node-a", "box-a", "storage", left, end)
		records = append(records, visible, foreign)
		own = append(own, visible)
	}
	writeActivityFixture(t, s, records, q.Until)
	page, err := s.ReadActivityRecords(context.Background(), observation.HostScope("node-a"), q)
	if err != nil || !page.Truncated || len(page.Gaps) != 1 || page.Gaps[0].Reason != observation.GapPartialCoverage ||
		page.Gaps[0].Window == nil || *page.Gaps[0].Window != q.TimeRange {
		t.Fatalf("boundary limit: rows=%d, truncated=%t, gaps=%+v, err=%v", len(page.Records), page.Truncated, page.Gaps, err)
	}
	checkActivityRecordOrder(t, page.Records, own[2:])
}

func TestHistoryActivityRejectsConflictingOverlapIndex(t *testing.T) {
	dir := privateDirectory(t)
	s := openTest(t, dir)
	q := fixtureQuery(0)
	scope := observation.HostScope("node-a")
	record := sample("still-readable", "node-a", "", "", q.From, q.Until)
	writeActivityFixture(t, s, []observation.Observation{record}, q.Until)
	if _, err := s.writer.Exec(`DROP INDEX ` + activityOverlapIndex + `; CREATE INDEX ` + activityOverlapIndex + ` ON records (seq)`); err != nil {
		t.Fatal(err)
	}
	finish(t, s)
	other, err := Open(context.Background(), dir)
	if other != nil {
		finish(t, other)
	}
	if !errors.Is(err, observation.ErrHistoryUnavailable) {
		t.Fatalf("conflicting index accepted: %v", err)
	}
	// The old scoped record reader can still open the file and read evidence.
	legacy, err := openPool(s.file.path, 1, true, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	legacyStore := &Store{reader: legacy, file: s.file, cursor: s.cursor}
	readIDs(t, legacyStore, scope, q, "", record.Key.ID)
}
