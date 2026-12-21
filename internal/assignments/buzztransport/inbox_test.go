package buzztransport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func testInboxSigner(t *testing.T, value byte) inboxSigner {
	t.Helper()
	var raw [32]byte
	raw[31] = value
	signer, err := newInboxSigner(raw[:])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(signer.key.Zero)
	return signer
}

func testInboxInput(t *testing.T) (inboxInput, inboxSigner) {
	t.Helper()
	return inboxInput{
		human: testInboxSigner(t, 2), service: testInboxSigner(t, 3),
		channel: "0395efab-3820-44de-ba53-a829adf820df",
	}, testInboxSigner(t, 4)
}

func TestInboxInput(t *testing.T) {
	input, _ := testInboxInput(t)
	fields := map[string]string{
		"human_hex":   hex.EncodeToString(input.human.key.Serialize()),
		"service_hex": hex.EncodeToString(input.service.key.Serialize()),
		"channel":     input.channel,
	}
	check := func() (inboxInput, error) {
		raw, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		return readInboxInput(bytes.NewReader(raw))
	}
	fields["owner_pem"] = "synthetic retired input"
	if _, err := check(); err != errInboxInput {
		t.Fatal("verify accepted an owner field")
	}
	delete(fields, "owner_pem")
	got, err := check()
	if err != nil || got.human.pubkey != input.human.pubkey || got.service.pubkey != input.service.pubkey {
		t.Fatalf("valid verify input failed: %v", err)
	}
	// The scalar for -2 has the same x-only identity as +2.
	fields["service_hex"] = "fffffffffffffffffffffffffffffffebaaedce6af48a03bbfd25e8cd036413f"
	if _, err := check(); err != errInboxInput {
		t.Fatal("equal x-only identities were accepted")
	}
	fields["service_hex"] = strings.Repeat("f", 64)
	if _, err := check(); err != errInboxInput {
		t.Fatal("out-of-range scalar was accepted")
	}
}

func testInboxEvent(t *testing.T, signer inboxSigner, kind int, tags [][]string) json.RawMessage {
	t.Helper()
	raw, err := signer.sign(context.Background(), newEvent(signer.pubkey, time.Now(), kind, tags, ""))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func testInboxMetadata(input inboxInput) [][]string {
	return [][]string{
		{"d", input.channel}, {"name", "Loom"}, {"private"}, {"restricted"}, {"closed"},
		{"t", "stream"}, {"P", input.human.pubkey}, {"join_role", "member"},
	}
}

func testInboxMembers(input inboxInput) [][]string {
	return [][]string{
		{"d", input.channel}, {"t", "stream"}, {"P", input.human.pubkey},
		{"p", input.human.pubkey, "", "owner"}, {"p", input.service.pubkey, "", "member"},
	}
}

type inboxTestStep struct {
	actor    inboxSigner
	kinds    []int
	response []json.RawMessage
}

func scriptedInbox(t *testing.T, origin InboxOrigin, host string, input inboxInput, anchor inboxSigner, steps []inboxTestStep) inboxRelay {
	t.Helper()
	index := 0
	nonces := make(map[string]bool)
	t.Cleanup(func() {
		if index != len(steps) {
			t.Errorf("handled %d of %d expected requests", index, len(steps))
		}
	})
	relay := newInboxRelay(origin, operationTimeout, 2*time.Second)
	if relay.client.Transport.(*http.Transport).Proxy != nil {
		t.Fatal("inbox allows a proxy")
	}
	if relay.client.CheckRedirect == nil || relay.client.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Fatal("inbox permits redirects")
	}
	relay.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		t.Helper()
		if index >= len(steps) {
			t.Fatal("unexpected extra request")
		}
		step := steps[index]
		index++
		body, nonce := readQueryRequest(t, req, host, step.actor.pubkey)
		if nonces[nonce] {
			t.Fatalf("reused authentication nonce at step %d", index)
		}
		nonces[nonce] = true
		var filters []inboxFilter
		if json.Unmarshal(body, &filters) != nil || len(filters) != 1 ||
			filters[0].Consistency != "strong" || !slices.Equal(filters[0].Kinds, step.kinds) {
			t.Fatalf("wrong strong query at step %d", index)
		}
		if step.kinds[0] == inboxMetadata && (!slices.Equal(filters[0].Authors, []string{anchor.pubkey}) ||
			!slices.Equal(filters[0].Channel, []string{input.channel}) ||
			!slices.Equal(filters[0].Identifier, []string{input.channel})) {
			t.Fatalf("wrong channel scope at step %d", index)
		}
		response, err := json.Marshal(step.response)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(response))}, nil
	})
	return relay
}

