package notesworkspacesync

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/fsnotify/fsnotify"
	noderuntime "loom.local/loom/internal/nodeagent/runtime"
	"loom.local/loom/internal/nodeagent/watchedroots"
)

func SharedSourceRepairInterval(dataDir string, scope InventoryScope) time.Duration {
	instance, err := noderuntime.NewStore(dataDir).LoadInstance(noderuntime.WatchedRootWorkerKey(scope.WatchKey))
	if err != nil || instance.IntervalSeconds <= 0 {
		return time.Minute
	}
	return time.Duration(instance.IntervalSeconds) * time.Second
}

type sharedSourceWatch struct {
	watcher  *fsnotify.Watcher
	cancel   context.CancelFunc
	done     chan struct{}
	once     sync.Once
	healthy  atomic.Bool
	watching atomic.Bool
	reason   atomic.Value
	stamp    func() string
	refresh  func(bool) string
	readMu   sync.Mutex
	onFeed   func()
}

func (w *sharedSourceWatch) Healthy() bool  { return w.healthy.Load() }
func (w *sharedSourceWatch) Watching() bool { return w.watching.Load() }
func (w *sharedSourceWatch) Close() error   { w.once.Do(func() { w.cancel(); <-w.done }); return nil }
func (w *sharedSourceWatch) WatchReason() string {
	reason, _ := w.reason.Load().(string)
	return reason
}

func (w *sharedSourceWatch) onFeedChange(wake func()) {
	w.readMu.Lock()
	defer w.readMu.Unlock()
	w.onFeed = wake
}

type sharedWatchFailure string

func (e sharedWatchFailure) Error() string { return string(e) }
func (e sharedWatchFailure) Unwrap() error { return ErrHeld }

func sourceWatchDetail(err error) string {
	var failure sharedWatchFailure
	if errors.As(err, &failure) {
		return string(failure)
	}
	return "watch_registration_failed"
}

func recoverableOwnerWatch(reason string) bool {
	return reason == "watch_owner_not_active" || reason == "watch_observation_unavailable" || reason == "watch_feed_unavailable"
}

func sourceWatchObserving(watch SourceWatch) bool {
	observer, ok := watch.(interface{ Watching() bool })
	return ok && observer.Watching()
}

func sourceWatchLeaseDetail(watch SourceWatch) string {
	if diagnostic, ok := watch.(interface{ WatchReason() string }); ok {
		return diagnostic.WatchReason()
	}
	return "watch_lease_unhealthy"
}

// Both owner files are atomically replaced. A reconnect can detect a feed or
// owner-state change with two stats, even when the wake notification was lost.
func sharedSourceFeedStamp(store watchedroots.Store, rootKey string) string {
	var stamps []string
	for _, file := range []string{store.SourceHintsPath(rootKey), filepath.Join(store.RootDir(rootKey), "watch-observation.json")} {
		info, err := os.Lstat(file)
		if err != nil || !info.Mode().IsRegular() {
			return ""
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return ""
		}
		stamps = append(stamps, fmt.Sprintf("%d:%d:%d:%d", stat.Dev, stat.Ino, info.Size(), info.ModTime().UnixNano()))
	}
	return key(stamps...)
}

