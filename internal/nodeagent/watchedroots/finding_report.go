package watchedroots

import (
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const findingReportLimit = 100

type FindingReportCoverage struct {
	Available    bool `json:"available"`
	ScanComplete bool `json:"scan_complete"`
	Truncated    bool `json:"truncated"`
	Reportable   int  `json:"reportable"`
	Limit        int  `json:"limit"`
}

type findingSnapshot struct {
	dir        string
	info       os.FileInfo
	revision   string
	findings   []Finding
	open       int
	reportable int
}

type findingReportCache struct {
	mu             sync.Mutex
	latest         *findingSnapshot
	externalChange bool
}

// Watched-root findings can change after the scan, for example during backup
// output. Reuse its bounded snapshot only while the same store revision holds.
func (s Store) FindingsForReport(root ValidatedRoot, result ScanResult) ([]Finding, FindingReportCoverage, error) {
	rootKey := root.Config.RootKey
	previous := result.findingSnapshot
	cache := result.findingReportCache
	if cache != nil {
		cache.mu.Lock()
		defer cache.mu.Unlock()
		previous = cache.latest
	}
	snapshot, _, err := s.collectFindings(rootKey, previous, time.Time{}, nil)
	if err != nil {
		return nil, FindingReportCoverage{}, err
	}
	coverage := FindingReportCoverage{
		Available:  snapshot.info != nil,
		Truncated:  snapshot.reportable > findingReportLimit,
		Reportable: snapshot.reportable,
		Limit:      findingReportLimit,
	}
	if cache != nil {
		if snapshot != previous && (previous.info == nil || snapshot.info == nil ||
			!os.SameFile(previous.info, snapshot.info) || previous.revision == snapshot.revision) {
			cache.externalChange = true
		}
		cache.latest = snapshot
	}
	if coverage.Available && cache != nil && !cache.externalChange && root.RootReachable &&
		result.findingsReconciled && result.Status != RunStatusBlocked {
		checkpoint, err := s.LoadCheckpoint(rootKey)
		if err != nil && !IsNotExist(err) {
			return nil, FindingReportCoverage{}, err
		}
		// A later scan can reuse the same root config. Only the checkpoint made
		// by this result can authorize reconciliation from its absence evidence.
		coverage.ScanComplete = checkpoint.ConfigHash == root.ConfigHash &&
			checkpoint.RootKey == result.RootKey && checkpoint.LastSequence == result.Checkpoint.LastSequence &&
			checkpoint.LastFinishedAt != nil && checkpoint.LastFinishedAt.Equal(result.FinishedAt)
	}
	return slices.Clone(snapshot.findings), coverage, nil
}

// The revision is an invalidation token, updated before any finding write under
// the same lock used by readers. It contains no finding data and is never read
// as evidence after restarting a scan or process.
func (s Store) findingRevisionPath(rootKey string) string {
	return filepath.Join(s.RootDir(rootKey), "finding-report-revision")
}

func (s Store) advanceFindingRevision(rootKey string) (string, error) {
	revision := rand.Text()
	return revision, os.WriteFile(s.findingRevisionPath(rootKey), []byte(revision), 0o600)
}

func (s Store) collectFindings(rootKey string, previous *findingSnapshot, resolvedAt time.Time, seen func(string) bool) (*findingSnapshot, int, error) {
	release, err := s.findingsLock(rootKey)
	if err != nil {
		return nil, 0, err
	}
	defer release()
	snapshot := &findingSnapshot{dir: s.findingsDir(rootKey)}
	dir, err := os.Open(snapshot.dir)
	if IsNotExist(err) {
		return snapshot, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	defer dir.Close()
	snapshot.info, err = dir.Stat()
	if err != nil {
		return nil, 0, err
	}
	raw, readErr := os.ReadFile(s.findingRevisionPath(rootKey))
	if readErr != nil && !IsNotExist(readErr) {
		return nil, 0, readErr
	}
	snapshot.revision = string(raw)
	if seen == nil && previous != nil && previous.info != nil && previous.dir == snapshot.dir &&
		previous.revision == snapshot.revision && os.SameFile(previous.info, snapshot.info) && previous.info.ModTime().Equal(snapshot.info.ModTime()) {
		return previous, 0, nil
	}
	resolved := 0
	pageSize := 256
	if seen != nil {
		// Resolution atomically replaces entries in this directory. Collect its
		// names before writing so an active directory cursor cannot skip one.
		pageSize = -1
	}
	for {
		entries, readErr := dir.ReadDir(pageSize)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return nil, resolved, readErr
		}
		for _, entry := range entries {
			if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			path := filepath.Join(snapshot.dir, entry.Name())
			var finding Finding
			if err := readJSONFile(path, &finding); err != nil {
				return nil, resolved, err
			}
			id := strings.TrimSpace(finding.FindingID)
			if id == "" && strings.TrimSpace(finding.Kind) != "" {
				id = FindingID(rootKey, finding.Kind, finding.RelativePath)
			}
			if seen != nil && FindingIsActive(finding) && id != "" && !seen(id) {
				if resolved == 0 {
					snapshot.revision, err = s.advanceFindingRevision(rootKey)
					if err != nil {
						return nil, resolved, err
					}
				}
				finding.FindingID, finding.RootKey = id, rootKey
				finding.Status, finding.LastSeenAt = FindingStatusResolved, resolvedAt
				if err := writeJSONFile(s.findingPath(rootKey, id), finding, 0o600); err != nil {
					return nil, resolved, err
				}
				resolved++
				continue
			}
			if FindingIsReportable(finding) {
				snapshot.add(finding)
			}
		}
		if seen != nil || errors.Is(readErr, io.EOF) {
			break
		}
	}
	if resolved > 0 {
		snapshot.info, err = dir.Stat()
	}
	return snapshot, resolved, err
}

func (snapshot *findingSnapshot) add(finding Finding) {
	snapshot.reportable++
	if FindingIsActive(finding) {
		snapshot.open++
	}
	findings := snapshot.findings
	index := sort.Search(len(findings), func(i int) bool {
		if active, current := FindingIsActive(finding), FindingIsActive(findings[i]); active != current {
			return active
		}
		if findings[i].LastSeenAt.Equal(finding.LastSeenAt) {
			return findings[i].FindingID >= finding.FindingID
		}
		return findings[i].LastSeenAt.Before(finding.LastSeenAt)
	})
	if index >= findingReportLimit {
		return
	}
	if len(findings) < findingReportLimit {
		findings = append(findings, Finding{})
	}
	copy(findings[index+1:], findings[index:])
	findings[index] = finding
	snapshot.findings = findings
}
