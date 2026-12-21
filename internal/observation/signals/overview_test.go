package signals

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"

	"loom.local/loom/internal/observation"
)

type recordingSink struct {
	records []observation.Observation
	reject  bool
}

func (s *recordingSink) TryRecord(record observation.Observation) bool {
	s.records = append(s.records, record)
	return !s.reject
}

func testCollector(t *testing.T, sink *recordingSink) (*OverviewCollector, *time.Time) {
	t.Helper()
	c, err := NewOverviewCollector("test-node", sink)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := c.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	now := c.through
	c.now = func() time.Time { return now }
	return c, &now
}

func flush(t *testing.T, c *OverviewCollector, now *time.Time) {
	t.Helper()
	*now = now.Add(OverviewFlushInterval)
	if err := c.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func checkSample(t *testing.T, record observation.Observation, bytes uint64) {
	t.Helper()
	if err := record.Validate(); err != nil || record.Kind != observation.KindServiceSample ||
		record.Key.Source != observation.SourceService || record.ServiceID != OverviewServiceID ||
		record.Scope != (observation.ScopeRef{NodeID: "test-node"}) ||
		record.Counters == nil || record.Counters.SendBytes == nil || *record.Counters.SendBytes != bytes ||
		record.Counters.CPUNanoseconds != nil || record.Counters.ReadBytes != nil ||
		record.Counters.WriteBytes != nil || record.Counters.ReceiveBytes != nil ||
		record.Work != nil || record.Process != nil || record.Binding != nil {
		t.Fatalf("got %#v, want host-only service sample with %d bytes", record, bytes)
	}
}

func TestSignalMeasuresOnlyUnlabelledOverviewBytes(t *testing.T) {
	global := otel.GetMeterProvider()
	sink := &recordingSink{}
	c, now := testCollector(t, sink)
	collect := c.collect
	c.collect = func(ctx context.Context, data *metricdata.ResourceMetrics) error {
		err := collect(ctx, data)
		data.Resource = resource.NewSchemaless(attribute.String("test.marker", "synthetic-private-dimension"))
		return err
	}
	flush(t, c, now)
	if len(sink.records) != 0 {
		t.Fatal("an idle counter produced evidence")
	}
	firstStart := *now
	for _, n := range []int{15, 5, 0, -2} {
		c.RecordBytes(n)
	}
	flush(t, c, now)
	c.RecordBytes(2)
	if err := c.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(sink.records) != 1 {
		t.Fatalf("duplicate time boundary emitted %d records", len(sink.records))
	}
	flush(t, c, now)
	flush(t, c, now)
	if len(sink.records) != 2 || otel.GetMeterProvider() != global {
		t.Fatal("unexpected evidence count or global provider change")
	}
	first, second := sink.records[0], sink.records[1]
	checkSample(t, first, 20)
	checkSample(t, second, 2)
	if first.Window.From != firstStart || first.Window.Until != second.Window.From || first.Key == second.Key {
		t.Fatalf("unexpected windows or duplicate evidence keys: %v, %v", first.Window, second.Window)
	}
	encoded, err := json.Marshal(sink.records)
	if err != nil || strings.Contains(string(encoded), "synthetic-private-dimension") {
		t.Fatal("the evidence contained an SDK resource dimension")
	}
}

func TestSignalDropShutdownAndRestart(t *testing.T) {
	sink := &recordingSink{reject: true}
	c, now := testCollector(t, sink)
	c.RecordBytes(41)
	flush(t, c, now)
	sink.reject = false
	c.RecordBytes(3)
	flush(t, c, now)
	if err := c.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.RecordBytes(80)
	flush(t, c, now)
	if len(sink.records) != 2 || c.total.Load() != 44 {
		t.Fatal("shutdown or sink rejection caused a retry or more accounting")
	}
	checkSample(t, sink.records[1], 3)

	restarted, restartClock := testCollector(t, sink)
	*restartClock, restarted.through = *now, *now
	restarted.RecordBytes(7)
	flush(t, restarted, restartClock)
	if len(sink.records) != 3 || sink.records[2].Window.Overlaps(*sink.records[1].Window) {
		t.Fatal("restart produced an overlapping measurement")
	}
	checkSample(t, sink.records[2], 7)
}

func TestSignalReportsBoundedGapsAndResumes(t *testing.T) {
	sink := &recordingSink{}
	c, now := testCollector(t, sink)
	c.RecordBytes(11)
	flush(t, c, now)
	read := c.collect
	c.collect = func(context.Context, *metricdata.ResourceMetrics) error {
		return errors.New("synthetic-private-failure")
	}
	*now = now.Add(OverviewFlushInterval)
	c.RecordBytes(17)
	if err := c.Flush(t.Context()); err != errCollection {
		t.Fatalf("collection returned an unsanitized error: %v", err)
	}
	c.collect = read
	flush(t, c, now)
	c.total.Store(2)
	flush(t, c, now)
	*now = now.Add(maxOverviewWindow)
	flush(t, c, now)
	c.RecordBytes(5)
	flush(t, c, now)
	if len(sink.records) != 6 {
		t.Fatalf("got %d records, want two samples and four gaps", len(sink.records))
	}
	for i, want := range []observation.GapReason{observation.GapMissingSource, observation.GapPartialCoverage,
		observation.GapCounterReset, observation.GapSamplingDrift} {
		previous, gap := sink.records[i], sink.records[i+1]
		if gap.Validate() != nil || gap.Gap == nil || gap.Gap.Reason != want || gap.Scope.BoxID != "" ||
			gap.Window.From != previous.Window.Until {
			t.Fatalf("gap %d did not contain bounded host evidence for %s: %#v", i, want, gap)
		}
	}
	checkSample(t, sink.records[0], 11)
	checkSample(t, sink.records[5], 5)
}

func TestSignalFlushSkipsContentionAndHasDeadline(t *testing.T) {
	sink := &recordingSink{}
	c, now := testCollector(t, sink)
	*now = now.Add(OverviewFlushInterval)
	started, finished := make(chan struct{}), make(chan error, 1)
	release := make(chan struct{}, 1)
	defer close(release)
	c.collect = func(ctx context.Context, _ *metricdata.ResourceMetrics) error {
		close(started)
		<-release
		<-ctx.Done()
		return ctx.Err()
	}
	go func() { finished <- c.Flush(t.Context()) }()
	<-started
	c.RecordBytes(4)
	contender := make(chan error, 1)
	go func() { contender <- c.Flush(t.Context()) }()
	select {
	case err := <-contender:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("an overlapping flush waited for the reader")
	}
	release <- struct{}{}
	select {
	case err := <-finished:
		if err != errCollection || len(sink.records) != 1 || sink.records[0].Gap == nil {
			t.Fatalf("timed-out collection did not yield one gap: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SDK collection did not have a deadline")
	}
}

func TestSignalDeclinesAmbientSDKConfiguration(t *testing.T) {
	for key, value := range map[string]string{
		"OTEL_GO_X_OBSERVABILITY": "true", "OTEL_GO_X_SELF_OBSERVABILITY": "TRUE",
		"OTEL_RESOURCE_ATTRIBUTES": "test.synthetic=value", "OTEL_SERVICE_NAME": "synthetic-service",
	} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, value)
			collector, err := NewOverviewCollector("test-node", &recordingSink{})
			if collector != nil || err == nil {
				t.Fatal("accepted ambient SDK configuration")
			}
			collector.RecordBytes(5)
			if err := collector.Flush(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}
