package samples

import (
	"testing"
	"time"

	"loom.local/loom/internal/observation"
)

var (
	testTime    = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	testProcess = observation.ProcessRef{NodeID: "node-example", BootID: "boot-example", PID: 41, StartTicks: 10}
)

func TestDeltaPreservesZeroAndPartialReset(t *testing.T) {
	before := timedReading{testTime, Reading{Counters: map[Metric]Counter{
		CPUTime: {Value: 400}, ReadBytes: {Value: 12}, WriteBytes: {Value: 10},
	}}}
	after := timedReading{testTime.Add(6 * time.Second), Reading{Counters: map[Metric]Counter{
		CPUTime: {Value: 900}, ReadBytes: {Value: 1}, WriteBytes: {Value: 10},
	}}}
	sample := difference("node-example", Target{ServiceID: "service-example"}, before, after)
	if sample.Elapsed != 6*time.Second || sample.Counters[CPUTime].Value != 500 {
		t.Fatalf("incorrect measured interval: %+v", sample)
	}
	if zero, ok := sample.Counters[WriteBytes]; !ok || zero.Value != 0 {
		t.Fatalf("measured zero did not survive: %v", sample.Counters)
	}
	assertGap(t, sample, ReadBytes, observation.GapCounterReset)
	records := sample.Records()
	if len(records) != 2 || records[0].Kind != observation.KindServiceSample ||
		records[0].Scope.BoxID != "" || records[0].Work != nil || records[0].Counters.ReadBytes != nil ||
		records[0].Counters.WriteBytes == nil || *records[0].Counters.WriteBytes != 0 ||
		records[1].Gap.Reason != observation.GapCounterReset {
		t.Fatalf("unexpected service projection: %+v", records)
	}
	if records[0].Key != sample.Records()[0].Key {
		t.Fatal("same sample produced different keys")
	}
}

func TestProcessDisappearanceAndReuse(t *testing.T) {
	target := Target{Process: testProcess}
	before := timedReading{testTime, Reading{Process: testProcess,
		Counters: map[Metric]Counter{ReadBytes: {Value: 2}}}}
	gone := timedReading{testTime.Add(time.Second), Reading{Failure: observation.GapMissingSource}}
	reused := before
	reused.at = testTime.Add(2 * time.Second)
	reused.Process.StartTicks++
	reused.Counters = map[Metric]Counter{ReadBytes: {Value: 20}}

	sample := difference(testProcess.NodeID, target, before, gone)
	assertGap(t, sample, "", observation.GapMissingSource)
	if len(sample.Counters) != 0 || sample.Process.Valid() {
		t.Fatalf("disappeared process produced evidence: %+v", sample)
	}
	sample = difference(testProcess.NodeID, target, before, reused)
	assertGap(t, sample, "", observation.GapCounterReset)
	if len(sample.Counters) != 0 {
		t.Fatal("calculated a delta across different lifetimes")
	}
	recovered := before
	recovered.at = reused.at
	sample = difference(testProcess.NodeID, target, gone, recovered)
	if len(sample.Counters) != 0 {
		t.Fatal("calculated a delta over a missing read")
	}
	assertGap(t, sample, "", observation.GapPartialCoverage)
}

func TestUnsupportedAndDeniedFieldsStayUnknown(t *testing.T) {
	before := timedReading{testTime, Reading{Counters: map[Metric]Counter{
		ReceiveBytes: {Value: 0}, CPUTime: {Value: 100},
	}}}
	after := timedReading{testTime.Add(time.Second), Reading{
		Counters: map[Metric]Counter{CPUTime: {Value: 100}},
		Gaps: []Gap{
			{Temperature, observation.GapUnsupported},
			{ReceiveBytes, observation.GapUnsupported},
			{SendBytes, observation.GapSourceDenied},
		},
	}}
	sample := difference("node-example", Target{}, before, after)
	assertGap(t, sample, Temperature, observation.GapUnsupported)
	assertGap(t, sample, ReceiveBytes, observation.GapUnsupported)
	assertGap(t, sample, SendBytes, observation.GapSourceDenied)
	records := sample.Records()
	if sample.Thermal != nil || len(records) != 3 ||
		records[0].Counters.ReceiveBytes != nil || *records[0].Counters.CPUNanoseconds != 0 {
		t.Fatalf("unknown inputs projected as measures: %+v", sample)
	}
}

func TestCounterSourceReplacementIsLocal(t *testing.T) {
	before := timedReading{testTime, Reading{Counters: map[Metric]Counter{
		CPUTime: {Value: 1000}, ReceiveBytes: {Value: 10, Dimension: "synthetic-net", Generation: "old"},
		SendBytes: {Value: 20, Dimension: "synthetic-net", Generation: "old"},
	}}}
	after := timedReading{testTime.Add(time.Second), Reading{Counters: map[Metric]Counter{
		CPUTime: {Value: 2000}, ReceiveBytes: {Value: 11, Dimension: "synthetic-net", Generation: "new"},
		SendBytes: {Value: 27, Dimension: "synthetic-net", Generation: "old"},
	}}}
	sample := difference("node-example", Target{}, before, after)
	assertGap(t, sample, ReceiveBytes, observation.GapCounterReset)
	if _, ok := sample.Counters[ReceiveBytes]; ok ||
		sample.Counters[CPUTime].Value != 1000 || sample.Counters[SendBytes].Value != 7 {
		t.Fatalf("source replacement affected other counters: %+v", sample)
	}
	if sample.Records()[0].Counters.SendBytes != nil {
		t.Fatal("selected interface was projected as a generic host total")
	}
}

func TestNonpositiveElapsedProducesPointGap(t *testing.T) {
	reading := timedReading{testTime, Reading{Counters: map[Metric]Counter{CPUTime: {Value: 10}}}}
	sample := difference("node-example", Target{}, reading, reading)
	assertGap(t, sample, "", observation.GapSamplingDrift)
	records := sample.Records()
	if len(records) != 1 || records[0].At == nil || records[0].Window != nil || records[0].Counters != nil {
		t.Fatalf("invalid interval produced counters: %+v", records)
	}
}

func assertGap(t *testing.T, sample Sample, metric Metric, reason observation.GapReason) {
	t.Helper()
	for _, gap := range sample.Gaps {
		if gap.Metric == metric && gap.Reason == reason {
			return
		}
	}
	t.Fatalf("missing gap %q for %q: %v", reason, metric, sample.Gaps)
}