func TestInboxVerifiesBothExistingParticipants(t *testing.T) {
	input, anchor := testInboxInput(t)
	roster := testInboxEvent(t, anchor, inboxRelayMembers, [][]string{
		{"-"}, {"member", testInboxSigner(t, 1).pubkey, "owner"},
		{"member", input.human.pubkey, "member"}, {"member", input.service.pubkey, "member"},
	})
	group := []json.RawMessage{
		testInboxEvent(t, anchor, inboxMetadata, testInboxMetadata(input)),
		testInboxEvent(t, anchor, inboxMembers, testInboxMembers(input)),
	}
	relay := scriptedInbox(t, testBoundInboxOrigin(t), inboxTestHost, input, anchor, []inboxTestStep{
		{actor: input.human, kinds: []int{inboxRelayMembers}, response: []json.RawMessage{roster}},
		{actor: input.human, kinds: []int{inboxMetadata, inboxMembers}, response: group},
		{actor: input.service, kinds: []int{inboxMetadata, inboxMembers}, response: group},
	})
	if err := relay.verify(t.Context(), input); err != nil {
		t.Fatal(err)
	}
}

func TestInboxRefusesWrongScopeOrMembership(t *testing.T) {
	input, anchor := testInboxInput(t)
	for _, tc := range []struct {
		name       string
		metadata   [][]string
		members    [][]string
		metaSigner inboxSigner
		want       error
	}{
		{
			name: "public", metadata: append(testInboxMetadata(input), []string{"public"}), members: testInboxMembers(input),
			metaSigner: anchor, want: errInboxScope,
		},
		{
			name: "third member", metadata: testInboxMetadata(input),
			members:    append(testInboxMembers(input), []string{"p", testInboxSigner(t, 5).pubkey, "", "member"}),
			metaSigner: anchor, want: errInboxMembers,
		},
		{
			name: "unexpected signer", metadata: testInboxMetadata(input), members: testInboxMembers(input),
			metaSigner: input.human, want: errInboxResponse,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			roster := testInboxEvent(t, anchor, inboxRelayMembers, [][]string{
				{"-"}, {"member", input.human.pubkey, "member"}, {"member", input.service.pubkey, "member"},
			})
			relay := scriptedInbox(t, InboxOrigin{}, "buzz.invalid", input, anchor, []inboxTestStep{
				{actor: input.human, kinds: []int{inboxRelayMembers}, response: []json.RawMessage{roster}},
				{actor: input.human, kinds: []int{inboxMetadata, inboxMembers}, response: []json.RawMessage{
					testInboxEvent(t, tc.metaSigner, inboxMetadata, tc.metadata),
					testInboxEvent(t, anchor, inboxMembers, tc.members),
				}},
			})
			if err := relay.verify(t.Context(), input); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

// All retained operations must send a signed read to the exact loopback
// query endpoint. The fixture never accepts a request for an event writer.
func readQueryRequest(t *testing.T, req *http.Request, host, author string) ([]byte, string) {
	t.Helper()
	defer req.Body.Close()
	const path = "/query"
	if req.URL.String() != "http://127.0.0.1:3000"+path || req.Host != host || req.Method != "POST" ||
		req.GetBody != nil || req.Header.Get("X-Auth-Tag") != "" {
		t.Fatal("query did not bind the exact relay and operation")
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(req.Header.Get("Authorization"), "Nostr "))
	proof, ok := verifiedInboxEvent(auth)
	hash := sha256.Sum256(body)
	if err != nil || !ok || proof.Author != author || proof.Kind != httpAuthKind ||
		!exactInboxTag(proof, "method", "POST") || !exactInboxTag(proof, "u", "https://"+host+path) ||
		!exactInboxTag(proof, "payload", hex.EncodeToString(hash[:])) ||
		len(proof.Tags) != 4 || len(proof.Tags[2]) != 2 || proof.Tags[2][0] != "nonce" || len(proof.Tags[2][1]) != 32 {
		t.Fatal("authentication did not cover the exact query")
	}
	return body, proof.Tags[2][1]
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
