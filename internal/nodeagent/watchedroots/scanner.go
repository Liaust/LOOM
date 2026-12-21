package watchedroots

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"loom.local/loom/internal/filepolicy"
	"loom.local/loom/internal/filesystemmeta"
)

type ScanRequest struct {
	Mode           string
	Root           ValidatedRoot
	StartedAt      time.Time
	Force          bool
	StabilityDelay time.Duration
	WorkerKey      string
}

func Reconcile(ctx context.Context, store Store, req ScanRequest) (out ScanResult, outErr error) {
	turnStarted := time.Now()
	trigger := "unknown"
	store.metrics = &stateReadMetrics{}
	defer func() {
		if outErr == nil {
			if out.Persistence == nil {
				out.Persistence = map[string]int64{}
			}
			out.Persistence["path_state_reads"] = store.metrics.reads
			out.Persistence["path_state_writes"] = store.metrics.writes
			out.Persistence["inventory_index_reads"] = store.metrics.indexReads
			out.Persistence["reconcile_millis"] = time.Since(turnStarted).Milliseconds()
			out.Persistence["source_paths_visited"] = int64(out.Counts.Visited)
			out.Persistence["source_bytes_hashed"] = out.Counts.HashBytesRead
			out.Persistence["trigger_"+trigger] = 1
		}
	}()
	root := req.Root
	mode := normalizeScanMode(req.Mode)
	started := req.StartedAt
	if started.IsZero() {
		started = time.Now().UTC()
	}
	workerKey := strings.TrimSpace(req.WorkerKey)
	if workerKey == "" {
		workerKey = "node-agent.watched_root." + root.Config.RootKey
	}
	if err := store.EnsureRoot(root.Config.RootKey); err != nil {
		return ScanResult{}, err
	}
	dirtyHints, err := store.ListDirtyHints(root.Config.RootKey)
	if err != nil {
		return ScanResult{}, err
	}
	observedHints := dirtyHints
	dirtyHints, ignoredHintPaths := effectiveDirtyHints(root, dirtyHints)
	if len(ignoredHintPaths) > 0 {
		ignored := []DirtyHint{}
		for _, hint := range observedHints {
			for _, path := range ignoredHintPaths {
				if hint.RelativePath == path {
					ignored = append(ignored, hint)
					break
				}
			}
		}
		if _, err := store.ClearObservedDirtyHints(root.Config.RootKey, ignored); err != nil {
			return ScanResult{}, err
		}
	}
	checkpoint, checkpointErr := store.LoadCheckpoint(root.Config.RootKey)
	if checkpointErr != nil && !IsNotExist(checkpointErr) {
		return ScanResult{}, checkpointErr
	}
	consumedHints := dirtyHints
	for _, path := range checkpoint.DeferredHashPaths {
		dirtyHints = append(dirtyHints, DirtyHint{RelativePath: path, HintKind: DirtyHintModified, Source: "deferred_hash"})
	}
	if mode == ScanModeAuto {
		mode = autoScanMode(root, checkpoint, dirtyHints, started)
	}
	if req.Force {
		mode = ScanModeFull
	}
	if mode == ScanModeDirty && hasRescanHint(dirtyHints) {
		mode = ScanModeFull
	}
	trigger = "idle_skip"
	if mode == ScanModeDirty {
		trigger = "dirty_hint"
		if len(consumedHints) == 0 {
			trigger = "deferred_hash"
		}
	} else if mode == ScanModeFull {
		switch {
		case req.Force || normalizeScanMode(req.Mode) == ScanModeFull:
			trigger = "explicit_verification"
		case !root.RootReachable:
			trigger = "source_unavailable"
		case !coverageConfigMatches(root, checkpoint):
			trigger = "configuration_changed"
		case checkpoint.FullScanID != "":
			trigger = "full_continuation"
		case hasRescanHint(dirtyHints):
			trigger = "coverage_repair"
		case checkpoint.LastFullRescanAt == nil:
			trigger = "initial_inventory"
		default:
			trigger = "periodic_integrity"
		}
	}

	result := ScanResult{
		OutputsPreviouslyCurrent: coverageConfigMatches(root, checkpoint) && checkpoint.OutputsCurrent && !checkpoint.PendingRescan,
		forceHash:                req.Force || req.Mode == ScanModeFull || mode == ScanModeDirty,
		RootKey:                  root.Config.RootKey,
		Mode:                     mode,
		Status:                   RunStatusHealthy,
		StartedAt:                started,
		Counts: ScanCounts{
			DirtyHintsBefore:  len(dirtyHints),
			IgnoredDirtyHints: len(ignoredHintPaths),
			IgnoredBySource:   map[string]int{},
		},
	}
	result.stabilityHints = map[string]DirtyHint{}
	result.subtreeScans = map[string]SubtreeScan{}
	if coverageConfigMatches(root, checkpoint) {
		for path, scan := range checkpoint.SubtreeScans {
			for _, hint := range dirtyHints {
				if hint.RelativePath == path && hint.Generation == scan.Generation {
					result.subtreeScans[path] = scan
				}
			}
		}
	}
	if mode == ScanModeFull {
		result.fullScanID = checkpoint.FullScanID
		if !coverageConfigMatches(root, checkpoint) || req.Force || normalizeScanMode(req.Mode) == ScanModeFull {
			result.fullScanID = ""
		}
		if result.fullScanID == "" {
			result.fullScanID = rand.Text()
		} else {
			result.fullScanAfter, result.fullScanResumed = checkpoint.FullScanAfter, checkpoint.FullScanAfter != ""
		}
	}
	for _, hint := range consumedHints {
		result.stabilityHints[hint.RelativePath] = hint
	}
	if root.PolicyResolver != nil {
		result.PolicyVersion = filePolicyVersion(root)
		result.PolicyFingerprint = root.PolicyResolver.Fingerprint()
	}
	if mode == RunStatusSkipped {
		return finishScan(store, root, workerKey, result, checkpoint, dirtyHints, "no dirty hints and full rescan is not due")
	}
	if !root.RootReachable {
		finding := rootUnavailableFinding(root.Config.RootKey, "watched root path is not reachable")
		_ = store.SaveFinding(finding)
		result.Findings = append(result.Findings, finding)
		result.Counts.Findings = len(result.Findings)
		result.Status = RunStatusBlocked
		result.Message = "watched root is not reachable"
		return finishScan(store, root, workerKey, result, checkpoint, dirtyHints, result.Message)
	}
	if info, err := os.Stat(root.RootPath); err != nil || !info.IsDir() {
		message := "watched root is not reachable"
		if err == nil {
			message = "watched root is not a directory"
		}
		finding := rootUnavailableFinding(root.Config.RootKey, message)
		_ = store.SaveFinding(finding)
		result.Findings = append(result.Findings, finding)
		result.Counts.Findings = len(result.Findings)
		result.Status = RunStatusBlocked
		result.Message = message
		return finishScan(store, root, workerKey, result, checkpoint, dirtyHints, message)
	}
	store.sourceInfo, err = os.Stat(root.RootPath)
	if err != nil {
		return ScanResult{}, err
	}
	indexStarted := time.Now()
	store, err = store.openInventory(ctx, root.Config.RootKey, mode == ScanModeFull)
	if err != nil {
		return ScanResult{}, err
	}
	defer store.inventory.close()
	result.Persistence = map[string]int64{"inventory_open_millis": time.Since(indexStarted).Milliseconds()}
	if mode == ScanModeFull && store.inventory.bucket("walks").Bucket([]byte(result.fullScanID)) != nil {
		result.fullScanResumed = true
	}

	switch mode {
	case ScanModeFull:
		err = reconcileFull(ctx, store, root, &result, started)
	case ScanModeDirty:
		err = reconcileDirty(ctx, store, root, &result, dirtyHints, started)
	default:
		err = fmt.Errorf("unsupported scan mode %q", mode)
	}
	if err != nil {
		return ScanResult{}, err
	}
	if result.Status == "" || result.Status == RunStatusHealthy {
		result.Status = statusFromResult(result)
	}
	if result.Message == "" {
		result.Message = "reconciliation completed"
	}
	return finishScan(store, root, workerKey, result, checkpoint, consumedHints, result.Message)
}

