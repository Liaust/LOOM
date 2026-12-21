package jobs

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"loom.local/loom/internal/observation"
	"loom.local/loom/internal/observation/activity"
)

func TestActivityReceiptOneBoundedQuery(t *testing.T) {
	store, service := newOverviewTestService(t)
	at := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	q := observation.Query{
		TimeRange: observation.TimeRange{From: at.Add(time.Nanosecond), Until: at.Add(time.Second)},
		NodeID:    "node-a",
	}
	owner := observation.ScopeRef{NodeID: q.NodeID, BoxID: "box-a"}
	first := activity.Job{Scope: owner, JobID: "job-a", AttemptID: "attempt-a"}
	second := activity.Job{Scope: owner, JobID: "job-b", AttemptID: "attempt-b"}
	other := activity.Job{Scope: observation.ScopeRef{NodeID: q.NodeID, BoxID: "box-b"}, JobID: "job-c"}
	wrongNode := activity.Job{Scope: observation.ScopeRef{NodeID: "node-b", BoxID: owner.BoxID}, JobID: "job-d"}
	input := []activity.Job{first, other, first, wrongNode, second}
	store.queries = []overviewTestQuery{{columns: 6, check: func(_ string, args []driver.NamedValue) {
		var keys []activityReceiptKey
		err := json.Unmarshal([]byte(args[0].Value.(string)), &keys)
		want := []activityReceiptKey{{"job-a", "attempt-a", "node-a"}, {"job-b", "attempt-b", "node-a"}}
		if err != nil || !reflect.DeepEqual(keys, want) ||
			args[1].Value != owner.BoxID || args[2].Value != at.Add(time.Microsecond) ||
			args[3].Value != q.Until || args[4].Value != int64(observation.MaxLimit+1) {
			t.Fatalf("incorrect receipt query parameters: %v", args)
		}
	}}}
	scope := observation.BoxScope(owner.BoxID)
	if got, truncated, err := service.ReadJobReceipts(t.Context(), scope, q, input); err != nil || truncated || len(got) != 0 || len(store.queries) != 0 {
		t.Fatalf("expected one successful batched read, got %v, %v, %v", got, truncated, err)
	}

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := service.ReadJobReceipts(cancelled, scope, q, input); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled context: %v", err)
	}
	if _, _, err := service.ReadJobReceipts(t.Context(), scope, q, make([]activity.Job, observation.MaxLimit+1)); !errors.Is(err, observation.ErrInvalidQuery) {
		t.Fatalf("oversized batch: %v", err)
	}
	q.Limit = observation.MaxLimit + 1
	if _, _, err := service.ReadJobReceipts(t.Context(), scope, q, input); !errors.Is(err, observation.ErrInvalidQuery) {
		t.Fatalf("oversized result limit: %v", err)
	}
}

func TestActivityReceiptSanitizesDatabaseFailure(t *testing.T) {
	store, service := newOverviewTestService(t)
	store.queries = []overviewTestQuery{{err: errors.New("unexposed database detail")}}
	at := time.Now().UTC()
	q := observation.Query{TimeRange: observation.TimeRange{From: at, Until: at.Add(time.Second)}}
	key := activity.Job{Scope: observation.ScopeRef{NodeID: "node-a", BoxID: "box-a"}, JobID: "job-a"}
	if got, truncated, err := service.ReadJobReceipts(t.Context(), observation.BoxScope("box-a"), q, []activity.Job{key}); err != observation.ErrHistoryUnavailable || len(got) != 0 || truncated {
		t.Fatalf("database failure was not reduced to an unavailable source: %v, %v, %v", got, truncated, err)
	}
}
