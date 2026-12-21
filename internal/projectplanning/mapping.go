package projectplanning

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"time"
)

var (
	timeZonePattern  = regexp.MustCompile(`^(UTC|[A-Za-z][A-Za-z0-9_+-]*(/[A-Za-z0-9_+-]+)+)$`)
	timestampPattern = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)
)

func mapSnapshot(source snapshot, content map[Ref]ContentEvidence) (Preview, error) {
	out := Preview{
		SchemaVersion: PreviewSchema, Scope: source.Scope, Inventory: source.Inventory,
		Records: make([]RecordPreview, 0, len(source.Records)), Gaps: []Gap{},
	}
	if source.SchemaVersion == ContentSnapshotSchema {
		out.SchemaVersion = ContentPreviewSchema
	}
	if !coverage(source.Inventory) {
		return Preview{}, inconsistent("invalid inventory coverage")
	}
	if source.Inventory != "complete" {
		out.addGap("incomplete", "inventory", nil)
	}

	items := make(map[Ref]Item, len(source.Records))
	for _, row := range source.Records {
		if row.AccountID != source.Scope.AccountID || row.ProjectID != source.Scope.ProjectID {
			return Preview{}, inconsistent("record outside the selected account or project")
		}
		if _, ok := items[row.Ref]; ok {
			return Preview{}, inconsistent("duplicate kind and record ID")
		}
		if err := validateItem(row.Item); err != nil {
			return Preview{}, err
		}
		items[row.Ref] = row.Item
	}

	type position struct {
		Parent Ref
		Kind   string
		Index  int
	}
	positions := make(map[position]struct{}, len(items))
	moves := map[Ref][]Item{}
	for _, row := range source.Records {
		if row.Parent != nil {
			if _, ok := items[*row.Parent]; !ok {
				return Preview{}, inconsistent("missing or mismatched parent reference")
			}
		}
		parent := Ref{}
		if row.Parent != nil {
			parent = *row.Parent
		}
		if row.Position != nil {
			key := position{parent, row.Kind, *row.Position}
			if _, ok := positions[key]; ok {
				return Preview{}, inconsistent("duplicate member position")
			}
			positions[key] = struct{}{}
		}
		if row.Move != nil {
			card := items[parent]
			from, foundFrom := items[row.Move.From]
			to, foundTo := items[row.Move.To]
			current, foundCurrent := items[*card.Parent]
			if !foundFrom || !foundTo || !foundCurrent || *from.Parent != *to.Parent || *from.Parent != *current.Parent {
				return Preview{}, inconsistent("card move columns must belong to the card's table")
			}
			moves[parent] = append(moves[parent], row.Item)
		}
		links, err := out.mapLinks(row)
		if err != nil {
			return Preview{}, err
		}
		slices.SortFunc(row.Participants, func(a, b Participant) int {
			return compareRef(Ref{a.Role, a.ID}, Ref{b.Role, b.ID})
		})
		out.recordGaps(row.Item)
		projected := RecordPreview{Item: row.Item, Links: links}
		if out.SchemaVersion == ContentPreviewSchema {
			projected.Content = content[row.Ref].coverage(row.Kind)
		}
		out.Records = append(out.Records, projected)
	}
	for card, events := range moves {
		if !consistentMoves(events, items[card]) {
			return Preview{}, inconsistent("card moves disagree with current membership or event order")
		}
	}
	slices.SortFunc(out.Records, func(a, b RecordPreview) int {
		if a.Parent == nil && b.Parent != nil {
			return -1
		}
		if a.Parent != nil && b.Parent == nil {
			return 1
		}
		if a.Parent != nil && b.Parent != nil {
			if c := compareRef(*a.Parent, *b.Parent); c != 0 {
				return c
			}
		}
		if c := cmp.Compare(a.Kind, b.Kind); c != 0 {
			return c
		}
		// Comments and moves have separate ordering within a card's history.
		return cmp.Or(cmp.Compare(*a.Position, *b.Position), compareRef(a.Ref, b.Ref))
	})
	slices.SortFunc(out.Gaps, func(a, b Gap) int {
		switch {
		case a.Subject != nil && b.Subject != nil:
			if c := compareRef(*a.Subject, *b.Subject); c != 0 {
				return c
			}
		case a.Subject != nil:
			return 1
		case b.Subject != nil:
			return -1
		}
		return cmp.Compare(a.Code, b.Code)
	})
	return out, nil
}