func reconcileFull(ctx context.Context, store Store, root ValidatedRoot, result *ScanResult, started time.Time) error {
	complete, err := reconcileIndexedTree(ctx, store, root, result, ".", result.fullScanID, started)
	if err != nil {
		return err
	}
	if !complete && result.Status != RunStatusBlocked {
		// Older readers safely restart at the root; new readers resume the
		// additive indexed queue, whose ordering is not a legacy WalkDir cursor.
		result.fullScanAfter = "."
		if result.inventoryIncomplete {
			return nil
		}
		finding := budgetFinding(root.Config.RootKey, result.Counts)
		result.Findings = append(result.Findings, finding)
		return store.SaveFinding(finding)
	}
	return nil
}

func markExcludedByCurrentPolicy(store Store, root ValidatedRoot, previousStates []PathState, observed map[string]struct{}, now time.Time, result *ScanResult) error {
	for _, previousState := range previousStates {
		if previousState.Status == PathStatusExcluded || previousState.Status == PathStatusDeleted || previousState.Status == PathStatusMissingDeferred {
			continue
		}
		excluded, decision := excludedByCurrentFilePolicy(root, previousState.RelativePath, previousState.Kind == PathKindDirectory)
		included, _ := MatchAny(root.Config.Include, previousState.RelativePath)
		if !excluded && included {
			continue
		}
		observed[previousState.RelativePath] = struct{}{}
		next := previousState
		next.SchemaVersion = PathStateSchemaVersion
		next.Status = PathStatusExcluded
		next.LastSeenAt = now
		next.LastScannedAt = now
		reasonCode := ReasonExcludedFilePolicy
		reason := "excluded by file policy pattern " + decision.Pattern
		if root.PolicyResolver == nil {
			reasonCode = ReasonExcludedByPattern
			reason = "excluded by pattern " + decision.Pattern
		}
		if !excluded {
			reasonCode = ReasonExcludedNoInclude
			reason = "path did not match any include pattern"
		}
		next.Classification = Classification{
			Included:       false,
			ReasonCode:     reasonCode,
			Reason:         reason,
			MatchedExclude: decision.Pattern,
			Safe:           true,
			Policies:       EffectivePolicies(root.Config, previousState.RelativePath),
		}
		if root.PolicyResolver != nil {
			next.Classification = withPolicyEvidence(next.Classification, decision, policyFingerprint(root))
		}
		next.HashStatus = HashStatusNotNeeded
		next.ContentHashURI = ""
		if err := store.SaveObservedPathState(root, next); err != nil {
			return err
		}
		result.Counts.Excluded++
		if root.PolicyResolver != nil {
			result.Counts.IgnoredBySource[string(decision.RuleCategory)]++
		}
		result.Counts.Changed++
		result.ChangedPaths = append(result.ChangedPaths, PathChange{
			RelativePath:   previousState.RelativePath,
			ChangeKind:     PathStatusExcluded,
			PreviousHash:   previousState.ContentHashURI,
			PreviousStatus: previousState.Status,
			CurrentStatus:  next.Status,
		})
	}
	return nil
}

func reconcileDirty(ctx context.Context, store Store, root ValidatedRoot, result *ScanResult, hints []DirtyHint, started time.Time) error {
	seen := map[string]struct{}{}
	limits := scanLimits(root, started, result)
	for _, hint := range hints {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		relativePath := strings.TrimSpace(hint.RelativePath)
		if relativePath == "" || relativePath == "__rescan__" {
			continue
		}
		if _, exists := seen[relativePath]; exists {
			continue
		}
		seen[relativePath] = struct{}{}
		if limits.exhausted() {
			result.Counts.BudgetExhausted++
			break
		}
		if hint.HintKind == DirtyHintSubtree {
			complete, err := reconcileSubtree(ctx, store, root, result, hint, started)
			if err != nil {
				return err
			}
			if complete {
				result.dirtyConsumed = append(result.dirtyConsumed, hint)
			}
			continue
		}
		result.dirtyConsumed = append(result.dirtyConsumed, hint)
		previous, prevErr := store.LoadPathState(root.Config.RootKey, relativePath)
		if prevErr != nil && !IsNotExist(prevErr) {
			return prevErr
		}
		obs := ObservePath(root, relativePath)
		if !obs.Exists && obs.Safe && obs.ErrorCode == "" {
			if prevErr == nil && previous.Status != PathStatusDeleted {
				deleted := deletedState(previous, time.Now().UTC(), false)
				if err := store.SaveObservedPathState(root, deleted); err != nil {
					return err
				}
				result.Counts.Deleted++
				result.Counts.Changed++
				result.ChangedPaths = append(result.ChangedPaths, PathChange{
					RelativePath:   previous.RelativePath,
					ChangeKind:     "deleted",
					PreviousHash:   previous.ContentHashURI,
					PreviousStatus: previous.Status,
					CurrentStatus:  deleted.Status,
				})
			}
			continue
		}
		if obs.Kind == PathKindDirectory {
			result.Counts.Directories++
		} else {
			result.Counts.Files++
		}
		result.Counts.Visited++
		state, change, err := reconcileObservation(store, root, previous, obs, result, "")
		if err != nil {
			return err
		}
		_ = state
		if change != nil {
			result.ChangedPaths = append(result.ChangedPaths, *change)
		}
	}
	return nil
}

