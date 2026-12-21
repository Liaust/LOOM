package workers

import (
	"reflect"
	"strings"
	"testing"
)

func codexUsageForecast(interactive, safety, committed, additional int64) InferenceForecast {
	return InferenceForecast{Interactive: &interactive, Safety: &safety, Committed: &committed, Additional: &additional}
}

func TestCodexUsageHeadroomSharedAccountAndTightestWindow(t *testing.T) {
	binding, payload, bucket := codexUsageFixture()
	binding.Windows = append(binding.Windows, CodexUsageWindowBinding{
		Slot: CodexUsageSecondary, WindowRef: "win_0000000000000002", DurationMinutes: 10080,
	})
	bucket["secondary"] = syntheticCodexUsage{"usedPercent": 73, "windowDurationMins": 10080}
	payload["rateLimitsByLimitId"] = syntheticCodexUsage{binding.BucketID: bucket}
	forecasts := map[string]InferenceForecast{
		binding.Windows[0].WindowRef: codexUsageForecast(1100, 100, 800, 500),
		binding.Windows[1].WindowRef: codexUsageForecast(1100, 100, 800, 500),
	}
	payload["client"] = "synthetic-client-one"
	first, err := PreviewCodexUsageHeadroom(marshalCodexUsage(t, payload), binding, InferenceLaunch, forecasts)
	if err != nil || first.Headroom == nil {
		t.Fatalf("shared account preview unavailable: %v, %+v", err, first)
	}
	payload["client"] = "synthetic-client-two"
	second, err := PreviewCodexUsageHeadroom(marshalCodexUsage(t, payload), binding, InferenceLaunch, forecasts)
	if err != nil || !reflect.DeepEqual(first, second) {
		t.Fatalf("same native account yielded a different assessment: %v", err)
	}

	report := first.Headroom
	if report.Status != InferenceSurplus || len(report.Windows) != 2 ||
		report.LimitingWindow.WindowRef != binding.Windows[1].WindowRef || len(first.Evidence.Windows) != 2 {
		t.Fatalf("unexpected limiting allowance: %+v", report)
	}
	for i, wantMargin := range []int64{4000, 200} {
		window := report.Windows[i]
		native := first.Evidence.Windows[i]
		if window.Window.AccountRef != binding.AccountRef || window.Window.AppRef != "" ||
			native.Window != window.Window || *window.EstimatedAfterWork != wantMargin ||
			native.UsedPercent != []int64{35, 73}[i] {
			t.Fatalf("unexpected account-scoped window or forecast: %+v, %+v", window, native)
		}
	}
	serialized := string(marshalCodexUsage(t, first))
	for _, private := range []string{"app_ref", "synthetic-client", binding.NativeAccountID, binding.BucketID} {
		if strings.Contains(serialized, private) {
			t.Fatal("account preview included private input or an app budget")
		}
	}
}

func TestCodexUsageHeadroomWithholdsUnknownAndRestrictedForecasts(t *testing.T) {
	for _, tt := range []struct {
		name       string
		permission any
		status     CodexUsageStatus
		reason     CodexUsageReason
	}{
		{"unknown", nil, CodexUsageUnknown, CodexUsagePermissionUnknown},
		{"denied", false, CodexUsageRestricted, CodexUsageOrdinaryUsageDenied},
	} {
		t.Run(tt.name, func(t *testing.T) {
			binding, payload, _ := codexUsageFixture()
			payload["ordinaryUsageAllowed"] = tt.permission
			forecasts := map[string]InferenceForecast{binding.Windows[0].WindowRef: codexUsageForecast(0, 0, 0, 0)}
			preview, err := PreviewCodexUsageHeadroom(marshalCodexUsage(t, payload), binding, InferenceLaunch, forecasts)
			if err != nil || preview.Headroom != nil || preview.Evidence.Status != tt.status || preview.Evidence.Reason != tt.reason {
				t.Fatalf("preview supplied beyond qualified evidence: %v, %+v", err, preview)
			}
		})
	}
}

func TestCodexUsageHeadroomZeroMarginPreservesNativeUsage(t *testing.T) {
	binding, payload, _ := codexUsageFixture()
	forecasts := map[string]InferenceForecast{
		binding.Windows[0].WindowRef: codexUsageForecast(5000, 500, 300, 700),
	}
	preview, err := PreviewCodexUsageHeadroom(marshalCodexUsage(t, payload), binding, InferenceCheckpoint, forecasts)
	if err != nil || preview.Headroom == nil || preview.Evidence.Status != CodexUsageObserved {
		t.Fatalf("zero margin preview unavailable: %v, %+v", err, preview)
	}
	report := preview.Headroom
	assessment := report.Windows[0]
	if report.Phase != InferenceCheckpoint || report.Status != InferenceHold || report.Reason != InferenceInsufficientHeadroom ||
		*assessment.EstimatedAfterWork != 0 || *assessment.Observation.Remaining != 6500 || preview.Evidence.Windows[0].UsedPercent != 35 {
		t.Fatalf("zero margin changed observed usage: %+v", report)
	}
}

func TestCodexUsageHeadroomRequiresIndependentForecastForEachWindow(t *testing.T) {
	binding, payload, _ := codexUsageFixture()
	alias := binding.Windows[0].WindowRef
	for _, forecasts := range []map[string]InferenceForecast{
		nil,
		{"synthetic-client-forecast": codexUsageForecast(0, 0, 0, 0)},
		{alias: codexUsageForecast(0, 0, 0, 0), "unbound": codexUsageForecast(0, 0, 0, 0)},
		{alias: {}},
	} {
		preview, err := PreviewCodexUsageHeadroom(marshalCodexUsage(t, payload), binding, InferenceLaunch, forecasts)
		if err == nil || preview.Headroom != nil || preview.Evidence.Status != CodexUsageObserved {
			t.Fatalf("invalid forecast produced a preview: %v, %+v", err, preview)
		}
		if strings.Contains(err.Error(), "synthetic-client") {
			t.Fatal("error included untrusted forecast key")
		}
	}
}
