package history

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/observation"
)

var exampleAt = time.Date(2026, 12, 14, 16, 0, 0, 0, time.UTC)

func privateDirectory(t *testing.T) string {
	t.Helper()
	directory := filepath.Join(t.TempDir(), "history")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	return directory
}

func openTest(t *testing.T, directory string) *Store {
	t.Helper()
	limits := defaultLimits()
	limits.now = func() time.Time { return exampleAt.Add(time.Minute) }
	s, err := open(context.Background(), directory, limits)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func sample(id, node, box, service string, from, until time.Time) observation.Observation {
	kind, source := observation.KindServiceSample, observation.SourceService
	if service == "" {
		kind, source = observation.KindHostSample, observation.SourceHost
	}
	value := uint64(0)
	return observation.Observation{
		Kind: kind, Key: observation.EvidenceRef{Source: source, ID: id},
		Scope: observation.ScopeRef{NodeID: node, BoxID: box}, ServiceID: service,
		Window:   &observation.TimeRange{From: from, Until: until},
		Counters: &observation.Counters{CPUNanoseconds: &value},
	}
}

func exampleSample(id, box string, offset time.Duration) observation.Observation {
	from := exampleAt.Add(offset)
	return sample(id, "node-a", box, "service-a", from, from.Add(time.Second))
}

func fixtureQuery(limit int) observation.Query {
	return observation.Query{
		TimeRange: observation.TimeRange{From: exampleAt, Until: exampleAt.Add(time.Minute)}, Limit: limit,
	}
}

func admit(t *testing.T, s *Store, records ...observation.Observation) {
	t.Helper()
	for _, record := range records {
		if !s.TryRecord(record) {
			t.Fatal("valid evidence was not accepted")
		}
	}
}

func finish(t *testing.T, s *Store) {
	t.Helper()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func readIDs(t *testing.T, s *Store, scope observation.Scope, query observation.Query, cursor string, ids ...string) observation.RecordPage {
	t.Helper()
	page, err := s.ReadRecords(context.Background(), scope, query, cursor)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, record := range page.Records {
		got = append(got, record.Key.ID)
	}
	if !reflect.DeepEqual(got, ids) {
		t.Fatalf("record IDs = %v, want %v", got, ids)
	}
	return page
}

func TestIngestSnapshotsRedactsAndDeduplicates(t *testing.T) {
	directory := privateDirectory(t)
	s := openTest(t, directory)
	later := exampleSample("later", "box-a", 2*time.Second)
	early := exampleSample("early", "box-a", 0)
	malformed := exampleSample("unsafe", "box-a", 0)
	malformed.ServiceID = "/fixture/private/command"
	if s.TryRecord(malformed) {
		t.Fatal("invalid private-shaped field was admitted")
	}
	admit(t, s, later, early, later)
	*later.Counters.CPUNanoseconds = 19
	finish(t, s)
	s = openTest(t, directory)
	page := readIDs(t, s, observation.BoxScope("box-a"), fixtureQuery(0), "", "early", "later")
	cost := page.Records[1].Counters.CPUNanoseconds
	if cost == nil || *cost != 0 || page.Records[1].Counters.WriteBytes != nil {
		t.Fatal("snapshot lost measured zero or filled an unavailable counter")
	}
	for _, suffix := range []string{"", "-wal"} {
		data, err := os.ReadFile(filepath.Join(directory, databaseName+suffix))
		if err == nil && strings.Contains(string(data), malformed.ServiceID) {
			t.Fatal("rejected metadata reached disk")
		}
	}
}

func TestReadPagedCursorBoundToQueryAndStableAcrossReopen(t *testing.T) {
	directory := privateDirectory(t)
	s := openTest(t, directory)
	admit(t, s, exampleSample("later", "box-a", 4*time.Second), exampleSample("earlier", "box-a", 0))
	finish(t, s)
	s = openTest(t, directory)
	box := observation.BoxScope("box-a")
	query := fixtureQuery(1)
	first := readIDs(t, s, box, query, "", "earlier")
	if first.NextCursor == "" || first.Truncated {
		t.Fatal("ordinary paging lost its continuation")
	}
	admit(t, s, exampleSample("new", "box-a", 2*time.Second))
	finish(t, s)
	s = openTest(t, directory)
	second := readIDs(t, s, box, query, first.NextCursor, "later")
	if second.NextCursor != "" {
		t.Fatal("a later arrival entered the original read")
	}
	readIDs(t, s, box, fixtureQuery(0), "", "earlier", "new", "later")
	for _, check := range []struct {
		scope  observation.Scope
		query  observation.Query
		cursor string
	}{
		{observation.BoxScope("box-b"), query, first.NextCursor},
		{box, fixtureQuery(2), first.NextCursor},
		{box, query, first.NextCursor + "x"},
		{box, query, strings.Repeat("A", len(first.NextCursor))},
	} {
		page, err := s.ReadRecords(context.Background(), check.scope, check.query, check.cursor)
		if !errors.Is(err, observation.ErrInvalidQuery) || !reflect.DeepEqual(page, observation.RecordPage{}) {
			t.Fatalf("invalid cursor returned %+v, %v", page, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.ReadRecords(ctx, box, query, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled read: %v", err)
	}
}

func TestScopeAppliesBeforePagingAndCoversHalfOpenWindows(t *testing.T) {
	directory := privateDirectory(t)
	s := openTest(t, directory)
	from := exampleAt
	before := from.Add(-time.Second)
	after := from.Add(time.Second)
	until := from.Add(time.Minute)
	admit(t, s,
		sample("exclude-boundary-before", "node-a", "box-a", "service-a", before, from),
		sample("include-overlap", "node-a", "box-a", "service-a", before, after),
		sample("other-box", "node-a", "box-b", "service-a", from, after),
		sample("include-other-node", "node-b", "box-a", "service-b", from, after),
		sample("host-only", "node-a", "", "", from, after),
		sample("exclude-boundary-after", "node-a", "box-a", "service-a", until, until.Add(time.Second)),
	)
	finish(t, s)
	s = openTest(t, directory)
	box := observation.BoxScope("box-a")
	q := fixtureQuery(0)
	readIDs(t, s, box, q, "", "include-overlap", "include-other-node")
	readIDs(t, s, observation.HostScope("node-a"), q, "", "host-only")
	q.NodeID, q.ServiceID = "node-a", "service-a"
	q.Limit = 1
	page := readIDs(t, s, box, q, "", "include-overlap")
	if page.NextCursor != "" || page.Truncated {
		t.Fatal("excluded data changed page completeness")
	}
	q.BoxID = "box-b"
	if _, err := s.ReadRecords(context.Background(), box, q, ""); !errors.Is(err, observation.ErrScopeDenied) {
		t.Fatalf("conflicting scope: %v", err)
	}
}

func TestReopenChecksVersionAndExclusiveWriter(t *testing.T) {
	ctx := context.Background()
	directory := privateDirectory(t)
	s := openTest(t, directory)
	if _, err := Open(ctx, directory); !errors.Is(err, observation.ErrHistoryUnavailable) {
		t.Fatalf("second concurrent writer: %v", err)
	}
	var version string
	if err := s.reader.QueryRowContext(ctx, `SELECT sqlite_version()`).Scan(&version); err != nil || version != "3.53.4" {
		t.Fatalf("expected pinned SQLite 3.53.4, got %q: %v", version, err)
	}
	t.Logf("SQLite %s", version)
	finish(t, s)
	s = openTest(t, directory)
	finish(t, s)
	db, err := sql.Open("sqlite", filepath.Join(directory, databaseName))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`PRAGMA user_version=999`); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, directory); !errors.Is(err, observation.ErrHistoryUnavailable) {
		t.Fatalf("unknown schema: %v", err)
	}
	var got int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&got); err != nil || got != 999 {
		t.Fatalf("unknown schema changed: %d, %v", got, err)
	}
}

func TestReadCancelsWhileReadPoolIsBusy(t *testing.T) {
	s := openTest(t, privateDirectory(t))
	for range 2 {
		conn, err := s.reader.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	page, err := s.ReadRecords(ctx, observation.BoxScope("box-a"), fixtureQuery(0), "")
	if !errors.Is(err, context.DeadlineExceeded) || !reflect.DeepEqual(page, observation.RecordPage{}) {
		t.Fatalf("blocked read returned %+v, %v", page, err)
	}
}

func TestReopenRefusesIncompleteKnownSchema(t *testing.T) {
	directory := privateDirectory(t)
	s := openTest(t, directory)
	finish(t, s)
	db, err := sql.Open("sqlite", filepath.Join(directory, databaseName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE rollups`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(context.Background(), directory); !errors.Is(err, observation.ErrHistoryUnavailable) {
		t.Fatalf("invalid known schema: %v", err)
	}
}

func TestReopenPreservesMissingOrEmptiedInitializedDatabase(t *testing.T) {
	directory := privateDirectory(t)
	s := openTest(t, directory)
	admit(t, s, exampleSample("prior-evidence", "box-a", 0))
	finish(t, s)
	path := filepath.Join(directory, databaseName)
	saved := path + ".preserved"
	if err := os.Rename(path, saved); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(context.Background(), directory); !errors.Is(err, observation.ErrHistoryUnavailable) {
		t.Fatalf("missing initialized database: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("open recreated a missing initialized database: %v", err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(context.Background(), directory); !errors.Is(err, observation.ErrHistoryUnavailable) {
		t.Fatalf("empty initialized database: %v", err)
	}
	if info, err := os.Stat(path); err != nil || info.Size() != 0 {
		t.Fatalf("open reset the empty database: %v", err)
	}
	if err := os.Rename(saved, path); err != nil {
		t.Fatal(err)
	}
	s = openTest(t, directory)
	readIDs(t, s, observation.BoxScope("box-a"), fixtureQuery(0), "", "prior-evidence")
}
