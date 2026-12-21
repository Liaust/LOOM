package buzztransport

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
)

func TestMailboxThreadInputRequiresExactRootAndServiceScope(t *testing.T) {
	m, _ := testMailbox(t)
	signer := hex.EncodeToString(m.signer.key.Serialize())
	base := fmt.Sprintf(`{"signer_hex":%q,"peer_pubkey":%q,"channel":%q`, signer, m.peer, m.channel)
	root := strings.Repeat("a", 64)
	parent := fmt.Sprintf(`,"parent":%q`, root)
	in, key, _, err := decodeMailboxInput("thread", strings.NewReader(base+parent+"}"))
	if err != nil {
		t.Fatal(err)
	}
	key.Zero()
	if in.Parent != root || in.Signer != "" {
		t.Fatal("thread did not retain only the public root and scope")
	}
	for _, tail := range []string{"}", `,"parent":null}`, `,"parent":"short"}`, parent + `,"content":"private"}`,
		parent + `,"created_at":1}`, parent + parent + "}"} {
		var out strings.Builder
		err := (InboxOrigin{}).RunMailbox(context.Background(), "thread", strings.NewReader(base+tail), &out)
		if !errors.Is(err, ErrMailboxInput) || out.Len() != 0 {
			t.Fatal("invalid thread request reached the mailbox")
		}
	}
}

func TestMailboxThreadReadsSignedPagesAndProjectsOnlyTheResolvedConversation(t *testing.T) {
	m, human := testBoundMailbox(t)
	service := m.signer
	now := time.Now().Unix()
	root := mailboxTestEvent(t, service, m.self, m.channel, now-60, "Service start", nil)
	direct := mailboxTestEvent(t, human, m.peer, m.channel, now-59, "Please continue", threadReply(root.ID))
	nested := mailboxTestEvent(t, service, m.self, m.channel, now-58, "I will continue",
		[][]string{{"e", root.ID, "", "root"}, {"e", direct.ID, "", "reply"}})
	rootless := mailboxTestEvent(t, human, m.peer, m.channel, now-57, "One more thing",
		append(threadReply(nested.ID), []string{"p", m.self}))
	other := mailboxTestEvent(t, human, m.peer, m.channel, now-61, "Older conversation", nil)
	otherReply := mailboxTestEvent(t, service, m.self, m.channel, now-56, "Unrelated reply", threadReply(other.ID))
	standalone := mailboxTestEvent(t, human, m.peer, m.channel, now-55, "Standalone", nil)
	stranger, _ := btcec.PrivKeyFromBytes([]byte{9}) // Synthetic signer.
	defer stranger.Zero()
	strangerID := hex.EncodeToString(stranger.PubKey().SerializeCompressed()[1:])
	outside := mailboxTestEvent(t, inboxSigner{key: stranger, pubkey: strangerID}, strangerID, m.channel, now-54, "Not enrolled", threadReply(root.ID))
	rows := []event{root, direct, nested, rootless, other, otherReply, standalone, outside}
	wantIDs := []string{root.ID, direct.ID, nested.ID, rootless.ID}

	// The first page cuts through a tied second. Two of these signed events
	// repeat in the next page, which also supplies the remaining tied events.
	for _, ms := range []string{"10", "20", "400"} {
		var ties []string
		for i := range 2 {
			ev := mailboxTestEvent(t, human, m.peer, m.channel, now-31, fmt.Sprintf("Follow up %d", i),
				append(threadReply(root.ID), []string{"ms", ms}))
			rows = append(rows, ev)
			ties = append(ties, ev.ID)
		}
		slices.Sort(ties)
		wantIDs = append(wantIDs, ties...)
	}
	for i := range 30 {
		ev := mailboxTestEvent(t, human, m.peer, m.channel, now-30+int64(i), "Same text", threadReply(root.ID))
		rows = append(rows, ev)
		wantIDs = append(wantIDs, ev.ID)
	}
	var untils []int64
	installMailboxThreadRelay(t, m, rows, func(filter inboxFilter, result []event) []event {
		if len(filter.IDs) == 0 {
			if filter.Since != root.CreatedAt {
				t.Fatal("history did not begin at the exact root's second")
			}
			untils = append(untils, filter.Until)
		} else if filter.IDs[0] == root.ID && !slices.Equal(filter.Authors, []string{m.self}) {
			t.Fatal("root lookup was not confined to the service signer")
		}
		return result
	})
	var previous mailboxThreadResult
	for range 2 {
		got, err := m.thread(context.Background(), root.ID, now)
		if err != nil || len(got.Messages) != len(wantIDs) || got.Root != root.ID {
			t.Fatalf("thread returned %d messages with root match %t: %v", len(got.Messages), got.Root == root.ID, err)
		}
		for i, want := range wantIDs {
			if got.Messages[i].ID != want {
				t.Fatalf("signed thread order or membership differs at index %d", i)
			}
		}
		if got.Messages[0] != (mailboxThreadMessage{ID: root.ID, Pubkey: m.self, Content: root.Content, CreatedAt: root.CreatedAt, Plain: true}) ||
			got.Messages[1].Pubkey != m.peer || got.Messages[1].Parent != root.ID || got.Messages[1].Root != "" ||
			got.Messages[2].Root != root.ID || got.Messages[2].Parent != direct.ID ||
			got.Messages[3].Plain || got.Messages[3].Parent != nested.ID || got.Messages[4].Milliseconds != 10 {
			t.Fatal("thread projection lost author, ancestry, timestamp or plain metadata")
		}
		if previous.Root != "" && !reflect.DeepEqual(got, previous) {
			t.Fatal("replaying the same signed history changed the result")
		}
		previous = got
	}
	if !slices.Equal(untils, []int64{now, now - 31, now, now - 31}) {
		t.Fatalf("expected two overlapping queries per read, got %v", untils)
	}
}

