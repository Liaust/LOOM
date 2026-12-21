package workers

import (
	"cmp"
	"errors"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	InferenceHeadroomVersion = 1
	// A basis point is 1/100 of a percentage point of that window's allowance.
	InferenceHeadroomUnit = "basis_points"
	maxInferenceAmount    = 10_000
)

type InferenceWorkPhase string

const (
	InferenceLaunch          InferenceWorkPhase = "launch"
	InferenceCheckpoint      InferenceWorkPhase = "checkpoint"
	InferenceUninterruptible InferenceWorkPhase = "uninterruptible"
)

type InferenceHeadroomRequest struct {
	Version          int                    `json:"version"`
	Unit             string                 `json:"unit"`
	Now              time.Time              `json:"now"`
	FreshnessSeconds int64                  `json:"freshness_seconds"`
	Phase            InferenceWorkPhase     `json:"phase"`
	AccountRef       string                 `json:"account_ref"`
	AppRef           string                 `json:"app_ref,omitempty"`
	Windows          []InferenceWindowPlan  `json:"windows"`
	Observations     []InferenceObservation `json:"observations"`
}

// InferenceWindow identifies one allowance window. An empty AppRef denotes
// an account-wide constraint shared by its clients.
type InferenceWindow struct {
	AccountRef string `json:"account_ref"`
	AppRef     string `json:"app_ref,omitempty"`
	WindowRef  string `json:"window_ref"`
}

type InferenceWindowPlan struct {
	Window   InferenceWindow   `json:"window"`
	Forecast InferenceForecast `json:"forecast"`
}

// All amounts are explicit, even zero. Committed work is demand not already
// reflected in the observed remaining allowance.
type InferenceForecast struct {
	Interactive *int64 `json:"interactive"`
	Safety      *int64 `json:"safety"`
	Committed   *int64 `json:"committed"`
	Additional  *int64 `json:"additional"`
}

type InferenceObservation struct {
	Window InferenceWindow `json:"window"`
	InferenceReading
}

type InferenceReading struct {
	ObservedAt time.Time  `json:"observed_at"`
	Remaining  *int64     `json:"remaining"`
	ResetAt    *time.Time `json:"reset_at,omitempty"`
}

type InferenceHeadroomStatus string

const (
	InferenceHold    InferenceHeadroomStatus = "hold"
	InferenceSurplus InferenceHeadroomStatus = "estimated_surplus"
)

type InferenceHeadroomReason string

const (
	InferenceMissingObservation   InferenceHeadroomReason = "missing_observation"
	InferenceDuplicateObservation InferenceHeadroomReason = "duplicate_observation"
	InferenceInvalidObservation   InferenceHeadroomReason = "invalid_observation"
	InferenceFutureObservation    InferenceHeadroomReason = "future_observation"
	InferenceExpiredObservation   InferenceHeadroomReason = "expired_observation"
	InferenceStaleObservation     InferenceHeadroomReason = "stale_observation"
	InferenceInsufficientHeadroom InferenceHeadroomReason = "insufficient_headroom"
	InferencePositiveHeadroom     InferenceHeadroomReason = "positive_headroom"
)

type InferenceWindowAssessment struct {
	Window             InferenceWindow         `json:"window"`
	Observation        *InferenceReading       `json:"observation,omitempty"`
	Forecast           InferenceForecast       `json:"forecast"`
	EstimatedAfterWork *int64                  `json:"estimated_after_work,omitempty"`
	Reason             InferenceHeadroomReason `json:"reason"`
}

type InferenceHeadroomReport struct {
	Version          int                         `json:"version"`
	Unit             string                      `json:"unit"`
	Now              time.Time                   `json:"now"`
	FreshnessSeconds int64                       `json:"freshness_seconds"`
	Phase            InferenceWorkPhase          `json:"phase"`
	Status           InferenceHeadroomStatus     `json:"status"`
	LimitingWindow   InferenceWindow             `json:"limiting_window"`
	Reason           InferenceHeadroomReason     `json:"reason"`
	Guidance         string                      `json:"guidance"`
	Limitations      []string                    `json:"limitations"`
	Windows          []InferenceWindowAssessment `json:"windows"`
}

