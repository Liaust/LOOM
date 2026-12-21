//go:build !linux && !darwin

package workspacefiles

import "github.com/fsnotify/fsnotify"

func watchApplicationEvents(_ map[string]*applicationWatchDirectory, _ func(<-chan fsnotify.Event, <-chan error) error) error {
	return ErrUnknownRoot
}