func TestMailboxThreadNativeTextStampsAreNotApprovalTags(t *testing.T) {
	m, human := testBoundMailbox(t)
	service := m.signer
	now := time.Now().Unix()
	root := mailboxTestEvent(t, service, m.self, m.channel, now-60, "Service start", nil)
	stamp := []string{"client-id", "12345678-9abc-4def-b012-3456789abcde"}
	native := append(threadReply(root.ID), stamp, []string{"ms", "42"})
	rows := []event{root}
	var want []bool
	for i, tc := range []struct {
		extra [][]string
		plain bool
	}{
		{nil, true},
		{[][]string{{"p", m.self}, {"mention", m.self}}, true},
		{[][]string{stamp}, false},
		{[][]string{{"p", strings.Repeat("b", 64)}}, false},
		{[][]string{{"imeta", "attachment"}}, false},
		{[][]string{{"broadcast"}}, false},
	} {
		tags := append(slices.Clone(native), tc.extra...)
		rows = append(rows, mailboxTestEvent(t, human, m.peer, m.channel, now-50+int64(i), "Follow up", tags))
		want = append(want, tc.plain)
	}
	for i, invalid := range [][]string{{"client-id"}, {"client-id", "invalid"}, {"client-id", stamp[1], "extra"}} {
		rows = append(rows, mailboxTestEvent(t, human, m.peer, m.channel, now-20+int64(i), "Follow up", append(threadReply(root.ID), invalid)))
		want = append(want, false)
	}
	rows = append(rows, mailboxTestEvent(t, service, m.self, m.channel, now-5, "Service reply", native))
	want = append(want, false)
	installMailboxThreadRelay(t, m, rows, nil)
	out, err := m.thread(t.Context(), root.ID, now)
	if err != nil || len(out.Messages) != len(rows) {
		t.Fatalf("read native replies: %d %v", len(out.Messages), err)
	}
	for i, plain := range want {
		if got := out.Messages[i+1]; got.ID != rows[i+1].ID || got.Plain != plain {
			t.Errorf("reply %d: unexpected eligibility", i)
		}
	}
	original, err := m.exact(t.Context(), rows[1].ID, []string{m.self, m.peer}, now)
	if err != nil || original == nil || original.plain {
		t.Fatal("strict non-conversation validation changed")
	}
}

