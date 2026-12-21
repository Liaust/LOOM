package nodeagent

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
)

// Root's permission bypass must not turn a service-owned atomic replacement
// into a root-owned file. Run mutations as the existing state owner instead.
func validateStoreWriter(store Store, uid int) error {
	for _, path := range []string{store.DataDir, store.ConfigPath, store.StatePath} {
		info, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return fmt.Errorf("cannot verify node-agent state owner: %s", path)
		}
		if int(stat.Uid) != uid {
			return fmt.Errorf("node-agent state %s belongs to uid %d, not current uid %d; run this mutation as the state owner (on Main: sudo -u loom loom-node-agent ...); no state was changed", path, stat.Uid, uid)
		}
	}
	return nil
}

func nodeAgentReadOnlyCommand(path string) bool {
	switch strings.TrimPrefix(path, "loom-node-agent ") {
	case "version", "status", "workers list", "workers status", "outbox status", "outbox list", "inbox status",
		"filesystem roots list", "storage-mount status", "storage-mount cloud status",
		"sync status", "sync records status", "watched-roots list", "watched-roots status", "watched-roots explain",
		"watched-roots backups status", "watched-roots backups failures", "watched-roots backups outbox", "watched-roots backups artifacts":
		return true
	}
	return false
}
