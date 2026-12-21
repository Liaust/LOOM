package localclient

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"loom.local/loom/internal/identity"
)

const knowledgeCredentialFile = "loom-knowledge.json"

type knowledgeCredential struct {
	Profile string `json:"profile"`
	Socket  string `json:"socket"`
	Token   string `json:"token"`
}

// KnowledgeCredentialDigest identifies a 32-byte local bearer credential
// without retaining the bearer on the server.
func KnowledgeCredentialDigest(token string) ([sha256.Size]byte, bool) {
	var raw [32]byte
	if len(token) != hex.EncodedLen(len(raw)) {
		return [sha256.Size]byte{}, false
	}
	if _, err := hex.Decode(raw[:], []byte(token)); err != nil || hex.EncodeToString(raw[:]) != token {
		return [sha256.Size]byte{}, false
	}
	return sha256.Sum256(raw[:]), true
}

func readKnowledgeCredential(profile identity.RuntimeProfile, socket string) (string, bool) {
	if profile.Name == "" || !filepath.IsAbs(profile.Home) ||
		!filepath.IsAbs(socket) || filepath.Clean(socket) != socket {
		return "", false
	}
	root, err := unix.Open(profile.Home, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return "", false
	}
	defer unix.Close(root)
	fd, err := unix.Openat(root, knowledgeCredentialFile, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return "", false
	}
	file := os.NewFile(uintptr(fd), knowledgeCredentialFile)
	defer file.Close()

	const limit = 4096
	var info unix.Stat_t
	if unix.Fstat(fd, &info) != nil || info.Uid != uint32(os.Geteuid()) || info.Nlink != 1 ||
		info.Mode&unix.S_IFMT != unix.S_IFREG || (info.Mode&07777 != 0400 && info.Mode&07777 != 0600) ||
		info.Size <= 0 || info.Size > limit {
		return "", false
	}
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	defer clear(raw)
	if err != nil || len(raw) > limit {
		return "", false
	}
	var credential knowledgeCredential
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&credential) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF ||
		credential.Profile != profile.Name || credential.Socket != socket {
		return "", false
	}
	if _, ok := KnowledgeCredentialDigest(credential.Token); !ok {
		return "", false
	}
	return credential.Token, true
}
