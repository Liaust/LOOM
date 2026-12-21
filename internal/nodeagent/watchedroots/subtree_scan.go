package watchedroots

import (
	"context"
	"crypto/rand"
	"time"
)

type SubtreeScan struct {
	Generation string    `json:"generation"`
	ID         string    `json:"id"`
	After      string    `json:"after,omitempty"`
	RetryAt    time.Time `json:"retry_at,omitempty"`
}

// Directory events retain prefix/generation progress. A newer event replaces
// that generation rather than letting an old walk acknowledge unseen changes.
func reconcileSubtree(ctx context.Context, store Store, root ValidatedRoot, result *ScanResult, hint DirtyHint, started time.Time) (bool, error) {
	prefix := hint.RelativePath
	cursor := result.subtreeScans[prefix]
	if cursor.Generation != hint.Generation || cursor.ID == "" {
		cursor = SubtreeScan{Generation: hint.Generation, ID: "subtree_" + rand.Text()}
	}
	if time.Now().Before(cursor.RetryAt) {
		return false, nil
	}
	complete, err := reconcileIndexedTree(ctx, store, root, result, prefix, cursor.ID, started)
	if err != nil {
		return false, err
	}
	if complete {
		delete(result.subtreeScans, prefix)
	} else {
		cursor.After = "."
		if result.Status == RunStatusBlocked || result.inventoryIncomplete {
			cursor.RetryAt = time.Now().Add(time.Minute)
		}
		result.subtreeScans[prefix] = cursor
	}
	return complete, nil
}