func reconcileObservation(store Store, root ValidatedRoot, previous PathState, obs PathObservation, result *ScanResult, generation string) (PathState, *PathChange, error) {
	now := time.Now().UTC()
	classification := ClassifyPath(obs, root)
	state := PathState{
		FullScanID:       previous.FullScanID,
		SchemaVersion:    PathStateSchemaVersion,
		RootKey:          root.Config.RootKey,
		PathKey:          PathKey(root.Config.RootKey, obs.RelativePath),
		RelativePath:     obs.RelativePath,
		Status:           statusForClassification(classification),
		Kind:             obs.Kind,
		Classification:   classification,
		SizeBytes:        obs.SizeBytes,
		Mode:             obs.Mode,
		Fidelity:         obs.Fidelity,
		FirstSeenAt:      previous.FirstSeenAt,
		LastSeenAt:       now,
		LastScannedAt:    now,
		HashStatus:       HashStatusNotNeeded,
		LastErrorCode:    obs.ErrorCode,
		LastErrorMessage: obs.Error,
	}
	if !obs.ModifiedAt.IsZero() {
		modified := obs.ModifiedAt
		state.ModifiedAt = &modified
	}
	if state.FirstSeenAt.IsZero() {
		state.FirstSeenAt = now
	}
	if previous.DeletedAt != nil && state.Status == PathStatusDeleted {
		state.DeletedAt = previous.DeletedAt
	}
	preserveOutputState(previous, &state)
	if state.Status == PathStatusIncluded && obs.Kind == PathKindFile {
		state.HashObservedAt = hashObservationSince(previous, obs, now)
		if hint, ok := result.stabilityHints[obs.RelativePath]; ok {
			if observed := stableNativeObservation(hint, obs, now); observed != nil {
				state.HashObservedAt = observed
			}
		}
		state.HashVerifiedAt = previous.HashVerifiedAt
		hashURI, hashStatus, err := hashStableFile(root, obs.RelativePath, previous, &state, result)
		if err != nil {
			state.HashStatus = HashStatusError
			state.LastErrorCode = HashStatusError
			state.LastErrorMessage = err.Error()
			result.Counts.Errors++
		} else {
			state.ContentHashURI = hashURI
			state.HashStatus = hashStatus
		}
	} else if state.Status == PathStatusSkipped && classification.ReasonCode == ReasonSkippedTooLarge {
		state.HashStatus = HashStatusTooLarge
	} else if obs.Kind != PathKindFile {
		state.HashStatus = HashStatusNotRegularFile
	}
	if err := recordObservationFinding(store, root, state, result); err != nil {
		return PathState{}, nil, err
	}
	countState(result, state)
	change := stateChange(previous, state)
	if change == nil && root.Config.SchemaVersion == IndependentConfigSchemaVersion && previous.Classification.Policies != state.Classification.Policies {
		change = &PathChange{
			RelativePath:   state.RelativePath,
			ChangeKind:     "policy_changed",
			PreviousHash:   previous.ContentHashURI,
			CurrentHash:    state.ContentHashURI,
			PreviousStatus: previous.Status,
			CurrentStatus:  state.Status,
		}
	}
	if change != nil {
		result.Counts.Changed++
	} else {
		result.Counts.Unchanged++
	}
	reusedHash := state.FullScanID == previous.FullScanID && state.HashStatus == HashStatusUnchanged && state.HashVerifiedAt == previous.HashVerifiedAt
	unchangedNonFile := state.Kind != PathKindFile && state.HashStatus == previous.HashStatus
	if change == nil && (reusedHash || unchangedNonFile) {
		if store.inventory != nil {
			if err := store.inventory.upsert(previous, generation); err != nil {
				return PathState{}, nil, err
			}
		}
		return previous, nil, nil
	}
	if err := store.SaveObservedPathState(root, state); err != nil {
		return PathState{}, nil, err
	}
	if generation != "" {
		if err := store.inventory.markSeen(obs.RelativePath, generation); err != nil {
			return PathState{}, nil, err
		}
	}
	return state, change, nil
}

func preserveOutputState(previous PathState, state *PathState) {
	state.SyncStatus = previous.SyncStatus
	state.IndexStatus = previous.IndexStatus
	state.DeletionStatus = previous.DeletionStatus
	state.BackupStatus = previous.BackupStatus
	state.BackupMode = previous.BackupMode
	state.LocalObjectID = previous.LocalObjectID
	state.LocalVersionID = previous.LocalVersionID
	state.LocalSyncOutboxID = previous.LocalSyncOutboxID
	state.LocalBackupArtifactID = previous.LocalBackupArtifactID
	state.LocalBackupOutboxID = previous.LocalBackupOutboxID
	state.LocalBackupBatchID = previous.LocalBackupBatchID
	state.LastQueuedHashURI = previous.LastQueuedHashURI
	state.LastSyncedHashURI = previous.LastSyncedHashURI
	state.LastSyncedModifiedAt = previous.LastSyncedModifiedAt
	state.LastQueuedMetadataMtime = previous.LastQueuedMetadataMtime
	state.LastSyncedMetadataSequence = previous.LastSyncedMetadataSequence
	state.LastQueuedFileObservation = previous.LastQueuedFileObservation
	state.LastFileObservationSequence = previous.LastFileObservationSequence
	state.LastQueuedBackupHashURI = previous.LastQueuedBackupHashURI
	state.LastBackedUpHashURI = previous.LastBackedUpHashURI
	state.MainObjectID = previous.MainObjectID
	state.MainVersionID = previous.MainVersionID
	state.MainBlobID = previous.MainBlobID
	state.MainBackupBatchID = previous.MainBackupBatchID
	state.MainBackupItemID = previous.MainBackupItemID
	state.PrivateBackupOperationID = previous.PrivateBackupOperationID
	state.FileTransferID = previous.FileTransferID
	state.FileTransferStorageEntryID = previous.FileTransferStorageEntryID
	state.DeletionRequestID = previous.DeletionRequestID
	state.BackupDeletionMarkerID = previous.BackupDeletionMarkerID
	state.LastOutputPlannedAt = previous.LastOutputPlannedAt
	state.LastOutputAppliedAt = previous.LastOutputAppliedAt
	state.LastBackupQueuedAt = previous.LastBackupQueuedAt
	state.LastBackedUpAt = previous.LastBackedUpAt
	state.LastOutputErrorCode = previous.LastOutputErrorCode
	state.LastOutputErrorMessage = previous.LastOutputErrorMessage
	state.LastBackupErrorCode = previous.LastBackupErrorCode
	state.LastBackupErrorMessage = previous.LastBackupErrorMessage
}

