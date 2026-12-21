package buzztransport

import (
	"context"
	"errors"
	"regexp"
	"slices"
)

const (
	mailboxThreadMaxPages   = 16
	mailboxThreadMaxAnchors = 16
)

// ErrMailboxThreadIncomplete means the reader could not establish the history or ancestry.
var ErrMailboxThreadIncomplete = errors.New("mailbox thread history could not be verified as complete")

type mailboxThreadResult struct {
	Root     string                 `json:"root"`
	Messages []mailboxThreadMessage `json:"messages"`
}

type mailboxThreadMessage struct {
	ID           string `json:"id"`
	Pubkey       string `json:"pubkey"`
	Content      string `json:"content"`
	CreatedAt    int64  `json:"created_at"`
	Milliseconds int    `json:"milliseconds"`
	Root         string `json:"root"`
	Parent       string `json:"parent"`
	Plain        bool   `json:"plain"`
}

func (m *mailbox) thread(ctx context.Context, rootID string, now int64) (mailboxThreadResult, error) {
	root, err := m.exact(ctx, rootID, []string{m.self}, now)
	if err != nil || root == nil || root.parent != "" {
		return mailboxThreadResult{}, ErrMailboxParent
	}
	history, err := m.threadHistory(ctx, *root, now)
	if err != nil {
		return mailboxThreadResult{}, err
	}
	thread, err := m.threadMembers(ctx, *root, history, now)
	if err != nil {
		return mailboxThreadResult{}, err
	}
	slices.SortFunc(thread, compareMailboxEvents)
	out := mailboxThreadResult{Root: root.ID, Messages: make([]mailboxThreadMessage, 0, len(thread))}
	for _, ev := range thread {
		plain := ev.plain || (ev.Author == m.peer && ev.parent != "" && m.nativeTextReply(ev))
		out.Messages = append(out.Messages, mailboxThreadMessage{
			ID: ev.ID, Pubkey: ev.Author, Content: ev.Content, CreatedAt: ev.CreatedAt,
			Milliseconds: ev.milliseconds, Root: ev.root, Parent: ev.parent, Plain: plain,
		})
	}
	return out, nil
}

var clientStamp = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// Desktop and iOS stamp ordinary text with a per-send UUID. This exception
// applies only to verified conversation replies, never questions or approvals.
func (m *mailbox) nativeTextReply(ev mailboxEvent) bool {
	stamped := false
	for _, tag := range ev.Tags {
		switch tag[0] {
		case "h", "e", "ms":
			// Already validated with the signature and thread ancestry.
		case "client-id":
			if stamped || len(tag) != 2 || !clientStamp.MatchString(tag[1]) {
				return false
			}
			stamped = true
		case "p", "mention":
			if len(tag) != 2 || (tag[1] != m.self && tag[1] != m.peer) {
				return false
			}
		default:
			return false
		}
	}
	return stamped
}

func (m *mailbox) threadHistory(ctx context.Context, root mailboxEvent, now int64) (map[string]mailboxEvent, error) {
	filter := inboxFilter{
		Kinds: []int{questionKind}, Authors: []string{m.self, m.peer}, Channel: []string{m.channel},
		Since: root.CreatedAt, Until: now, Limit: mailboxLimit, Consistency: "strong",
	}
	history := make(map[string]mailboxEvent)
	var overlap []string
	for range mailboxThreadMaxPages {
		page, err := m.queryFilter(ctx, filter)
		if err != nil {
			return nil, ErrMailboxThreadIncomplete
		}
		for _, id := range overlap {
			if !slices.ContainsFunc(page, func(ev mailboxEvent) bool { return ev.ID == id }) {
				return nil, ErrMailboxThreadIncomplete
			}
		}
		oldest := filter.Until
		for _, ev := range page {
			history[ev.ID] = ev
			oldest = min(oldest, ev.CreatedAt)
		}
		if len(page) < filter.Limit {
			if _, ok := history[root.ID]; !ok {
				return nil, ErrMailboxThreadIncomplete
			}
			history[root.ID] = root
			return history, nil
		}
		if oldest == filter.Until {
			// The relay pages by seconds. A full oldest second has no safe cursor.
			return nil, ErrMailboxThreadIncomplete
		}
		// Repeat the entire oldest second so a page cut cannot hide tied events.
		overlap = overlap[:0]
		for _, ev := range page {
			if ev.CreatedAt == oldest {
				overlap = append(overlap, ev.ID)
			}
		}
		filter.Until = oldest
	}
	return nil, ErrMailboxThreadIncomplete
}

func (m *mailbox) threadMembers(ctx context.Context, root mailboxEvent, history map[string]mailboxEvent, now int64) ([]mailboxEvent, error) {
	older := make(map[string]mailboxEvent)
	parent := func(id string) (mailboxEvent, error) {
		if ev, ok := history[id]; ok {
			return ev, nil
		}
		if ev, ok := older[id]; ok {
			return ev, nil
		}
		// An unrelated thread can start before this history window. Only an
		// exact older event can resolve a parent outside the window.
		if len(older) == mailboxThreadMaxAnchors {
			return mailboxEvent{}, ErrMailboxThreadIncomplete
		}
		ev, err := m.exact(ctx, id, []string{m.self, m.peer}, now)
		if err != nil || ev == nil || ev.CreatedAt >= root.CreatedAt {
			return mailboxEvent{}, ErrMailboxThreadIncomplete
		}
		older[id] = *ev
		return *ev, nil
	}

	roots := make(map[string]string, len(history))
	visiting := make(map[string]bool)
	var ancestry func(mailboxEvent) (string, error)
	ancestry = func(ev mailboxEvent) (string, error) {
		if id, ok := roots[ev.ID]; ok {
			return id, nil
		}
		if ev.parent == "" {
			roots[ev.ID] = ev.ID
			return ev.ID, nil
		}
		if visiting[ev.ID] {
			return "", ErrMailboxThreadIncomplete
		}
		visiting[ev.ID] = true
		ancestor, err := parent(ev.parent)
		if err != nil || ancestor.CreatedAt > ev.CreatedAt {
			return "", ErrMailboxThreadIncomplete
		}
		id, err := ancestry(ancestor)
		if err != nil || (ev.root != "" && ev.root != id) {
			return "", ErrMailboxThreadIncomplete
		}
		delete(visiting, ev.ID)
		roots[ev.ID] = id
		return id, nil
	}

	var thread []mailboxEvent
	for _, ev := range history {
		id, err := ancestry(ev)
		if err != nil {
			return nil, err
		}
		if id == root.ID {
			thread = append(thread, ev)
		}
	}
	return thread, nil
}
