package workspacefiles

import "github.com/fsnotify/fsnotify"

func watchApplicationEvents(directories map[string]*applicationWatchDirectory, consume func(<-chan fsnotify.Event, <-chan error) error) error {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer watcher.Close()
	for _, directory := range directories {
		if err := directory.verifyLocation(); err != nil {
			return err
		}
		// Inotify follows the procfs descriptor link to the admitted inode.
		// The provider file stays open until the watcher closes.
		if err := watcher.Add(directory.watchKey()); err != nil {
			return err
		}
	}
	if len(watcher.WatchList()) != len(directories) {
		return ErrRootChanged
	}
	return consume(watcher.Events, watcher.Errors)
}
