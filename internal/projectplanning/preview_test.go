package projectplanning

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

var fixtureSelection = Selection{BoxID: "box_example", AccountID: "91", ProjectID: "92"}

func snapshotFixture() snapshot {
	source := snapshot{
		SchemaVersion: SnapshotSchema, Scope: scope{fixtureSelection, "basecamp", "personal"}, Inventory: "complete",
		Records: []record{
			{Item: Item{Ref: Ref{"task_list", "1"}, Position: pointer(0)}},
			{Item: Item{Ref: Ref{"task", "1"}, Parent: pointer(Ref{"task_list", "1"}), Position: pointer(1),
				State: "completed", History: "partial", Visibility: "private", Archived: pointer(true), Revision: "r-2",
				ParticipantsState: "partial", Participants: []Participant{{"assignee", "22"}, {"assignee", "2"}},
				Due: &Due{On: "2030-01-02", Recurrence: "present"}},
				Links: []linkInput{{"current", basecampURL + "/91/buckets/92/todos/1"}, {"historical", basecampURL + "/legacy/fixture-link"}}},
			{Item: Item{Ref: Ref{"task", "12"}, Parent: pointer(Ref{"task_list", "1"}), Position: pointer(0)}},
			{Item: Item{Ref: Ref{"comment", "2"}, Parent: pointer(Ref{"task", "1"}), Position: pointer(0),
				OccurredAt: "2030-01-02T09:30:00Z"},
				Links: []linkInput{{"current", basecampURL + "/91/buckets/92/todos/1#__recording_2"}}},
			{Item: Item{Ref: Ref{"card_table", "3"}, Position: pointer(0)}},
			{Item: Item{Ref: Ref{"card_column", "4"}, Parent: pointer(Ref{"card_table", "3"}), Position: pointer(0)}},
			{Item: Item{Ref: Ref{"card_column", "5"}, Parent: pointer(Ref{"card_table", "3"}), Position: pointer(1)}},
			{Item: Item{Ref: Ref{"card", "6"}, Parent: pointer(Ref{"card_column", "5"}), Position: pointer(0),
				State: "open", History: "complete", Due: &Due{At: "2030-01-03T11:00:00-05:00", TimeZone: "America/New_York", Recurrence: "none"}},
				Links: []linkInput{{"current", basecampURL + "/91/buckets/92/card_tables/cards/6"}}},
			{Item: Item{Ref: Ref{"card_move", "7"}, Parent: pointer(Ref{"card", "6"}), Position: pointer(0),
				OccurredAt: "2030-01-02T09:30:00Z", Move: &Move{Ref{"card_column", "4"}, Ref{"card_column", "5"}}}},
		},
	}
	for i := range source.Records {
		source.Records[i].AccountID = source.Scope.AccountID
		source.Records[i].ProjectID = source.Scope.ProjectID
	}
	return source
}

func TestReadPreviewPreservesScopedEvidence(t *testing.T) {
	source := snapshotFixture()
	out := readFixture(t, source)
	if out.Scope.Selection != fixtureSelection || out.SchemaVersion != PreviewSchema ||
		len(out.Records) != len(source.Records) || out.Inventory != "complete" {
		t.Fatalf("unexpected preview: %+v", out)
	}
	var tasks []string
	var completed RecordPreview
	for _, row := range out.Records {
		switch row.Kind {
		case "task":
			tasks = append(tasks, row.ID)
			if row.ID == "1" {
				completed = row
			}
		case "card_move":
			if row.Move == nil || row.Move.From.ID != "4" || row.Move.To.ID != "5" {
				t.Fatalf("card move evidence changed: %+v", row)
			}
		case "comment":
			if row.Parent == nil || *row.Parent != (Ref{"task", "1"}) ||
				len(row.Links) != 1 || !strings.HasSuffix(row.Links[0].URL, "#__recording_2") {
				t.Fatalf("comment evidence changed: %+v", row)
			}
		case "card":
			if row.Due == nil || row.Due.TimeZone != "America/New_York" || row.Parent.ID != "5" {
				t.Fatalf("card evidence changed: %+v", row)
			}
		}
	}
	if !slices.Equal(tasks, []string{"12", "1"}) || completed.Due == nil ||
		completed.Due.On != "2030-01-02" || completed.State != "completed" ||
		completed.Archived == nil || !*completed.Archived || completed.Visibility != "private" ||
		completed.Revision != "r-2" || completed.Participants[0].ID != "2" ||
		completed.Links[0].URL == "" || completed.Links[1].URL != "" || !strings.HasPrefix(completed.Links[1].Digest, "sha256:") {
		t.Fatalf("task order or evidence changed: %v %+v", tasks, completed)
	}
	for code, status := range map[string]string{
		"history": "incomplete", "participants": "incomplete", "time_zone": "incomplete",
		"recurrence": "unsupported", "historical_link_format": "unsupported",
	} {
		if !slices.ContainsFunc(out.Gaps, func(g Gap) bool {
			return g.Subject != nil && *g.Subject == completed.Ref && g.Code == code && g.Status == status
		}) {
			t.Errorf("missing %s %s gap for completed task", status, code)
		}
	}
	raw := jsonFixture(t, out)
	slices.Reverse(source.Records)
	for i := range source.Records {
		slices.Reverse(source.Records[i].Links)
		slices.Reverse(source.Records[i].Participants)
	}
	if alternate := jsonFixture(t, readFixture(t, source)); !bytes.Equal(raw, alternate) {
		t.Fatal("preview depends on adapter array order")
	}
	if bytes.Contains(raw, []byte("fixture-link")) {
		t.Fatal("unrepresentable historical URL leaked")
	}
}

