package projectplanning

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestContentEvidenceHashesExactBoundedUTF8(t *testing.T) {
	baseline, err := NewContentEvidence(pointer("Fixture é\n"), pointer(""))
	if err != nil || baseline.TitleSHA256 == "" ||
		baseline.BodySHA256 != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Fatal("an observed empty body must have the SHA-256 digest of empty input")
	}
	same, err := NewContentEvidence(pointer("Fixture é\n"), nil)
	if err != nil || same.TitleSHA256 != baseline.TitleSHA256 || same.BodySHA256 != "" {
		t.Fatal("identical bytes must match and an unobserved body must stay absent")
	}
	for _, text := range []string{"fixture é\n", "Fixture é", "Fixture é\r\n", "Fixture e\u0301\n"} {
		changed, err := NewContentEvidence(pointer(text), nil)
		if err != nil || changed.TitleSHA256 == baseline.TitleSHA256 {
			t.Fatal("exact content hashing normalized source text")
		}
	}
	for _, fields := range [][2]*string{{nil, pointer("\xff")}, {pointer(strings.Repeat("a", MaxSnapshotBytes)), pointer("b")}} {
		out, err := NewContentEvidence(fields[0], fields[1])
		if !errors.Is(err, ErrUnsupported) || out != (ContentEvidence{}) {
			t.Fatal("invalid or oversized fields must produce no evidence")
		}
	}
}

func TestContentPreviewReportsFieldsAndPreservesLegacyMetadata(t *testing.T) {
	source := snapshotFixture()
	legacy := readFixture(t, source)
	source.SchemaVersion = ContentSnapshotSchema
	source.Records[1].Content = contentFixture(t, pointer("Fixture title"), pointer(""))
	source.Records[3].Content = contentFixture(t, nil, pointer("Fixture comment"))
	source.Records[7].Content = contentFixture(t, nil, pointer("Fixture card body"))
	preview := readFixture(t, source)
	if preview.SchemaVersion != ContentPreviewSchema {
		t.Fatal("missing version 2 preview")
	}
	raw := jsonFixture(t, preview)
	if bytes.Contains(raw, []byte("_digest\"")) || bytes.Contains(raw, []byte("Fixture ")) {
		t.Fatal("preview disclosed private content evidence")
	}
	want := map[Ref]ContentCoverage{
		{"task", "1"}:    {ContentObserved, ContentObserved},
		{"task", "12"}:   {ContentUnavailable, ContentUnavailable},
		{"comment", "2"}: {Body: ContentObserved},
		{"card", "6"}:    {ContentUnavailable, ContentObserved},
	}
	for i, row := range preview.Records {
		coverage, applies := want[row.Ref]
		if applies && (row.Content == nil || *row.Content != coverage) || !applies && row.Content != nil {
			t.Errorf("unexpected content coverage for %v: %v", row.Ref, row.Content)
		}
		preview.Records[i].Content = nil
	}
	preview.SchemaVersion = PreviewSchema
	if !reflect.DeepEqual(preview, legacy) {
		t.Fatal("version 2 changed existing metadata, gaps or record order")
	}
}

func TestContentPreviewRejectsUnsafeFieldsWithoutDisclosure(t *testing.T) {
	const privateMarker = "fixture-private-content"
	evidence := contentFixture(t, pointer(privateMarker), nil)
	parsed := strings.Trim(string(evidence), "{}")
	for _, tc := range []struct {
		name    string
		version string
		row     int
		input   string
	}{
		{"v1 evidence", SnapshotSchema, 1, string(evidence)},
		{"v1 null", SnapshotSchema, 1, `null`},
		{"null", ContentSnapshotSchema, 1, `null`},
		{"empty", ContentSnapshotSchema, 1, `{}`},
		{"null field", ContentSnapshotSchema, 1, `{"title_digest":null}`},
		{"null with observed field", ContentSnapshotSchema, 1, `{` + parsed + `,"body_digest":null}`},
		{"wrong digest length", ContentSnapshotSchema, 1, `{"title_digest":"` + privateMarker + `"}`},
		{"uppercase digest", ContentSnapshotSchema, 1, `{"title_digest":"` + strings.Repeat("A", 64) + `"}`},
		{"duplicate field", ContentSnapshotSchema, 1, `{` + parsed + `,` + parsed + `}`},
		{"case alias", ContentSnapshotSchema, 1, strings.Replace(string(evidence), "title_digest", "TITLE_DIGEST", 1)},
		{"raw body", ContentSnapshotSchema, 1, `{` + parsed + `,"body":"` + privateMarker + `"}`},
		{"unsupported kind", ContentSnapshotSchema, 0, string(evidence)},
		{"comment title", ContentSnapshotSchema, 3, string(evidence)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := snapshotFixture()
			source.SchemaVersion = tc.version
			source.Records[tc.row].Content = json.RawMessage(tc.input)
			out, err := ReadPreview(bytes.NewReader(jsonFixture(t, source)), fixtureSelection)
			if !errors.Is(err, ErrUnsupported) || out.SchemaVersion != "" || strings.Contains(err.Error(), privateMarker) {
				t.Fatal("invalid content is required to produce a bounded refusal with no result")
			}
		})
	}
}

func contentFixture(t *testing.T, title, body *string) json.RawMessage {
	t.Helper()
	evidence, err := NewContentEvidence(title, body)
	if err != nil {
		t.Fatal(err)
	}
	return jsonFixture(t, evidence)
}
