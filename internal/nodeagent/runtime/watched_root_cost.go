package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"loom.local/loom/internal/filesystemconnector"
)

const (
	maxCostInterval     = 31 * 24 * time.Hour
	maxCostEntries      = 16_384
	costDirectoryPage   = 256
	costHeaderBytes     = 1 << 10
	maxCostInstanceSize = 1 << 20
	maxCostReceiptSize  = 16 << 20
	maxCostHistoryBytes = 128 << 20
)

var (
	errCostFileTooLarge  = errors.New("retained file exceeds the per-file read limit")
	errCostReadBudget    = errors.New("retained history exceeds the total read limit")
	errCostOutsideWindow = errors.New("retained receipt header is outside the interval")
)

// ReadWatchedRootCost reads the registration and retained local receipts. It
// does not take a worker lock, initialize the store, or open a queue or inventory.
func (s Store) ReadWatchedRootCost(ctx context.Context, rootKey string, from, until time.Time) (WatchedRootCost, error) {
	if rootKey == "" || rootKey != filesystemconnector.NormalizeRootKey(rootKey) {
		return WatchedRootCost{}, errors.New("cost requires a registered watched-root key")
	}
	if from.IsZero() || !from.Before(until) || until.Sub(from) > maxCostInterval {
		return WatchedRootCost{}, errors.New("cost requires an increasing interval of at most 31 days")
	}
	if err := ctx.Err(); err != nil {
		return WatchedRootCost{}, err
	}

	fd, _, _, err := openDirectoryPathNoFollow(s.DataDir, false)
	if errors.Is(err, fs.ErrNotExist) {
		return WatchedRootCost{}, errors.New("local watched-root registration is missing")
	}
	if err != nil {
		return WatchedRootCost{}, errors.New("cannot safely open local node-agent data")
	}
	defer unix.Close(fd)
	workers, err := openCostDirectory(fd, "workers")
	if errors.Is(err, fs.ErrNotExist) {
		return WatchedRootCost{}, errors.New("local watched-root registration is missing")
	}
	if err != nil {
		return WatchedRootCost{}, errors.New("cannot safely open local workers")
	}
	defer workers.Close()

	workerKey := WatchedRootWorkerKey(rootKey)
	if err := validateCostRegistration(workers, workerKey, rootKey); err != nil {
		return WatchedRootCost{}, err
	}

	report := newWatchedRootCost(from, until)
	history, err := openCostDirectory(int(workers.Fd()), "runs")
	if errors.Is(err, fs.ErrNotExist) {
		return report, nil
	}
	if err != nil {
		return WatchedRootCost{}, errors.New("cannot safely open local run history")
	}
	defer history.Close()
	workerHistory, err := openCostDirectory(int(history.Fd()), workerKey)
	if errors.Is(err, fs.ErrNotExist) {
		return report, nil
	}
	if err != nil {
		return WatchedRootCost{}, errors.New("cannot safely open watched-root history")
	}
	defer workerHistory.Close()

	dirs := []*os.File{workerHistory}
	for _, bucket := range []string{"completed", "failed"} {
		dir, err := openCostDirectory(int(workerHistory.Fd()), bucket)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return WatchedRootCost{}, errors.New("cannot safely open a watched-root history bucket")
		}
		defer dir.Close()
		dirs = append(dirs, dir)
	}
	if err := report.readReceipts(ctx, dirs, workerKey, rootKey, maxCostHistoryBytes); err != nil {
		return WatchedRootCost{}, err
	}
	return report, nil
}

func validateCostRegistration(workers *os.File, workerKey, rootKey string) error {
	instances, err := openCostDirectory(int(workers.Fd()), "instances")
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("local watched-root registration is missing")
	}
	if err != nil {
		return errors.New("cannot safely open local worker registrations")
	}
	defer instances.Close()

	budget := maxCostInstanceSize + 1
	raw, err := readCostFile(instances, workerKey+".json", maxCostInstanceSize, &budget, nil)
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("local watched-root registration is missing")
	}
	if err != nil {
		return errors.New("cannot safely read the local watched-root registration")
	}
	var instance WorkerInstance
	var config struct {
		RootKey string `json:"root_key"`
	}
	if json.Unmarshal(raw, &instance) != nil ||
		instance.Kind != KindWatchedRoot || instance.WorkerKey != workerKey ||
		json.Unmarshal(instance.ConfigJSON, &config) != nil || config.RootKey != rootKey {
		return errors.New("local watched-root registration does not match the requested key")
	}
	return nil
}

