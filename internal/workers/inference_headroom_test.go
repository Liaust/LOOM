package workers

import (
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

func inferenceTestAmount(value int64) *int64 { return &value }

func inferenceTestRequest() InferenceHeadroomRequest {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	accountWindow := InferenceWindow{AccountRef: "acct_0000000000000001", WindowRef: "win_0000000000000001"}
	appWindow := InferenceWindow{AccountRef: accountWindow.AccountRef, AppRef: "app_0000000000000001", WindowRef: accountWindow.WindowRef}
	forecast := InferenceForecast{
		Interactive: inferenceTestAmount(1000), Safety: inferenceTestAmount(500),
		Committed: inferenceTestAmount(500), Additional: inferenceTestAmount(1000),
	}
	return InferenceHeadroomRequest{
		Version: 1, Unit: "basis_points", Now: now, FreshnessSeconds: 60,
		Phase: InferenceLaunch, AccountRef: accountWindow.AccountRef, AppRef: appWindow.AppRef,
		Windows: []InferenceWindowPlan{{accountWindow, forecast}, {appWindow, forecast}},
		Observations: []InferenceObservation{
			{accountWindow, InferenceReading{ObservedAt: now.Add(-time.Minute), Remaining: inferenceTestAmount(6000)}},
			{appWindow, InferenceReading{ObservedAt: now, Remaining: inferenceTestAmount(3500)}},
		},
	}
}

func TestInferenceHeadroomTightestWindowAndIndependentScopes(t *testing.T) {
	req := inferenceTestRequest()
	unrelatedApp, unrelatedAccount := req.Observations[1], req.Observations[0]
	unrelatedApp.Window.AppRef = "app_0000000000000002"
	unrelatedAccount.Window.AccountRef = "acct_0000000000000002"
	unrelatedApp.Remaining, unrelatedAccount.Remaining = inferenceTestAmount(0), inferenceTestAmount(0)
	req.Observations = append(req.Observations, unrelatedAccount, unrelatedApp, unrelatedApp)

	report, err := AssessInferenceHeadroom(req)
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != InferenceSurplus || report.LimitingWindow != req.Windows[1].Window ||
		len(report.Windows) != 2 || *report.Windows[0].EstimatedAfterWork != 3000 ||
		*report.Windows[1].EstimatedAfterWork != 500 {
		t.Fatalf("unexpected report: %+v", report)
	}
	req.Windows[0], req.Windows[1] = req.Windows[1], req.Windows[0]
	reordered, err := AssessInferenceHeadroom(req)
	if err != nil || !reflect.DeepEqual(reordered, report) {
		t.Fatalf("order affected the report: %+v, %v", reordered, err)
	}

	req.Windows[0].Forecast.Committed = inferenceTestAmount(1000)
	report, err = AssessInferenceHeadroom(req)
	if err != nil || report.Status != InferenceHold || report.Reason != InferenceInsufficientHeadroom ||
		report.Windows[1].EstimatedAfterWork == nil || *report.Windows[1].EstimatedAfterWork != 0 {
		t.Fatalf("peer work must consume remaining headroom: %+v, %v", report, err)
	}
}

func TestInferenceHeadroomIncompleteEvidence(t *testing.T) {
	tests := []struct {
		name   string
		reason InferenceHeadroomReason
		change func(*InferenceHeadroomRequest)
	}{
		{"missing window", InferenceMissingObservation, func(req *InferenceHeadroomRequest) {
			req.Observations = req.Observations[:1]
		}},
		{"stale", InferenceStaleObservation, func(req *InferenceHeadroomRequest) {
			req.Observations[1].ObservedAt = req.Now.Add(-time.Minute - time.Nanosecond)
		}},
		{"future", InferenceFutureObservation, func(req *InferenceHeadroomRequest) {
			req.Observations[1].ObservedAt = req.Now.Add(time.Nanosecond)
		}},
		{"reset elapsed", InferenceExpiredObservation, func(req *InferenceHeadroomRequest) {
			req.Observations[1].ObservedAt = req.Now.Add(-time.Second)
			req.Observations[1].ResetAt = &req.Now
		}},
		{"reset before observation", InferenceInvalidObservation, func(req *InferenceHeadroomRequest) {
			reset := req.Now.Add(-time.Second)
			req.Observations[1].ResetAt = &reset
		}},
		{"missing timestamp", InferenceInvalidObservation, func(req *InferenceHeadroomRequest) {
			req.Observations[1].ObservedAt = time.Time{}
		}},
		{"missing remaining", InferenceInvalidObservation, func(req *InferenceHeadroomRequest) {
			req.Observations[1].Remaining = nil
		}},
		{"negative remaining", InferenceInvalidObservation, func(req *InferenceHeadroomRequest) {
			req.Observations[1].Remaining = inferenceTestAmount(-1)
		}},
		{"overflow-sized remaining", InferenceInvalidObservation, func(req *InferenceHeadroomRequest) {
			req.Observations[1].Remaining = inferenceTestAmount(math.MaxInt64)
		}},
		{"duplicate", InferenceDuplicateObservation, func(req *InferenceHeadroomRequest) {
			req.Observations = append(req.Observations, req.Observations[1])
		}},
		{"contrary duplicate", InferenceDuplicateObservation, func(req *InferenceHeadroomRequest) {
			read := req.Observations[1]
			read.Remaining = inferenceTestAmount(0)
			req.Observations = append(req.Observations, read)
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := inferenceTestRequest()
			tc.change(&req)
			report, err := AssessInferenceHeadroom(req)
			if err != nil || report.Status != InferenceHold || report.Reason != tc.reason ||
				report.LimitingWindow != req.Windows[1].Window || report.Windows[1].EstimatedAfterWork != nil {
				t.Fatalf("invalid evidence produced an estimate: %+v, %v", report, err)
			}
		})
	}
}

func TestInferenceHeadroomResetAndCheckpointGuidance(t *testing.T) {
	req := inferenceTestRequest()
	req.Phase = InferenceCheckpoint
	reset := req.Now.Add(time.Hour)
	req.Observations[1].ResetAt = &reset
	req.Observations[1].Remaining = inferenceTestAmount(1)

	report, err := AssessInferenceHeadroom(req)
	if err != nil || report.Status != InferenceHold || report.Reason != InferenceInsufficientHeadroom ||
		!strings.Contains(report.Guidance, "Hold at the safe checkpoint") ||
		report.Windows[1].Observation == nil || !report.Windows[1].Observation.ResetAt.Equal(reset) {
		t.Fatalf("future reset cannot lift a hold: %+v, %v", report, err)
	}

	req.Observations[1].Remaining = inferenceTestAmount(9000)
	report, err = AssessInferenceHeadroom(req)
	if err != nil || report.Status != InferenceSurplus || !strings.Contains(report.Guidance, "Review continuation") {
		t.Fatalf("surplus should support reviewing continuation: %+v, %v", report, err)
	}

	req.Phase = InferenceUninterruptible
	req.Now = reset
	report, err = AssessInferenceHeadroom(req)
	if err != nil || report.Status != InferenceHold || !strings.Contains(report.Guidance, "Leave in-flight work alone") {
		t.Fatalf("hold should preserve in-flight work: %+v, %v", report, err)
	}
}

func TestInferenceHeadroomRejectsInvalidRequest(t *testing.T) {
	for name, change := range map[string]func(*InferenceHeadroomRequest){
		"unknown unit":          func(req *InferenceHeadroomRequest) { req.Unit = "tokens" },
		"missing clock":         func(req *InferenceHeadroomRequest) { req.Now = time.Time{} },
		"overflowing freshness": func(req *InferenceHeadroomRequest) { req.FreshnessSeconds = math.MaxInt64 },
		"overflowing forecast": func(req *InferenceHeadroomRequest) {
			req.Windows[0].Forecast.Additional = inferenceTestAmount(math.MaxInt64)
		},
		"missing forecast":    func(req *InferenceHeadroomRequest) { req.Windows[0].Forecast.Safety = nil },
		"no required windows": func(req *InferenceHeadroomRequest) { req.Windows = nil },
		"app cap without shared allowance": func(req *InferenceHeadroomRequest) {
			req.Windows = req.Windows[1:]
			req.Observations = req.Observations[1:]
		},
		"duplicate window":          func(req *InferenceHeadroomRequest) { req.Windows = append(req.Windows, req.Windows[0]) },
		"unrelated declared window": func(req *InferenceHeadroomRequest) { req.Windows[0].Window.AppRef = "app_0000000000000002" },
		"undeclared applicable observation": func(req *InferenceHeadroomRequest) {
			req.Observations[1].Window.WindowRef = "win_0000000000000002"
		},
		"literal account identity": func(req *InferenceHeadroomRequest) { req.AccountRef = "not-an-alias" },
	} {
		t.Run(name, func(t *testing.T) {
			req := inferenceTestRequest()
			change(&req)
			report, err := AssessInferenceHeadroom(req)
			if err == nil || report.Status != "" {
				t.Fatalf("invalid input received an assessment: %+v, %v", report, err)
			}
		})
	}
}

func TestInferenceHeadroomClientNameCreatesNoAllowance(t *testing.T) {
	req := inferenceTestRequest()
	req.Windows = req.Windows[:1]
	req.Observations = req.Observations[:1]
	for _, app := range []string{"", req.AppRef, "app_0000000000000002"} {
		req.AppRef = app
		report, err := AssessInferenceHeadroom(req)
		if err != nil || len(report.Windows) != 1 || report.LimitingWindow != req.Windows[0].Window ||
			report.Windows[0].EstimatedAfterWork == nil || *report.Windows[0].EstimatedAfterWork != 3000 {
			t.Fatalf("client label changed the shared forecast: %+v, %v", report, err)
		}
	}
}

func TestInferenceHeadroomMaximumDemand(t *testing.T) {
	req := inferenceTestRequest()
	maximum := inferenceTestAmount(10_000)
	req.Windows[0].Forecast = InferenceForecast{maximum, maximum, maximum, maximum}
	req.Observations[0].Remaining = inferenceTestAmount(0)
	report, err := AssessInferenceHeadroom(req)
	if err != nil || report.Status != InferenceHold || report.Reason != InferenceInsufficientHeadroom ||
		report.Windows[0].EstimatedAfterWork == nil || *report.Windows[0].EstimatedAfterWork != -40_000 {
		t.Fatalf("maximum demand must preserve its signed margin: %+v, %v", report, err)
	}
}
