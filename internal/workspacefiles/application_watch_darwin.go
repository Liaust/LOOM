package workspacefiles

import (
	"os"

	"github.com/fsnotify/fsnotify"
	"golang.org/x/sys/unix"
)

// The fsnotify kqueue backend enumerates a directory to open its children.
// Register only the provider's directory descriptors for membership hints.
func watchApplicationEvents(directories map[string]*applicationWatchDirectory, consume func(<-chan fsnotify.Event, <-chan error) error) error {
	queue, err := unix.Kqueue()
	if err != nil {
		return err
	}
	defer unix.Close(queue)
	unix.CloseOnExec(queue)

	wakeReader, wakeWriter, err := os.Pipe()
	if err != nil {
		return err
	}
	defer wakeReader.Close()
	defer wakeWriter.Close()
	wake := unix.Kevent_t{Ident: uint64(wakeReader.Fd()), Filter: unix.EVFILT_READ, Flags: unix.EV_ADD}
	if _, err := unix.Kevent(queue, []unix.Kevent_t{wake}, nil, nil); err != nil {
		return err
	}

	keys := make(map[uint64]string, len(directories))
	for _, directory := range directories {
		if err := directory.verifyLocation(); err != nil {
			return err
		}
		change := unix.Kevent_t{Ident: uint64(directory.file.Fd()), Filter: unix.EVFILT_VNODE, Flags: unix.EV_ADD | unix.EV_CLEAR,
			Fflags: unix.NOTE_WRITE | unix.NOTE_ATTRIB | unix.NOTE_DELETE | unix.NOTE_RENAME | unix.NOTE_REVOKE}
		if _, err := unix.Kevent(queue, []unix.Kevent_t{change}, nil, nil); err != nil {
			return err
		}
		keys[change.Ident] = directory.watchKey()
	}

	events := make(chan fsnotify.Event)
	failures := make(chan error, 1)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		defer close(events)
		var batch [64]unix.Kevent_t
		for {
			count, err := unix.Kevent(queue, nil, batch[:], nil)
			if err == unix.EINTR {
				continue
			}
			if err != nil {
				failures <- err
				return
			}
			for _, event := range batch[:count] {
				if event.Filter == unix.EVFILT_READ {
					return
				}
				name := keys[event.Ident]
				if name == "" || event.Flags&(unix.EV_EOF|unix.EV_ERROR) != 0 ||
					event.Fflags&(unix.NOTE_RENAME|unix.NOTE_DELETE|unix.NOTE_REVOKE) != 0 {
					return
				}
				select {
				case events <- fsnotify.Event{Name: name, Op: fsnotify.Write}:
				case <-stop:
					return
				}
			}
		}
	}()
	err = consume(events, failures)
	close(stop)
	_ = wakeWriter.Close()
	<-done
	return err
}
