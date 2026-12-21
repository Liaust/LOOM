package notesworkspacesync

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"loom.local/loom/internal/knowledge"
	"loom.local/loom/internal/nodeagent/watchedroots"
	"loom.local/loom/internal/notesworkspace"
)

const (
	verifiedChangeRetention = 128
	verifiedChangePageSize  = 32
)

// VerifiedFileChange invalidates a location. Withdrawal is evidence of absence
// at observation time and never authorizes deleting a replica or pending edit.
type VerifiedFileChange struct {
	Path     string `json:"path"`
	Kind     string `json:"kind"`
	Revision int64  `json:"revision"`
	Present  bool   `json:"present"`
}

type verifiedChange struct {
	VerifiedFileChange
	Fingerprint string `json:"fingerprint,omitempty"`
}

type verifiedChangeWindow struct {
	Epoch   string           `json:"epoch"`
	Root    string           `json:"root_identity"`
	Floor   int64            `json:"floor"`
	Head    int64            `json:"head"`
	Entries []verifiedChange `json:"entries,omitempty"`
}

func verifiedRootIdentity(scope InventoryScope) (string, error) {
	root, err := verifiedDirectoryIdentity(scope.Root, "")
	if err != nil || scope.Prefix == "" {
		return root, err
	}
	prefix, err := verifiedDirectoryIdentity(scope.Root, scope.Prefix)
	if err != nil {
		return "", err
	}
	return root + "/" + prefix, nil
}

