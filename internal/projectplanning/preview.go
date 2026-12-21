// Package projectplanning compares a scoped offline task snapshot.
package projectplanning

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"loom.local/loom/internal/boxregistry"
)

const SnapshotSchema = "loom.project_planning_snapshot.v1"
const PreviewSchema = "loom.project_planning_preview.v1"
const ContentSnapshotSchema = "loom.project_planning_snapshot.v2"
const ContentPreviewSchema = "loom.project_planning_preview.v2"
const MaxSnapshotBytes = 1 << 20

var (
	ErrUnsupported  = errors.New("planning preview: unsupported snapshot format")
	ErrInconsistent = errors.New("planning preview: inconsistent snapshot")
	revisionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:+-]{0,95}$`)
)

// Selection is supplied independently of the snapshot. BoxID is a stable Box
// ID, not an alias selected through the current profile.
type Selection struct {
	BoxID     string `json:"box_id"`
	AccountID string `json:"account_id"`
	ProjectID string `json:"project_id"`
}

type scope struct {
	Selection
	Provider    string `json:"provider"`
	AccountKind string `json:"account_kind"`
}

type Ref struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type Participant struct {
	Role string `json:"role"`
	ID   string `json:"id"`
}

type Due struct {
	On         string `json:"on,omitempty"`
	At         string `json:"at,omitempty"`
	TimeZone   string `json:"time_zone,omitempty"`
	Recurrence string `json:"recurrence,omitempty"`
}

type Move struct {
	From Ref `json:"from"`
	To   Ref `json:"to"`
}

type Item struct {
	Ref
	Parent            *Ref          `json:"parent,omitempty"`
	Position          *int          `json:"position,omitempty"`
	Visibility        string        `json:"visibility,omitempty"`
	Archived          *bool         `json:"archived,omitempty"`
	Revision          string        `json:"revision,omitempty"`
	State             string        `json:"state,omitempty"`
	History           string        `json:"history,omitempty"`
	ParticipantsState string        `json:"participants_state,omitempty"`
	Participants      []Participant `json:"participants,omitempty"`
	Due               *Due          `json:"due,omitempty"`
	OccurredAt        string        `json:"occurred_at,omitempty"`
	Move              *Move         `json:"move,omitempty"`
}

type record struct {
	Item
	AccountID string          `json:"account_id"`
	ProjectID string          `json:"project_id"`
	Links     []linkInput     `json:"links,omitempty"`
	Content   json.RawMessage `json:"content,omitempty"`
}

type snapshot struct {
	SchemaVersion string   `json:"schema_version"`
	Scope         scope    `json:"scope"`
	Inventory     string   `json:"inventory,omitempty"`
	Records       []record `json:"records"`
}

type Link struct {
	Kind   string `json:"kind"`
	Digest string `json:"digest"`
	URL    string `json:"url,omitempty"`
}

type RecordPreview struct {
	Item
	Links   []Link           `json:"links,omitempty"`
	Content *ContentCoverage `json:"content,omitempty"`
}

type Gap struct {
	Status  string `json:"status"`
	Code    string `json:"code"`
	Subject *Ref   `json:"subject,omitempty"`
}

type Preview struct {
	SchemaVersion string          `json:"schema_version"`
	Scope         scope           `json:"scope"`
	Inventory     string          `json:"inventory,omitempty"`
	Records       []RecordPreview `json:"records"`
	Gaps          []Gap           `json:"gaps"`
}

// ReadPreview accepts one bounded UTF-8 JSON snapshot. Errors use fixed
// messages and never include decoder diagnostics or supplied values.
func ReadPreview(input io.Reader, expected Selection) (Preview, error) {
	preview, _, err := readPreview(input, expected)
	return preview, err
}

func readPreview(input io.Reader, expected Selection) (Preview, map[Ref]ContentEvidence, error) {
	source, err := readSnapshot(input, expected)
	if err != nil {
		return Preview{}, nil, err
	}
	content, err := snapshotContent(source)
	if err != nil {
		return Preview{}, nil, err
	}
	preview, err := mapSnapshot(source, content)
	if err != nil {
		return Preview{}, nil, err
	}
	return preview, content, nil
}

func readSnapshot(input io.Reader, expected Selection) (snapshot, error) {
	if !boxregistry.IsBoxRef("box:"+expected.BoxID) || !validID(expected.AccountID) || !validID(expected.ProjectID) {
		return snapshot{}, inconsistent("select one stable Box ID, account ID, and project ID")
	}
	data, err := io.ReadAll(io.LimitReader(input, MaxSnapshotBytes+1))
	if len(data) > MaxSnapshotBytes {
		return snapshot{}, fmt.Errorf("%w: size limit is 1 MiB", ErrUnsupported)
	}
	if err != nil {
		return snapshot{}, errors.New("planning preview: could not read standard input")
	}
	if !utf8.Valid(data) || !strictStructure(data) {
		return snapshot{}, fmt.Errorf("%w: expected one JSON object with unique fields and bounded nesting", ErrUnsupported)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var source snapshot
	if decoder.Decode(&source) != nil || source.Records == nil ||
		(source.SchemaVersion != SnapshotSchema && source.SchemaVersion != ContentSnapshotSchema) {
		return snapshot{}, fmt.Errorf("%w: expected version 1 or 2 snapshot fields", ErrUnsupported)
	}
	if source.Scope.Provider != "basecamp" {
		return snapshot{}, fmt.Errorf("%w: expected a Basecamp snapshot", ErrUnsupported)
	}
	if source.Scope.AccountKind != "personal" || source.Scope.Selection != expected {
		return snapshot{}, inconsistent("snapshot must match the selected Personal Box, account, and project")
	}
	return source, nil
}

func strictStructure(data []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	root, err := decoder.Token()
	if err != nil || root != json.Delim('{') || !uniqueFields(decoder, root, 1) {
		return false
	}
	_, err = decoder.Token()
	return err == io.EOF
}

func uniqueFields(decoder *json.Decoder, token json.Token, depth int) bool {
	const maxDepth = 8
	switch token {
	case json.Delim('{'):
		if depth > maxDepth {
			return false
		}
		seen := map[string]bool{}
		for decoder.More() {
			key, err := decoder.Token()
			name, ok := key.(string)
			// encoding/json otherwise accepts case-insensitive aliases.
			if err != nil || !ok || !fieldName(name) || seen[name] {
				return false
			}
			seen[name] = true
			value, err := decoder.Token()
			if err != nil || !uniqueFields(decoder, value, depth+1) {
				return false
			}
		}
	case json.Delim('['):
		if depth > maxDepth {
			return false
		}
		for decoder.More() {
			value, err := decoder.Token()
			if err != nil || !uniqueFields(decoder, value, depth+1) {
				return false
			}
		}
	default:
		return true
	}
	_, err := decoder.Token()
	return err == nil
}

func fieldName(name string) bool {
	if name == "" {
		return false
	}
	for _, char := range name {
		if (char < 'a' || char > 'z') && char != '_' {
			return false
		}
	}
	return true
}

func validID(id string) bool {
	if id == "" || id[0] < '1' || id[0] > '9' {
		return false
	}
	_, err := strconv.ParseUint(id, 10, 64)
	return err == nil
}

func inconsistent(message string) error {
	return fmt.Errorf("%w: %s", ErrInconsistent, message)
}

func coverage(value string) bool {
	return slices.Contains([]string{"", "complete", "partial", "unavailable"}, value)
}

func compareRef(a, b Ref) int {
	if a.Kind != b.Kind {
		return strings.Compare(a.Kind, b.Kind)
	}
	// IDs are canonical decimal strings. Length comparison gives numeric order.
	if len(a.ID) != len(b.ID) {
		return len(a.ID) - len(b.ID)
	}
	return strings.Compare(a.ID, b.ID)
}