func TestMailboxThreadRootOnlyHasAnExplicitServiceRoot(t *testing.T) {
	m, _ := testMailbox(t)
	now := time.Now().Unix()
	root := mailboxTestEvent(t, m.signer, m.self, m.channel, now, "Start", nil)
	installMailboxThreadRelay(t, m, []event{root}, nil)
	got, err := m.thread(context.Background(), root.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(got)
	want := fmt.Sprintf(`{"root":%q,"messages":[{"id":%q,"pubkey":%q,"content":"Start","created_at":%d,"milliseconds":0,"root":"","parent":"","plain":true}]}`,
		root.ID, root.ID, m.self, now)
	if err != nil || string(raw) != want {
		t.Fatal("root-only response changed the public JSON shape")
	}
}

func TestMailboxThreadRejectsWrongRootAndUnverifiedHistory(t *testing.T) {
	m, human := testMailbox(t)
	service := m.signer
	now := time.Now().Unix()
	root := mailboxTestEvent(t, service, m.self, m.channel, now-3, "Start", nil)
	other := mailboxTestEvent(t, human, m.peer, m.channel, now-2, "Other root", nil)
	parent := mailboxTestEvent(t, service, m.self, m.channel, now-2, "Service reply", threadReply(root.ID))
	nested := mailboxTestEvent(t, human, m.peer, m.channel, now-1, "Nested", threadReply(parent.ID))
	wrongParent := mailboxTestEvent(t, human, m.peer, m.channel, now, "Ambiguous",
		[][]string{{"e", root.ID, "", "root"}, {"e", other.ID, "", "reply"}})
	orphan := mailboxTestEvent(t, human, m.peer, m.channel, now, "Gap", threadReply(strings.Repeat("a", 64)))
	ambiguous := mailboxTestEvent(t, human, m.peer, m.channel, now, "Two parents",
		append(threadReply(root.ID), []string{"e", other.ID, "", "reply"}))
	wrongTime := mailboxTestEvent(t, human, m.peer, m.channel, root.CreatedAt, "Earlier than parent", threadReply(parent.ID))
	badSignature := nested
	badSignature.Signature = strings.Repeat("0", 128)
	stranger, _ := btcec.PrivKeyFromBytes([]byte{9}) // Synthetic signer.
	defer stranger.Zero()
	strangerID := hex.EncodeToString(stranger.PubKey().SerializeCompressed()[1:])
	leak := mailboxTestEvent(t, inboxSigner{key: stranger, pubkey: strangerID}, strangerID, m.channel, now, "Stranger", threadReply(root.ID))
	for _, tc := range []struct {
		name    string
		rootID  string
		rows    []event
		replace func([]event) []event
		wantErr error
	}{
		{"human root", other.ID, []event{other}, nil, ErrMailboxParent},
		{"nested service root", parent.ID, []event{root, parent}, nil, ErrMailboxParent},
		{"absent exact root", root.ID, nil, nil, ErrMailboxParent},
		{"missing historical root", root.ID, []event{root}, func([]event) []event { return []event{} }, ErrMailboxThreadIncomplete},
		{"wrong parent", root.ID, []event{root, other, wrongParent}, nil, ErrMailboxThreadIncomplete},
		{"missing parent", root.ID, []event{root, orphan}, nil, ErrMailboxThreadIncomplete},
		{"parent omitted from history", root.ID, []event{root, parent, nested}, func([]event) []event { return []event{root, nested} }, ErrMailboxThreadIncomplete},
		{"ambiguous tags", root.ID, []event{root, ambiguous}, nil, ErrMailboxThreadIncomplete},
		{"parent in the future", root.ID, []event{root, parent, wrongTime}, nil, ErrMailboxThreadIncomplete},
		{"bad signature", root.ID, []event{root, badSignature}, nil, ErrMailboxThreadIncomplete},
		{"stranger leaked by relay", root.ID, []event{root}, func(page []event) []event { return append(page, leak) }, ErrMailboxThreadIncomplete},
		{"unreadable history", root.ID, []event{root}, func([]event) []event { return nil }, ErrMailboxThreadIncomplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installMailboxThreadRelay(t, m, tc.rows, func(filter inboxFilter, result []event) []event {
				if len(filter.IDs) == 0 && tc.replace != nil {
					return tc.replace(result)
				}
				return result
			})
			out, err := m.thread(context.Background(), tc.rootID, now)
			if !errors.Is(err, tc.wantErr) || out.Root != "" || out.Messages != nil {
				t.Fatalf("expected the redacted error and no output, got %v", err)
			}
		})
	}
}

