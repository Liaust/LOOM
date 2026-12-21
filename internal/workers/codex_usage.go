package workers

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"
)

const maxCodexUsageBytes = 128 * 1024

type CodexUsageWindowSlot string

const (
	CodexUsagePrimary   CodexUsageWindowSlot = "primary"
	CodexUsageSecondary CodexUsageWindowSlot = "secondary"
)

type CodexUsageWindowBinding struct {
	Slot            CodexUsageWindowSlot
	WindowRef       string
	DurationMinutes int64
}

// CodexUsageBinding comes from the trusted owner of the native snapshot.
// Windows attests the complete set of applicable slots in the selected bucket.
type CodexUsageBinding struct {
	NativeAccountID  string `json:"-"`
	BucketID         string `json:"-"`
	AccountRef       string
	ObservedAt       time.Time
	Now              time.Time
	FreshnessSeconds int64
	Windows          []CodexUsageWindowBinding
}

type CodexUsageStatus string

const (
	CodexUsageUnknown    CodexUsageStatus = "unknown"
	CodexUsageRestricted CodexUsageStatus = "observed_restriction"
	CodexUsageObserved   CodexUsageStatus = "observed"
)

type CodexUsageReason string

const (
	CodexUsageInvalidBinding      CodexUsageReason = "invalid_binding"
	CodexUsageInvalidSnapshot     CodexUsageReason = "invalid_snapshot"
	CodexUsageAccountMismatch     CodexUsageReason = "account_binding_mismatch"
	CodexUsageFutureSnapshot      CodexUsageReason = "future_snapshot"
	CodexUsageStaleSnapshot       CodexUsageReason = "stale_snapshot"
	CodexUsageBucketMissing       CodexUsageReason = "bucket_missing"
	CodexUsageBucketConflict      CodexUsageReason = "bucket_conflict"
	CodexUsageWindowCoverage      CodexUsageReason = "window_coverage_unverified"
	CodexUsageInvalidWindow       CodexUsageReason = "invalid_window"
	CodexUsageResetElapsed        CodexUsageReason = "reset_elapsed"
	CodexUsagePermissionUnknown   CodexUsageReason = "ordinary_usage_unavailable"
	CodexUsageSpendStateUnknown   CodexUsageReason = "spend_control_unavailable"
	CodexUsageUnknownReachedType  CodexUsageReason = "unknown_reached_type"
	CodexUsageOrdinaryUsageDenied CodexUsageReason = "ordinary_usage_denied"
	CodexUsageSpendControlReached CodexUsageReason = "spend_control_reached"
	CodexUsageRateLimitReached    CodexUsageReason = "rate_limit_reached"
)

type CodexUsageEvidence struct {
	Status  CodexUsageStatus           `json:"status"`
	Reason  CodexUsageReason           `json:"reason,omitempty"`
	Windows []CodexUsageWindowEvidence `json:"windows,omitempty"`
}

type CodexUsageWindowEvidence struct {
	Window          InferenceWindow `json:"window"`
	UsedPercent     int64           `json:"used_percent"`
	DurationMinutes int64           `json:"duration_minutes"`
	InferenceReading
}

