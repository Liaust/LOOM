package workers

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

type syntheticCodexUsage map[string]any

func codexUsageFixture() (CodexUsageBinding, syntheticCodexUsage, syntheticCodexUsage) {
	now := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	binding := CodexUsageBinding{
		NativeAccountID:  "synthetic-native-binding",
		BucketID:         "synthetic-meter",
		AccountRef:       "acct_0000000000000001",
		ObservedAt:       now.Add(-time.Minute),
		Now:              now,
		FreshnessSeconds: 120,
		Windows: []CodexUsageWindowBinding{
			{Slot: CodexUsagePrimary, WindowRef: "win_0000000000000001", DurationMinutes: 300},
		},
	}
	bucket := syntheticCodexUsage{
		"limitId": binding.BucketID, "spendControlReached": false,
		"primary": syntheticCodexUsage{
			"usedPercent": 35, "windowDurationMins": 300, "resetsAt": now.Add(time.Hour).Unix(),
		},
	}
	payload := syntheticCodexUsage{
		"accountId": binding.NativeAccountID, "ordinaryUsageAllowed": true, "rateLimits": bucket,
	}
	return binding, payload, bucket
}

func marshalCodexUsage(t *testing.T, value any) []byte {
	t.Helper()
	payload, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func TestCodexUsageNormalizesLegacyAndMirroredWindows(t *testing.T) {
	binding, payload, bucket := codexUsageFixture()
	check := func(evidence CodexUsageEvidence, count int) {
		t.Helper()
		if evidence.Status != CodexUsageObserved || evidence.Reason != "" || len(evidence.Windows) != count {
			t.Fatalf("unexpected evidence: %+v", evidence)
		}
		window := evidence.Windows[0]
		if window.Window.AccountRef != binding.AccountRef || window.Window.AppRef != "" ||
			window.Window.WindowRef != binding.Windows[0].WindowRef || window.UsedPercent != 35 ||
			window.DurationMinutes != 300 || window.Remaining == nil || *window.Remaining != 6500 ||
			window.ResetAt == nil || !window.ResetAt.Equal(binding.Now.Add(time.Hour)) ||
			!window.ObservedAt.Equal(binding.ObservedAt) {
			t.Fatalf("unexpected window: %+v", window)
		}
	}
	check(NormalizeCodexUsageEvidence(marshalCodexUsage(t, payload), binding), 1)

	binding.Windows = append(binding.Windows, CodexUsageWindowBinding{
		Slot: CodexUsageSecondary, WindowRef: "win_0000000000000002", DurationMinutes: 10080,
	})
	bucket["secondary"] = syntheticCodexUsage{"usedPercent": 73, "windowDurationMins": 10080}
	mirror := syntheticCodexUsage{
		"primary": bucket["primary"], "secondary": bucket["secondary"], "spendControlReached": false,
		"limitName": "synthetic-display-label",
	}
	payload["rateLimitsByLimitId"] = syntheticCodexUsage{
		binding.BucketID: mirror,
		"unrelated":      syntheticCodexUsage{"rateLimitReachedType": "rate_limit_reached"},
	}
	evidence := NormalizeCodexUsageEvidence(marshalCodexUsage(t, payload), binding)
	check(evidence, 2)
	secondary := evidence.Windows[1]
	if secondary.Window.WindowRef != binding.Windows[1].WindowRef || secondary.Window.AppRef != "" ||
		secondary.UsedPercent != 73 || *secondary.Remaining != 2700 || secondary.ResetAt != nil {
		t.Fatalf("unexpected secondary window: %+v", secondary)
	}
	delete(bucket, "limitId")
	check(NormalizeCodexUsageEvidence(marshalCodexUsage(t, payload), binding), 2)
	payload["rateLimits"] = syntheticCodexUsage{"limitId": "unrelated", "spendControlReached": true}
	check(NormalizeCodexUsageEvidence(marshalCodexUsage(t, payload), binding), 2)
}

func TestCodexUsageFailsClosedOnUnverifiedEvidence(t *testing.T) {
	type change func(*CodexUsageBinding, syntheticCodexUsage, syntheticCodexUsage)
	tests := []struct {
		name   string
		reason CodexUsageReason
		change change
	}{
		{"missing binding", CodexUsageInvalidBinding, func(b *CodexUsageBinding, _, _ syntheticCodexUsage) { b.NativeAccountID = "" }},
		{"invalid alias", CodexUsageInvalidBinding, func(b *CodexUsageBinding, _, _ syntheticCodexUsage) { b.AccountRef = "unbound" }},
		{"duplicate window binding", CodexUsageInvalidBinding, func(b *CodexUsageBinding, _, _ syntheticCodexUsage) {
			b.Windows = append(b.Windows, b.Windows[0])
		}},
		{"wrong account", CodexUsageAccountMismatch, func(_ *CodexUsageBinding, p, _ syntheticCodexUsage) { p["accountId"] = "unrelated" }},
		{"missing account", CodexUsageAccountMismatch, func(_ *CodexUsageBinding, p, _ syntheticCodexUsage) { delete(p, "accountId") }},
		{"stale denial", CodexUsageStaleSnapshot, func(b *CodexUsageBinding, p, _ syntheticCodexUsage) {
			b.ObservedAt = b.Now.Add(-121 * time.Second)
			p["ordinaryUsageAllowed"] = false
		}},
		{"future snapshot", CodexUsageFutureSnapshot, func(b *CodexUsageBinding, _, _ syntheticCodexUsage) {
			b.ObservedAt = b.Now.Add(time.Nanosecond)
		}},
		{"unidentified legacy bucket", CodexUsageBucketMissing, func(_ *CodexUsageBinding, _, s syntheticCodexUsage) { delete(s, "limitId") }},
		{"unrelated metered view", CodexUsageBucketMissing, func(_ *CodexUsageBinding, p, s syntheticCodexUsage) {
			p["rateLimitsByLimitId"] = syntheticCodexUsage{"unrelated": s}
		}},
		{"conflicting mirror", CodexUsageBucketConflict, func(b *CodexUsageBinding, p, s syntheticCodexUsage) {
			p["rateLimitsByLimitId"] = syntheticCodexUsage{b.BucketID: syntheticCodexUsage{"primary": s["primary"], "spendControlReached": true}}
		}},
		{"conflicting bucket identity", CodexUsageBucketConflict, func(b *CodexUsageBinding, p, s syntheticCodexUsage) {
			s["limitId"] = "unrelated"
			p["rateLimitsByLimitId"] = syntheticCodexUsage{b.BucketID: s}
		}},
		{"missing applicable window", CodexUsageWindowCoverage, func(b *CodexUsageBinding, _, _ syntheticCodexUsage) {
			b.Windows = append(b.Windows, CodexUsageWindowBinding{CodexUsageSecondary, "win_0000000000000002", 10080})
		}},
		{"unexpected window", CodexUsageWindowCoverage, func(_ *CodexUsageBinding, _, s syntheticCodexUsage) {
			s["secondary"] = syntheticCodexUsage{"usedPercent": 25, "windowDurationMins": 10080}
		}},
		{"changed duration", CodexUsageWindowCoverage, func(b *CodexUsageBinding, _, _ syntheticCodexUsage) { b.Windows[0].DurationMinutes = 180 }},
		{"absent usage", CodexUsageInvalidWindow, func(_ *CodexUsageBinding, _, s syntheticCodexUsage) {
			delete(s["primary"].(syntheticCodexUsage), "usedPercent")
		}},
		{"out of range usage", CodexUsageInvalidWindow, func(_ *CodexUsageBinding, _, s syntheticCodexUsage) {
			s["primary"].(syntheticCodexUsage)["usedPercent"] = 101
		}},
		{"fractional usage", CodexUsageInvalidSnapshot, func(_ *CodexUsageBinding, _, s syntheticCodexUsage) {
			s["primary"].(syntheticCodexUsage)["usedPercent"] = 0.4
		}},
		{"invalid reset", CodexUsageInvalidWindow, func(_ *CodexUsageBinding, _, s syntheticCodexUsage) {
			s["primary"].(syntheticCodexUsage)["resetsAt"] = int64(1<<63 - 1)
		}},
		{"reset boundary", CodexUsageResetElapsed, func(b *CodexUsageBinding, _, s syntheticCodexUsage) {
			s["primary"].(syntheticCodexUsage)["resetsAt"] = b.Now.Unix()
		}},
		{"unavailable permission", CodexUsagePermissionUnknown, func(_ *CodexUsageBinding, p, s syntheticCodexUsage) {
			p["ordinaryUsageAllowed"] = nil
			s["credits"] = syntheticCodexUsage{"hasCredits": true, "unlimited": true}
		}},
		{"unavailable spend state", CodexUsageSpendStateUnknown, func(_ *CodexUsageBinding, _, s syntheticCodexUsage) {
			delete(s, "spendControlReached")
			s["individualLimit"] = syntheticCodexUsage{"remainingPercent": 95}
		}},
		{"unknown restriction", CodexUsageUnknownReachedType, func(_ *CodexUsageBinding, _, s syntheticCodexUsage) {
			s["rateLimitReachedType"] = "unrecognized-provider-value"
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			binding, payload, bucket := codexUsageFixture()
			tt.change(&binding, payload, bucket)
			evidence := NormalizeCodexUsageEvidence(marshalCodexUsage(t, payload), binding)
			if evidence.Status != CodexUsageUnknown || evidence.Reason != tt.reason || len(evidence.Windows) != 0 {
				t.Fatalf("expected unknown %s, got %+v", tt.reason, evidence)
			}
		})
	}
}

func TestCodexUsageReportsExplicitCurrentRestrictions(t *testing.T) {
	tests := []struct {
		name   string
		target string
		key    string
		value  any
		reason CodexUsageReason
	}{
		{"ordinary usage", "root", "ordinaryUsageAllowed", false, CodexUsageOrdinaryUsageDenied},
		{"spend control", "bucket", "spendControlReached", true, CodexUsageSpendControlReached},
		{"rate limit", "bucket", "rateLimitReachedType", "rate_limit_reached", CodexUsageRateLimitReached},
		{"workspace credit policy", "bucket", "rateLimitReachedType", "workspace_member_credits_depleted", CodexUsageSpendControlReached},
		{"workspace usage policy", "bucket", "rateLimitReachedType", "workspace_owner_usage_limit_reached", CodexUsageSpendControlReached},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			binding, payload, bucket := codexUsageFixture()
			if tt.target == "root" {
				payload[tt.key] = tt.value
			} else {
				bucket[tt.key] = tt.value
			}
			evidence := NormalizeCodexUsageEvidence(marshalCodexUsage(t, payload), binding)
			if evidence.Status != CodexUsageRestricted || evidence.Reason != tt.reason || len(evidence.Windows) != 0 {
				t.Fatalf("expected restriction %s, got %+v", tt.reason, evidence)
			}
		})
	}
}

