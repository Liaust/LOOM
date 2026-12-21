// Package signals accounts for measured application traffic in local Activity.
package signals

import (
	"context"
	"errors"
	"math"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/exemplar"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"

	"loom.local/loom/internal/observation"
)

const (
	OverviewServiceID     = "loom-workspace-overview-responses"
	OverviewFlushInterval = 15 * time.Second
	maxOverviewWindow     = 4 * OverviewFlushInterval
	collectionTimeout     = 250 * time.Millisecond
	overviewMeterName     = "loom.workspace.overview"
	overviewMetricName    = "loom.workspace.overview.response.bytes"
	overviewMetricUnit    = "By"
)

var errCollection = errors.New("workspace overview metrics unavailable")

// OverviewCollector holds one in-process counter for an already resolved node.
// The assembly owner schedules Flush. A nil collector disables the signal.
type OverviewCollector struct {
	scope    observation.ScopeRef
	sink     observation.Sink
	provider *sdkmetric.MeterProvider
	collect  func(context.Context, *metricdata.ResourceMetrics) error
	now      func() time.Time

	total  atomic.Uint64
	closed atomic.Bool
	active chan struct{}

	// Access is serialized by active, including the synchronous SDK callback.
	reading   int64
	through   time.Time
	last      int64
	epoch     uint64
	disrupted observation.GapReason
	shutdown  bool
}

func NewOverviewCollector(nodeID string, sink observation.Sink) (*OverviewCollector, error) {
	if !observation.ValidID(nodeID) || sink == nil {
		return nil, errors.New("workspace overview metrics require a resolved node and observation sink")
	}
	// In v1.46 the SDK's experimental reader instrumentation uses the global
	// meter provider. Decline this optional signal if either switch is enabled.
	if strings.EqualFold(os.Getenv("OTEL_GO_X_OBSERVABILITY"), "true") ||
		strings.EqualFold(os.Getenv("OTEL_GO_X_SELF_OBSERVABILITY"), "true") {
		return nil, errors.New("workspace overview metrics require SDK self-observability to be disabled")
	}
	// v1.46 merges ambient resource attributes even with an explicit empty
	// resource, and can send them to its diagnostic logger at initialization.
	if os.Getenv("OTEL_RESOURCE_ATTRIBUTES") != "" || os.Getenv("OTEL_SERVICE_NAME") != "" {
		return nil, errors.New("workspace overview metrics require an empty SDK resource environment")
	}
	reader := sdkmetric.NewManualReader(sdkmetric.WithTemporalitySelector(sdkmetric.CumulativeTemporalitySelector))
	// The SDK reserves one cardinality slot for its overflow marker.
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader), sdkmetric.WithResource(resource.Empty()),
		sdkmetric.WithExemplarFilter(exemplar.AlwaysOffFilter), sdkmetric.WithCardinalityLimit(2))
	c := &OverviewCollector{
		scope: observation.ScopeRef{NodeID: nodeID}, sink: sink, provider: provider,
		collect: reader.Collect, now: time.Now, active: make(chan struct{}, 1), through: time.Now().UTC(),
	}
	_, err := provider.Meter(overviewMeterName).Int64ObservableCounter(overviewMetricName,
		metric.WithUnit(overviewMetricUnit), metric.WithInt64Callback(func(_ context.Context, observer metric.Int64Observer) error {
			if c.reading != 0 || c.last != 0 {
				observer.Observe(c.reading)
			}
			return nil
		}))
	if err != nil {
		_ = provider.Shutdown(context.Background())
		return nil, errCollection
	}
	return c, nil
}

// RecordBytes uses only atomic operations on the response path. No request
// context, body, labels or caller timestamps enter the collector.
func (c *OverviewCollector) RecordBytes(n int) {
	if c != nil && n > 0 && !c.closed.Load() {
		c.total.Add(uint64(n))
	}
}

