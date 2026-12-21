package watchedroots

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

type scanProgress struct {
	Prefix          string    `json:"prefix"`
	Phase           string    `json:"phase"`
	After           string    `json:"after,omitempty"`
	Candidates      int       `json:"candidates"`
	Active          int       `json:"active"`
	Failed          bool      `json:"failed,omitempty"`
	Steps           int64     `json:"steps"`
	RetryAt         time.Time `json:"retry_at,omitempty"`
	FindingCoverage bool      `json:"finding_coverage,omitempty"`
}

// Pending source entries are durable keys, not a repeatedly decoded directory
// listing or cumulative in-memory set. JSON records are opened only as needed.
func reconcileIndexedTree(ctx context.Context, store Store, root ValidatedRoot, result *ScanResult, prefix, generation string, started time.Time) (bool, error) {
	i := store.inventory
	b, err := i.bucket("walks").CreateBucketIfNotExists([]byte(generation))
	if err != nil {
		return false, err
	}
	var progress scanProgress
	if raw := b.Get([]byte("progress")); raw != nil {
		if err = json.Unmarshal(raw, &progress); err != nil {
			return false, err
		}
		if progress.Prefix != prefix {
			return false, errors.New("scan cursor prefix mismatch")
		}
	} else {
		var abandoned [][]byte
		if e := i.bucket("walks").ForEach(func(key, value []byte) error {
			if value != nil || string(key) == generation {
				return nil
			}
			other := i.bucket("walks").Bucket(key)
			var old scanProgress
			if e := json.Unmarshal(other.Get([]byte("progress")), &old); e != nil {
				return e
			}
			if prefix == "." || old.Prefix == prefix {
				abandoned = append(abandoned, append([]byte(nil), key...))
			}
			return nil
		}); e != nil {
			return false, e
		}
		for _, key := range abandoned {
			if e := i.bucket("walks").DeleteBucket(key); e != nil {
				return false, e
			}
		}
		progress = scanProgress{Prefix: prefix, Phase: "walk"}
		pending, e := b.CreateBucket([]byte("pending"))
		if e != nil {
			return false, e
		}
		if _, e = b.CreateBucket([]byte("missing")); e != nil {
			return false, e
		}
		if prefix == "." && result.Mode == ScanModeFull {
			if _, e = b.CreateBucket([]byte("findings")); e != nil {
				return false, e
			}
			progress.FindingCoverage = true
		}
		if e = pending.Put([]byte(prefix), []byte{1}); e != nil {
			return false, e
		}
	}
	if progress.FindingCoverage {
		// The set is scoped to the existing walk generation and commits with
		// its cursor. Older progress cannot attest to findings on prior pages.
		store.scanFindings = b.Bucket([]byte("findings"))
	}
	finish := func() (bool, error) {
		if result.Mode == ScanModeFull && progress.FindingCoverage && store.scanFindings != nil {
			snapshot, resolved, err := store.collectFindings(root.Config.RootKey, nil, started, func(id string) bool {
				return store.scanFindings.Get([]byte(id)) != nil
			})
			if err != nil {
				return false, err
			}
			result.Counts.FindingsResolved = resolved
			result.findingSnapshot = snapshot
			result.findingsReconciled = snapshot.info != nil
		}
		return true, i.bucket("walks").DeleteBucket([]byte(generation))
	}
	save := func() (bool, error) {
		raw, e := json.Marshal(progress)
		if e == nil {
			e = b.Put([]byte("progress"), raw)
		}
		return false, e
	}
	defer func() {
		if result.Persistence == nil {
			result.Persistence = map[string]int64{}
		}
		result.Persistence["scan_progress_steps"] += progress.Steps
	}()
	postpone := func() (bool, error) {
		result.inventoryIncomplete = true
		result.Status = RunStatusDegraded
		result.Message = "inventory coverage is incomplete; missing paths were not reconciled"
		progress.RetryAt = time.Now().Add(time.Minute)
		return save()
	}
	if time.Now().Before(progress.RetryAt) {
		result.inventoryIncomplete = true
		result.Status = RunStatusDegraded
		return save()
	}
	progress.RetryAt = time.Time{}
	limits := scanLimits(root, started, result)
	if progress.Phase == "walk" {
		pending := b.Bucket([]byte("pending"))
		collisions := map[string]string{}
		for {
			if err = ctx.Err(); err != nil {
				return false, err
			}
			key, _ := pending.Cursor().First()
			if key == nil {
				progress.Phase, progress.After = "count", ""
				break
			}
			if limits.exhausted() {
				result.Counts.BudgetExhausted++
				return save()
			}
			relative := string(key)
			obs := ObservePath(root, relative)
			if !obs.Exists && obs.Safe && obs.ErrorCode == "" {
				if err = pending.Delete([]byte(relative)); err != nil {
					return false, err
				}
				progress.Steps++
				continue
			}
			if relative != "." {
				previous, e := store.LoadPathState(root.Config.RootKey, relative)
				if e != nil && !IsNotExist(e) {
					return false, e
				}
				if e = recordPathCollisionFinding(store, root, collisions, &obs, result); e != nil {
					return false, e
				}
				if obs.Kind == PathKindDirectory {
					result.Counts.Directories++
				} else {
					result.Counts.Files++
				}
				result.Counts.Visited++
				if obs.ErrorCode != "" {
					result.Counts.Errors++
					return postpone()
				}
				errorsBefore := result.Counts.Errors
				state, change, e := reconcileObservation(store, root, previous, obs, result, generation)
				if e != nil {
					return false, e
				}
				if result.Counts.Errors != errorsBefore {
					progress.FindingCoverage = false
				}
				if change != nil {
					result.ChangedPaths = append(result.ChangedPaths, *change)
				}
				if !treeDescend(root, relative, obs, state) {
					if e = pending.Delete([]byte(relative)); e != nil {
						return false, e
					}
					progress.Steps++
					continue
				}
			}
			if relative == "." || obs.Kind == PathKindDirectory {
				if e := enqueueDirectory(ctx, pending, root.RootPath, relative); e != nil {
					if ctx.Err() != nil {
						return false, ctx.Err()
					}
					result.Counts.Errors++
					finding := Finding{RootKey: root.Config.RootKey, Severity: FindingSeverityWarning, Status: FindingStatusOpen,
						Kind: FindingPermissionDenied, RelativePath: relative, Summary: "path could not be scanned"}
					result.Findings = append(result.Findings, finding)
					if err = store.SaveFinding(finding); err != nil {
						return false, err
					}
					return postpone()
				}
			}
			if err = pending.Delete([]byte(relative)); err != nil {
				return false, err
			}
			progress.Steps++
		}
	}
	pageLimit := 4096
	if progress.Phase == "count" {
		entries, more, e := i.page(prefix, progress.After, pageLimit)
		if e != nil {
			return false, e
		}
		for _, entry := range entries {
			if err = ctx.Err(); err != nil {
				return false, err
			}
			previousAfter := progress.After
			progress.After = entry.Path
			progress.Steps++
			if entry.Candidate {
				progress.Active++
			}
			if entry.Seen == generation || !entry.Candidate {
				continue
			}
			previous, e := store.LoadPathState(root.Config.RootKey, entry.Path)
			if e != nil {
				return false, e
			}
			observed := map[string]struct{}{}
			if e = markExcludedByCurrentPolicy(store, root, []PathState{previous}, observed, started, result); e != nil {
				return false, e
			}
			if _, excluded := observed[entry.Path]; excluded {
				continue
			}
			obs := ObservePath(root, entry.Path)
			if obs.ErrorCode != "" || !obs.Safe {
				result.Counts.Errors++
				progress.After = previousAfter
				if entry.Candidate {
					progress.Active--
				}
				return postpone()
			}
			if obs.Exists {
				// A late arrival survives; exact dirty work observes its new bytes.
				progress.FindingCoverage = false
				if e = store.AddDirtyHint(root.Config.RootKey, DirtyHint{RelativePath: entry.Path, HintKind: DirtyHintModified, Source: "scan_race"}); e != nil {
					return false, e
				}
				continue
			}
			if e = b.Bucket([]byte("missing")).Put([]byte(entry.Path), []byte{1}); e != nil {
				return false, e
			}
			progress.Candidates++
		}
		if more {
			result.Counts.BudgetExhausted++
			return save()
		}
		progress.Phase, progress.After = "apply", ""
	}
	active := progress.Active
	if prefix != "." {
		active = i.meta.Active
	}
	percent := 0
	if active > 0 {
		percent = progress.Candidates * 100 / active
	}
	massDelete := progress.Candidates >= root.Config.DeletePolicy.MassDeleteThresholdCount && percent >= root.Config.DeletePolicy.MassDeleteThresholdPercent
	if massDelete {
		finding := Finding{RootKey: root.Config.RootKey, Severity: FindingSeverityCritical, Status: FindingStatusOpen,
			Kind: FindingMassDeleteDeferred, Summary: "mass deletion protection deferred deletion output",
			Details: mustJSON(map[string]any{"candidate_count": progress.Candidates, "active_count": active, "percent": percent})}
		if err = store.observeFinding(finding); err != nil {
			return false, err
		}
		result.Findings = append(result.Findings, finding)
		result.Status = RunStatusRequiresManualAction
	}
	missing := b.Bucket([]byte("missing"))
	for n := 0; n < pageLimit; n++ {
		if err = ctx.Err(); err != nil {
			return false, err
		}
		key, _ := missing.Cursor().First()
		if key == nil {
			return finish()
		}
		path := string(key)
		previous, e := store.LoadPathState(root.Config.RootKey, path)
		if e != nil {
			return false, e
		}
		obs := ObservePath(root, path)
		if obs.Safe && obs.ErrorCode == "" && !obs.Exists && deletionReconcileCandidate(previous) {
			next := deletedState(previous, time.Now().UTC(), massDelete)
			if e = store.SaveObservedPathState(root, next); e != nil {
				return false, e
			}
			if massDelete {
				result.Counts.MissingDeferred++
			} else {
				result.Counts.Deleted++
			}
			result.Counts.Changed++
			result.ChangedPaths = append(result.ChangedPaths, *stateChange(previous, next))
		} else if obs.ErrorCode != "" || !obs.Safe {
			result.Counts.Errors++
			return postpone()
		} else if obs.Exists {
			progress.FindingCoverage = false
			if e = store.AddDirtyHint(root.Config.RootKey, DirtyHint{RelativePath: path, HintKind: DirtyHintModified, Source: "scan_race"}); e != nil {
				return false, e
			}
		}
		if e = missing.Delete([]byte(path)); e != nil {
			return false, e
		}
		progress.Steps++
	}
	if key, _ := missing.Cursor().First(); key == nil {
		return finish()
	}
	result.Counts.BudgetExhausted++
	return save()
}