func TestCodexUsageBoundsWireInputAndRedactsEvidence(t *testing.T) {
	binding, payload, bucket := codexUsageFixture()
	bucket["normalModelSlug"] = "synthetic-model-label"
	payload["rateLimitUpsell"] = syntheticCodexUsage{"label": "synthetic-banner"}
	valid := string(marshalCodexUsage(t, payload))
	tests := []struct {
		name, input string
		reason      CodexUsageReason
	}{
		{"baseline", valid, ""},
		{"unknown reached text", strings.Replace(valid, `"spendControlReached":false`, `"spendControlReached":false,"rateLimitReachedType":"synthetic-reached-text"`, 1), CodexUsageUnknownReachedType},
		{"body limit", valid + strings.Repeat(" ", maxCodexUsageBytes), CodexUsageInvalidSnapshot},
		{"multiple bodies", valid + "{}", CodexUsageInvalidSnapshot},
		{"duplicate identity", `{"accountId":"other",` + valid[1:], CodexUsageInvalidSnapshot},
		{"duplicate nested usage", strings.Replace(valid, `"usedPercent":35`, `"usedPercent":99,"usedPercent":35`, 1), CodexUsageInvalidSnapshot},
		{"case folded permission", strings.Replace(valid, "ordinaryUsageAllowed", "OrdinaryUsageAllowed", 1), CodexUsagePermissionUnknown},
		{"null legacy", string(marshalCodexUsage(t, syntheticCodexUsage{"rateLimits": nil})), CodexUsageInvalidSnapshot},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			evidence := NormalizeCodexUsageEvidence([]byte(tt.input), binding)
			if evidence.Reason != tt.reason || (tt.reason != "" && evidence.Status != CodexUsageUnknown) ||
				(tt.reason == "" && evidence.Status != CodexUsageObserved) {
				t.Fatalf("unexpected evidence: %+v", evidence)
			}
			response := string(marshalCodexUsage(t, evidence))
			for _, private := range []string{binding.NativeAccountID, binding.BucketID, "synthetic-model-label", "synthetic-banner", "synthetic-reached-text"} {
				if strings.Contains(response, private) {
					t.Fatal("evidence leaked an input-only field")
				}
			}
		})
	}
}
