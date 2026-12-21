package health

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	ServiceReportBytes = 4096
	maxChecks          = 128
	// A full current view must not hide an older unresolved failure behind
	// more recent healthy reports. History stays capped per check.
	MaxServiceResults = maxChecks
	maxTransitions    = 32
)

var (
	ErrInvalidServiceReport = errors.New("invalid service health report")
	ErrInvalidServiceQuery  = errors.New("invalid service health query")
	ErrServiceCapacity      = errors.New("service health check capacity reached")
	ErrServiceRetired       = errors.New("service health check is retired")
	healthKey               = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)
)

// ServiceSource is assigned by the local caller binding, never decoded from
// the report. An empty BoxID denotes host-wide evidence.
type ServiceSource struct {
	Service string
	BoxID   string
}

func (s ServiceSource) Valid() bool {
	return healthKey.MatchString(s.Service) && (s.BoxID == "" || healthKey.MatchString(s.BoxID))
}

type ServiceObservation struct {
	Service    string             `json:"service"`
	Check      string             `json:"check"`
	State      string             `json:"state,omitempty"`
	Summary    string             `json:"summary"`
	ObservedAt time.Time          `json:"observed_at"`
	ValidUntil *time.Time         `json:"valid_until,omitempty"`
	Metrics    map[string]float64 `json:"metrics,omitempty"`
	Units      map[string]string  `json:"units,omitempty"`
	Retire     bool               `json:"retire,omitempty"`
}

type ServiceItem struct {
	ServiceObservation
	Node      string    `json:"node"`
	BoxID     string    `json:"box_id,omitempty"`
	ChangedAt time.Time `json:"changed_at"`
	Freshness string    `json:"freshness,omitempty"`
	Recovered bool      `json:"recovered,omitempty"`
}

type ServiceResults struct {
	Items []ServiceItem `json:"items"`
	More  bool          `json:"more,omitempty"`
}

type ServiceQuery struct {
	Service string    `json:"service,omitempty"`
	Check   string    `json:"check,omitempty"`
	State   string    `json:"state,omitempty"`
	Summary string    `json:"summary,omitempty"`
	From    time.Time `json:"from,omitempty"`
	Until   time.Time `json:"until,omitempty"`
	Limit   int       `json:"limit,omitempty"`
	History bool      `json:"history,omitempty"`
}

func DecodeServiceObservation(r io.Reader) (ServiceObservation, error) {
	return decodeServiceJSON[ServiceObservation](r, ServiceReportBytes)
}

func DecodeServiceQuery(r io.Reader) (ServiceQuery, error) {
	q, err := decodeServiceJSON[ServiceQuery](r, ServiceReportBytes)
	if err != nil {
		return ServiceQuery{}, ErrInvalidServiceQuery
	}
	return q.Normalize()
}

func decodeServiceJSON[T any](r io.Reader, limit int64) (T, error) {
	var input T
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || int64(len(data)) > limit || !utf8.Valid(data) {
		return input, ErrInvalidServiceReport
	}
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' {
		return input, ErrInvalidServiceReport
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(&input) != nil || d.Decode(new(any)) != io.EOF {
		return input, ErrInvalidServiceReport
	}
	return input, nil
}

func (o ServiceObservation) normalized(now time.Time) (ServiceObservation, error) {
	if !healthKey.MatchString(o.Service) || !healthKey.MatchString(o.Check) ||
		!validHealthText(o.Summary, 240) || o.Summary == "" || o.ObservedAt.IsZero() ||
		o.ObservedAt.Year() < 1 || o.ObservedAt.After(now.Add(time.Minute)) {
		return o, ErrInvalidServiceReport
	}
	if o.Retire {
		if o.State != "" || o.ValidUntil != nil || len(o.Metrics) != 0 || len(o.Units) != 0 {
			return o, ErrInvalidServiceReport
		}
		o.State, o.Retire = "retired", false
	} else if !serviceState(o.State) {
		return o, ErrInvalidServiceReport
	}
	o.ObservedAt = o.ObservedAt.UTC()
	if o.ValidUntil != nil {
		if o.ValidUntil.IsZero() || o.ValidUntil.Year() < 1 || o.ValidUntil.Year() > 9999 {
			return o, ErrInvalidServiceReport
		}
		until := o.ValidUntil.UTC()
		o.ValidUntil = &until
	}
	if len(o.Metrics) > 12 || len(o.Units) > len(o.Metrics) {
		return o, ErrInvalidServiceReport
	}
	for key, value := range o.Metrics {
		if !healthKey.MatchString(key) || math.IsNaN(value) || math.Abs(value) > 1e15 {
			return o, ErrInvalidServiceReport
		}
	}
	for key, unit := range o.Units {
		if _, ok := o.Metrics[key]; !ok || !validHealthText(unit, 24) || unit == "" {
			return o, ErrInvalidServiceReport
		}
	}
	return o, nil
}

func validHealthText(s string, max int) bool {
	return len(s) <= max && utf8.ValidString(s) && strings.TrimSpace(s) == s &&
		!strings.ContainsFunc(s, func(r rune) bool {
			return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
		})
}

func serviceState(state string) bool {
	return state == "healthy" || state == "degraded" || state == "failed" || state == "unknown"
}

func (q ServiceQuery) Normalize() (ServiceQuery, error) {
	if (q.Service != "" && !healthKey.MatchString(q.Service)) || (q.Check != "" && !healthKey.MatchString(q.Check)) ||
		(q.History && (q.Service == "" || q.Check == "")) ||
		(q.State != "" && q.State != "retired" && !serviceState(q.State)) ||
		!validHealthText(q.Summary, 160) || q.Limit < 0 || q.Limit > MaxServiceResults ||
		(!q.From.IsZero() && !q.Until.IsZero() && !q.From.Before(q.Until)) {
		return q, ErrInvalidServiceQuery
	}
	if q.Limit == 0 {
		q.Limit = MaxServiceResults
	}
	return q, nil
}

func (q ServiceQuery) matches(i ServiceItem) bool {
	return (q.State == "" || q.State == i.State) &&
		strings.Contains(strings.ToLower(i.Summary), strings.ToLower(q.Summary)) &&
		(q.From.IsZero() || !i.ObservedAt.Before(q.From)) && (q.Until.IsZero() || i.ObservedAt.Before(q.Until))
}

func (i ServiceItem) freshAt(now time.Time) ServiceItem {
	switch {
	case i.State == "retired":
		i.Freshness = "unknown"
	case i.ValidUntil != nil && !now.Before(*i.ValidUntil):
		i.Freshness = "overdue"
	case i.State == "unknown":
		i.Freshness = "unknown"
	default:
		i.Freshness = "current"
	}
	return i
}