var inferenceAliasSuffix = regexp.MustCompile(`^[0-9a-f]{16}$`)

func validInferenceAlias(alias, prefix string) bool {
	suffix, ok := strings.CutPrefix(alias, prefix)
	return ok && inferenceAliasSuffix.MatchString(suffix)
}

func validInferenceTime(at time.Time) bool {
	return !at.IsZero() && at.UTC().Year() >= 1 && at.UTC().Year() <= 9999
}

func validInferenceAmount(amount *int64) bool {
	return amount != nil && *amount >= 0 && *amount <= maxInferenceAmount
}

func (window InferenceWindow) valid() bool {
	return validInferenceAlias(window.AccountRef, "acct_") &&
		(window.AppRef == "" || validInferenceAlias(window.AppRef, "app_")) &&
		validInferenceAlias(window.WindowRef, "win_")
}

func (window InferenceWindow) appliesTo(req InferenceHeadroomRequest) bool {
	return window.AccountRef == req.AccountRef && (window.AppRef == "" || window.AppRef == req.AppRef)
}

// AssessInferenceHeadroom previews one proposed launch or continuation from
// supplied observations. It has no authority to start, pause or stop work.
func AssessInferenceHeadroom(req InferenceHeadroomRequest) (InferenceHeadroomReport, error) {
	if req.Version != InferenceHeadroomVersion || req.Unit != InferenceHeadroomUnit {
		return InferenceHeadroomReport{}, errors.New("use version 1 and the basis_points unit")
	}
	switch req.Phase {
	case InferenceLaunch, InferenceCheckpoint, InferenceUninterruptible:
	default:
		return InferenceHeadroomReport{}, errors.New("use phase launch, checkpoint, or uninterruptible")
	}
	if !validInferenceTime(req.Now) || req.FreshnessSeconds < 1 || req.FreshnessSeconds > math.MaxInt64/int64(time.Second) {
		return InferenceHeadroomReport{}, errors.New("supply now and a positive freshness_seconds representable as a duration")
	}
	if !validInferenceAlias(req.AccountRef, "acct_") || (req.AppRef != "" && !validInferenceAlias(req.AppRef, "app_")) {
		return InferenceHeadroomReport{}, errors.New("use opaque account and app aliases")
	}
	hasSharedAllowance := false
	declared := make(map[InferenceWindow]bool, len(req.Windows))
	for _, plan := range req.Windows {
		if !plan.Window.valid() || !plan.Window.appliesTo(req) || declared[plan.Window] {
			return InferenceHeadroomReport{}, errors.New("declare each applicable window once using opaque aliases")
		}
		forecast := plan.Forecast
		if !validInferenceAmount(forecast.Interactive) || !validInferenceAmount(forecast.Safety) ||
			!validInferenceAmount(forecast.Committed) || !validInferenceAmount(forecast.Additional) {
			return InferenceHeadroomReport{}, errors.New("supply every forecast amount as an integer from 0 to 10000")
		}
		declared[plan.Window] = true
		hasSharedAllowance = hasSharedAllowance || plan.Window.AppRef == ""
	}
	if !hasSharedAllowance {
		return InferenceHeadroomReport{}, errors.New("include an account-wide window; an optional app cap is not a separate allowance")
	}

	type observations struct {
		reading   InferenceReading
		duplicate bool
	}
	readings := make(map[InferenceWindow]observations, len(declared))
	for _, observation := range req.Observations {
		if !observation.Window.valid() {
			return InferenceHeadroomReport{}, errors.New("identify observed windows using opaque aliases")
		}
		if !observation.Window.appliesTo(req) {
			continue
		}
		if !declared[observation.Window] {
			return InferenceHeadroomReport{}, errors.New("an applicable observation refers to an undeclared window")
		}
		if reading, exists := readings[observation.Window]; exists {
			reading.duplicate = true
			readings[observation.Window] = reading
		} else {
			readings[observation.Window] = observations{reading: observation.InferenceReading}
		}
	}

	now := req.Now.UTC()
	freshness := time.Duration(req.FreshnessSeconds) * time.Second
	windows := make([]InferenceWindowAssessment, 0, len(req.Windows))
	for _, plan := range req.Windows {
		row := InferenceWindowAssessment{Window: plan.Window, Forecast: plan.Forecast}
		switch observed, exists := readings[plan.Window]; {
		case !exists:
			row.Reason = InferenceMissingObservation
		case observed.duplicate:
			row.Reason = InferenceDuplicateObservation
		default:
			row.assessReading(observed.reading, now, freshness)
		}
		windows = append(windows, row)
	}
	slices.SortFunc(windows, func(a, b InferenceWindowAssessment) int {
		return cmp.Or(cmp.Compare(a.Window.AppRef, b.Window.AppRef), cmp.Compare(a.Window.WindowRef, b.Window.WindowRef))
	})
	limiting := windows[0]
	for _, row := range windows[1:] {
		// Incomplete evidence blocks the assessment ahead of any numeric
		// estimate. Otherwise use the smallest signed margin.
		if limiting.EstimatedAfterWork != nil &&
			(row.EstimatedAfterWork == nil || *row.EstimatedAfterWork < *limiting.EstimatedAfterWork) {
			limiting = row
		}
	}
	status := InferenceHold
	if limiting.Reason == InferencePositiveHeadroom {
		status = InferenceSurplus
	}
	return InferenceHeadroomReport{
		Version: InferenceHeadroomVersion, Unit: InferenceHeadroomUnit,
		Now: now, FreshnessSeconds: req.FreshnessSeconds, Phase: req.Phase,
		Status: status, LimitingWindow: limiting.Window, Reason: limiting.Reason,
		Guidance: inferenceHeadroomGuidance(req.Phase, status),
		Limitations: []string{
			"This preview carries no admission authority. Independent native activity can consume the allowance.",
			"A zero forecast margin does not mean the observed balance is zero. App caps, if supplied, restrict shared usage.",
			"Window coverage and forecasts come from the supplied data. A reset prompts a fresh check and establishes no available capacity.",
		},
		Windows: windows,
	}, nil
}

