package buzztransport

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
)

const maxMailboxInput = 4096

type mailboxInput struct {
	Signer  string `json:"signer_hex"`
	Peer    string `json:"peer_pubkey"`
	Channel string `json:"channel"`
	Parent  string `json:"parent"`
}

func decodeMailboxInput(operation string, input io.Reader) (mailboxInput, *btcec.PrivateKey, *btcec.PublicKey, error) {
	bad := mailboxInput{}
	if operation != "read" && operation != "thread" {
		return bad, nil, nil, ErrMailboxInput
	}
	raw, err := io.ReadAll(io.LimitReader(input, maxMailboxInput+1))
	defer clear(raw)
	if err != nil || len(raw) > maxMailboxInput {
		return bad, nil, nil, ErrMailboxInput
	}
	fields := mailboxObject(raw)
	var in mailboxInput
	if !mailboxFieldsValid(fields, "signer_hex", "peer_pubkey", "channel", "parent") ||
		json.Unmarshal(raw, &in) != nil || !in.valid(operation, fields) {
		return bad, nil, nil, ErrMailboxInput
	}

	var secret [32]byte
	defer clear(secret[:])
	if len(in.Signer) != hex.EncodedLen(len(secret)) {
		return bad, nil, nil, ErrMailboxInput
	}
	if _, err := hex.Decode(secret[:], []byte(in.Signer)); err != nil {
		return bad, nil, nil, ErrMailboxInput
	}
	in.Signer = ""
	var scalar btcec.ModNScalar
	defer scalar.Zero()
	if scalar.SetBytes(&secret) != 0 || scalar.IsZero() {
		return bad, nil, nil, ErrMailboxInput
	}
	key := btcec.PrivKeyFromScalar(&scalar)
	peerBytes, _ := hex.DecodeString(in.Peer)
	peer, err := schnorr.ParsePubKey(peerBytes)
	if err != nil || bytes.Equal(peerBytes, schnorr.SerializePubKey(key.PubKey())) {
		key.Zero()
		return bad, nil, nil, ErrMailboxInput
	}
	return in, key, peer, nil
}

func (in *mailboxInput) valid(operation string, fields map[string]json.RawMessage) bool {
	in.Peer = strings.ToLower(in.Peer)
	if !validID(in.Peer) || !channelID.MatchString(in.Channel) || in.Channel == "00000000-0000-0000-0000-000000000000" {
		return false
	}
	required := []string{"signer_hex", "peer_pubkey", "channel"}
	if operation == "thread" {
		if !validID(in.Parent) {
			return false
		}
		required = append(required, "parent")
	}
	return len(fields) == len(required) && mailboxFieldsValid(fields, required...)
}

type mailboxEvent struct {
	event
	parent       string
	root         string
	milliseconds int
	plain        bool
}

func (m *mailbox) verifyEvent(raw []byte, filter inboxFilter) (mailboxEvent, error) {
	var out mailboxEvent
	if len(raw) > maxEventBytes {
		return out, errMailboxRelay
	}
	fields := mailboxObject(raw)
	if len(fields) != 7 || !mailboxFieldsValid(fields, "id", "pubkey", "created_at", "kind", "tags", "content", "sig") ||
		!out.decode(raw) || out.Kind != questionKind ||
		out.CreatedAt <= 0 || out.CreatedAt < filter.Since || out.CreatedAt > filter.Until || !validID(out.ID) ||
		(len(filter.IDs) != 0 && !slices.Contains(filter.IDs, out.ID)) || !slices.Contains(filter.Authors, out.Author) ||
		!safeMailboxText(out.Content, true) || !out.validateTags(m.channel) {
		return mailboxEvent{}, errMailboxRelay
	}

	digest := mailboxEventID(out.event)
	if digest != out.ID || len(out.Signature) != 128 || !validID(out.Signature[:64]) || !validID(out.Signature[64:]) {
		return mailboxEvent{}, errMailboxRelay
	}
	authorKey := m.peerKey
	if out.Author == m.self {
		authorKey = m.signer.key.PubKey()
	}
	rawSig, _ := hex.DecodeString(out.Signature)
	rawID, _ := hex.DecodeString(digest)
	sig, err := schnorr.ParseSignature(rawSig)
	if err != nil || !sig.Verify(rawID, authorKey) {
		return mailboxEvent{}, errMailboxRelay
	}
	return out, nil
}

