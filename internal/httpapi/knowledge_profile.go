package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/localclient"
	"loom.local/loom/internal/requestctx"
)

const knowledgeProfileSource = "knowledge-local-profile"

var errKnowledgeProfileBinding = errors.New("Knowledge profile binding is unavailable")

type knowledgeProfileGrant struct {
	Digest  string   `json:"digest"`
	ActorID string   `json:"actor_id"`
	NodeID  string   `json:"node_id"`
	ScopeID string   `json:"scope_id"`
	BoxID   string   `json:"box_id"`
	Actions []string `json:"actions"`
}

type knowledgeProfileOwner struct{ grantsFile string }
type knowledgeProfileDigestKey struct{}

func (o knowledgeProfileOwner) authenticate(r *http.Request) (context.Context, requestctx.Context, error) {
	ctx := r.Context()
	if local, _ := ctx.Value(localFileTransportKey{}).(bool); !local {
		return ctx, requestctx.Context{}, errRankedNotesDenied
	}
	headers, boxes := r.Header.Values("Authorization"), r.Header.Values("X-Loom-Box")
	if len(headers) != 1 || len(boxes) != 1 {
		return ctx, requestctx.Context{}, errRankedNotesDenied
	}
	token, bearer := strings.CutPrefix(headers[0], "Bearer ")
	digest, ok := localclient.KnowledgeCredentialDigest(token)
	if !bearer || !ok {
		return ctx, requestctx.Context{}, errRankedNotesDenied
	}
	grants, err := o.readGrants()
	if err != nil {
		return ctx, requestctx.Context{}, err
	}
	grant, ok := grants[digest]
	if !ok || grant.BoxID != boxes[0] {
		return ctx, requestctx.Context{}, errRankedNotesDenied
	}
	return context.WithValue(ctx, knowledgeProfileDigestKey{}, digest), requestctx.Context{
		ActorID: grant.ActorID, OriginNodeID: grant.NodeID, ScopeID: grant.ScopeID,
		FreshnessMode: "live_required", Source: knowledgeProfileSource,
	}, nil
}

// The daemon's operator supplies one protected file. Reopening its exact path
// lets atomic replacements revoke credentials or actions without a restart.
func (o knowledgeProfileOwner) readGrants() (map[[sha256.Size]byte]knowledgeProfileGrant, error) {
	path := o.grantsFile
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, errKnowledgeProfileBinding
	}
	dir, err := unix.Open(filepath.Dir(path), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, errKnowledgeProfileBinding
	}
	defer unix.Close(dir)
	var parent unix.Stat_t
	if unix.Fstat(dir, &parent) != nil || !knowledgeServerOwner(parent.Uid) || parent.Mode&0022 != 0 {
		return nil, errKnowledgeProfileBinding
	}
	fd, err := unix.Openat(dir, filepath.Base(path), unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, errKnowledgeProfileBinding
	}
	file := os.NewFile(uintptr(fd), "Knowledge profile binding")
	defer file.Close()

	const limit = 64 << 10
	var info unix.Stat_t
	if unix.Fstat(fd, &info) != nil || !knowledgeServerOwner(info.Uid) ||
		info.Nlink != 1 || info.Mode&unix.S_IFMT != unix.S_IFREG || info.Mode&07137 != 0 ||
		info.Size <= 0 || info.Size > limit {
		return nil, errKnowledgeProfileBinding
	}
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(raw) > limit {
		return nil, errKnowledgeProfileBinding
	}
	var entries []knowledgeProfileGrant
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&entries) != nil || entries == nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		return nil, errKnowledgeProfileBinding
	}
	grants := make(map[[sha256.Size]byte]knowledgeProfileGrant, len(entries))
	actors := make(map[string]bool, len(entries))
	for _, entry := range entries {
		var digest [sha256.Size]byte
		if len(entry.Digest) != hex.EncodedLen(len(digest)) {
			return nil, errKnowledgeProfileBinding
		}
		_, err := hex.Decode(digest[:], []byte(entry.Digest))
		if err != nil || entry.Digest != hex.EncodeToString(digest[:]) ||
			ids.Validate(ids.ActorPrefix, entry.ActorID) != nil || ids.Validate(ids.NodePrefix, entry.NodeID) != nil ||
			ids.Validate(ids.ScopePrefix, entry.ScopeID) != nil || !boxregistry.IsBoxRef("box:"+entry.BoxID) ||
			!slices.Contains(entry.Actions, "read") || actors[entry.ActorID] {
			return nil, errKnowledgeProfileBinding
		}
		for _, action := range entry.Actions {
			switch action {
			case "read", "write", "accept",
				"reject", "correct":
			default:
				return nil, errKnowledgeProfileBinding
			}
		}
		if _, exists := grants[digest]; exists {
			return nil, errKnowledgeProfileBinding
		}
		actors[entry.ActorID], grants[digest] = true, entry
	}
	return grants, nil
}

func knowledgeServerOwner(uid uint32) bool {
	return uid == 0 || uid == uint32(os.Geteuid())
}