// Flush takes at most one measurement and attempts at most one sink admission.
// Concurrent calls skip a busy collection. A rejected record advances the
// interval because the sink owns loss accounting and must never be retried here.
func (c *OverviewCollector) Flush(ctx context.Context) error {
	if c == nil || c.closed.Load() {
		return nil
	}
	select {
	case c.active <- struct{}{}:
		defer func() { <-c.active }()
	default:
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	until := c.now().UTC()
	if !observation.ValidTimestamp(until) || until.Before(c.through) {
		c.disrupted = observation.GapSamplingDrift
		return nil
	}
	if until.Equal(c.through) {
		return nil
	}
	// The SDK counter is signed. Keep the low 63 bits and detect crossing
	// their lifetime boundary before deriving a delta from the SDK values.
	snapshot := c.total.Load()
	epoch := snapshot >> 63
	c.reading = int64(snapshot & math.MaxInt64)
	collectCtx, cancel := context.WithTimeout(ctx, collectionTimeout)
	defer cancel()
	total, err := c.readCounter(collectCtx)
	if cancelErr := ctx.Err(); cancelErr != nil {
		return cancelErr
	}
	if c.closed.Load() {
		return nil
	}

	window := observation.TimeRange{From: c.through, Until: until}
	c.through = until
	record := observation.Observation{
		Key: observation.EvidenceRef{Source: observation.SourceService,
			ID: OverviewServiceID + ":" + strconv.FormatInt(until.UnixNano(), 10)},
		Scope: c.scope, Window: &window, ServiceID: OverviewServiceID,
	}
	if err != nil || collectCtx.Err() != nil {
		c.disrupted = observation.GapPartialCoverage
		c.emitGap(record, observation.GapMissingSource)
		return errCollection
	}
	previous, previousEpoch, disrupted := c.last, c.epoch, c.disrupted
	c.last, c.epoch, c.disrupted = total, epoch, ""
	switch {
	case disrupted != "":
		c.emitGap(record, disrupted)
	case window.Until.Sub(window.From) > maxOverviewWindow:
		c.emitGap(record, observation.GapSamplingDrift)
	case epoch != previousEpoch || total < previous:
		c.emitGap(record, observation.GapCounterReset)
	case total > previous:
		count := uint64(total - previous)
		record.Kind = observation.KindServiceSample
		record.Counters = &observation.Counters{SendBytes: &count}
		if record.Validate() == nil {
			c.sink.TryRecord(record)
		}
	}
	return nil
}

func (c *OverviewCollector) readCounter(ctx context.Context) (int64, error) {
	var data metricdata.ResourceMetrics
	if err := c.collect(ctx, &data); err != nil {
		return 0, errCollection
	}
	// SDK resource metadata is intentionally excluded from observation records.
	if len(data.ScopeMetrics) == 0 && c.reading == 0 && c.last == 0 {
		return 0, nil
	}
	if len(data.ScopeMetrics) != 1 || data.ScopeMetrics[0].Scope.Name != overviewMeterName ||
		len(data.ScopeMetrics[0].Metrics) != 1 {
		return 0, errCollection
	}
	reading := data.ScopeMetrics[0].Metrics[0]
	sum, ok := reading.Data.(metricdata.Sum[int64])
	if !ok || reading.Name != overviewMetricName || reading.Unit != overviewMetricUnit ||
		!sum.IsMonotonic || sum.Temporality != metricdata.CumulativeTemporality || len(sum.DataPoints) != 1 {
		return 0, errCollection
	}
	point := sum.DataPoints[0]
	if point.Value < 0 || point.Attributes.Len() != 0 || len(point.Exemplars) != 0 {
		return 0, errCollection
	}
	return point.Value, nil
}

func (c *OverviewCollector) emitGap(record observation.Observation, reason observation.GapReason) {
	record.Kind = observation.KindGap
	record.Gap = &observation.Gap{Reason: reason, Source: observation.SourceService}
	if record.Validate() == nil {
		c.sink.TryRecord(record)
	}
}

// Shutdown disables intake and waits for any in-flight collection before
// closing the provider. The owner may explicitly Flush before Shutdown.
func (c *OverviewCollector) Shutdown(ctx context.Context) error {
	if c == nil {
		return nil
	}
	c.closed.Store(true)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case c.active <- struct{}{}:
		defer func() { <-c.active }()
	}
	if c.shutdown {
		return nil
	}
	c.shutdown = true
	return c.provider.Shutdown(ctx)
}
