package searchstore

import (
	"path"
	"strings"
	"unicode"
	"unicode/utf8"

	"loom.local/loom/internal/boxregistry"
	"loom.local/loom/internal/ids"
	"loom.local/loom/internal/knowledge"
)

const (
	maxChunks    = 32
	maxTitle     = 4096
	maxPath      = 4096
	maxRevision  = 256
	maxLocator   = 512
	maxChunkText = 4096
)

// ObjectKey identifies one independently admitted Notes object. ProjectID is
// empty for a Box area. A producer moving scope explicitly withdraws the old key.
type ObjectKey struct {
	BoxID     string
	ScopeID   string
	ProjectID string
	RootID    string
	ObjectID  string
}

// Projection contains a single exact revision and its bounded retrieval data.
// It carries proposals for Core admission. The caller must enforce current
// read authorization before exposing any of this data.
type Projection struct {
	VersionID      string  `json:"version_id"`
	SourceRevision string  `json:"source_revision"`
	SourceHash     string  `json:"source_hash"`
	Title          string  `json:"title"`
	RelativePath   string  `json:"relative_path"`
	Chunks         []Chunk `json:"chunks,omitempty"`
}

// Chunk carries a stable Core chunk identifier, structural locator and short text.
type Chunk struct {
	ID      string `json:"id"`
	Locator string `json:"locator"`
	Text    string `json:"text"`
}

// Candidate constructs the object's exact, untrusted metadata candidate. For
// a passage the caller adds the matching Chunk.ID before requesting admission.
func (p Projection) Candidate(key ObjectKey) knowledge.NotesSearchCandidate {
	return knowledge.NotesSearchCandidate{
		KnowledgeObjectID:        key.ObjectID,
		NotesSourceRootID:        key.RootID,
		KnowledgeObjectVersionID: p.VersionID,
		SourceRevision:           p.SourceRevision,
		SourceHash:               p.SourceHash,
	}
}

func (key ObjectKey) valid() bool {
	return key.validSource() && typedID(ids.KnowledgeObjectPrefix, key.ObjectID)
}

func (key ObjectKey) validSource() bool {
	return boxregistry.IsBoxRef("box:"+key.BoxID) &&
		typedID(ids.ScopePrefix, key.ScopeID) &&
		(key.ProjectID == "" || typedID(ids.ProjectPrefix, key.ProjectID)) &&
		typedID(ids.NotesSourceRootPrefix, key.RootID)
}

func (key ObjectKey) args() []any {
	return []any{key.BoxID, key.ScopeID, key.ProjectID, key.RootID, key.ObjectID}
}

func (p Projection) valid() bool {
	if !typedID(ids.KnowledgeObjectVersionPrefix, p.VersionID) ||
		!metadataText(p.SourceRevision, maxRevision) || !validHash(p.SourceHash) ||
		!metadataText(p.Title, maxTitle) || !relativePath(p.RelativePath) || len(p.Chunks) > maxChunks {
		return false
	}
	seen := make(map[string]bool, len(p.Chunks))
	for _, chunk := range p.Chunks {
		if !typedID(ids.KnowledgeChunkPrefix, chunk.ID) || seen[chunk.ID] ||
			!metadataText(chunk.Locator, maxLocator) || !shortText(chunk.Text, maxChunkText) {
			return false
		}
		seen[chunk.ID] = true
	}
	return true
}

func typedID(prefix, value string) bool {
	return len(value) == len(prefix)+27 && ids.Validate(prefix, value) == nil
}

func validHash(value string) bool {
	digest, ok := strings.CutPrefix(value, "sha256:")
	return ok && len(digest) == 64 && strings.Trim(digest, "0123456789abcdef") == ""
}

func shortText(value string, maxBytes int) bool {
	return len(value) <= maxBytes && utf8.ValidString(value) &&
		!strings.ContainsRune(value, 0) && strings.TrimSpace(value) != ""
}

func metadataText(value string, maxBytes int) bool {
	return shortText(value, maxBytes) && strings.TrimSpace(value) == value &&
		strings.IndexFunc(value, unicode.IsControl) == -1
}

func relativePath(value string) bool {
	return metadataText(value, maxPath) && path.Clean(value) == value &&
		!path.IsAbs(value) && value != "." && value != ".." &&
		!strings.HasPrefix(value, "../") && !strings.Contains(value, "\\")
}
