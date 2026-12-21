package watchedroots

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

// The index is rebuildable. Canonical JSON and queue redo remain authoritative.
// Shard signatures detect interrupted writes and changes by compatible readers.
type inventoryIndex struct {
	db      *bolt.DB
	tx      *bolt.Tx
	meta    inventoryMeta
	metrics *stateReadMetrics
}

type inventoryMeta struct {
	Version  int        `json:"version"`
	ID       string     `json:"id"`
	Revision int64      `json:"revision"`
	Count    int        `json:"count"`
	Active   int        `json:"active"`
	Counts   ScanCounts `json:"counts"`
}

type inventoryEntry struct {
	Path      string `json:"path"`
	Key       string `json:"key"`
	Status    string `json:"status"`
	Kind      string `json:"kind"`
	Hash      string `json:"hash,omitempty"`
	Fidelity  string `json:"fidelity,omitempty"`
	Casefold  string `json:"casefold,omitempty"`
	IgnoredBy string `json:"ignored_by,omitempty"`
	Deferred  bool   `json:"deferred,omitempty"`
	Seen      string `json:"seen,omitempty"`
	Candidate bool   `json:"candidate,omitempty"`
}

var inventoryBuckets = []string{"entries", "hashes", "shards", "meta", "deferred", "walks", "casefold"}

// RebuildInventory is an explicit, same-root execution-locked operator repair.
// Retain the old derived bytes; canonical path records are never removed.
func (s Store) RebuildInventory(ctx context.Context, root string) (string, error) {
	path := filepath.Join(s.RootDir(root), "inventory-index.db")
	retained := ""
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return "", errors.New("derived inventory index is not a regular file")
		}
		retained = path + ".retained-" + time.Now().UTC().Format("20060102T150405.000000000")
		if err = os.Rename(path, retained); err != nil {
			return "", err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	indexed, err := s.openInventory(ctx, root, true)
	if err != nil {
		return retained, err
	}
	defer indexed.inventory.close()
	return retained, indexed.inventory.commit()
}

func (s Store) openInventory(ctx context.Context, root string, refresh bool) (Store, error) {
	if err := s.EnsureRoot(root); err != nil {
		return s, err
	}
	// Each scan turn reopens this index. Persist free pages rather than
	// rediscovering them by walking every reachable page on each open.
	db, err := bolt.Open(filepath.Join(s.RootDir(root), "inventory-index.db"), 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return s, fmt.Errorf("open derived inventory index: %w", err)
	}
	idx := &inventoryIndex{db: db, metrics: s.metrics}
	idx.tx, err = db.Begin(true)
	if err != nil {
		_ = db.Close()
		return s, err
	}
	s.inventory = idx
	for _, name := range inventoryBuckets {
		if _, err = idx.tx.CreateBucketIfNotExists([]byte(name)); err != nil {
			idx.close()
			return s, err
		}
	}
	newIndex := idx.bucket("meta").Get([]byte("summary")) == nil
	if raw := idx.bucket("meta").Get([]byte("summary")); raw != nil {
		if err = json.Unmarshal(raw, &idx.meta); err != nil {
			idx.close()
			return s, err
		}
		if idx.meta.Version != 1 {
			idx.close()
			return s, errors.New("unsupported derived inventory index; explicit rebuild required")
		}
	} else {
		idx.meta = inventoryMeta{Version: 1, ID: rand.Text()}
	}
	// A dirty operation reads its exact canonical paths below. Revalidating
	// unrelated shards belongs to a full integrity pass, not a foreground edit.
	if !newIndex && !refresh {
		return s, nil
	}
	for shard := 0; shard < 256; shard++ {
		if err = ctx.Err(); err != nil {
			idx.close()
			return s, err
		}
		prefix := fmt.Sprintf("%02x", shard)
		sig, e := s.inventoryShardSignature(root, prefix)
		if e != nil {
			idx.close()
			return s, e
		}
		if string(idx.bucket("shards").Get([]byte(prefix))) == sig {
			continue
		}
		if err = s.refreshInventoryShard(root, prefix, sig); err != nil {
			idx.close()
			return s, err
		}
	}
	return s, nil
}

func (i *inventoryIndex) bucket(name string) *bolt.Bucket { return i.tx.Bucket([]byte(name)) }

func (i *inventoryIndex) close() {
	if i.tx != nil {
		_ = i.tx.Rollback()
		i.tx = nil
	}
	if i.db != nil {
		_ = i.db.Close()
		i.db = nil
	}
}