func reconcileDeletedPaths(store Store, root ValidatedRoot, previous []PathState, observed map[string]struct{}, result *ScanResult) error {
	candidates := []PathState{}
	active := 0
	for _, state := range previous {
		if deletionReconcileActiveState(state) {
			active++
		}
		if _, ok := observed[state.RelativePath]; ok {
			continue
		}
		if !deletionReconcileCandidate(state) {
			continue
		}
		candidates = append(candidates, state)
	}
	if len(candidates) == 0 {
		return nil
	}
	percent := 0
	if active > 0 {
		percent = (len(candidates) * 100) / active
	}
	massDelete := len(candidates) >= root.Config.DeletePolicy.MassDeleteThresholdCount &&
		percent >= root.Config.DeletePolicy.MassDeleteThresholdPercent
	now := time.Now().UTC()
	if massDelete {
		finding := Finding{
			RootKey:  root.Config.RootKey,
			Severity: FindingSeverityCritical,
			Status:   FindingStatusOpen,
			Kind:     FindingMassDeleteDeferred,
			Summary:  "mass deletion protection deferred deletion output",
			Details: mustJSON(map[string]any{
				"candidate_count": len(candidates),
				"active_count":    active,
				"percent":         percent,
			}),
		}
		result.Findings = append(result.Findings, finding)
		if err := store.SaveFinding(finding); err != nil {
			return err
		}
		result.Status = RunStatusRequiresManualAction
	}
	for _, previousState := range candidates {
		next := deletedState(previousState, now, massDelete)
		if err := store.SaveObservedPathState(root, next); err != nil {
			return err
		}
		if massDelete {
			result.Counts.MissingDeferred++
		} else {
			result.Counts.Deleted++
		}
		result.Counts.Changed++
		result.ChangedPaths = append(result.ChangedPaths, PathChange{
			RelativePath:   previousState.RelativePath,
			ChangeKind:     next.Status,
			PreviousHash:   previousState.ContentHashURI,
			PreviousStatus: previousState.Status,
			CurrentStatus:  next.Status,
		})
	}
	return nil
}

func deletionReconcileActiveState(state PathState) bool {
	if state.Status == PathStatusDeleted || state.Status == PathStatusMissingDeferred {
		return false
	}
	if state.Status == PathStatusExcluded && !backedDirectoryMetadataState(state) {
		return false
	}
	return true
}

func deletionReconcileCandidate(state PathState) bool {
	if state.Status == PathStatusDeleted || state.Status == PathStatusMissingDeferred {
		return false
	}
	if state.Status == PathStatusExcluded && !backedDirectoryMetadataState(state) {
		return false
	}
	return true
}

func backedDirectoryMetadataState(state PathState) bool {
	if state.Kind != PathKindDirectory || state.Classification.ReasonCode != ReasonExcludedDirectoryMetadata {
		return false
	}
	return state.BackupStatus == OutputStatusQueued ||
		state.BackupStatus == OutputStatusRecorded ||
		state.BackupStatus == OutputStatusAlreadyCurrent ||
		state.LastQueuedBackupHashURI != "" ||
		state.LastBackedUpHashURI != ""
}

func deletedState(previous PathState, now time.Time, deferred bool) PathState {
	next := previous
	next.SchemaVersion = PathStateSchemaVersion
	if deferred {
		next.Status = PathStatusMissingDeferred
	} else {
		next.Status = PathStatusDeleted
	}
	next.Kind = PathKindMissing
	next.LastSeenAt = now
	next.LastScannedAt = now
	next.DeletedAt = &now
	next.Classification = Classification{
		Included:   false,
		ReasonCode: ReasonDeletedLocalState,
		Reason:     "path was not observed in the latest successful scan",
		Safe:       true,
		Policies:   previous.Classification.Policies,
	}
	return next
}

func finishScan(store Store, root ValidatedRoot, workerKey string, result ScanResult, previous RootCheckpoint, dirtyHints []DirtyHint, message string) (ScanResult, error) {
	finished := time.Now().UTC()
	result.FinishedAt = finished
	result.DurationMS = finished.Sub(result.StartedAt).Milliseconds()
	result.Message = message
	if result.Status == "" {
		result.Status = statusFromResult(result)
	}
	if result.Status != RunStatusBlocked {
		if result.Mode == ScanModeFull || result.Mode == ScanModeDirty {
			if result.Mode == ScanModeDirty {
				dirtyHints = result.dirtyConsumed
			}
			if result.Mode == ScanModeFull && result.fullScanID != "" {
				var consumed []DirtyHint
				if result.Counts.BudgetExhausted == 0 {
					for _, hint := range dirtyHints {
						if !result.fullScanResumed || hint.HintKind == DirtyHintRescanRequired {
							consumed = append(consumed, hint)
						}
					}
				}
				dirtyHints = consumed
			}
			cleared, err := store.ClearObservedDirtyHints(root.Config.RootKey, dirtyHints)
			if err != nil {
				return ScanResult{}, err
			}
			result.Counts.DirtyHintsCleared = cleared
		}
	}
	var err error
	if result.findingSnapshot == nil {
		result.findingSnapshot, _, err = store.collectFindings(root.Config.RootKey, nil, time.Time{}, nil)
		if err != nil {
			return ScanResult{}, err
		}
	}
	var states []PathState
	result.InventoryUnchanged = result.Mode == ScanModeDirty && coverageConfigMatches(root, previous) &&
		previous.StoredCounts != nil && !previous.PendingRescan && result.Counts.Changed == 0 &&
		result.Counts.Errors == 0 && result.Counts.BudgetExhausted == 0 && result.Counts.HashDeferred == 0
	if result.Status == RunStatusSkipped || result.Mode == RunStatusSkipped || result.InventoryUnchanged {
		if previous.StoredCounts != nil {
			counts := *previous.StoredCounts
			result.Counts.Files, result.Counts.Directories = counts.Files, counts.Directories
			result.Counts.Included, result.Counts.Excluded = counts.Included, counts.Excluded
			result.Counts.Skipped, result.Counts.Deleted = counts.Skipped, counts.Deleted
			result.Counts.MissingDeferred = counts.MissingDeferred
		}
	} else if store.inventory != nil {
		meta := store.inventory.meta
		result.inventorySnapshot, result.inventoryHash = &meta, store.inventory.fingerprint()
		cursor := store.inventory.bucket("deferred").Cursor()
		for key, _ := cursor.First(); key != nil && len(states) < 4096; key, _ = cursor.Next() {
			state, e := store.LoadPathState(root.Config.RootKey, string(key))
			if e != nil {
				return ScanResult{}, e
			}
			if state.SizeBytes <= root.Config.Scan.MaxHashBytesPerRun && state.SizeBytes <= root.Config.Scan.MaxHashFileBytes {
				states = append(states, state)
			}
		}
	} else if result.Status != RunStatusBlocked {
		states, err = store.ListPathStates(root.Config.RootKey, 0)
		if err != nil {
			return ScanResult{}, err
		}
	}
	result.FinishedAt = time.Now().UTC()
	result.DurationMS = result.FinishedAt.Sub(result.StartedAt).Milliseconds()
	result.Counts.Findings = result.findingSnapshot.open
	result.Checkpoint = buildCheckpoint(root, workerKey, previous, result, states)
	result.Summary = buildSummary(root, workerKey, result)
	if result.Checkpoint.LastFullRescanAt != nil {
		result.Summary.LastFullScanAt = *result.Checkpoint.LastFullRescanAt
	}
	if store.inventory != nil {
		if err := store.inventory.commit(); err != nil {
			return ScanResult{}, err
		}
	}
	if err := store.SaveCheckpoint(root.Config.RootKey, result.Checkpoint); err != nil {
		return ScanResult{}, err
	}
	if err := store.SaveLatestSummary(root.Config.RootKey, result.Summary); err != nil {
		return ScanResult{}, err
	}
	result.findingReportCache = &findingReportCache{latest: result.findingSnapshot}
	return result, nil
}

