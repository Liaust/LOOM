package events

import (
	"errors"
	"reflect"
	"testing"

	"loom.local/loom/internal/ids"
)

func TestRevisionFeedRejectsInvalidCursor(t *testing.T) {
	scope := ids.NewScopeID()
	for _, item := range []struct {
		name  string
		scope string
		after RevisionFeedCursor
	}{
		{"zero value", scope, RevisionFeedCursor{}},
		{"unknown version", scope, RevisionFeedCursor{RevisionFeedVersion + 1, scope, 1}},
		{"missing version", scope, RevisionFeedCursor{0, scope, 1}},
		{"other scope", scope, RevisionFeedCursor{RevisionFeedVersion, ids.NewScopeID(), 1}},
		{"scope alias", "system", RevisionFeedCursor{RevisionFeedVersion, "system", 1}},
		{"negative position", scope, RevisionFeedCursor{RevisionFeedVersion, scope, -1}},
	} {
		t.Run(item.name, func(t *testing.T) {
			// These must fail before attempting to open a query.
			var service Service
			got, err := service.ReadRevisionFeed(t.Context(), item.scope, item.after, 1)
			if !errors.Is(err, ErrInvalidRevisionCursor) || !reflect.DeepEqual(got, RevisionFeedPage{}) {
				t.Fatalf("page = %+v, error = %v", got, err)
			}
		})
	}
}

func TestRevisionFeedChecksLookahead(t *testing.T) {
	start := RevisionFeedCursor{RevisionFeedVersion, ids.NewScopeID(), 3}
	refs := []ObjectRevisionRef{{Position: 4}, {Position: 5}, {Position: 6}}
	got, err := revisionFeedPage(start, 6, refs, 2)
	if err != nil || len(got.Refs) != 2 || cap(got.Refs) != 2 || !got.HasMore || got.Next.Position != 5 || got.Next.ScopeID != start.ScopeID {
		t.Fatalf("page = %+v, error = %v", got, err)
	}
	refs[2].Position = 7
	got, err = revisionFeedPage(start, 7, refs, 2)
	if !errors.Is(err, ErrRevisionSnapshotNeeded) || !reflect.DeepEqual(got, RevisionFeedPage{}) {
		t.Fatalf("lookahead gap advanced cursor: %+v, error = %v", got, err)
	}
}