func treeDescend(root ValidatedRoot, relative string, obs PathObservation, state PathState) bool {
	if obs.Kind != PathKindDirectory || !obs.Safe || obs.Symlink {
		return false
	}
	if !state.Classification.Included && !mayMatchDescendant(root.Config.Include, relative) {
		return false
	}
	switch state.Classification.ReasonCode {
	case ReasonExcludedByPattern, ReasonExcludedHidden, ReasonExcludedPackageBoundary:
		return false
	case ReasonExcludedFilePolicy:
		return root.PolicyResolver != nil && root.PolicyResolver.MayIncludeDescendant(relative)
	}
	return true
}

func enqueueDirectory(ctx context.Context, pending *bolt.Bucket, root, relative string) error {
	file, err := os.Open(filepath.Join(root, filepath.FromSlash(relative)))
	if err != nil {
		return err
	}
	defer file.Close()
	for {
		if err = ctx.Err(); err != nil {
			return err
		}
		entries, readErr := file.ReadDir(256)
		for _, entry := range entries {
			name := entry.Name()
			if strings.ContainsAny(name, "/\x00") || name == "." || name == ".." {
				return errors.New("invalid directory entry")
			}
			path := name
			if relative != "." {
				path = relative + "/" + name
			}
			if err = pending.Put([]byte(path), []byte{1}); err != nil {
				return err
			}
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
}
