package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"loom.local/loom/internal/assignments/buzzthread"
)

const maxEnvelopeBytes = 4096

var (
	errInput  = errors.New("invalid input")
	signedID  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	channelID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

type bindingInput struct {
	RootID        string `json:"root_id"`
	Channel       string `json:"channel"`
	ServicePubkey string `json:"service_pubkey"`
	HumanPubkey   string `json:"human_pubkey"`
	BoxID         string `json:"box_id"`
	AssignmentID  string `json:"assignment_id"`
}

// projection matches the original shape of a reply in the inspection receipt.
type projection struct {
	ID           string `json:"id"`
	Pubkey       string `json:"pubkey"`
	Content      string `json:"content"`
	CreatedAt    int64  `json:"created_at"`
	Milliseconds int    `json:"milliseconds"`
	Root         string `json:"root"`
	Parent       string `json:"parent"`
	Plain        bool   `json:"plain"`
}

func readBinding(in io.Reader) (buzzthread.Binding, error) {
	raw, err := io.ReadAll(io.LimitReader(in, maxEnvelopeBytes+1))
	if err != nil || len(raw) > maxEnvelopeBytes || !utf8.Valid(raw) || !json.Valid(raw) || !validUnicodeEscapes(raw) {
		return buzzthread.Binding{}, errInput
	}
	fields, ok := exactObject(raw, "binding")
	if !ok {
		return buzzthread.Binding{}, errInput
	}
	var b bindingInput
	if !decodeObject(fields["binding"], &b, "root_id", "channel", "service_pubkey", "human_pubkey", "box_id", "assignment_id") ||
		!signedID.MatchString(b.RootID) || !signedID.MatchString(b.ServicePubkey) || !signedID.MatchString(b.HumanPubkey) ||
		b.ServicePubkey == b.HumanPubkey || !channelID.MatchString(b.Channel) ||
		b.Channel == "00000000-0000-0000-0000-000000000000" || !scopeID(b.BoxID) || !scopeID(b.AssignmentID) {
		return buzzthread.Binding{}, errInput
	}
	return buzzthread.Binding{
		RootID: b.RootID, Channel: b.Channel, ServicePubKey: b.ServicePubkey,
		HumanPubKey: b.HumanPubkey, BoxID: b.BoxID, AssignmentID: b.AssignmentID,
	}, nil
}

func scopeID(id string) bool {
	return id != "" && strings.IndexFunc(id, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) < 0
}

func decodeObject(raw json.RawMessage, out any, names ...string) bool {
	_, ok := exactObject(raw, names...)
	return ok && json.Unmarshal(raw, out) == nil
}

// json.Valid on the envelope validates syntax for every nested RawMessage.
// Check exact required names, duplicate members and nulls before unmarshaling.
func exactObject(raw []byte, names ...string) (map[string]json.RawMessage, bool) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if opening, _ := decoder.Token(); opening != json.Delim('{') {
		return nil, false
	}
	fields := make(map[string]json.RawMessage, len(names))
	for decoder.More() {
		token, err := decoder.Token()
		name, isName := token.(string)
		if err != nil || !isName || !slices.Contains(names, name) || fields[name] != nil {
			return nil, false
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil || bytes.Equal(value, []byte("null")) {
			return nil, false
		}
		fields[name] = value
	}
	return fields, len(fields) == len(names)
}

// encoding/json replaces lone escaped UTF-16 surrogates. Reject them before
// decoding so a projected body cannot silently change.
func validUnicodeEscapes(raw []byte) bool {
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
			return false
		}
		second, _ := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
		if second < 0xdc00 || second > 0xdfff {
			return false
		}
		i += 6
	}
	return true
}
