package workspacefiles

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io/fs"
)

var ErrStatRevisionUnavailable = errors.New("files: enhanced stat revision unavailable")

type statRevisionContextKey struct{}

// WithStatRevision requests replacement-aware weak revisions for ordinary
// filesystem reads. Application views continue to use their existing tags.
func WithStatRevision(ctx context.Context) context.Context {
	return context.WithValue(ctx, statRevisionContextKey{}, true)
}

func wantsStatRevision(ctx context.Context) bool {
	wanted, _ := ctx.Value(statRevisionContextKey{}).(bool)
	return wanted
}

type statRevisionIdentity struct {
	device, inode              uint64
	changeSeconds, changeNanos int64
}

func revisionEntry(relative string, info fs.FileInfo, enhanced bool) (Entry, error) {
	result := entry(relative, info)
	if !enhanced {
		return result, nil
	}
	identity, ok := fileStatRevisionIdentity(info)
	if !ok || identity.inode == 0 || (identity.changeSeconds == 0 && identity.changeNanos == 0) {
		return Entry{}, ErrStatRevisionUnavailable
	}
	modified := result.ModifiedAt
	data := make([]byte, 0, len("loom:file:stat-v2")+7*8)
	data = append(data, "loom:file:stat-v2"...)
	data = binary.BigEndian.AppendUint64(data, uint64(result.Size))
	data = binary.BigEndian.AppendUint64(data, uint64(modified.Unix()))
	data = binary.BigEndian.AppendUint64(data, uint64(modified.Nanosecond()))
	data = binary.BigEndian.AppendUint64(data, identity.device)
	data = binary.BigEndian.AppendUint64(data, identity.inode)
	data = binary.BigEndian.AppendUint64(data, uint64(identity.changeSeconds))
	data = binary.BigEndian.AppendUint64(data, uint64(identity.changeNanos))
	digest := sha256.Sum256(data)
	hexDigest := hex.EncodeToString(digest[:])
	result.Revision = `W/"` + hexDigest[:32] + "-" + hexDigest[32:] + `"`
	return result, nil
}