func (i *inventoryIndex) commit() error {
	raw, err := json.Marshal(i.meta)
	if err == nil {
		err = i.bucket("meta").Put([]byte("summary"), raw)
	}
	if err != nil {
		return err
	}
	err = i.tx.Commit()
	i.tx = nil
	return err
}

func (s Store) inventoryShardSignature(root, shard string) (string, error) {
	info, err := os.Stat(filepath.Join(s.pathsDir(root), shard))
	if errors.Is(err, fs.ErrNotExist) {
		return "missing", nil
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("inventory shard is not a directory")
	}
	return fmt.Sprintf("%d:%d", info.ModTime().UnixNano(), info.Size()), nil
}

func (s Store) refreshInventoryShard(root, shard, signature string) error {
	entries, err := os.ReadDir(filepath.Join(s.pathsDir(root), shard))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	seen := map[string]bool{}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		key := strings.TrimSuffix(entry.Name(), ".json")
		state, err := s.LoadPathStateByKey(root, key)
		if err != nil {
			return err
		}
		if state.RootKey != normalizeRootKey(root) || state.PathKey != key || PathKey(root, state.RelativePath) != key || !strings.HasPrefix(key, shard) {
			return errors.New("canonical inventory record identity mismatch")
		}
		seen[key] = true
		if err = s.inventory.upsert(state, ""); err != nil {
			return err
		}
	}
	var removed []string
	cursor := s.inventory.bucket("hashes").Cursor()
	for k, v := cursor.Seek([]byte(shard)); k != nil && strings.HasPrefix(string(k), shard); k, v = cursor.Next() {
		if !seen[string(k)] {
			removed = append(removed, string(v))
		}
	}
	for _, path := range removed {
		if err = s.inventory.remove(path); err != nil {
			return err
		}
	}
	after, err := s.inventoryShardSignature(root, shard)
	if err != nil {
		return err
	}
	if after != signature {
		return errors.New("canonical inventory changed during index refresh; retry required")
	}
	return s.inventory.bucket("shards").Put([]byte(shard), []byte(signature))
}

func entryForState(state PathState) inventoryEntry {
	entry := inventoryEntry{Path: state.RelativePath, Key: state.PathKey, Status: state.Status, Kind: state.Kind,
		Hash: state.ContentHashURI, Fidelity: fidelityFingerprint(state.Fidelity), IgnoredBy: state.Classification.PolicyRuleSource,
		Deferred: state.Status == PathStatusIncluded && state.Kind == PathKindFile && state.HashStatus == HashStatusDeferred,
		Seen:     state.FullScanID, Candidate: deletionReconcileCandidate(state)}
	if state.Fidelity != nil && state.Status != PathStatusDeleted && state.Status != PathStatusMissingDeferred {
		entry.Casefold = state.Fidelity.CasefoldKey
	}
	return entry
}

func (i *inventoryIndex) get(path string) (inventoryEntry, bool, error) {
	var entry inventoryEntry
	raw := i.bucket("entries").Get([]byte(path))
	if raw == nil {
		return entry, false, nil
	}
	err := json.Unmarshal(raw, &entry)
	return entry, true, err
}

func (i *inventoryIndex) upsert(state PathState, generation string) error {
	old, exists, err := i.get(state.RelativePath)
	if err != nil {
		return err
	}
	next := entryForState(state)
	// A canonical refresh preserves the walk's marker.
	if generation != "" {
		next.Seen = generation
	} else if exists {
		next.Seen = old.Seen
	}
	before, after := old, next
	before.Seen, after.Seen = "", ""
	unchangedVisit := generation != "" && exists && before == after
	if !unchangedVisit {
		if !exists {
			i.meta.Count++
		} else {
			i.count(old, -1)
		}
		i.count(next, 1)
		if before != after {
			i.meta.Revision++
		}
		if old.Casefold != "" && old.Casefold != next.Casefold {
			if err = i.bucket("casefold").Delete([]byte(old.Casefold + "\x00" + old.Path)); err != nil {
				return err
			}
		}
	}
	if !unchangedVisit || old.Seen != generation {
		if err = i.putEntry(next); err != nil {
			return err
		}
	}
	return i.updateSecondaryIndexes(next, unchangedVisit)
}