func verifiedDirectoryIdentity(root, prefix string) (string, error) {
	info, err := noFollowInfo(root, prefix)
	if err != nil {
		return "", err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() {
		return "", ErrHeld
	}
	return fmt.Sprintf("%d:%d", stat.Dev, stat.Ino), nil
}

func newVerifiedChangeWindow(root string, floor int64) *verifiedChangeWindow {
	return &verifiedChangeWindow{Epoch: rand.Text(), Root: root, Floor: floor, Head: floor}
}

func verifyObservedChange(scope InventoryScope, change VerifiedFileChange) (string, error) {
	current, err := observeInventoryPath(scope.Root, strings.TrimSuffix(change.Path, "/"))
	if err != nil {
		return "", err
	}
	present := current.Present && current.Kind == change.Kind
	if present != change.Present {
		return "", ErrHeld
	}
	if !present {
		return "", nil
	}
	return current.Fingerprint, nil
}

func (w *verifiedChangeWindow) add(entry InventoryEntry) {
	w.Head = entry.Sequence
	// Keep the newest observation per location in sequence order. Coalescing
	// leaves the latest invalidation visible to every earlier cursor.
	for i, old := range w.Entries {
		if old.Path == entry.Path {
			w.Entries = append(w.Entries[:i], w.Entries[i+1:]...)
			break
		}
	}
	if len(w.Entries) == verifiedChangeRetention {
		w.Floor = w.Entries[0].Revision
		w.Entries = w.Entries[1:]
	}
	w.Entries = append(w.Entries, verifiedChange{
		VerifiedFileChange: VerifiedFileChange{Path: entry.Path, Kind: entry.Kind, Revision: entry.Sequence, Present: entry.Present},
		Fingerprint:        entry.Fingerprint,
	})
}

type VerifiedFileChangePage struct {
	Collection  string               `json:"collection"`
	ScopeFolder *string              `json:"scope_folder,omitempty"`
	Status      string               `json:"status"`
	Changes     []VerifiedFileChange `json:"changes"`
	NextCursor  string               `json:"next_cursor,omitempty"`
	More        bool                 `json:"more"`
}

func verifiedFileChangePage(ctx context.Context, state InventoryState, scope InventoryScope, view, cursor, feedStamp string, verify func(VerifiedFileChange) (string, bool, error)) (VerifiedFileChangePage, error) {
	out := VerifiedFileChangePage{Collection: scope.Collection, Status: "pending", Changes: []VerifiedFileChange{}}
	window := state.VerifiedChanges
	if window == nil || !state.Complete || len(state.Scans) != 0 || state.Degraded != "" || state.WatchReason != "" ||
		(scope.WatchKey != "" && (feedStamp == "" || feedStamp != state.SourceFeedStamp)) {
		return out, nil
	}
	root, err := verifiedRootIdentity(scope)
	if err != nil || root != window.Root {
		return out, nil
	}
	binding := key("verified-file-changes/v1", view, scope.Collection, scope.Generation, scope.Prefix, window.Epoch)
	position := window.Head
	if cursor != "start" {
		scopeKey, sequence, ok := strings.Cut(cursor, ".")
		position, err = strconv.ParseInt(sequence, 10, 64)
		if !ok || err != nil || scopeKey != binding || position < window.Floor || position > window.Head {
			out.Status = "reset"
			return out, nil
		}
	}
	changes := make([]VerifiedFileChange, 0)
	examined := 0
	more := false
	for _, entry := range window.Entries {
		if entry.Revision <= position {
			continue
		}
		if examined == verifiedChangePageSize {
			more = true
			break
		}
		if err := ctx.Err(); err != nil {
			return out, err
		}
		change := entry.VerifiedFileChange
		examined++
		fingerprint, visible, err := verify(change)
		if err != nil || (visible && fingerprint != entry.Fingerprint) {
			return out, nil
		}
		position = entry.Revision
		if visible {
			changes = append(changes, change)
		}
	}
	if len(changes) != 0 {
		root, err := verifiedRootIdentity(scope)
		if err != nil || root != window.Root {
			return out, nil
		}
	}
	if !more {
		position = window.Head
	}
	out.Status, out.Changes, out.NextCursor, out.More = "ready", changes, binding+"."+strconv.FormatInt(position, 10), more
	return out, nil
}

// ReadVerifiedFileChanges reads one exact-generation record, bypassing the
// inventory writer, the delivery queue and all discovery/repair entry points.
func (s SQLStore) readVerifiedFileChanges(ctx context.Context, scope InventoryScope, view, cursor, feedStamp string, verify func(VerifiedFileChange) (string, bool, error)) (VerifiedFileChangePage, error) {
	if s.DB == nil || scope.Collection == "" || scope.Generation == "" {
		return VerifiedFileChangePage{}, ErrHeld
	}
	var raw []byte
	err := s.DB.QueryRowContext(ctx, `SELECT record FROM notes_workspace.source_inventory_generations
 WHERE collection_id=$1 AND generation=$2`, scope.Collection, scope.Generation).Scan(&raw)
	var state InventoryState
	if err == nil {
		err = json.Unmarshal(raw, &state)
	}
	if err != nil && !missing(err) {
		return VerifiedFileChangePage{}, err
	}
	return verifiedFileChangePage(ctx, state, scope, view, cursor, feedStamp, verify)
}

// ReadVerifiedFileChanges reuses the owner's committed selection and admits only
// the identified source. The file adapter confines the source to its current
// root and projects inventory locations into that root's relative namespace.
func (r *Runtime) VerifiedWatchEnrollment() ([]EnrollmentCollection, error) {
	enrollment, err := readEnrollment(enrollmentPath(r.Config))
	if err != nil || enrollment.NodeKey != r.NodeKey || enrollment.Replica != r.Config.Replica || enrollment.ConfigSHA256 != enrollmentConfigHash(r.Config) {
		return nil, notesworkspace.ErrMembership
	}
	var active []EnrollmentCollection
	for _, selection := range enrollment.Collections {
		if selection.Status == "active" && !selection.Archived && !selection.ReadOnly {
			active = append(active, selection)
		}
	}
	return active, nil
}

func (r *Runtime) ReadVerifiedFileChanges(ctx context.Context, dataDir, view, collection, cursor string, bind func(string, string) (string, func(string) (string, bool), error)) (VerifiedFileChangePage, error) {
	if r.DB == nil || !token(collection) {
		return VerifiedFileChangePage{}, notesworkspace.ErrMembership
	}
	pending := VerifiedFileChangePage{Collection: collection, Status: "pending", Changes: []VerifiedFileChange{}}
	if recoveryRequested(r.Config.ReplicaDir) {
		return pending, nil
	}
	enrollment, err := r.VerifiedWatchEnrollment()
	if err != nil {
		return VerifiedFileChangePage{}, notesworkspace.ErrMembership
	}
	for _, selection := range enrollment {
		if selection.SourceCollection == collection {
			return r.readVerifiedSelection(ctx, dataDir, view, cursor, selection, pending, bind)
		}
	}
	return VerifiedFileChangePage{}, notesworkspace.ErrMembership
}

func (r *Runtime) readVerifiedSelection(ctx context.Context, dataDir, view, cursor string, selection EnrollmentCollection, pending VerifiedFileChangePage, bind func(string, string) (string, func(string) (string, bool), error)) (VerifiedFileChangePage, error) {
	scope := InventoryScope{Collection: selection.SourceCollection, Prefix: selection.PathPrefix}
	resolver := notesworkspace.KnowledgeResolver{Knowledge: r.Knowledge, NodeKey: r.NodeKey,
		WithSelection: func(_ context.Context, id string, use func(string) error) error {
			if id != scope.Collection {
				return notesworkspace.ErrMembership
			}
			return use(inventorySelectionGeneration(selection.RuntimeSelection))
		},
		ObserveRoot: func(_ notesworkspace.Source, root knowledge.SourceRoot) {
			scope.WatchKey = root.BackendRootKey
		},
	}
	err := resolver.WithRoot(ctx, scope.Collection, func(src notesworkspace.Source) error {
		scope.Root, scope.Generation = src.Path, src.Generation
		return nil
	})
	if err != nil || scope.Generation != selection.SourceGeneration || scope.Root != selection.SourcePath {
		return VerifiedFileChangePage{}, notesworkspace.ErrMembership
	}
	folder, relativePath, err := bind(scope.Root, scope.Prefix)
	if err != nil {
		return VerifiedFileChangePage{}, err
	}
	// WithPaths also calls ObserveRoot. The initial WithRoot resolved the exact
	// producer already; retain that identity through the page.
	resolver.ObserveRoot = nil
	var currentFeed func() string = func() string { return "" }
	if scope.WatchKey != "" {
		store := watchedroots.NewStore(filepath.Join(dataDir, "node-agent"))
		currentFeed = func() string { return sharedSourceFeedStamp(store, scope.WatchKey) }
	}
	stamp := currentFeed()
	page, err := (SQLStore{DB: r.DB}).readVerifiedFileChanges(ctx, scope, view, cursor, stamp, func(change VerifiedFileChange) (string, bool, error) {
		path := strings.TrimSuffix(change.Path, "/")
		if !inventoryContains(scope.Prefix, path) {
			return "", false, nil
		}
		if _, permitted := relativePath(path); !permitted {
			return "", false, nil
		}
		admit := resolver.WithPaths
		if change.Kind == "directory" {
			admit = resolver.WithReadDirectoryPaths
		}
		var fingerprint string
		err := admit(ctx, scope.Collection, []string{path}, func(src notesworkspace.Source) error {
			if src.Path != scope.Root || src.Generation != scope.Generation {
				return ErrHeld
			}
			var err error
			fingerprint, err = verifyObservedChange(scope, change)
			return err
		})
		if errors.Is(err, knowledge.ErrNotesPathExcluded) {
			return "", false, nil
		}
		return fingerprint, true, err
	})
	if err != nil {
		return VerifiedFileChangePage{}, err
	}
	if stamp != currentFeed() || recoveryRequested(r.Config.ReplicaDir) {
		return pending, nil
	}
	page.ScopeFolder = &folder
	for i := range page.Changes {
		page.Changes[i].Path, _ = relativePath(strings.TrimSuffix(page.Changes[i].Path, "/"))
	}
	return page, nil
}

func inventorySelectionGeneration(selection RuntimeSelection) string {
	if selection.PathPrefix != "" {
		return key(selection.Generation, selection.PathPrefix)
	}
	return selection.Generation
}
