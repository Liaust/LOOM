package buzztransport

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
)

func TestMailboxReadVerifiesScopeAndProjectsSafeTextInDateOrder(t *testing.T) {
	m, peer := testBoundMailbox(t)
	now := time.Now().Unix()
	old := mailboxTestEvent(t, peer, m.peer, m.channel, now-1, "Olá <&> 🧵", nil)
	newer := mailboxTestEvent(t, m.signer, m.self, m.channel, now, "answer primary",
		[][]string{{"e", old.ID, "", "reply"}})
	otherChannel := mailboxTestEvent(t, peer, m.peer, "223e4567-e89b-12d3-a456-426614174000", now, "outside", nil)
	control := mailboxTestEvent(t, peer, m.peer, m.channel, now, "unsafe\u001b", nil)
	wrongAuthor := mailboxTestEvent(t, peer, m.self, m.channel, now, "wrong signature", nil)
	tampered := old
	tampered.Content = "changed"
	for _, test := range []struct {
		name string
		rows []event
	}{
		{"valid", []event{newer, old}},
		{"wrong channel", []event{otherChannel}},
		{"wrong key", []event{wrongAuthor}},
		{"invalid digest", []event{tampered}},
		{"control", []event{control}},
		{"duplicate", []event{old, old}},
		{"empty", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			queryCount := 0
			m.relay.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				queryCount++
				body, _ := readQueryRequest(t, req, m.relay.host, m.self)
				var filters []inboxFilter
				want := inboxFilter{Kinds: []int{9}, Authors: []string{m.self, m.peer}, Channel: []string{m.channel},
					Until: now, Limit: 32, Consistency: "strong"}
				if json.Unmarshal(body, &filters) != nil || !reflect.DeepEqual(filters, []inboxFilter{want}) {
					t.Fatalf("query escaped the mailbox filter: %+v", filters)
				}
				raw := "[]"
				if test.rows != nil {
					encoded, err := json.Marshal(test.rows)
					if err != nil {
						t.Fatal(err)
					}
					raw = string(encoded)
				}
				return response(http.StatusOK, raw), nil
			})
			result, err := m.read(context.Background(), now)
			switch test.name {
			case "valid":
				want := mailboxReadResult{Messages: []mailboxMessage{
					{old.ID, "peer", old.Content, now - 1, ""},
					{newer.ID, "self", newer.Content, now, old.ID},
				}}
				if err != nil || !reflect.DeepEqual(result, want) {
					t.Fatalf("read returned %+v, %v", result, err)
				}
			case "empty":
				if err != nil || result.Messages == nil || len(result.Messages) != 0 {
					t.Fatalf("empty read returned %+v, %v", result, err)
				}
			default:
				if !errors.Is(err, errMailboxRelay) || len(result.Messages) != 0 {
					t.Fatalf("invalid record escaped the read: %+v %v", result, err)
				}
			}
			if queryCount != 1 {
				t.Fatalf("expected one query, got %d", queryCount)
			}
		})
	}
}

func TestMailboxHTTPDoesNotFollowRedirects(t *testing.T) {
	m, _ := testBoundMailbox(t)
	requests := 0
	m.relay.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		readQueryRequest(t, req, m.relay.host, m.self)
		redirect := response(http.StatusFound, "")
		redirect.Header = http.Header{"Location": []string{"http://example.invalid/outside"}}
		return redirect, nil
	})
	if _, err := m.read(context.Background(), time.Now().Unix()); !errors.Is(err, errMailboxRelay) || requests != 1 {
		t.Fatalf("handled redirect as valid data: requests=%d error=%v", requests, err)
	}
}

func TestMailboxInputRejectsMalformedAndRoleInvalidRequests(t *testing.T) {
	m, _ := testMailbox(t)

	base := fmt.Sprintf(`{"signer_hex":%q,"peer_pubkey":%q,"channel":%q`,
		hex.EncodeToString(m.signer.key.Serialize()), m.peer, m.channel)
	for _, tc := range []struct{ op, tail string }{
		{"read", `,"signer\u005fhex":"duplicate"}`},
		{"read", `,"Peer_Pubkey":"wrong case"}`},
		{"read", `,"parent":null}`},
		{"read", `,"content":""}`},
		{"read", `} {}`},
		{"read", `,"created_at":1}`},
	} {
		if _, key, _, err := decodeMailboxInput(tc.op, strings.NewReader(base+tc.tail)); !errors.Is(err, ErrMailboxInput) {
			if key != nil {
				key.Zero()
			}
			t.Errorf("accepted invalid %s input with optional fields %q", tc.op, tc.tail)
		}
	}
	_, key, _, err := decodeMailboxInput("read", strings.NewReader(base+"}"))
	if err != nil {
		t.Fatal(err)
	}
	key.Zero()
	for _, operation := range []string{"reply", "notify", "plan-reply", "plan-notify"} {
		err := (InboxOrigin{}).RunMailbox(t.Context(), operation, strings.NewReader(base+"}"), &strings.Builder{})
		if !errors.Is(err, ErrMailboxInput) {
			t.Fatalf("retired %s reached the relay: %v", operation, err)
		}
	}
}

func testMailbox(t *testing.T) (*mailbox, inboxSigner) {
	t.Helper()
	return testMailboxWithOrigin(t, InboxOrigin{}, "buzz.invalid")
}

func testBoundMailbox(t *testing.T) (*mailbox, inboxSigner) {
	t.Helper()
	return testMailboxWithOrigin(t, testBoundInboxOrigin(t), inboxTestHost)
}

func testMailboxWithOrigin(t *testing.T, origin InboxOrigin, host string) (*mailbox, inboxSigner) {
	t.Helper()
	human, _ := btcec.PrivKeyFromBytes([]byte{7})   // Synthetic signer.
	service, _ := btcec.PrivKeyFromBytes([]byte{8}) // Synthetic signer.
	t.Cleanup(human.Zero)
	t.Cleanup(service.Zero)
	peerID := hex.EncodeToString(service.PubKey().SerializeCompressed()[1:])
	m := newMailbox(origin, "123e4567-e89b-12d3-a456-426614174000", peerID, human, service.PubKey())
	assertMailboxOrigin(t, m, host)
	return m, inboxSigner{key: service, pubkey: peerID}
}

func assertMailboxOrigin(t *testing.T, m *mailbox, host string) {
	t.Helper()
	if m.relay.host != host ||
		m.relay.client.Transport.(*http.Transport).Proxy != nil {
		t.Fatal("mailbox did not bind the exact signed host without a proxy")
	}
}

func mailboxTestEvent(t *testing.T, signer inboxSigner, author, channel string, at int64, content string, extra [][]string) event {
	t.Helper()
	ev := event{Author: author, CreatedAt: at, Kind: questionKind, Content: content,
		Tags: append([][]string{{"h", channel}}, extra...)}
	ev.ID = mailboxEventID(ev)
	raw, err := signer.sign(t.Context(), ev)
	if err != nil || json.Unmarshal(raw, &ev) != nil {
		t.Fatalf("sign archive fixture: %v", err)
	}
	return ev
}

func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}