func (row *InferenceWindowAssessment) assessReading(reading InferenceReading, now time.Time, freshness time.Duration) {
	if !validInferenceAmount(reading.Remaining) || !validInferenceTime(reading.ObservedAt) ||
		(reading.ResetAt != nil && (!validInferenceTime(*reading.ResetAt) || !reading.ResetAt.After(reading.ObservedAt))) {
		row.Reason = InferenceInvalidObservation
		return
	}
	reading.ObservedAt = reading.ObservedAt.UTC()
	if reading.ResetAt != nil {
		reset := reading.ResetAt.UTC()
		reading.ResetAt = &reset
	}
	row.Observation = &reading

	switch {
	case reading.ObservedAt.After(now):
		row.Reason = InferenceFutureObservation
	case reading.ResetAt != nil && !now.Before(*reading.ResetAt):
		row.Reason = InferenceExpiredObservation
	case now.Sub(reading.ObservedAt) > freshness:
		row.Reason = InferenceStaleObservation
	default:
		// Each term is at most 10,000, so the signed margin is in [-40,000, 10,000].
		forecast := row.Forecast
		margin := *reading.Remaining - *forecast.Interactive - *forecast.Safety - *forecast.Committed - *forecast.Additional
		row.EstimatedAfterWork = &margin
		row.Reason = InferenceInsufficientHeadroom
		if margin > 0 {
			row.Reason = InferencePositiveHeadroom
		}
	}
}

func inferenceHeadroomGuidance(phase InferenceWorkPhase, status InferenceHeadroomStatus) string {
	switch {
	case phase == InferenceUninterruptible:
		return "Leave in-flight work alone and reassess at the next safe checkpoint."
	case phase == InferenceCheckpoint && status == InferenceHold:
		return "Hold at the safe checkpoint and reassess before continuing."
	case phase == InferenceCheckpoint:
		return "Review continuation at the safe checkpoint with the work owner."
	case status == InferenceHold:
		return "Wait before launching and reassess with current evidence."
	default:
		return "Review the proposed launch with the work owner."
	}
}