func applyStoredStateCounts(result *ScanResult, states []PathState) {
	for _, state := range states {
		countState(result, state)
		switch state.Kind {
		case PathKindFile:
			result.Counts.Files++
		case PathKindDirectory:
			result.Counts.Directories++
		}
	}
}

// A missing timestamp in older path state starts a new stability observation.
// Repeated polls preserve the timestamp; a replacement or metadata change resets it.
func hashObservationSince(previous PathState, obs PathObservation, now time.Time) *time.Time {
	if previous.HashObservedAt != nil && sameHashObservation(previous, obs) {
		return previous.HashObservedAt
	}
	return &now
}

func stableNativeObservation(hint DirtyHint, current PathObservation, now time.Time) *time.Time {
	if hint.Source != "native" || hint.Observation == nil || hint.LastSeenAt.IsZero() || hint.LastSeenAt.After(now) {
		return nil
	}
	observed := hint.Observation
	if !observed.Exists || !observed.Safe || observed.RelativePath != current.RelativePath {
		return nil
	}
	previous := PathState{Kind: observed.Kind, Mode: observed.Mode, SizeBytes: observed.SizeBytes, ModifiedAt: &observed.ModifiedAt, Fidelity: observed.Fidelity}
	if !sameHashObservation(previous, current) {
		return nil
	}
	return &hint.LastSeenAt
}

func sameHashObservation(previous PathState, obs PathObservation) bool {
	if previous.Kind != PathKindFile || obs.Kind != PathKindFile || !obs.Exists || !obs.Safe ||
		previous.Mode != obs.Mode || previous.SizeBytes != obs.SizeBytes || previous.ModifiedAt == nil || !previous.ModifiedAt.Equal(obs.ModifiedAt) {
		return false
	}
	a, b := previous.Fidelity, obs.Fidelity
	return a != nil && b != nil && a.DeviceID != nil && b.DeviceID != nil && a.Inode != nil && b.Inode != nil &&
		*a.DeviceID == *b.DeviceID && *a.Inode == *b.Inode
}

func sameHashFileInfo(before, opened, after os.FileInfo) bool {
	return before.Mode().IsRegular() && opened.Mode().IsRegular() && after.Mode().IsRegular() &&
		os.SameFile(before, opened) && os.SameFile(opened, after) &&
		before.Size() == opened.Size() && opened.Size() == after.Size() &&
		before.ModTime().Equal(opened.ModTime()) && opened.ModTime().Equal(after.ModTime())
}

func hashStableFile(root ValidatedRoot, relativePath string, previous PathState, current *PathState, result *ScanResult) (string, string, error) {
	verifiedAt := previous.HashVerifiedAt
	// Older successful scans hashed on every visit. Their scan timestamp is
	// already verification evidence, not a reason to reread the entire library.
	if verifiedAt == nil && !previous.LastScannedAt.IsZero() {
		verified := previous.LastScannedAt
		verifiedAt = &verified
	}
	if !result.forceHash && current.ModifiedAt != nil && previous.ContentHashURI != "" &&
		(previous.HashStatus == HashStatusComputed || previous.HashStatus == HashStatusUnchanged) &&
		verifiedAt != nil && time.Since(*verifiedAt) >= 0 && time.Since(*verifiedAt) < 24*time.Hour &&
		sameHashObservation(previous, PathObservation{Kind: current.Kind, Exists: true, Safe: current.Classification.Safe, SizeBytes: current.SizeBytes, Mode: current.Mode, ModifiedAt: *current.ModifiedAt, Fidelity: current.Fidelity}) &&
		sameHashObservation(previous, ObservePath(root, relativePath)) {
		current.HashVerifiedAt = verifiedAt
		result.Counts.HashReused++
		return previous.ContentHashURI, HashStatusUnchanged, nil
	}
	target := filepath.Join(root.RootPath, filepath.FromSlash(relativePath))
	before, err := os.Stat(target)
	if err != nil {
		return "", HashStatusError, err
	}
	delay := effectiveHashStability(root.Config.Scan, relativePath, current.SizeBytes, current.Kind)
	// Stability is observed across ordinary scans, never by sleeping while the
	// caller owns the shared sync queue lock. Keep the prior hash until eligible.
	if delay > 0 && (current.HashObservedAt == nil || time.Since(*current.HashObservedAt) < delay) {
		result.Counts.HashDeferred++
		return previous.ContentHashURI, HashStatusDeferred, nil
	}
	if before.Size() > root.Config.Scan.MaxHashFileBytes {
		return "", HashStatusTooLarge, nil
	}
	if before.Size() > root.Config.Scan.MaxHashBytesPerRun-result.Counts.HashBytesRead {
		result.Counts.HashDeferred++
		return previous.ContentHashURI, HashStatusDeferred, nil
	}
	file, err := os.Open(target)
	if err != nil {
		return "", HashStatusError, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return "", HashStatusError, err
	}
	hasher := sha256.New()
	remaining := root.Config.Scan.MaxHashBytesPerRun - result.Counts.HashBytesRead
	read, copyErr := io.Copy(hasher, io.LimitReader(file, remaining))
	result.Counts.HashBytesRead += read
	if copyErr != nil {
		return "", HashStatusError, copyErr
	}
	after, err := os.Lstat(target)
	if err != nil {
		return "", HashStatusError, err
	}
	observed := ObservePath(root, relativePath)
	if read != before.Size() || !sameHashFileInfo(before, opened, after) || !sameHashObservation(*current, observed) {
		current.HashObservedAt = nil
		result.Counts.HashDeferred++
		return previous.ContentHashURI, HashStatusDeferred, nil
	}
	hashURI := "sha256:" + hex.EncodeToString(hasher.Sum(nil))
	verified := time.Now().UTC()
	current.HashVerifiedAt = &verified
	if hashURI == previous.ContentHashURI && previous.HashStatus != "" {
		result.Counts.HashUnchanged++
		return hashURI, HashStatusUnchanged, nil
	}
	result.Counts.HashComputed++
	return hashURI, HashStatusComputed, nil
}