// NormalizeCodexUsageEvidence consumes an injected GetAccountRateLimitsResponse.
// Observed evidence can feed an offline preview. It carries no admission authority.
func NormalizeCodexUsageEvidence(payload []byte, binding CodexUsageBinding) CodexUsageEvidence {
	unknown := func(reason CodexUsageReason) CodexUsageEvidence {
		return CodexUsageEvidence{Status: CodexUsageUnknown, Reason: reason}
	}
	restricted := func(reason CodexUsageReason) CodexUsageEvidence {
		return CodexUsageEvidence{Status: CodexUsageRestricted, Reason: reason}
	}

	if !binding.valid() {
		return unknown(CodexUsageInvalidBinding)
	}
	switch {
	case binding.ObservedAt.After(binding.Now):
		return unknown(CodexUsageFutureSnapshot)
	case binding.Now.Sub(binding.ObservedAt) > time.Duration(binding.FreshnessSeconds)*time.Second:
		return unknown(CodexUsageStaleSnapshot)
	}

	var root, legacy, metered codexUsageObject
	var accountID string
	var ordinaryAllowed *bool
	if len(payload) > maxCodexUsageBytes || !utf8.Valid(payload) || json.Unmarshal(payload, &root) != nil ||
		!root.read("accountId", &accountID) || !root.read("ordinaryUsageAllowed", &ordinaryAllowed) ||
		!root.read("rateLimits", &legacy) || legacy == nil || !root.read("rateLimitsByLimitId", &metered) {
		return unknown(CodexUsageInvalidSnapshot)
	}
	if accountID == "" || accountID != binding.NativeAccountID {
		return unknown(CodexUsageAccountMismatch)
	}
	// The provider reports ordinary usage permission at account scope.
	if ordinaryAllowed != nil && !*ordinaryAllowed {
		return restricted(CodexUsageOrdinaryUsageDenied)
	}

	snapshot, reason := selectCodexUsageBucket(legacy, metered, binding.BucketID)
	if reason != "" {
		return unknown(reason)
	}
	windows, reason := normalizeCodexUsageWindows(snapshot, binding)
	if reason != "" {
		return unknown(reason)
	}
	if snapshot.spendReached != nil && *snapshot.spendReached {
		return restricted(CodexUsageSpendControlReached)
	}
	if snapshot.reachedType != nil {
		switch *snapshot.reachedType {
		case "rate_limit_reached":
			return restricted(CodexUsageRateLimitReached)
		case "workspace_owner_credits_depleted", "workspace_member_credits_depleted",
			"workspace_owner_usage_limit_reached", "workspace_member_usage_limit_reached":
			return restricted(CodexUsageSpendControlReached)
		default:
			return unknown(CodexUsageUnknownReachedType)
		}
	}
	if ordinaryAllowed == nil {
		return unknown(CodexUsagePermissionUnknown)
	}
	if snapshot.spendReached == nil {
		return unknown(CodexUsageSpendStateUnknown)
	}
	return CodexUsageEvidence{Status: CodexUsageObserved, Windows: windows}
}

func (binding CodexUsageBinding) valid() bool {
	if !validCodexUsageIdentifier(binding.NativeAccountID) || !validCodexUsageIdentifier(binding.BucketID) ||
		!validInferenceAlias(binding.AccountRef, "acct_") || !validInferenceTime(binding.ObservedAt) ||
		!validInferenceTime(binding.Now) || binding.FreshnessSeconds < 1 ||
		binding.FreshnessSeconds > math.MaxInt64/int64(time.Second) || len(binding.Windows) < 1 || len(binding.Windows) > 2 {
		return false
	}
	for i, window := range binding.Windows {
		if (window.Slot != CodexUsagePrimary && window.Slot != CodexUsageSecondary) ||
			!validInferenceAlias(window.WindowRef, "win_") || window.DurationMinutes <= 0 {
			return false
		}
		if i > 0 && (window.Slot == binding.Windows[0].Slot || window.WindowRef == binding.Windows[0].WindowRef) {
			return false
		}
	}
	return true
}

func validCodexUsageIdentifier(value string) bool {
	return value != "" && len(value) <= 256 && strings.TrimSpace(value) == value &&
		utf8.ValidString(value) && !strings.ContainsRune(value, utf8.RuneError)
}

type codexUsageSnapshot struct {
	primary      *codexUsageWindow
	secondary    *codexUsageWindow
	spendReached *bool
	reachedType  *string
}

type codexUsageWindow struct {
	usedPercent     *int64
	durationMinutes *int64
	resetSeconds    *int64
}

func selectCodexUsageBucket(legacy, metered codexUsageObject, expectedBucket string) (codexUsageSnapshot, CodexUsageReason) {
	var legacyID string
	if !legacy.read("limitId", &legacyID) {
		return codexUsageSnapshot{}, CodexUsageInvalidSnapshot
	}
	if metered == nil {
		if legacyID != expectedBucket {
			return codexUsageSnapshot{}, CodexUsageBucketMissing
		}
		return readCodexUsageSnapshot(legacy)
	}

	raw, exists := metered[expectedBucket]
	if !exists {
		return codexUsageSnapshot{}, CodexUsageBucketMissing
	}
	var selected codexUsageObject
	if json.Unmarshal(raw, &selected) != nil || selected == nil {
		return codexUsageSnapshot{}, CodexUsageInvalidSnapshot
	}
	var selectedID *string
	if !selected.read("limitId", &selectedID) {
		return codexUsageSnapshot{}, CodexUsageInvalidSnapshot
	}
	if selectedID != nil && *selectedID != expectedBucket {
		return codexUsageSnapshot{}, CodexUsageBucketConflict
	}

	snapshot, reason := readCodexUsageSnapshot(selected)
	if reason != "" || (legacyID != "" && legacyID != expectedBucket) {
		return snapshot, reason
	}
	mirror, reason := readCodexUsageSnapshot(legacy)
	if reason != "" {
		return codexUsageSnapshot{}, reason
	}
	// An unidentified empty legacy view adds no evidence. Any other possible
	// mirror must agree on the fields this adapter uses.
	if !(legacyID == "" && mirror == (codexUsageSnapshot{})) && !reflect.DeepEqual(snapshot, mirror) {
		return codexUsageSnapshot{}, CodexUsageBucketConflict
	}
	return snapshot, ""
}