func (report *WatchedRootCost) readReceipts(ctx context.Context, dirs []*os.File, workerKey, rootKey string, budget int) error {
	// Detect duplicate filenames across the legacy flat layout and the two
	// retained buckets before counting any receipt for that ID.
	remaining := maxCostEntries
	locations := make(map[string]*os.File)
	for _, dir := range dirs {
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			entries, err := dir.Readdirnames(min(costDirectoryPage, remaining+1))
			if err != nil && !errors.Is(err, io.EOF) {
				return errors.New("cannot enumerate watched-root history")
			}
			if len(entries) > remaining {
				return fmt.Errorf("watched-root history exceeds the %d-entry limit", maxCostEntries)
			}
			remaining -= len(entries)
			for _, name := range entries {
				if !strings.HasSuffix(name, ".json") {
					continue
				}
				if previous, found := locations[name]; found {
					if previous != nil {
						report.Evidence.DuplicateIDs++
					}
					locations[name] = nil
				} else {
					locations[name] = dir
				}
			}
			if errors.Is(err, io.EOF) {
				break
			}
		}
	}

	markers := make(map[[32]byte]bool)
	for name, dir := range locations {
		if err := ctx.Err(); err != nil {
			return err
		}
		if dir == nil {
			continue
		}
		raw, err := readCostFile(dir, name, maxCostReceiptSize, &budget, func(prefix []byte) bool {
			return report.outsideWindowHeader(prefix, workerKey, name)
		})
		switch {
		case errors.Is(err, errCostReadBudget):
			return err
		case errors.Is(err, errCostOutsideWindow):
			report.Evidence.OutsideWindowHeaders++
		case errors.Is(err, errCostFileTooLarge):
			report.Evidence.OversizedReceipts++
		case err != nil:
			report.Evidence.UnreadableReceipts++
		default:
			report.addReceipt(raw, workerKey, rootKey, name, markers)
		}
	}
	return ctx.Err()
}

// Only the ordered, indented header emitted by writeJSONFile for WorkerRun
// can stand in for a full read of an out-of-window receipt. Recognize it with
// JSON tokens so values in result_json cannot substitute for outer fields.
func (report *WatchedRootCost) outsideWindowHeader(prefix []byte, workerKey, filename string) bool {
	decoder := json.NewDecoder(bytes.NewReader(prefix))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	var run WorkerRun
	for _, field := range []struct {
		key   string
		value any
	}{
		{"local_run_id", &run.LocalRunID},
		{"worker_key", &run.WorkerKey},
		{"kind", &run.Kind},
		{"status", &run.Status},
		{"started_at", &run.StartedAt},
		{"finished_at", &run.FinishedAt},
		{"duration_ms", &run.DurationMS},
	} {
		if key, err := decoder.Token(); err != nil || key != field.key || decoder.Decode(field.value) != nil {
			return false
		}
	}
	if !matchesCostReceipt(run, workerKey, filename) || historyBucket(run) == "" || report.includesFinish(*run.FinishedAt) {
		return false
	}
	headerEnd := decoder.InputOffset()
	// Re-encoding the fixed fields catches unfamiliar formatting and verifies
	// the exact writer prefix before relying on its field order.
	header, err := json.MarshalIndent(run, "", "  ")
	if err != nil || !bytes.Equal(prefix[:headerEnd], bytes.TrimSuffix(header, []byte("\n}"))) {
		return false
	}
	if key, err := decoder.Token(); err != nil || key != "result_json" {
		return false
	}
	if !bytes.HasPrefix(prefix[decoder.InputOffset():], []byte(": {\n")) {
		return false
	}
	// An early end or syntax error in the portion already read makes the
	// shortcut unsuitable. The probe must end inside a large object result.
	var result json.RawMessage
	return errors.Is(decoder.Decode(&result), io.ErrUnexpectedEOF)
}

func openCostDirectory(parent int, name string) (*os.File, error) {
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func readCostFile(dir *os.File, name string, limit int, budget *int, skipBody func([]byte) bool) ([]byte, error) {
	parent := int(dir.Fd())
	var listed unix.Stat_t
	if err := unix.Fstatat(parent, name, &listed, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nil, err
	}
	if listed.Mode&unix.S_IFMT != unix.S_IFREG || listed.Nlink != 1 || listed.Size < 0 {
		return nil, errors.New("retained file is not a regular single-link file")
	}
	if listed.Size > int64(limit) {
		return nil, errCostFileTooLarge
	}
	size := int(listed.Size)
	readSize := size + 1 // Allow one extra byte to detect growth.
	if skipBody != nil && size > costHeaderBytes {
		readSize = costHeaderBytes
	}
	if readSize > *budget {
		return nil, errCostReadBudget
	}
	*budget -= readSize
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	var opened unix.Stat_t
	if err := unix.Fstat(fd, &opened); err != nil || !sameUnixFile(listed, opened) {
		return nil, errors.New("retained file changed during open")
	}
	if readSize == size+1 {
		return readCostFileRemainder(file, size, nil)
	}
	var prefix [costHeaderBytes]byte
	if _, err := io.ReadFull(file, prefix[:]); err != nil {
		return nil, err
	}
	if skipBody(prefix[:]) {
		var current unix.Stat_t
		if err := unix.Fstat(fd, &current); err != nil || !sameUnixFile(opened, current) {
			return nil, errors.New("retained file changed during read")
		}
		return nil, errCostOutsideWindow
	}
	remaining := size + 1 - len(prefix)
	if remaining > *budget {
		return nil, errCostReadBudget
	}
	*budget -= remaining
	return readCostFileRemainder(file, size, prefix[:])
}

func readCostFileRemainder(file *os.File, size int, prefix []byte) ([]byte, error) {
	raw := make([]byte, size+1)
	copy(raw, prefix)
	n, err := io.ReadFull(file, raw[len(prefix):])
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	if len(prefix)+n != size {
		return nil, errors.New("retained file changed during read")
	}
	return raw[:size], nil
}
