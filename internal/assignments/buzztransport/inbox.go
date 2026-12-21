package buzztransport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"
)

const (
	inboxRelayMembers = 13534
	inboxMetadata     = 39000
	inboxMembers      = 39002
)

var (
	errInboxRole    = errors.New("role_conflict")
	errInboxScope   = errors.New("scope_conflict")
	errInboxMembers = errors.New("membership_conflict")
)

type inboxChannel uint8

const (
	inboxAbsent inboxChannel = iota
	inboxHumanOnly
	inboxComplete
)

// VerifyInbox attests the existing private channel using its two established
// participants and the pinned relay. The caller supplies protected input.
func (origin InboxOrigin) VerifyInbox(ctx context.Context, input io.Reader) error {
	config, err := readInboxInput(input)
	if err != nil {
		return err
	}
	defer config.human.key.Zero()
	defer config.service.key.Zero()
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	return newInboxRelay(origin, operationTimeout, 2*time.Second).verify(ctx, config)
}

func (relay inboxRelay) verify(ctx context.Context, input inboxInput) error {
	roster, author, err := relay.relayRoster(ctx, input.human)
	if err != nil {
		return fmt.Errorf("relay_roster: %w", err)
	}
	if roster[input.human.pubkey] != "member" || roster[input.service.pubkey] != "member" {
		return fmt.Errorf("relay_roster: %w", errInboxRole)
	}
	for _, reader := range []struct {
		signer inboxSigner
		step   string
	}{{input.human, "verify_human"}, {input.service, "verify_service"}} {
		state, err := relay.channelState(ctx, reader.signer, input, author)
		if err != nil {
			return fmt.Errorf("%s: %w", reader.step, err)
		}
		if state != inboxComplete {
			return fmt.Errorf("%s: %w", reader.step, errInboxMembers)
		}
	}
	return nil
}

func (relay inboxRelay) relayRoster(ctx context.Context, reader inboxSigner) (map[string]string, string, error) {
	filter := inboxFilter{Kinds: []int{inboxRelayMembers}, Limit: 2}
	// Only the pinned relay may publish kind 13534. Its signer becomes the
	// anchor for the channel events, which may otherwise include client events.
	events, err := relay.query(ctx, reader, filter)
	if err != nil {
		return nil, "", err
	}
	if len(events) != 1 || events[0].Content != "" || !exactInboxTag(events[0], "-") {
		return nil, "", errInboxResponse
	}
	roster := make(map[string]string)
	for _, tag := range events[0].Tags {
		if len(tag) == 1 && tag[0] == "-" {
			continue
		}
		if len(tag) != 3 || tag[0] != "member" || !validID(tag[1]) || roster[tag[1]] != "" ||
			(tag[2] != "owner" && tag[2] != "admin" && tag[2] != "member") {
			return nil, "", errInboxResponse
		}
		roster[tag[1]] = tag[2]
	}
	return roster, events[0].Author, nil
}

func (relay inboxRelay) channelState(ctx context.Context, reader inboxSigner, input inboxInput, author string) (inboxChannel, error) {
	events, err := relay.query(ctx, reader, inboxFilter{
		Kinds: []int{inboxMetadata, inboxMembers}, Authors: []string{author}, Limit: 3,
		Channel: []string{input.channel}, Identifier: []string{input.channel},
	})
	if err != nil || len(events) == 0 {
		return inboxAbsent, err
	}
	if len(events) != 2 || events[0].Kind == events[1].Kind {
		return inboxAbsent, errInboxResponse
	}
	metadata, roster := events[0], events[1]
	if metadata.Kind == inboxMembers {
		metadata, roster = roster, metadata
	}
	for _, e := range []event{metadata, roster} {
		if e.Content != "" || !exactInboxTag(e, "d", input.channel) ||
			!exactInboxTag(e, "P", input.human.pubkey) || !inboxStream(e) {
			return inboxAbsent, errInboxScope
		}
	}
	if !exactInboxTag(metadata, "name", "Loom") || !exactInboxTag(metadata, "private") ||
		!exactInboxTag(metadata, "closed") || !exactInboxTag(metadata, "join_role", "member") ||
		hasInboxTag(metadata, "public") || hasInboxTag(metadata, "archived") {
		return inboxAbsent, errInboxScope
	}

	state := inboxHumanOnly
	foundOwner := false
	for _, tag := range roster.Tags {
		if len(tag) == 0 || tag[0] != "p" {
			continue
		}
		switch {
		case !foundOwner && slices.Equal(tag, []string{"p", input.human.pubkey, "", "owner"}):
			foundOwner = true
		case state == inboxHumanOnly && slices.Equal(tag, []string{"p", input.service.pubkey, "", "member"}):
			state = inboxComplete
		default:
			return inboxAbsent, errInboxMembers
		}
	}
	if !foundOwner {
		return inboxAbsent, errInboxMembers
	}
	return state, nil
}

func exactInboxTag(e event, name string, values ...string) bool {
	found := false
	for _, tag := range e.Tags {
		if len(tag) == 0 || tag[0] != name {
			continue
		}
		if found || !slices.Equal(tag[1:], values) {
			return false
		}
		found = true
	}
	return found
}

func hasInboxTag(e event, name string) bool {
	return slices.ContainsFunc(e.Tags, func(tag []string) bool {
		return len(tag) > 0 && tag[0] == name
	})
}

func inboxStream(e event) bool {
	// Group-state events put the channel type in the first t tag and any
	// labels in subsequent t tags.
	for _, tag := range e.Tags {
		if len(tag) > 0 && tag[0] == "t" {
			return slices.Equal(tag, []string{"t", "stream"})
		}
	}
	return false
}