func stateChange(previous PathState, current PathState) *PathChange {
	if previous.RelativePath == "" {
		return &PathChange{
			RelativePath:  current.RelativePath,
			ChangeKind:    "created",
			CurrentHash:   current.ContentHashURI,
			CurrentStatus: current.Status,
		}
	}
	if previous.Status == current.Status &&
		previous.ContentHashURI == current.ContentHashURI &&
		previous.SizeBytes == current.SizeBytes &&
		previous.Classification.ReasonCode == current.Classification.ReasonCode &&
		fidelityFingerprint(previous.Fidelity) == fidelityFingerprint(current.Fidelity) {
		return nil
	}
	kind := "modified"
	if current.Status == PathStatusDeleted || current.Status == PathStatusMissingDeferred {
		kind = current.Status
	} else if previous.Status != current.Status {
		kind = "status_changed"
	}
	return &PathChange{
		RelativePath:   current.RelativePath,
		ChangeKind:     kind,
		PreviousHash:   previous.ContentHashURI,
		CurrentHash:    current.ContentHashURI,
		PreviousStatus: previous.Status,
		CurrentStatus:  current.Status,
	}
}

func buildCheckpoint(root ValidatedRoot, workerKey string, previous RootCheckpoint, result ScanResult, states []PathState) RootCheckpoint {
	checkpoint := previous
	checkpoint.SchemaVersion = CheckpointSchemaVersion
	checkpoint.RootKey = root.Config.RootKey
	checkpoint.WorkerKey = workerKey
	compatible := coverageConfigMatches(root, previous)
	checkpoint.ContentConfigHash = ContentConfigHash(root.Config)
	if !compatible || checkpoint.ObservationConfigHash == "" {
		checkpoint.ObservationConfigHash = root.ConfigHash
		if compatible && previous.ConfigHash != "" {
			checkpoint.ObservationConfigHash = previous.ConfigHash
		}
	}
	checkpoint.ConfigHash = root.ConfigHash
	checkpoint.LastSequence++
	checkpoint.LastStartedAt = &result.StartedAt
	checkpoint.LastFinishedAt = &result.FinishedAt
	checkpoint.RootReachable = result.Status != RunStatusBlocked
	if result.Mode != RunStatusSkipped && !result.InventoryUnchanged {
		if result.inventorySnapshot != nil {
			checkpoint.PathStateCount = result.inventorySnapshot.Count
			checkpoint.PathStateSnapshotHash = result.inventoryHash
			counts := result.inventorySnapshot.Counts
			checkpoint.StoredCounts = &counts
		} else if result.Status != RunStatusBlocked {
			checkpoint.PathStateCount = len(states)
			checkpoint.PathStateSnapshotHash = pathStateSnapshotHash(states)
			inventory := ScanResult{}
			applyStoredStateCounts(&inventory, states)
			checkpoint.StoredCounts = &inventory.Counts
		}
		checkpoint.OutputsCurrent = false
	}
	if result.Status != RunStatusBlocked {
		checkpoint.LastSuccessfulReconcileAt = &result.FinishedAt
		if result.Mode == ScanModeFull && result.Counts.BudgetExhausted == 0 && !result.inventoryIncomplete {
			checkpoint.LastFullRescanAt = &result.FinishedAt
		}
		if result.Mode == ScanModeFull {
			checkpoint.FullScanID, checkpoint.FullScanAfter = "", ""
			if result.Counts.BudgetExhausted > 0 || result.inventoryIncomplete {
				checkpoint.FullScanID, checkpoint.FullScanAfter = result.fullScanID, result.fullScanAfter
			}
		}
		if result.Mode == ScanModeDirty {
			checkpoint.SubtreeScans = result.subtreeScans
		}
		if result.Mode == ScanModeFull && result.Counts.BudgetExhausted == 0 && !result.inventoryIncomplete {
			checkpoint.SubtreeScans = nil
		}
		if result.Mode != RunStatusSkipped && !result.InventoryUnchanged {
			checkpoint.PendingRescan = result.Mode == ScanModeFull && (result.Counts.BudgetExhausted > 0 || result.inventoryIncomplete)
			checkpoint.DeferredHashPaths = nil
			checkpoint.NextHashReadyAt = nil
			if result.inventoryIncomplete {
				retry := time.Now().Add(time.Minute)
				checkpoint.NextHashReadyAt = &retry
			}
		}
		for _, state := range states {
			// An input beyond the configured hash budget needs policy/operator
			// attention, not an immediate full rescan on every ordinary tick.
			if state.Status == PathStatusIncluded && state.Kind == PathKindFile && state.HashStatus == HashStatusDeferred && state.SizeBytes <= root.Config.Scan.MaxHashBytesPerRun && state.SizeBytes <= root.Config.Scan.MaxHashFileBytes {
				checkpoint.PendingRescan = true
				if result.Counts.BudgetExhausted == 0 {
					checkpoint.DeferredHashPaths = append(checkpoint.DeferredHashPaths, state.RelativePath)
				}
				if state.HashObservedAt != nil {
					stability := effectiveHashStability(root.Config.Scan, state.RelativePath, state.SizeBytes, state.Kind)
					due := state.HashObservedAt.Add(stability)
					if checkpoint.NextHashReadyAt == nil || due.Before(*checkpoint.NextHashReadyAt) {
						checkpoint.NextHashReadyAt = &due
					}
				}
			}
		}
		checkpoint.LastErrorCode = ""
		checkpoint.LastErrorMessage = ""
	} else {
		checkpoint.LastErrorCode = ReasonRootUnavailable
		checkpoint.LastErrorMessage = result.Message
	}
	return checkpoint
}