func TestMailboxThreadRejectsTruncationAtThePageBoundary(t *testing.T) {
	m, human := testMailbox(t)
	now := time.Now().Unix()
	root := mailboxTestEvent(t, m.signer, m.self, m.channel, now-2, "Start", nil)
	rows := []event{root}
	for i := range mailboxLimit + 1 {
		rows = append(rows, mailboxTestEvent(t, human, m.peer, m.channel, now-1, fmt.Sprintf("Reply %d", i), threadReply(root.ID)))
	}
	for _, dropOverlap := range []bool{false, true} {
		installMailboxThreadRelay(t, m, rows, func(filter inboxFilter, result []event) []event {
			if dropOverlap && len(filter.IDs) == 0 && filter.Until == now-1 {
				return []event{root}
			}
			return result
		})
		out, err := m.thread(context.Background(), root.ID, now)
		if !errors.Is(err, ErrMailboxThreadIncomplete) || out.Messages != nil {
			t.Fatalf("partially observed seconds escaped verification: %v", err)
		}
	}
}

func threadReply(id string) [][]string { return [][]string{{"e", id, "", "reply"}} }

func installMailboxThreadRelay(t *testing.T, m *mailbox, rows []event, adjust func(inboxFilter, []event) []event) {
	t.Helper()
	m.relay.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		body, _ := readQueryRequest(t, req, m.relay.host, m.self)
		var filters []inboxFilter
		if json.Unmarshal(body, &filters) != nil || len(filters) != 1 {
			t.Fatal("expected one strong query filter")
		}
		f := filters[0]
		if f.Consistency != "strong" || !slices.Equal(f.Kinds, []int{questionKind}) ||
			!slices.Equal(f.Channel, []string{m.channel}) || f.Until <= 0 {
			t.Fatal("thread query escaped the pinned mailbox scope")
		}
		both := slices.Equal(f.Authors, []string{m.self, m.peer})
		if (len(f.IDs) == 0 && (!both || f.Since <= 0 || f.Limit != mailboxLimit)) ||
			(len(f.IDs) != 0 && (len(f.IDs) != 1 || f.Since != 0 || f.Limit != 1 ||
				(!both && !slices.Equal(f.Authors, []string{m.self})))) {
			t.Fatal("thread query used an unbounded page or wrong authors")
		}
		page := make([]event, 0)
		for _, ev := range rows {
			if ev.CreatedAt >= f.Since && ev.CreatedAt <= f.Until && slices.Contains(f.Authors, ev.Author) &&
				(len(f.IDs) == 0 || slices.Contains(f.IDs, ev.ID)) {
				page = append(page, ev)
			}
		}
		slices.SortFunc(page, func(a, b event) int {
			if a.CreatedAt == b.CreatedAt {
				return strings.Compare(a.ID, b.ID)
			}
			if a.CreatedAt > b.CreatedAt {
				return -1
			}
			return 1
		})
		page = page[:min(len(page), f.Limit)]
		if adjust != nil {
			page = adjust(f, page)
		}
		encoded, err := json.Marshal(page)
		if err != nil {
			t.Fatal(err)
		}
		return response(http.StatusOK, string(encoded)), nil
	})
}
