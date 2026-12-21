package projectplanning

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"unicode/utf8"
)

var contentDigestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ContentEvidence carries exact field digests in private v2 snapshot input.
// A digest can identify short or predictable text by guessing its contents.
type ContentEvidence struct {
	TitleSHA256 string `json:"title_digest,omitempty"`
	BodySHA256  string `json:"body_digest,omitempty"`
}

// NewContentEvidence hashes exact UTF-8 bytes within the snapshot size bound.
// Nil marks an unobserved field. A pointer to an empty string observes it.
func NewContentEvidence(title, body *string) (ContentEvidence, error) {
	remaining := MaxSnapshotBytes
	var evidence ContentEvidence
	for _, field := range []struct {
		text   *string
		digest *string
	}{{title, &evidence.TitleSHA256}, {body, &evidence.BodySHA256}} {
		if field.text == nil {
			continue
		}
		if len(*field.text) > remaining || !utf8.ValidString(*field.text) {
			return ContentEvidence{}, fmt.Errorf("%w: content source fields require bounded UTF-8", ErrUnsupported)
		}
		remaining -= len(*field.text)
		sum := sha256.Sum256([]byte(*field.text))
		*field.digest = hex.EncodeToString(sum[:])
	}
	return evidence, nil
}

type ContentFieldCoverage string

const (
	ContentObserved    ContentFieldCoverage = "observed"
	ContentUnavailable ContentFieldCoverage = "unavailable"
)

// ContentCoverage describes applicable fields without disclosing their values.
// An omitted field does not apply to the record kind.
type ContentCoverage struct {
	Title ContentFieldCoverage `json:"title,omitempty"`
	Body  ContentFieldCoverage `json:"body,omitempty"`
}

func contentFields(kind string) (title, body bool) {
	switch kind {
	case "task", "card":
		return true, true
	case "comment":
		return false, true
	default:
		return false, false
	}
}

func (e ContentEvidence) validFor(kind string) bool {
	title, body := contentFields(kind)
	return (e.TitleSHA256 == "" || title && contentDigestPattern.MatchString(e.TitleSHA256)) &&
		(e.BodySHA256 == "" || body && contentDigestPattern.MatchString(e.BodySHA256))
}

func (e ContentEvidence) coverage(kind string) *ContentCoverage {
	title, body := contentFields(kind)
	if !title && !body {
		return nil
	}
	var fields ContentCoverage
	if title {
		fields.Title = contentFieldCoverage(e.TitleSHA256)
	}
	if body {
		fields.Body = contentFieldCoverage(e.BodySHA256)
	}
	return &fields
}

func contentFieldCoverage(digest string) ContentFieldCoverage {
	if digest != "" {
		return ContentObserved
	}
	return ContentUnavailable
}

func snapshotContent(source snapshot) (map[Ref]ContentEvidence, error) {
	var content map[Ref]ContentEvidence
	for _, row := range source.Records {
		if row.Content == nil {
			continue
		}
		if source.SchemaVersion != ContentSnapshotSchema {
			return nil, fmt.Errorf("%w: content evidence requires version 2", ErrUnsupported)
		}
		evidence, err := decodeContent(row.Content, row.Kind)
		if err != nil {
			return nil, err
		}
		if content == nil {
			content = make(map[Ref]ContentEvidence)
		}
		content[row.Ref] = evidence
	}
	return content, nil
}

func decodeContent(raw json.RawMessage, kind string) (ContentEvidence, error) {
	// The bounded snapshot structure check has already refused duplicate keys.
	// Reject an empty object, explicit null, unknown fields and empty digests.
	invalid := fmt.Errorf("%w: invalid content evidence fields or digests", ErrUnsupported)
	var fields map[string]string
	if json.Unmarshal(raw, &fields) != nil || len(fields) == 0 {
		return ContentEvidence{}, invalid
	}
	var evidence ContentEvidence
	for field, digest := range fields {
		if digest == "" {
			return ContentEvidence{}, invalid
		}
		switch field {
		case "title_digest":
			evidence.TitleSHA256 = digest
		case "body_digest":
			evidence.BodySHA256 = digest
		default:
			return ContentEvidence{}, invalid
		}
	}
	if !evidence.validFor(kind) {
		return ContentEvidence{}, invalid
	}
	return evidence, nil
}