func buildSummary(root ValidatedRoot, workerKey string, result ScanResult) RootSummary {
	summary := RootSummary{
		SchemaVersion:     SummarySchemaVersion,
		RootKey:           root.Config.RootKey,
		WorkerKey:         workerKey,
		Status:            result.Status,
		RootReachable:     result.Status != RunStatusBlocked,
		LastScanAt:        result.FinishedAt,
		Included:          result.Counts.Included,
		Excluded:          result.Counts.Excluded,
		Skipped:           result.Counts.Skipped,
		Deleted:           result.Counts.Deleted,
		MissingDeferred:   result.Counts.MissingDeferred,
		Changed:           result.Counts.Changed,
		HashComputed:      result.Counts.HashComputed,
		BudgetExhausted:   result.Counts.BudgetExhausted,
		DirtyHints:        result.Counts.DirtyHintsBefore - result.Counts.DirtyHintsCleared,
		Findings:          result.Counts.Findings,
		Message:           result.Message,
		GeneratedAt:       result.FinishedAt,
		PolicyVersion:     result.PolicyVersion,
		PolicyFingerprint: result.PolicyFingerprint,
		IgnoredBySource:   copyStringIntMap(result.Counts.IgnoredBySource),
	}
	if result.Mode == ScanModeFull && result.Counts.BudgetExhausted == 0 && !result.inventoryIncomplete && result.Status != RunStatusBlocked {
		summary.LastFullScanAt = result.FinishedAt
	}
	return summary
}