func validateItem(item Item) error {
	if !validID(item.ID) || item.Position == nil || *item.Position < 0 {
		return inconsistent("records require a canonical ID and nonnegative position")
	}
	parentKind := ""
	if item.Parent != nil {
		parentKind = item.Parent.Kind
	}
	switch item.Kind {
	case "task_list", "card_table":
		if item.Parent != nil {
			return inconsistent("root containers cannot have parents")
		}
	case "task":
		if parentKind != "task_list" {
			return inconsistent("task requires a task list parent")
		}
	case "card_column":
		if parentKind != "card_table" {
			return inconsistent("card column requires a card table parent")
		}
	case "card":
		if parentKind != "card_column" {
			return inconsistent("card requires a column parent")
		}
	case "comment":
		if parentKind != "task" && parentKind != "card" {
			return inconsistent("comment requires a task or card parent")
		}
	case "card_move":
		if parentKind != "card" || item.Move == nil || item.Move.From.Kind != "card_column" ||
			item.Move.To.Kind != "card_column" || item.Move.From == item.Move.To {
			return inconsistent("card move requires a card and two distinct columns")
		}
	default:
		return fmt.Errorf("%w: unknown record kind", ErrUnsupported)
	}
	isCommitment := item.Kind == "task" || item.Kind == "card"
	isEvent := item.Kind == "comment" || item.Kind == "card_move"
	if (!isCommitment && (item.State != "" || item.History != "" || item.Due != nil)) ||
		(!isEvent && item.OccurredAt != "") || (item.Kind != "card_move" && item.Move != nil) {
		return inconsistent("record evidence does not apply to its kind")
	}
	if !slices.Contains([]string{"", "project", "private", "client"}, item.Visibility) ||
		!slices.Contains([]string{"", "open", "completed"}, item.State) ||
		(item.Revision != "" && !revisionPattern.MatchString(item.Revision)) ||
		!coverage(item.History) || !coverage(item.ParticipantsState) {
		return inconsistent("invalid visibility, revision, or coverage evidence")
	}
	participants := map[Participant]bool{}
	for _, person := range item.Participants {
		if !validID(person.ID) || !slices.Contains([]string{"author", "assignee", "participant"}, person.Role) ||
			participants[person] || item.ParticipantsState == "unavailable" {
			return inconsistent("invalid or duplicate participant evidence")
		}
		participants[person] = true
	}
	if !validTime(time.RFC3339, item.OccurredAt) || !validDue(item.Due) {
		return inconsistent("invalid date or time evidence")
	}
	return nil
}

func consistentMoves(events []Item, card Item) bool {
	slices.SortFunc(events, func(a, b Item) int {
		return cmp.Compare(*a.Position, *b.Position)
	})
	complete := card.History == "complete"
	if complete && events[len(events)-1].Move.To != *card.Parent {
		return false
	}
	for i := 1; i < len(events); i++ {
		previous, next := events[i-1], events[i]
		if complete && previous.Move.To != next.Move.From {
			return false
		}
		before, errBefore := time.ParseInLocation(time.RFC3339, previous.OccurredAt, time.UTC)
		after, errAfter := time.ParseInLocation(time.RFC3339, next.OccurredAt, time.UTC)
		if errBefore == nil && errAfter == nil && after.Before(before) {
			return false
		}
	}
	return true
}

func validDue(due *Due) bool {
	if due == nil {
		return true
	}
	return (due.On == "" || due.At == "") && validTime(time.DateOnly, due.On) &&
		validTime(time.RFC3339, due.At) &&
		(due.TimeZone == "" || timeZonePattern.MatchString(due.TimeZone) && len(due.TimeZone) <= 64) &&
		slices.Contains([]string{"", "none", "present"}, due.Recurrence)
}

func validTime(layout, value string) bool {
	if value == "" {
		return true
	}
	if layout == time.RFC3339 && !timestampPattern.MatchString(value) {
		return false
	}
	_, err := time.ParseInLocation(layout, value, time.UTC)
	return err == nil
}

func (p *Preview) recordGaps(item Item) {
	ref := item.Ref
	for _, field := range []struct {
		missing bool
		code    string
	}{
		{item.Visibility == "", "visibility"},
		{item.Archived == nil, "archive_state"},
		{item.Revision == "", "revision"},
		{item.ParticipantsState != "complete", "participants"},
		{(item.Kind == "task" || item.Kind == "card") && item.History != "complete", "history"},
		{(item.Kind == "comment" || item.Kind == "card_move") && item.OccurredAt == "", "event_time"},
	} {
		if field.missing {
			p.addGap("incomplete", field.code, &ref)
		}
	}
	if item.Kind != "task" && item.Kind != "card" {
		return
	}
	if item.State == "" {
		p.addGap("incomplete", "completion_state", &ref)
	}
	if item.Due == nil {
		p.addGap("incomplete", "due_date", &ref)
		p.addGap("incomplete", "recurrence", &ref)
		return
	}
	if item.Due.Recurrence == "present" {
		p.addGap("unsupported", "recurrence", &ref)
	} else if item.Due.Recurrence == "" {
		p.addGap("incomplete", "recurrence", &ref)
	}
	if (item.Due.On != "" || item.Due.At != "") && item.Due.TimeZone == "" {
		p.addGap("incomplete", "time_zone", &ref)
	}
}

func (p *Preview) addGap(status, code string, subject *Ref) {
	p.Gaps = append(p.Gaps, Gap{Status: status, Code: code, Subject: subject})
}