func TestReadPreviewRejectsUnsafeJoins(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*snapshot)
	}{
		{"wrong Box", func(s *snapshot) { s.Scope.BoxID = "box_elsewhere" }},
		{"wrong account", func(s *snapshot) { s.Scope.AccountID = "999" }},
		{"wrong project", func(s *snapshot) { s.Scope.ProjectID = "999" }},
		{"company account", func(s *snapshot) { s.Scope.AccountKind = "company" }},
		{"foreign account row", func(s *snapshot) { s.Records[0].AccountID = "999" }},
		{"foreign project row", func(s *snapshot) { s.Records[0].ProjectID = "999" }},
		{"noncanonical ID", func(s *snapshot) { s.Records[0].ID = "01" }},
		{"duplicate ID", func(s *snapshot) { s.Records[2].ID = "1" }},
		{"surplus placement", func(s *snapshot) { s.Records[2].Position = pointer(1) }},
		{"wrong parent type", func(s *snapshot) { s.Records[3].Parent.Kind = "task_list" }},
		{"missing parent", func(s *snapshot) { s.Records[7].Parent.ID = "888" }},
		{"move precedes missing column", func(s *snapshot) {
			s.Records[7].Parent.ID = "888"
			slices.Reverse(s.Records)
		}},
		{"missing position", func(s *snapshot) { s.Records[2].Position = nil }},
		{"duplicate participant", func(s *snapshot) { s.Records[1].Participants[1].ID = "22" }},
		{"duplicate link", func(s *snapshot) { s.Records[1].Links[1] = s.Records[1].Links[0] }},
		{"foreign source link", func(s *snapshot) { s.Records[1].Links[0].URL = basecampURL + "/99/buckets/92/todos/1" }},
		{"misbound source link", func(s *snapshot) { s.Records[1].Links[0].URL = basecampURL + "/91/buckets/92/todos/12" }},
		{"unsound move", func(s *snapshot) {
			s.Records[8].Move.From, s.Records[8].Move.To = s.Records[8].Move.To, s.Records[8].Move.From
		}},
		{"bad date", func(s *snapshot) { s.Records[1].Due.On = "2030-02-31" }},
		{"bad offset", func(s *snapshot) { s.Records[3].OccurredAt = "2030-01-02T09:30:00+00:60" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := snapshotFixture()
			tc.mutate(&source)
			out, err := ReadPreview(bytes.NewReader(jsonFixture(t, source)), fixtureSelection)
			if !errors.Is(err, ErrInconsistent) || out.SchemaVersion != "" {
				t.Fatalf("wanted inconsistent snapshot with no result, got %+v %v", out, err)
			}
		})
	}
}

func TestReadPreviewBoundsFormatAndRedactsErrors(t *testing.T) {
	valid := string(jsonFixture(t, snapshotFixture()))
	for _, input := range []string{
		"null",
		"[]",
		"fixture-private-value",
		valid + " " + valid,
		strings.Replace(valid, SnapshotSchema, "fixture-private-value", 1),
		strings.Replace(valid, `"box_id":`, `"box_id":"fixture-private-value","box_\u0069d":`, 1),
		strings.Replace(valid, `"box_id":`, `"BOX_ID":"fixture-private-value","box_id":`, 1),
		strings.Replace(valid, `"revision":`, `"fixture-private-value":"memo","revision":`, 1),
		`{"value":` + strings.Repeat("[", 30) + "null" + strings.Repeat("]", 30) + "}",
		strings.Repeat(" ", MaxSnapshotBytes+1),
	} {
		_, err := ReadPreview(strings.NewReader(input), fixtureSelection)
		if !errors.Is(err, ErrUnsupported) || strings.Contains(err.Error(), "fixture-private-value") {
			t.Fatalf("wanted bounded unsupported error, got %v", err)
		}
	}
	_, err := ReadPreview(iotestReader{err: errors.New("fixture-private-value")}, fixtureSelection)
	if err == nil || strings.Contains(err.Error(), "fixture-private-value") {
		t.Fatalf("reader failure leaked: %v", err)
	}
}

type iotestReader struct{ err error }

func (r iotestReader) Read([]byte) (int, error) { return 0, r.err }

func readFixture(t *testing.T, source snapshot) Preview {
	t.Helper()
	out, err := ReadPreview(bytes.NewReader(jsonFixture(t, source)), fixtureSelection)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func jsonFixture(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func pointer[T any](value T) *T { return &value }
