package health

import (
	"strings"
	"testing"
	"time"

	"loom.local/loom/internal/testpg"
)

func TestServiceHealthValidation(t *testing.T) {
	if q, err := (ServiceQuery{}).Normalize(); err != nil || q.Limit < maxChecks {
		t.Fatal("a default query must cover every current check")
	}
	for _, body := range []string{
		`{"node":"injected"}`, `{"box_id":"injected"}`, `{} {}`, `[]`, `null`, strings.Repeat(" ", ServiceReportBytes+1),
	} {
		if _, err := DecodeServiceObservation(strings.NewReader(body)); err == nil {
			t.Errorf("unexpectedly accepted an invalid document of length %d", len(body))
		}
	}
	now := time.Now().UTC()
	valid := ServiceObservation{Service: "documents", Check: "recent_writes", ObservedAt: now, State: "degraded", Summary: "4 of the last 5 writes completed", Metrics: map[string]float64{"completed": 4, "window": 5}}
	if _, err := valid.normalized(now); err != nil {
		t.Fatal(err)
	}
	wrong := valid
	wrong.Summary = "heading\nraw error"
	if _, err := wrong.normalized(now); err == nil {
		t.Fatal("accepted raw multiline text")
	}
	wrong = valid
	wrong.State = "retired"
	if _, err := wrong.normalized(now); err == nil {
		t.Fatal("accepted retirement as a verdict")
	}
}

func TestServiceHealthDurableTransitionsAndFreshness(t *testing.T) {
	db, _ := testpg.New(t)
	reports := NewServiceReports(db, "synthetic-node")
	stamp := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	now := stamp
	reports.now = func() time.Time { return now }
	source := ServiceSource{Service: "documents"}
	observation := ServiceObservation{Service: "documents", Check: "recent_writes", Summary: "Write failed", State: "failed", ObservedAt: stamp}
	record := func(o ServiceObservation) {
		t.Helper()
		if err := reports.Record(t.Context(), source, o); err != nil {
			t.Fatal(err)
		}
	}
	read := func(store *ServiceReports, box string, q ServiceQuery) []ServiceItem {
		t.Helper()
		result, err := store.Query(t.Context(), box, q)
		if err != nil {
			t.Fatal(err)
		}
		return result.Items
	}
	if result := read(reports, "", ServiceQuery{}); result == nil || len(result) != 0 {
		t.Fatalf("expected an empty list: %+v", result)
	}
	record(observation)
	record(observation)
	older := observation
	older.ObservedAt, older.State = stamp.Add(-time.Second), "healthy"
	record(older)
	now = now.Add(15 * time.Second)
	recovered := observation
	expires := now.Add(5 * time.Second)
	recovered.ObservedAt, recovered.State, recovered.Summary, recovered.ValidUntil = now, "healthy", "Writes recovered", &expires
	record(recovered)
	now = now.Add(10 * time.Second)
	fresh := recovered
	fresh.ObservedAt, fresh.ValidUntil = now, nil
	record(fresh)
	current := read(reports, "", ServiceQuery{State: "healthy", Summary: "RECOVERED", From: now})
	if len(current) != 1 || !current[0].ObservedAt.Equal(now) || !current[0].ChangedAt.Equal(recovered.ObservedAt) || !current[0].Recovered || current[0].Freshness != "current" {
		t.Fatalf("unexpected current report: %+v", current)
	}
	restarted := NewServiceReports(db, "synthetic-node")
	restarted.now = func() time.Time { return now }
	saved := read(restarted, "", ServiceQuery{})
	if len(saved) != 1 || saved[0].Freshness != "overdue" || !saved[0].ObservedAt.Equal(recovered.ObservedAt) {
		t.Fatalf("restart invented freshness: %+v", saved)
	}
	history := ServiceQuery{Service: observation.Service, Check: observation.Check, History: true}
	if items := read(reports, "", history); len(items) != 2 || items[0].State != "healthy" || items[1].State != "failed" {
		t.Fatalf("unexpected transitions: %+v", items)
	}
	if items := read(reports, "box_other", history); len(items) != 0 {
		t.Fatalf("history crossed scope: %+v", items)
	}
	now = now.Add(time.Minute)
	fresh.ObservedAt = now
	record(fresh)
	restarted = NewServiceReports(db, "synthetic-node")
	restarted.now = func() time.Time { return now }
	if items := read(restarted, "", ServiceQuery{}); len(items) != 1 || !items[0].ObservedAt.Equal(now) {
		t.Fatalf("coalesced freshness was not checkpointed: %+v", items)
	}
	now = now.Add(time.Second)
	retired := ServiceObservation{Service: observation.Service, Check: observation.Check, Retire: true, Summary: "Check retired", ObservedAt: now}
	record(retired)
	if items := read(reports, "", history); len(items) != 3 || items[0].State != "retired" {
		t.Fatalf("retirement lost history: %+v", items)
	}
}