func readCodexUsageSnapshot(object codexUsageObject) (codexUsageSnapshot, CodexUsageReason) {
	var snapshot codexUsageSnapshot
	if !object.read("primary", &snapshot.primary) || !object.read("secondary", &snapshot.secondary) ||
		!object.read("spendControlReached", &snapshot.spendReached) ||
		!object.read("rateLimitReachedType", &snapshot.reachedType) {
		return codexUsageSnapshot{}, CodexUsageInvalidSnapshot
	}
	return snapshot, ""
}

func (window *codexUsageWindow) UnmarshalJSON(input []byte) error {
	var object codexUsageObject
	if json.Unmarshal(input, &object) != nil || object == nil ||
		!object.read("usedPercent", &window.usedPercent) ||
		!object.read("windowDurationMins", &window.durationMinutes) ||
		!object.read("resetsAt", &window.resetSeconds) {
		return errors.New("invalid native usage window")
	}
	return nil
}

func normalizeCodexUsageWindows(snapshot codexUsageSnapshot, binding CodexUsageBinding) ([]CodexUsageWindowEvidence, CodexUsageReason) {
	native := map[CodexUsageWindowSlot]*codexUsageWindow{
		CodexUsagePrimary:   snapshot.primary,
		CodexUsageSecondary: snapshot.secondary,
	}
	windows := make([]CodexUsageWindowEvidence, 0, len(binding.Windows))
	for _, expected := range binding.Windows {
		window := native[expected.Slot]
		delete(native, expected.Slot)
		if window == nil || window.durationMinutes == nil || *window.durationMinutes != expected.DurationMinutes {
			return nil, CodexUsageWindowCoverage
		}
		if window.usedPercent == nil || *window.usedPercent < 0 || *window.usedPercent > 100 {
			return nil, CodexUsageInvalidWindow
		}
		remaining := maxInferenceAmount - *window.usedPercent*100
		reading := InferenceReading{ObservedAt: binding.ObservedAt.UTC(), Remaining: &remaining}
		if window.resetSeconds != nil {
			reset := time.Unix(*window.resetSeconds, 0).UTC()
			if *window.resetSeconds <= 0 || !validInferenceTime(reset) {
				return nil, CodexUsageInvalidWindow
			}
			if !reset.After(binding.Now) {
				return nil, CodexUsageResetElapsed
			}
			reading.ResetAt = &reset
		}
		windows = append(windows, CodexUsageWindowEvidence{
			Window:           InferenceWindow{AccountRef: binding.AccountRef, WindowRef: expected.WindowRef},
			UsedPercent:      *window.usedPercent,
			DurationMinutes:  expected.DurationMinutes,
			InferenceReading: reading,
		})
	}
	if native[CodexUsagePrimary] != nil || native[CodexUsageSecondary] != nil {
		return nil, CodexUsageWindowCoverage
	}
	return windows, ""
}

// Exact wire keys avoid Go's struct field case folding. Reject duplicate keys
// in each consumed object so a later value cannot replace earlier evidence.
type codexUsageObject map[string]json.RawMessage

func (object *codexUsageObject) UnmarshalJSON(input []byte) error {
	if bytes.Equal(input, []byte("null")) {
		*object = nil
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(input))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return errors.New("invalid native usage object")
	}
	fields := make(codexUsageObject)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		key := token.(string)
		if _, exists := fields[key]; exists {
			return errors.New("duplicate native usage field")
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return err
		}
		fields[key] = value
	}
	if _, err := decoder.Token(); err != nil {
		return err
	}
	*object = fields
	return nil
}

func (object codexUsageObject) read(key string, target any) bool {
	value, exists := object[key]
	return !exists || json.Unmarshal(value, target) == nil
}
