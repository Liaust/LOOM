package loomcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"golang.org/x/sys/unix"

	"loom.local/loom/internal/identity"
)

const (
	secretsSocketPath  = "/run/openbao/openbao.sock"
	secretsBindingFile = "loom-openbao.json"
	secretsMaxResponse = 1 << 20
)

var (
	errSecretsBinding = errors.New("profile secrets require a registered profile with a private OpenBao binding")
	errSecretsLogin   = errors.New("OpenBao profile login is unavailable or does not match the provisioned identity")
	errSecretsStore   = errors.New("OpenBao profile store request failed")
	errSecretsRead    = errors.New("credential is unavailable for this profile")
	secretsEntityID   = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	secretsCredential = regexp.MustCompile(`^[!-~]{1,512}$`)
)

type secretsAppRole struct {
	RoleID   string `json:"role_id"`
	SecretID string `json:"secret_id"`
}

type secretsBinding struct {
	Profile  string `json:"profile"`
	EntityID string `json:"entity_id"`
	secretsAppRole
}

func readSecretsBinding(profile identity.RuntimeProfile) (secretsBinding, error) {
	if profile.Name == "" || !filepath.IsAbs(profile.Home) {
		return secretsBinding{}, errSecretsBinding
	}

	fd, err := unix.Open(filepath.Join(profile.Home, secretsBindingFile), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return secretsBinding{}, errSecretsBinding
	}
	file := os.NewFile(uintptr(fd), secretsBindingFile)
	defer file.Close()

	const maxBindingSize = 4096
	var info unix.Stat_t
	if unix.Fstat(fd, &info) != nil || info.Uid != uint32(os.Geteuid()) || info.Nlink != 1 ||
		info.Mode&unix.S_IFMT != unix.S_IFREG || (info.Mode&07777 != 0400 && info.Mode&07777 != 0600) ||
		info.Size <= 0 || info.Size > maxBindingSize {
		return secretsBinding{}, errSecretsBinding
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxBindingSize+1))
	defer clear(raw)
	if err != nil || len(raw) > maxBindingSize {
		return secretsBinding{}, errSecretsBinding
	}
	var binding secretsBinding
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&binding) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF ||
		binding.Profile != profile.Name || !secretsEntityID.MatchString(binding.EntityID) ||
		!secretsCredential.MatchString(binding.RoleID) || !secretsCredential.MatchString(binding.SecretID) {
		return secretsBinding{}, errSecretsBinding
	}
	return binding, nil
}

type secretsSession struct {
	client   *http.Client
	entityID string
	token    string
}

func secretsUnixClient(socket string) *http.Client {
	dialer := net.Dialer{}
	return &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", socket)
			},
			DisableKeepAlives:      true,
			DisableCompression:     true,
			MaxResponseHeaderBytes: 16 << 10,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func openSecretsSession(ctx context.Context, binding secretsBinding, client *http.Client) (secretsSession, error) {
	session := secretsSession{client: client}
	var response struct {
		Auth struct {
			EntityID string `json:"entity_id"`
			Token    string `json:"client_token"`
		} `json:"auth"`
	}
	status, err := session.request(ctx, http.MethodPost, "/v1/auth/approle/login", binding.secretsAppRole, &response)
	auth := response.Auth
	if err != nil || status != http.StatusOK || auth.EntityID != binding.EntityID || !secretsCredential.MatchString(auth.Token) {
		return secretsSession{}, errSecretsLogin
	}
	session.entityID = auth.EntityID
	session.token = auth.Token
	return session, nil
}

// request uses the fixed Unix transport. Backend diagnostics can contain
// credentials, so only the operation's own errors cross the CLI boundary.
func (session secretsSession) request(ctx context.Context, method, path string, payload, result any) (int, error) {
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return 0, errSecretsStore
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://localhost"+path, body)
	if err != nil {
		return 0, errSecretsStore
	}
	req.GetBody = nil // Never replay a login or write body.
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if session.token != "" {
		req.Header.Set("X-Vault-Token", session.token)
	}
	resp, err := session.client.Do(req)
	if err != nil {
		return 0, errSecretsStore
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && !(method == "LIST" && resp.StatusCode == http.StatusNotFound) {
		return resp.StatusCode, nil
	}

	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" || resp.Header.Get("Content-Encoding") != "" || resp.ContentLength > secretsMaxResponse {
		return resp.StatusCode, errSecretsStore
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, secretsMaxResponse+1))
	defer clear(raw)
	if err != nil || len(raw) > secretsMaxResponse || json.Unmarshal(raw, result) != nil {
		return resp.StatusCode, errSecretsStore
	}
	return resp.StatusCode, nil
}

const secretsMaxValue = 64 << 10

// A JSON byte slice stores the exact credential as base64 in native KV.
// This also preserves newlines and non-UTF-8 input without conversion.
type secretsValue struct {
	Value []byte `json:"value_b64"`
}

func (session secretsSession) add(ctx context.Context, alias string, value []byte) (int, error) {
	payload := struct {
		Options map[string]int `json:"options"`
		Data    secretsValue   `json:"data"`
	}{Options: map[string]int{"cas": 0}, Data: secretsValue{Value: value}}
	var response struct {
		Data struct {
			Version int `json:"version"`
		} `json:"data"`
	}
	status, err := session.request(ctx, http.MethodPost, "/v1/loom-profile-secrets/data/profiles/"+session.entityID+"/"+alias, payload, &response)
	if err == nil {
		switch status {
		case http.StatusOK:
			if response.Data.Version == 1 {
				return response.Data.Version, nil
			}
		case http.StatusBadRequest, http.StatusForbidden:
			return 0, errors.New("OpenBao refused creation because the alias may already exist or this profile lacks create access")
		case http.StatusNotFound:
			return 0, errors.New("OpenBao profile KV mount is unavailable")
		}
	}
	return 0, errors.New("OpenBao did not confirm creation. Check the alias before submitting another create")
}

func (session secretsSession) list(ctx context.Context) ([]string, error) {
	var response struct {
		Data struct {
			Keys []string `json:"keys"`
		} `json:"data"`
		Errors []json.RawMessage `json:"errors"`
	}
	status, err := session.request(ctx, "LIST", "/v1/loom-profile-secrets/metadata/profiles/"+session.entityID+"/", nil, &response)
	if err != nil {
		return nil, errSecretsStore
	}
	aliases := []string{}
	if status == http.StatusNotFound && response.Errors != nil && len(response.Errors) == 0 {
		return aliases, nil
	}
	if status != http.StatusOK || response.Data.Keys == nil {
		return nil, errSecretsStore
	}
	for _, key := range response.Data.Keys {
		if secretsAlias.MatchString(key) {
			aliases = append(aliases, key)
		}
	}
	slices.Sort(aliases)
	return aliases, nil
}

func (session secretsSession) read(ctx context.Context, owner, alias string) ([]byte, error) {
	if owner == "" {
		owner = session.entityID
	}
	var response struct {
		Data struct {
			Data secretsValue `json:"data"`
		} `json:"data"`
	}
	status, err := session.request(ctx, http.MethodGet, "/v1/loom-profile-secrets/data/profiles/"+owner+"/"+alias, nil, &response)
	value := response.Data.Data.Value
	if err != nil || status != http.StatusOK || len(value) == 0 || len(value) > secretsMaxValue {
		clear(value)
		return nil, errSecretsRead
	}
	return value, nil
}