func (ev *mailboxEvent) decode(raw []byte) bool {
	wire := struct {
		*event
		Tags [][]*string `json:"tags"`
	}{event: &ev.event}
	if json.Unmarshal(raw, &wire) != nil {
		return false
	}
	ev.Tags = make([][]string, len(wire.Tags))
	for i, tag := range wire.Tags {
		ev.Tags[i] = make([]string, len(tag))
		for j, field := range tag {
			if field == nil {
				return false
			}
			ev.Tags[i][j] = *field
		}
	}
	return true
}

func (ev *mailboxEvent) validateTags(channel string) bool {
	ev.plain = true
	channelSeen, millisecondsSeen := false, false
	for _, tag := range ev.Tags {
		if len(tag) == 0 || tag[0] == "" {
			return false
		}
		for _, field := range tag {
			if !safeMailboxText(field, false) {
				return false
			}
		}
		switch tag[0] {
		case "h":
			if channelSeen || len(tag) != 2 || tag[1] != channel {
				return false
			}
			channelSeen = true
		case "e":
			if len(tag) != 4 || tag[2] != "" || !validID(tag[1]) || tag[1] == ev.ID {
				return false
			}
			switch {
			case tag[3] == "reply" && ev.parent == "":
				ev.parent = tag[1]
			case tag[3] == "root" && ev.root == "":
				ev.root = tag[1]
			default:
				return false
			}
		case "ms":
			if millisecondsSeen || len(tag) != 2 {
				return false
			}
			ms, err := strconv.Atoi(tag[1])
			if err != nil || ms < 0 || ms > 999 || strconv.Itoa(ms) != tag[1] {
				return false
			}
			ev.milliseconds, millisecondsSeen = ms, true
		default:
			// Pinned Buzz messages may contain mentions and media metadata.
			// The read projection exposes only text and verified thread tags.
			ev.plain = false
		}
	}
	return channelSeen && (ev.root == "" || (ev.parent != "" && ev.root != ev.parent))
}

func compareMailboxEvents(a, b mailboxEvent) int {
	if order := cmp.Compare(a.CreatedAt, b.CreatedAt); order != 0 {
		return order
	}
	if order := cmp.Compare(a.milliseconds, b.milliseconds); order != 0 {
		return order
	}
	return strings.Compare(a.ID, b.ID)
}

func mailboxEventID(ev event) string {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	// Input validation excludes the two Unicode line separators escaped by Go.
	// NIP-01 hashes the compact JSON array without Encode's terminal newline.
	_ = encoder.Encode([]any{0, ev.Author, ev.CreatedAt, ev.Kind, ev.Tags, ev.Content})
	raw := buf.Bytes()
	digest := sha256.Sum256(raw[:len(raw)-1])
	return hex.EncodeToString(digest[:])
}

func safeMailboxText(s string, multiline bool) bool {
	return strings.IndexFunc(s, func(r rune) bool {
		if multiline && r == '\n' {
			return false
		}
		return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) ||
			r == '\u2028' || r == '\u2029' || r == '\ufeff'
	}) < 0
}

func mailboxFieldsValid(fields map[string]json.RawMessage, names ...string) bool {
	if fields == nil {
		return false
	}
	for name, raw := range fields {
		if !slices.Contains(names, name) || bytes.Equal(raw, []byte("null")) {
			return false
		}
	}
	return true
}

func mailboxObject(raw []byte) map[string]json.RawMessage {
	fields := uniqueObject(raw)
	if fields == nil {
		return nil
	}
	// Go replaces lone escaped UTF-16 surrogates with U+FFFD. Preserve the
	// strict wire contract, even if the replacement would verify a signature.
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if raw[i] != 'u' {
			continue
		}
		first, _ := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		i += 4
		if first < 0xd800 || first > 0xdfff {
			continue
		}
		if first >= 0xdc00 || i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
			return nil
		}
		second, _ := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
		if second < 0xdc00 || second > 0xdfff {
			return nil
		}
		i += 6
	}
	return fields
}