// Subscribe to the existing owner's bounded durable hints, not its source tree.
// The scanner may clear its own hints without losing the Notes invalidation.
func StartSharedSourceWatch(ctx context.Context, dataDir string, scope InventoryScope, persist func(context.Context, string) error) (SourceWatch, error) {
	if scope.WatchKey == "" || persist == nil {
		return nil, sharedWatchFailure("watch_identity_missing")
	}
	store := watchedroots.NewStore(dataDir)
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, sharedWatchFailure("watch_backend_unavailable")
	}
	if err = watcher.Add(store.RootDir(scope.WatchKey)); err != nil {
		watcher.Close()
		return nil, sharedWatchFailure("watch_owner_directory_unavailable")
	}
	ctx, cancel := context.WithCancel(ctx)
	w := &sharedSourceWatch{watcher: watcher, cancel: cancel, done: make(chan struct{}),
		stamp: func() string { return sharedSourceFeedStamp(store, scope.WatchKey) }}
	seen := map[string]string{}
	var configHash, consumed string
	read := func(stamp string) error {
		observation, err := store.LoadWatchObservation(scope.WatchKey)
		if err != nil {
			return sharedWatchFailure("watch_observation_unavailable")
		}
		if observation.State != "active" {
			return sharedWatchFailure("watch_owner_not_active")
		}
		feed, err := store.LoadSourceHints(scope.WatchKey)
		if err != nil {
			return sharedWatchFailure("watch_feed_unavailable")
		}
		if feed.RootPath != scope.Root {
			return sharedWatchFailure("watch_root_mismatch")
		}
		if feed.ConfigHash == "" || len(feed.Hints) > 4096 {
			return sharedWatchFailure("watch_feed_invalid")
		}
		repair := !w.healthy.Load() || configHash != feed.ConfigHash
		for key := range seen {
			if _, ok := feed.Hints[key]; !ok {
				repair = true
				break
			}
		}
		next := make(map[string]string, len(feed.Hints))
		for key, hint := range feed.Hints {
			if hint.RootKey != scope.WatchKey || hint.Generation == "" {
				return sharedWatchFailure("watch_hint_identity_mismatch")
			}
			next[key] = hint.Generation
			if seen[key] != hint.Generation && hint.HintKind == watchedroots.DirtyHintRescanRequired {
				repair = true
			}
		}
		if repair {
			if err := persist(ctx, ""); err != nil {
				return sharedWatchFailure("watch_hint_persistence_failed")
			}
		}
		for key, hint := range feed.Hints {
			if repair || seen[key] == hint.Generation {
				continue
			}
			relative := hint.RelativePath
			if relative != "" && !inventoryContains(scope.Prefix, relative) {
				if !inventoryContains(relative, scope.Prefix) {
					continue
				}
				relative = ""
			}
			if !inventoryPath(relative) {
				continue
			}
			if err := persist(ctx, relative); err != nil {
				return sharedWatchFailure("watch_hint_persistence_failed")
			}
		}
		seen = next
		configHash = feed.ConfigHash
		w.healthy.Store(true)
		w.reason.Store("")
		if stamp == w.stamp() {
			consumed = stamp
		}
		return nil
	}
	if err = read(w.stamp()); err != nil {
		w.healthy.Store(false)
		if !recoverableOwnerWatch(sourceWatchDetail(err)) {
			cancel()
			watcher.Close()
			return nil, err
		}
		w.reason.Store(sourceWatchDetail(err))
	}
	w.watching.Store(true)
	fail := func(reason string) {
		alreadyFailed := !w.healthy.Load() && w.WatchReason() == reason
		w.reason.Store(reason)
		w.healthy.Store(false)
		if !recoverableOwnerWatch(reason) {
			w.watching.Store(false)
		}
		if !alreadyFailed {
			_ = persist(ctx, "")
		}
	}
	refresh := func(notify bool) string {
		w.readMu.Lock()
		defer w.readMu.Unlock()
		if ctx.Err() != nil || !w.Watching() {
			return ""
		}
		stamp := w.stamp()
		if stamp != "" && stamp == consumed && w.Healthy() {
			return consumed
		}
		consumed = ""
		if err := read(stamp); err != nil {
			fail(sourceWatchDetail(err))
		} else if notify && consumed != "" && w.onFeed != nil {
			// A feed can advance solely through out-of-scope hints. The owner
			// still needs to checkpoint that it has checked this version.
			w.onFeed()
		}
		return consumed
	}
	w.refresh = refresh
	go func() {
		defer close(w.done)
		defer watcher.Close()
		defer w.healthy.Store(false)
		defer w.watching.Store(false)
		for {
			select {
			case <-ctx.Done():
				return
			case <-watcher.Errors:
				if ctx.Err() == nil {
					w.readMu.Lock()
					fail("watch_event_stream_failed")
					w.readMu.Unlock()
				}
				return
			case event, ok := <-watcher.Events:
				if !ok {
					if ctx.Err() == nil {
						w.readMu.Lock()
						fail("watch_event_stream_failed")
						w.readMu.Unlock()
					}
					return
				}
				name := filepath.Base(event.Name)
				if name != "source-hints.json" && name != "watch-observation.json" {
					continue
				}
				refresh(true)
				if !w.Watching() {
					return
				}
			}
		}
	}()
	return w, nil
}
