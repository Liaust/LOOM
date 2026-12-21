package workspacefiles

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"strings"

	"golang.org/x/sys/unix"
	"loom.local/loom/internal/filesystemmeta"
)

// A substituted FIFO must not block the daemon before its descriptor is checked.
func openNonblocking(root *os.Root, relative string) (*os.File, error) {
	return openSourcePath(root, relative, false)
}

func openSourcePath(root *os.Root, relative string, stayOnMount bool) (*os.File, error) {
	current, err := root.OpenFile(".", os.O_RDONLY|unix.O_NONBLOCK|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	if relative == "." {
		return current, nil
	}
	var mount uint64
	if stayOnMount {
		mount, err = filesystemmeta.MountIDAt(int(current.Fd()), "")
		if err != nil {
			current.Close()
			return nil, err
		}
	}
	parts := strings.Split(relative, "/")
	for index, part := range parts {
		flags := unix.O_RDONLY | unix.O_NONBLOCK | unix.O_NOFOLLOW | unix.O_CLOEXEC
		if index < len(parts)-1 {
			flags |= unix.O_DIRECTORY
		}
		fd, openErr := unix.Openat(int(current.Fd()), part, flags, 0)
		_ = current.Close()
		if openErr != nil {
			if errors.Is(openErr, unix.ELOOP) || errors.Is(openErr, unix.ENOTDIR) {
				return nil, fs.ErrPermission
			}
			return nil, openErr
		}
		current = os.NewFile(uintptr(fd), part)
		if stayOnMount {
			found, err := filesystemmeta.MountIDAt(fd, "")
			if err != nil || found != mount {
				current.Close()
				return nil, fs.ErrPermission
			}
		}
	}
	return current, nil
}

// Missing entries are still eligible for collision/receipt checks by the
// mutation owner. The existing prefix must stay on the original mount.
func (s *Service) checkStorageMount(root Root, relative string) error {
	handle, err := s.openRoot(root)
	if err != nil {
		return err
	}
	defer handle.Close()
	parent, err := openSourcePath(handle, path.Dir(relative), true)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer parent.Close()
	parentMount, err := filesystemmeta.MountIDAt(int(parent.Fd()), "")
	if err != nil {
		return err
	}
	targetMount, err := filesystemmeta.MountIDAt(int(parent.Fd()), path.Base(relative))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil || parentMount != targetMount {
		return fs.ErrPermission
	}
	return nil
}
