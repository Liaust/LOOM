package buzztransport

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"time"

	"github.com/btcsuite/btcd/btcec/v2/schnorr"
)

const (
	inboxListener    = "http://127.0.0.1:3000"
	operationTimeout = 10 * time.Second
)

var (
	errInboxSign     = errors.New("signing_failed")
	errInboxHTTP     = errors.New("relay_http")
	errInboxResponse = errors.New("relay_response")
)

type inboxFilter struct {
	IDs         []string `json:"ids,omitempty"`
	Kinds       []int    `json:"kinds"`
	Authors     []string `json:"authors,omitempty"`
	Channel     []string `json:"#h,omitempty"`
	Identifier  []string `json:"#d,omitempty"`
	Since       int64    `json:"since,omitempty"`
	Until       int64    `json:"until,omitempty"`
	Limit       int      `json:"limit"`
	Consistency string   `json:"consistency"`
}

type inboxRelay struct {
	host   string
	client *http.Client
}

func newInboxRelay(origin InboxOrigin, requestTimeout, dialTimeout time.Duration) inboxRelay {
	return inboxRelay{host: origin.hostname(), client: &http.Client{
		Timeout: requestTimeout,
		Transport: &http.Transport{
			DialContext:            (&net.Dialer{Timeout: dialTimeout}).DialContext,
			DisableKeepAlives:      true,
			DisableCompression:     true,
			MaxResponseHeaderBytes: 16 * 1024,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (relay inboxRelay) postQuery(ctx context.Context, signer inboxSigner, body []byte, limit int64) ([]byte, error) {
	const path = "/query"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, inboxListener+path, bytes.NewReader(body))
	if err != nil {
		return nil, errInboxHTTP
	}
	req.Host = relay.host
	req.GetBody = nil
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")

	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, errInboxSign
	}
	digest := sha256.Sum256(body)
	proof := newEvent(signer.pubkey, time.Now(), httpAuthKind, [][]string{
		{"u", "https://" + relay.host + path}, {"method", http.MethodPost},
		{"nonce", hex.EncodeToString(nonce[:])}, {"payload", hex.EncodeToString(digest[:])},
	}, "")
	auth, err := signer.sign(ctx, proof)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Nostr "+base64.StdEncoding.EncodeToString(auth))

	resp, err := relay.client.Do(req)
	if err != nil {
		return nil, errInboxHTTP
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errInboxHTTP
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(raw)) > limit {
		return nil, errInboxResponse
	}
	return raw, nil
}

func (signer inboxSigner) sign(ctx context.Context, e event) ([]byte, error) {
	if ctx.Err() != nil {
		return nil, errInboxSign
	}
	digest, _ := hex.DecodeString(e.ID)
	signature, err := schnorr.Sign(signer.key, digest)
	if err != nil {
		return nil, errInboxSign
	}
	e.Signature = hex.EncodeToString(signature.Serialize())
	raw, err := json.Marshal(e)
	if err != nil {
		return nil, errInboxSign
	}
	return raw, nil
}

func (relay inboxRelay) queryRaw(ctx context.Context, signer inboxSigner, filter inboxFilter) ([]json.RawMessage, error) {
	filter.Consistency = "strong"
	payload, err := json.Marshal([]inboxFilter{filter})
	if err != nil {
		return nil, errInboxResponse
	}
	raw, err := relay.postQuery(ctx, signer, payload, int64(filter.Limit*(maxEventBytes+1)+127))
	if err != nil {
		return nil, err
	}
	var records []json.RawMessage
	if json.Unmarshal(raw, &records) != nil || records == nil || len(records) > filter.Limit {
		return nil, errInboxResponse
	}
	return records, nil
}

func (relay inboxRelay) query(ctx context.Context, signer inboxSigner, filter inboxFilter) ([]event, error) {
	records, err := relay.queryRaw(ctx, signer, filter)
	if err != nil {
		return nil, err
	}
	events := make([]event, 0, len(records))
	for _, record := range records {
		e, ok := verifiedInboxEvent(record)
		if !ok || !slices.Contains(filter.Kinds, e.Kind) ||
			(len(filter.Authors) != 0 && !slices.Contains(filter.Authors, e.Author)) {
			return nil, errInboxResponse
		}
		events = append(events, e)
	}
	return events, nil
}

func verifiedInboxEvent(raw []byte) (event, bool) {
	var e event
	if len(raw) > maxEventBytes {
		return e, false
	}
	fields := uniqueObject(raw)
	if len(fields) != 7 || fields["id"] == nil || fields["pubkey"] == nil ||
		fields["created_at"] == nil || fields["kind"] == nil || fields["tags"] == nil ||
		fields["content"] == nil || fields["sig"] == nil {
		return e, false
	}
	if json.Unmarshal(raw, &e) != nil || !validID(e.ID) || !validID(e.Author) ||
		len(e.Signature) != 128 || !validID(e.Signature[:64]) || !validID(e.Signature[64:]) ||
		e.CreatedAt <= 0 || e.Tags == nil {
		return e, false
	}

	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if encoder.Encode([]any{0, e.Author, e.CreatedAt, e.Kind, e.Tags, e.Content}) != nil {
		return e, false
	}
	// NIP-01 leaves the Unicode separators literal. Walk JSON escapes in pairs
	// so an escaped backslash followed by u2028 or u2029 stays literal text.
	canonical := bytes.TrimSuffix(encoded.Bytes(), []byte{'\n'})
	dst := canonical[:0]
	for len(canonical) > 0 {
		switch {
		case bytes.HasPrefix(canonical, []byte(`\u2028`)):
			dst, canonical = append(dst, "\u2028"...), canonical[6:]
		case bytes.HasPrefix(canonical, []byte(`\u2029`)):
			dst, canonical = append(dst, "\u2029"...), canonical[6:]
		case canonical[0] == '\\':
			dst, canonical = append(dst, canonical[:2]...), canonical[2:]
		default:
			dst, canonical = append(dst, canonical[0]), canonical[1:]
		}
	}
	digest := sha256.Sum256(dst)
	if hex.EncodeToString(digest[:]) != e.ID {
		return e, false
	}
	public, _ := hex.DecodeString(e.Author)
	key, err := schnorr.ParsePubKey(public)
	if err != nil {
		return e, false
	}
	encodedSignature, _ := hex.DecodeString(e.Signature)
	signature, err := schnorr.ParseSignature(encodedSignature)
	return e, err == nil && signature.Verify(digest[:], key)
}
