package buzztransport

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
)

const mailboxLimit = 32

var (
	errMailboxRelay  = errors.New("Buzz relay did not return valid evidence")
	ErrMailboxInput  = errors.New("invalid mailbox input")
	ErrMailboxParent = errors.New("mailbox parent could not be verified")
	ErrMailboxOutput = errors.New("mailbox result could not be written")
)

type mailbox struct {
	relay   inboxRelay
	signer  inboxSigner
	self    string
	peer    string
	peerKey *btcec.PublicKey
	channel string
}

type mailboxMessage struct {
	ID        string `json:"id"`
	Author    string `json:"author"`
	Content   string `json:"content"`
	CreatedAt int64  `json:"created_at"`
	Parent    string `json:"parent"`
}

type mailboxReadResult struct {
	Messages []mailboxMessage `json:"messages"`
}

// RunMailbox reads established inbox or thread history on the pinned relay.
// The protected caller attests the channel and supplies the existing signer.
func (origin InboxOrigin) RunMailbox(ctx context.Context, operation string, input io.Reader, output io.Writer) error {
	in, key, peer, err := decodeMailboxInput(operation, input)
	if err != nil {
		return err
	}
	defer key.Zero()
	now := time.Now().Unix()
	m := newMailbox(origin, in.Channel, in.Peer, key, peer)
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()

	var result any
	switch operation {
	case "read":
		result, err = m.read(ctx, now)
	case "thread":
		result, err = m.thread(ctx, in.Parent, now)
	}

	if err != nil {
		return err
	}
	if json.NewEncoder(output).Encode(result) != nil {
		return ErrMailboxOutput
	}
	return nil
}

func newMailbox(origin InboxOrigin, channel, peer string, key *btcec.PrivateKey, peerKey *btcec.PublicKey) *mailbox {
	self := publicInboxKey(key)
	return &mailbox{
		relay:  newInboxRelay(origin, 2*time.Second, time.Second),
		signer: inboxSigner{key: key, pubkey: self},
		self:   self, peer: peer, peerKey: peerKey, channel: channel,
	}
}

func (m *mailbox) read(ctx context.Context, now int64) (mailboxReadResult, error) {
	messages, err := m.query(ctx, "", []string{m.self, m.peer}, now, mailboxLimit)
	if err != nil {
		return mailboxReadResult{}, err
	}
	slices.SortFunc(messages, compareMailboxEvents)
	out := mailboxReadResult{Messages: make([]mailboxMessage, 0, len(messages))}
	for _, ev := range messages {
		author := "peer"
		if ev.Author == m.self {
			author = "self"
		}
		out.Messages = append(out.Messages, mailboxMessage{ev.ID, author, ev.Content, ev.CreatedAt, ev.parent})
	}
	return out, nil
}

func (m *mailbox) exact(ctx context.Context, id string, authors []string, now int64) (*mailboxEvent, error) {
	messages, err := m.query(ctx, id, authors, now, 1)
	if len(messages) == 0 || err != nil {
		return nil, err
	}
	return &messages[0], nil
}

func (m *mailbox) query(ctx context.Context, id string, authors []string, now int64, limit int) ([]mailboxEvent, error) {
	filter := inboxFilter{
		Kinds: []int{questionKind}, Authors: authors, Channel: []string{m.channel},
		Until: now, Limit: limit, Consistency: "strong",
	}
	if id != "" {
		filter.IDs = []string{id}
	}
	return m.queryFilter(ctx, filter)
}

func (m *mailbox) queryFilter(ctx context.Context, filter inboxFilter) ([]mailboxEvent, error) {
	records, err := m.relay.queryRaw(ctx, m.signer, filter)
	if err != nil {
		return nil, errMailboxRelay
	}
	result := make([]mailboxEvent, 0, len(records))
	seen := make(map[string]bool, len(records))
	for _, raw := range records {
		ev, err := m.verifyEvent(raw, filter)
		if err != nil || seen[ev.ID] {
			return nil, errMailboxRelay
		}
		seen[ev.ID] = true
		result = append(result, ev)
	}
	return result, nil
}
