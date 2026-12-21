package buzztransport

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
)

const maxInboxInput = 8 * 1024

var errInboxInput = errors.New("input: invalid")

type inboxSigner struct {
	key    *btcec.PrivateKey
	pubkey string
}

type inboxInput struct {
	human   inboxSigner
	service inboxSigner
	channel string
}

func readInboxInput(input io.Reader) (inboxInput, error) {
	var result inboxInput
	raw, err := io.ReadAll(io.LimitReader(input, maxInboxInput+1))
	defer clear(raw)
	if err != nil || len(raw) > maxInboxInput {
		return result, errInboxInput
	}

	fields := uniqueObject(raw)
	if len(fields) != 3 || json.Unmarshal(fields["channel"], &result.channel) != nil ||
		!channelID.MatchString(result.channel) || result.channel == "00000000-0000-0000-0000-000000000000" {
		return result, errInboxInput
	}

	result.human, err = readInboxHexKey(fields["human_hex"])
	if err != nil {
		return result, err
	}
	result.service, err = readInboxHexKey(fields["service_hex"])
	if err != nil {
		result.human.key.Zero()
		return inboxInput{}, errInboxInput
	}
	if result.service.pubkey == result.human.pubkey {
		result.human.key.Zero()
		result.service.key.Zero()
		return inboxInput{}, errInboxInput
	}
	return result, nil
}

func readInboxHexKey(field json.RawMessage) (inboxSigner, error) {
	var encoded string
	if json.Unmarshal(field, &encoded) != nil || len(encoded) != 64 {
		return inboxSigner{}, errInboxInput
	}
	raw, err := hex.DecodeString(encoded)
	defer clear(raw)
	if err != nil {
		return inboxSigner{}, errInboxInput
	}
	return newInboxSigner(raw)
}

func newInboxSigner(raw []byte) (inboxSigner, error) {
	var scalar btcec.ModNScalar
	defer scalar.Zero()
	if len(raw) != 32 || scalar.SetByteSlice(raw) || scalar.IsZero() {
		return inboxSigner{}, errInboxInput
	}
	key := btcec.PrivKeyFromScalar(&scalar)
	return inboxSigner{key: key, pubkey: publicInboxKey(key)}, nil
}

func publicInboxKey(key *btcec.PrivateKey) string {
	return hex.EncodeToString(schnorr.SerializePubKey(key.PubKey()))
}
