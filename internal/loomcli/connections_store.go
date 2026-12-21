package loomcli

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"golang.org/x/sys/unix"
	"gopkg.in/yaml.v3"

	"loom.local/loom/internal/identity"
)

const (
	connectionInventoryFile = "loom-connections.yaml"
	connectionInventoryLock = "loom-connections.lock"
	connectionFileLimit     = 1 << 20
)

type connectionInventory struct {
	Version     int                     `yaml:"version"`
	Profile     string                  `yaml:"profile"`
	Host        string                  `yaml:"host"`
	Connections []connectionDeclaration `yaml:"connections"`
	Hermes      bool                    `yaml:"-"`
}

func openConnectionInventory() (*os.File, connectionInventory, error) {
	profile := identity.ResolveRuntimeProfile()
	if profile.Name == "" {
		return nil, connectionInventory{}, errors.New("connections require a bound native profile")
	}
	host, err := os.Hostname()
	if err != nil || host == "" {
		return nil, connectionInventory{}, errors.New("could not establish the local host for connections")
	}
	fd, err := unix.Open(profile.Home, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, connectionInventory{}, fmt.Errorf("open native profile home: %w", err)
	}
	return os.NewFile(uintptr(fd), "native profile home"), connectionInventory{
		Version: 1, Profile: profile.Name, Host: host, Hermes: os.Getenv("OPENCLAW_SHELL") == "",
	}, nil
}

func openConnectionFile(root *os.File, name string, flags int, private bool) (*os.File, error) {
	flags |= unix.O_NONBLOCK | unix.O_CLOEXEC
	// An exclusive create already rejects a final symlink. Keep creation
	// separate from no-follow lookup so concurrent first writers can retry it.
	if flags&unix.O_EXCL == 0 {
		flags |= unix.O_NOFOLLOW
	}
	fd, err := unix.Openat(int(root.Fd()), name, flags, 0600)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), name)
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() || (private && info.Mode().Perm()&0077 != 0) {
		file.Close()
		return nil, errors.New("unexpected file type or permissions")
	}
	return file, nil
}

func readConnectionFile(file *os.File) ([]byte, error) {
	contents, err := io.ReadAll(io.LimitReader(file, connectionFileLimit+1))
	if err != nil {
		return nil, err
	}
	if len(contents) > connectionFileLimit {
		return nil, errors.New("file is too large")
	}
	return contents, nil
}

func (inventory *connectionInventory) read(root *os.File) error {
	file, err := openConnectionFile(root, connectionInventoryFile, unix.O_RDONLY, true)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open connection metadata: %w", err)
	}
	defer file.Close()
	contents, err := readConnectionFile(file)
	if err != nil {
		return fmt.Errorf("read connection metadata: %w", err)
	}
	var saved connectionInventory
	decoder := yaml.NewDecoder(bytes.NewReader(contents))
	decoder.KnownFields(true)
	if err := decoder.Decode(&saved); err != nil || decoder.Decode(new(yaml.Node)) != io.EOF {
		return errors.New("invalid connection metadata")
	}
	if saved.Version != inventory.Version || saved.Profile != inventory.Profile || saved.Host != inventory.Host {
		return errors.New("connection metadata belongs to another profile or host, or uses an unsupported format")
	}
	seen := make(map[[2]string]bool, len(saved.Connections))
	for _, entry := range saved.Connections {
		key := [2]string{entry.Kind, entry.Name}
		if seen[key] || entry.validate() != nil {
			return errors.New("invalid or duplicate connection declaration")
		}
		seen[key] = true
	}
	inventory.Connections = saved.Connections
	return nil
}

func (inventory *connectionInventory) change(root *os.File, action string, entry connectionDeclaration, accountChanged, purposeChanged bool) (connectionDeclaration, error) {
	lock, err := openConnectionFile(root, connectionInventoryLock, unix.O_RDWR, true)
	if errors.Is(err, os.ErrNotExist) {
		lock, err = openConnectionFile(root, connectionInventoryLock, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL, true)
		if errors.Is(err, os.ErrExist) {
			lock, err = openConnectionFile(root, connectionInventoryLock, unix.O_RDWR, true)
		}
	}
	if err != nil {
		return connectionDeclaration{}, fmt.Errorf("open connection metadata lock: %w", err)
	}
	defer lock.Close()
	for {
		err := unix.Flock(int(lock.Fd()), unix.LOCK_EX)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EINTR) {
			return connectionDeclaration{}, fmt.Errorf("lock connection metadata: %w", err)
		}
	}
	if err := inventory.read(root); err != nil {
		return connectionDeclaration{}, err
	}
	index := slices.IndexFunc(inventory.Connections, func(saved connectionDeclaration) bool {
		return saved.Kind == entry.Kind && saved.Name == entry.Name
	})
	if action == "add" {
		if index >= 0 {
			return connectionDeclaration{}, errors.New("connection already declared; use connections correct to change it")
		}
		inventory.Connections = append(inventory.Connections, entry)
	} else {
		if index < 0 {
			return connectionDeclaration{}, errors.New("no matching connection declaration")
		}
		saved := inventory.Connections[index]
		if action == "forget" {
			inventory.Connections = slices.Delete(inventory.Connections, index, index+1)
			// Report the forgotten alias without repeating its former metadata.
		} else {
			if accountChanged {
				saved.Account = entry.Account
			}
			if purposeChanged {
				saved.Purpose = entry.Purpose
			}
			inventory.Connections[index] = saved
			entry = saved
		}
	}
	if err := inventory.write(root); err != nil {
		return connectionDeclaration{}, fmt.Errorf("save connection metadata: %w", err)
	}
	return entry, nil
}

func (inventory connectionInventory) write(root *os.File) error {
	contents, err := yaml.Marshal(inventory)
	if err != nil {
		return err
	}
	if len(contents) > connectionFileLimit {
		return errors.New("connection metadata exceeds its size limit")
	}
	directory := int(root.Fd())
	tempName := ".loom-connections-" + rand.Text()
	temp, err := openConnectionFile(root, tempName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, true)
	if err != nil {
		return err
	}
	defer unix.Unlinkat(directory, tempName, 0)
	defer temp.Close()
	if _, err := temp.Write(contents); err != nil {
		return err
	}
	if err := temp.Sync(); err != nil {
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := unix.Renameat(directory, tempName, directory, connectionInventoryFile); err != nil {
		return err
	}
	if err := root.Sync(); err != nil {
		return fmt.Errorf("metadata replaced, but profile directory sync failed: %w", err)
	}
	return nil
}