// A healthy visit only needs the generation update. Keep repairing secondary
// rows even when the canonical projection already matches the primary entry.
func (i *inventoryIndex) updateSecondaryIndexes(entry inventoryEntry, repairOnly bool) error {
	path := []byte(entry.Path)
	marker := []byte{1}
	if entry.Casefold != "" {
		key := []byte(entry.Casefold + "\x00" + entry.Path)
		casefold := i.bucket("casefold")
		if !repairOnly || !bytes.Equal(casefold.Get(key), marker) {
			if err := casefold.Put(key, marker); err != nil {
				return err
			}
		}
	}
	hashes := i.bucket("hashes")
	key := []byte(entry.Key)
	if !repairOnly || string(hashes.Get(key)) != entry.Path {
		if err := hashes.Put(key, path); err != nil {
			return err
		}
	}
	deferred := i.bucket("deferred")
	if !entry.Deferred {
		return deferred.Delete(path)
	}
	if !repairOnly || !bytes.Equal(deferred.Get(path), marker) {
		return deferred.Put(path, marker)
	}
	return nil
}

func (i *inventoryIndex) remove(path string) error {
	old, exists, err := i.get(path)
	if err != nil || !exists {
		return err
	}
	i.count(old, -1)
	i.meta.Count--
	i.meta.Revision++
	if old.Casefold != "" {
		if err = i.bucket("casefold").Delete([]byte(old.Casefold + "\x00" + old.Path)); err != nil {
			return err
		}
	}
	if err = i.bucket("entries").Delete([]byte(path)); err != nil {
		return err
	}
	if err = i.bucket("hashes").Delete([]byte(old.Key)); err != nil {
		return err
	}
	return i.bucket("deferred").Delete([]byte(path))
}

func (i *inventoryIndex) count(entry inventoryEntry, delta int) {
	c := &i.meta.Counts
	if entry.Candidate {
		i.meta.Active += delta
	}
	if entry.Kind == PathKindFile {
		c.Files += delta
	}
	if entry.Kind == PathKindDirectory {
		c.Directories += delta
	}
	switch entry.Status {
	case PathStatusIncluded:
		c.Included += delta
	case PathStatusExcluded:
		c.Excluded += delta
		if entry.IgnoredBy != "" && entry.IgnoredBy != "none" {
			if c.IgnoredBySource == nil {
				c.IgnoredBySource = map[string]int{}
			}
			c.IgnoredBySource[entry.IgnoredBy] += delta
			if c.IgnoredBySource[entry.IgnoredBy] == 0 {
				delete(c.IgnoredBySource, entry.IgnoredBy)
			}
		}
	case PathStatusSkipped:
		c.Skipped += delta
	case PathStatusDeleted:
		c.Deleted += delta
	case PathStatusMissingDeferred:
		c.MissingDeferred += delta
	case PathStatusError:
		c.Errors += delta
	}
}

func (i *inventoryIndex) markSeen(path, generation string) error {
	entry, exists, err := i.get(path)
	if err != nil || !exists {
		return err
	}
	if entry.Seen == generation {
		return nil
	}
	entry.Seen = generation
	return i.putEntry(entry)
}

func (i *inventoryIndex) putEntry(entry inventoryEntry) error {
	raw, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	return i.bucket("entries").Put([]byte(entry.Path), raw)
}

func (i *inventoryIndex) page(prefix, after string, limit int) ([]inventoryEntry, bool, error) {
	c := i.bucket("entries").Cursor()
	start := prefix
	if prefix == "." {
		start = ""
	}
	if after != "" {
		start = after
	}
	k, v := c.Seek([]byte(start))
	if after != "" && string(k) == after {
		k, v = c.Next()
	}
	var entries []inventoryEntry
	for ; k != nil; k, v = c.Next() {
		path := string(k)
		if prefix != "." && path != prefix && !strings.HasPrefix(path, prefix+"/") {
			if path < prefix+"/" {
				continue
			}
			break
		}
		if len(entries) == limit {
			return entries, true, nil
		}
		var entry inventoryEntry
		if err := json.Unmarshal(v, &entry); err != nil {
			return nil, false, err
		}
		entries = append(entries, entry)
		if i.metrics != nil {
			i.metrics.indexReads++
		}
	}
	return entries, false, nil
}

func (i *inventoryIndex) fingerprint() string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("inventory-revision:%s:%d", i.meta.ID, i.meta.Revision)))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (s Store) updateInventoryAfterSave(state PathState, before string) error {
	if s.inventory == nil {
		return nil
	}
	if err := s.inventory.upsert(state, ""); err != nil {
		return err
	}
	shard := state.PathKey[:2]
	// Only bless a shard transition observed entirely by this writer. Other
	// changes remain detectably stale and are refreshed on the next turn.
	if string(s.inventory.bucket("shards").Get([]byte(shard))) == before {
		after, err := s.inventoryShardSignature(state.RootKey, shard)
		if err != nil {
			return err
		}
		return s.inventory.bucket("shards").Put([]byte(shard), []byte(after))
	}
	return nil
}
