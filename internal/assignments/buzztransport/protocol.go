package buzztransport

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	questionKind  = 9
	httpAuthKind  = 27235
	maxEventBytes = 16 * 1024
)

var (
	tenantOrigin = regexp.MustCompile(`^https://[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*$`)
	channelID    = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

func validID(value string) bool {
	return len(value) == 64 && strings.IndexFunc(value, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'f')
	}) < 0
}

type event struct {
	ID        string     `json:"id"`
	Author    string     `json:"pubkey"`
	CreatedAt int64      `json:"created_at"`
	Kind      int        `json:"kind"`
	Tags      [][]string `json:"tags"`
	Content   string     `json:"content"`
	Signature string     `json:"sig"`
}

func newEvent(author string, created time.Time, kind int, tags [][]string, content string) event {
	// Authentication events contain only the locally constructed NIP-98 fields.
	canonical, _ := json.Marshal([]any{0, author, created.Unix(), kind, tags, content})
	digest := sha256.Sum256(canonical)
	return event{
		ID: hex.EncodeToString(digest[:]), Author: author, CreatedAt: created.Unix(),
		Kind: kind, Tags: tags, Content: content,
	}
}

// uniqueObject rejects duplicate members, including escaped spellings, before
// any wire field can become acceptance or recovery evidence.
func uniqueObject(raw []byte) map[string]json.RawMessage {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if opening, _ := decoder.Token(); opening != json.Delim('{') {
		return nil
	}
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		token, _ := decoder.Token()
		name := token.(string) // json.Valid checked the object grammar.
		var value json.RawMessage
		if fields[name] != nil || decoder.Decode(&value) != nil {
			return nil
		}
		fields[name] = value
	}
	return fields
}