func pathStateSnapshotHash(states []PathState) string {
	builder := strings.Builder{}
	for _, state := range states {
		builder.WriteString(state.RelativePath)
		builder.WriteByte('\n')
		builder.WriteString(state.Status)
		builder.WriteByte('\n')
		builder.WriteString(state.ContentHashURI)
		builder.WriteByte('\n')
		builder.WriteString(fidelityFingerprint(state.Fidelity))
		builder.WriteByte('\n')
	}
	sum := sha256.Sum256([]byte(builder.String()))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func recordPathCollisionFinding(store Store, root ValidatedRoot, seen map[string]string, obs *PathObservation, result *ScanResult) error {
	if obs == nil || obs.Fidelity == nil || root.Config.FidelityPolicy.PathCollisionMode != PathCollisionModeWarn {
		return nil
	}
	key := strings.TrimSpace(obs.Fidelity.CasefoldKey)
	if key == "" {
		return nil
	}
	if store.inventory != nil {
		prefix := key + "\x00"
		cursor := store.inventory.bucket("casefold").Cursor()
		for candidate, _ := cursor.Seek([]byte(prefix)); candidate != nil && strings.HasPrefix(string(candidate), prefix); candidate, _ = cursor.Next() {
			path := strings.TrimPrefix(string(candidate), prefix)
			if path != obs.RelativePath && ObservePath(root, path).Exists {
				seen[key] = path
				break
			}
		}
	}
	if previous, ok := seen[key]; ok && previous != obs.RelativePath {
		obs.Fidelity.Risks = appendUniqueString(obs.Fidelity.Risks, filesystemmeta.FidelityRiskPathCollision)
		finding := Finding{
			RootKey:      root.Config.RootKey,
			Severity:     FindingSeverityWarning,
			Status:       FindingStatusOpen,
			Kind:         FindingPathCollisionWarning,
			RelativePath: obs.RelativePath,
			Summary:      "path has a case or Unicode-normalized name collision inside the watched root",
			Details: mustJSON(map[string]any{
				"casefold_key":  key,
				"previous_path": previous,
				"current_path":  obs.RelativePath,
			}),
		}
		result.Findings = append(result.Findings, finding)
		return store.observeFinding(finding)
	}
	seen[key] = obs.RelativePath
	return nil
}

func recordObservationFinding(store Store, root ValidatedRoot, state PathState, result *ScanResult) error {
	if state.Fidelity == nil {
		return nil
	}
	var finding Finding
	switch {
	case state.Fidelity.Kind == filesystemmeta.ObjectKindSymlink && containsString(state.Fidelity.Risks, filesystemmeta.FidelityRiskExternalReference):
		finding = Finding{
			RootKey:      root.Config.RootKey,
			Severity:     FindingSeverityWarning,
			Status:       FindingStatusOpen,
			Kind:         FindingExternalSymlinkReference,
			RelativePath: state.RelativePath,
			Summary:      "symlink points outside the watched root",
		}
	case state.Fidelity.Kind == filesystemmeta.ObjectKindSpecial:
		finding = Finding{
			RootKey:      root.Config.RootKey,
			Severity:     FindingSeverityWarning,
			Status:       FindingStatusOpen,
			Kind:         FindingSpecialFileObserved,
			RelativePath: state.RelativePath,
			Summary:      "special filesystem entry was observed and skipped",
		}
	case state.Fidelity.Kind == filesystemmeta.ObjectKindPackage && state.Classification.ReasonCode == ReasonExcludedPackageBoundary:
		finding = Finding{
			RootKey:      root.Config.RootKey,
			Severity:     FindingSeverityInfo,
			Status:       FindingStatusOpen,
			Kind:         FindingPackageBoundaryObserved,
			RelativePath: state.RelativePath,
			Summary:      "package directory boundary was observed and not descended into",
		}
	case state.Fidelity.GeneratedMetadata && state.Classification.ReasonCode == ReasonExcludedGeneratedMetadata:
		finding = Finding{
			RootKey:      root.Config.RootKey,
			Severity:     FindingSeverityInfo,
			Status:       FindingStatusOpen,
			Kind:         FindingGeneratedMetadataObserved,
			RelativePath: state.RelativePath,
			Summary:      "generated Apple metadata was observed and excluded",
		}
	default:
		return nil
	}
	finding.Details = mustJSON(map[string]any{
		"fidelity": state.Fidelity,
	})
	result.Findings = append(result.Findings, finding)
	return store.observeFinding(finding)
}

func fidelityFingerprint(obs *filesystemmeta.Observation) string {
	if obs == nil {
		return ""
	}
	raw, _ := json.Marshal(obs)
	return string(raw)
}

func appendUniqueString(values []string, value string) []string {
	if containsString(values, value) {
		return values
	}
	return append(values, value)
}

func containsString(values []string, value string) bool {
	for _, existing := range values {
		if existing == value {
			return true
		}
	}
	return false
}

func statusForClassification(classification Classification) string {
	if classification.Included {
		return PathStatusIncluded
	}
	switch classification.ReasonCode {
	case ReasonSkippedPathEscape, ReasonSkippedSymlink, ReasonSkippedSpecialFile, ReasonSkippedPermissionDenied, ReasonSkippedTooLarge:
		return PathStatusSkipped
	default:
		return PathStatusExcluded
	}
}

func countState(result *ScanResult, state PathState) {
	switch state.Status {
	case PathStatusIncluded:
		result.Counts.Included++
	case PathStatusExcluded:
		result.Counts.Excluded++
		if state.Classification.PolicyRuleSource != "" && state.Classification.PolicyRuleSource != string(filepolicy.RuleCategoryNone) {
			if result.Counts.IgnoredBySource == nil {
				result.Counts.IgnoredBySource = map[string]int{}
			}
			result.Counts.IgnoredBySource[state.Classification.PolicyRuleSource]++
		}
	case PathStatusSkipped:
		result.Counts.Skipped++
	case PathStatusDeleted:
		result.Counts.Deleted++
	case PathStatusMissingDeferred:
		result.Counts.MissingDeferred++
	case PathStatusError:
		result.Counts.Errors++
	}
}

func effectiveDirtyHints(root ValidatedRoot, hints []DirtyHint) ([]DirtyHint, []string) {
	if root.PolicyResolver == nil {
		return hints, nil
	}
	effective := make([]DirtyHint, 0, len(hints))
	ignored := []string{}
	for _, hint := range hints {
		if hint.RelativePath == "" || hint.RelativePath == "__rescan__" {
			effective = append(effective, hint)
			continue
		}
		isDir := false
		if info, err := os.Lstat(filepath.Join(root.RootPath, filepath.FromSlash(hint.RelativePath))); err == nil {
			isDir = info.IsDir()
		}
		excluded, _ := excludedByCurrentFilePolicy(root, hint.RelativePath, isDir)
		if excluded {
			ignored = append(ignored, hint.RelativePath)
			continue
		}
		effective = append(effective, hint)
	}
	return effective, ignored
}

func excludedByCurrentFilePolicy(root ValidatedRoot, relativePath string, isDir bool) (bool, filepolicy.Decision) {
	if IsNotesRecoveryPath(relativePath) {
		return true, filepolicy.Decision{Path: relativePath, Included: false, RuleCategory: filepolicy.RuleCategoryMandatorySafety, Pattern: "owned-notes-recovery-journal"}
	}
	if root.PolicyResolver != nil {
		resolution, err := root.PolicyResolver.Resolve(relativePath, isDir)
		if err == nil {
			return !resolution.Decision.Included, resolution.Decision
		}
	}
	excluded, pattern := MatchAny(root.Config.Exclude, relativePath)
	return excluded, filepolicy.Decision{Path: relativePath, Included: !excluded, RuleCategory: filepolicy.RuleCategoryContract, Pattern: pattern}
}

func policyFingerprint(root ValidatedRoot) string {
	if root.PolicyResolver == nil {
		return ""
	}
	return root.PolicyResolver.Fingerprint()
}

func filePolicyVersion(root ValidatedRoot) string {
	if root.PolicyResolver == nil {
		return ""
	}
	return filepolicy.BuiltInPolicyVersion
}

func copyStringIntMap(input map[string]int) map[string]int {
	if len(input) == 0 {
		return nil
	}
	result := make(map[string]int, len(input))
	for key, value := range input {
		result[key] = value
	}
	return result
}

func statusFromResult(result ScanResult) string {
	if result.Status == RunStatusRequiresManualAction || result.Status == RunStatusBlocked {
		return result.Status
	}
	if result.Counts.BudgetExhausted > 0 || result.Counts.Errors > 0 || hasDegradingFindings(result.Findings) {
		return RunStatusDegraded
	}
	return RunStatusHealthy
}

func hasDegradingFindings(findings []Finding) bool {
	for _, finding := range findings {
		if finding.Severity != FindingSeverityInfo {
			return true
		}
	}
	return false
}

func normalizeScanMode(mode string) string {
	mode = strings.ToLower(strings.TrimSpace(mode))
	switch mode {
	case "", ScanModeAuto:
		return ScanModeAuto
	case ScanModeFull, ScanModeDirty:
		return mode
	default:
		return mode
	}
}

func autoScanMode(root ValidatedRoot, checkpoint RootCheckpoint, hints []DirtyHint, now time.Time) string {
	if !coverageConfigMatches(root, checkpoint) || checkpoint.StoredCounts == nil || !root.RootReachable {
		return ScanModeFull
	}
	if checkpoint.PendingRescan && len(checkpoint.DeferredHashPaths) == 0 {
		return ScanModeFull
	}
	if len(hints) > 0 {
		return ScanModeDirty
	}
	if checkpoint.LastFullRescanAt == nil {
		return ScanModeFull
	}
	interval, err := time.ParseDuration(root.Config.Scan.FullRescanInterval)
	if err != nil || interval <= 0 {
		return ScanModeFull
	}
	if checkpoint.LastFullRescanAt.Add(interval).Before(now) {
		return ScanModeFull
	}
	return RunStatusSkipped
}

func hasRescanHint(hints []DirtyHint) bool {
	for _, hint := range hints {
		if hint.HintKind == DirtyHintRescanRequired || hint.RelativePath == "__rescan__" {
			return true
		}
	}
	return false
}

func relativeFromPath(rootPath, path string) string {
	relativePath, err := filepath.Rel(rootPath, path)
	if err != nil {
		return filepath.ToSlash(filepath.Base(path))
	}
	if relativePath == "" {
		return "."
	}
	return filepath.ToSlash(relativePath)
}

func rootUnavailableFinding(rootKey, message string) Finding {
	return Finding{
		RootKey:  rootKey,
		Severity: FindingSeverityCritical,
		Status:   FindingStatusOpen,
		Kind:     FindingRootUnavailable,
		Summary:  message,
	}
}

func budgetFinding(rootKey string, counts ScanCounts) Finding {
	return Finding{
		RootKey:  rootKey,
		Severity: FindingSeverityWarning,
		Status:   FindingStatusOpen,
		Kind:     FindingScanBudgetExceeded,
		Summary:  "scan budget was exhausted before the root was fully reconciled",
		Details: mustJSON(map[string]any{
			"visited":                         counts.Visited,
			"files":                           counts.Files,
			"directories":                     counts.Directories,
			"deletion_reconciliation_skipped": true,
		}),
	}
}

type scanBudget struct {
	root       ValidatedRoot
	started    time.Time
	maxRuntime time.Duration
	result     *ScanResult
}

func scanLimits(root ValidatedRoot, started time.Time, result *ScanResult) scanBudget {
	maxRuntime, _ := time.ParseDuration(root.Config.Scan.MaxRuntime)
	return scanBudget{root: root, started: started, maxRuntime: maxRuntime, result: result}
}

func (b scanBudget) exhausted() bool {
	if b.root.Config.Scan.MaxFilesPerRun > 0 && b.result.Counts.Files >= b.root.Config.Scan.MaxFilesPerRun {
		return true
	}
	if b.root.Config.Scan.MaxDirsPerRun > 0 && b.result.Counts.Directories >= b.root.Config.Scan.MaxDirsPerRun {
		return true
	}
	if b.maxRuntime > 0 && time.Since(b.started) > b.maxRuntime {
		return true
	}
	return false
}

func (b scanBudget) update(result *ScanResult) {
}

func mustJSON(value map[string]any) json.RawMessage {
	raw, err := json.Marshal(value)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return raw
}
