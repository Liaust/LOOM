package loomcli

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"

	"loom.local/loom/internal/localclient"
)

func secretsTestRoot(t *testing.T, opts *options, client *http.Client) *cobra.Command {
	t.Helper()
	root := newRootCommand(opts)
	installed, _, err := root.Find([]string{"secrets"})
	if err != nil || installed.Name() != "secrets" {
		t.Fatal("secrets not registered in CLI")
	}
	root.RemoveCommand(installed)
	root.AddCommand(secretsCommand(opts, client))
	return root
}

func TestSecretsCommands(t *testing.T) {
	t.Setenv("OPENCLAW_SHELL", "")
	var mu sync.Mutex
	var sharedReads atomic.Int32
	var grantAllowed atomic.Bool
	const ownerPath = "/v1/loom-profile-secrets/data/profiles/" + secretsTestEntity + "/"
	const sharedPath = ownerPath + "service-key"
	values := make(map[string][]byte)
	var tokens = map[string]string{secretsTestEntity: "synthetic-session-a", secretsTestOther: "synthetic-session-b"}
	client := secretsTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/auth/approle/login" {
			var role secretsAppRole
			if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&role) != nil {
				t.Error("invalid login")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			entity := secretsTestEntity
			if role.RoleID == "worker-b" {
				entity = secretsTestOther
			}
			secretsTestLogin(w, entity, tokens[entity])
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, ownerPath) && r.Header.Get("X-Vault-Token") == tokens[secretsTestOther] {
			sharedReads.Add(1)
			if r.URL.Path != sharedPath || !grantAllowed.Load() {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": secretsValue{Value: values[sharedPath]}}})
			return
		}
		for entity, token := range tokens {
			if r.Header.Get("X-Vault-Token") != token {
				continue
			}
			dataPath := "/v1/loom-profile-secrets/data/profiles/" + entity + "/"
			metadataPath := "/v1/loom-profile-secrets/metadata/profiles/" + entity + "/"
			switch {
			case r.Method == "LIST" && r.URL.Path == metadataPath:
				keys := []string{}
				for path := range values {
					if alias, ok := strings.CutPrefix(path, dataPath); ok {
						keys = append(keys, alias)
					}
				}
				if len(keys) == 0 {
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"errors":[]}`)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"keys": keys}})
				return
			case strings.HasPrefix(r.URL.Path, dataPath):
				switch r.Method {
				case http.MethodPost:
					var write struct {
						Options map[string]int `json:"options"`
						Data    secretsValue   `json:"data"`
					}
					decodeErr := json.NewDecoder(r.Body).Decode(&write)
					cas, hasCAS := write.Options["cas"]
					if decodeErr != nil || !hasCAS || cas != 0 || len(write.Options) != 1 {
						t.Error("write omitted CAS zero")
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if _, ok := values[r.URL.Path]; ok {
						w.WriteHeader(http.StatusForbidden)
						_, _ = io.WriteString(w, `{"errors":["synthetic-private-diagnostic"]}`)
						return
					}
					values[r.URL.Path] = write.Data.Value
					_, _ = io.WriteString(w, `{"data":{"version":1}}`)
					return
				case http.MethodGet:
					value, ok := values[r.URL.Path]
					if !ok {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": secretsValue{Value: value}}})
					return
				}
			}
		}
		t.Error("client attempted an operation outside the authenticated entity path")
		w.WriteHeader(http.StatusForbidden)
	})

	run := func(args []string, input []byte, pipeOutput bool, wantErr string) string {
		t.Helper()
		stdout, stderr, err := runSecretsFixtureCLI(t, client, args, input, pipeOutput)
		if wantErr == "" {
			if err != nil || stderr != "" {
				t.Fatal("command unexpectedly failed")
			}
		} else if err == nil || !strings.Contains(err.Error(), wantErr) || stdout != "" || strings.Contains(stderr, "synthetic-private-diagnostic") {
			t.Fatal("command did not return the expected safe failure")
		}
		return stdout
	}

	secretsTestProfile(t, "worker-a", secretsTestEntity)
	if got := run([]string{"status", "--json"}, nil, false, ""); got !=
		"{\"profile\":\"worker-a\",\"entity_id\":\""+secretsTestEntity+"\",\"ready\":true}\n" {
		t.Fatal("readiness did not confirm the registered profile and empty private namespace")
	}
	original := []byte{0xff, 0x00, 'a', '\n'}
	if got := run([]string{"add", "service-key", "--stdin", "--json"}, original, false, ""); got != "{\"alias\":\"service-key\",\"version\":1}\n" {
		t.Fatal("create did not report only the alias and version")
	}
	run([]string{"add", "service-key", "--stdin"}, []byte("replacement"), false, "refused creation")
	if got := run([]string{"read", "service-key"}, nil, true, ""); got != string(original) {
		t.Fatal("read did not return the exact original bytes")
	}
	run([]string{"add", "generated", "--generate"}, nil, false, "")
	generated := run([]string{"read", "generated"}, nil, true, "")
	if raw, err := base64.RawURLEncoding.DecodeString(generated); err != nil || len(raw) != 32 {
		t.Fatal("generated credential did not encode 32 random bytes")
	}
	bundle := run([]string{"read", "--bundle", "service-key", "generated"}, nil, true, "")
	var bundled map[string][]byte
	if err := json.Unmarshal([]byte(bundle), &bundled); err != nil || len(bundled) != 2 ||
		!bytes.Equal(bundled["service-key"], original) || string(bundled["generated"]) != generated {
		t.Fatal("bundle did not deliver the exact requested bytes")
	}
	run([]string{"read", "--bundle", "service-key", "absent"}, nil, true, "unavailable for this profile")
	if got := run([]string{"list"}, nil, false, ""); got != "generated\nservice-key\n" {
		t.Fatal("list did not report only the sorted aliases")
	}

	secretsTestProfile(t, "worker-b", secretsTestOther)
	if got := run([]string{"list", "--json"}, nil, false, ""); got != "[]\n" {
		t.Fatal("another profile did not start with an empty namespace")
	}
	run([]string{"read", "service-key"}, nil, true, "unavailable for this profile")
	run([]string{"add", "service-key", "--stdin"}, []byte("other credential"), false, "")
	if got := run([]string{"read", "service-key"}, nil, true, ""); got != "other credential" {
		t.Fatal("same alias in another profile did not resolve independently")
	}
	shared := []string{"read", "service-key", "--from-entity", secretsTestEntity}
	run(shared, nil, true, "unavailable for this profile")
	grantAllowed.Store(true)
	if got := run(shared, nil, true, ""); got != string(original) {
		t.Fatal("exact grant did not deliver the original bytes")
	}
	run([]string{"read", "generated", "--from-entity", secretsTestEntity}, nil, true, "unavailable for this profile")
	run([]string{"read", "--bundle", "service-key", "generated", "--from-entity", secretsTestEntity},
		nil, true, "unavailable for this profile")
	if got := run([]string{"list"}, nil, false, ""); got != "service-key\n" {
		t.Fatal("one-entry grant expanded ordinary listing")
	}
	grantAllowed.Store(false)
	run(shared, nil, true, "unavailable for this profile")
	if sharedReads.Load() != 6 {
		t.Fatal("an explicit read skipped the native ACL check")
	}
}

func TestSecretsRejectUnsafeStreamsAndOptions(t *testing.T) {
	t.Setenv("OPENCLAW_SHELL", "")
	secretsTestProfile(t, "worker-a", secretsTestEntity)
	var requests atomic.Int32
	client := secretsTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
	})
	regular, err := os.CreateTemp(t.TempDir(), "ordinary-file")
	if err != nil {
		t.Fatal(err)
	}
	defer regular.Close()
	fifoPath := filepath.Join(t.TempDir(), "named-pipe")
	if err := unix.Mkfifo(fifoPath, 0600); err != nil {
		t.Fatal(err)
	}
	// Nonblocking access avoids opening a peer to a stream the CLI must reject.
	fifo, err := os.OpenFile(fifoPath, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fifo.Close()
	_, sender := secretsTestPipe(t)
	tooMany := []string{"read", "--bundle"}
	for i := 0; i <= secretsMaxBundle; i++ {
		tooMany = append(tooMany, "key-"+strconv.Itoa(i))
	}
	for _, tc := range []struct {
		args []string
		in   io.Reader
		out  io.Writer
	}{
		{args: []string{"add", "service-key", "--stdin"}, in: regular},
		{args: []string{"add", "service-key", "--stdin"}, in: fifo},
		{args: []string{"add", "service-key", "--stdin"}, in: sender},
		{args: []string{"add", "service-key", "--stdin", "--generate"}},
		{args: []string{"add", "service-key", "--stdin=synthetic-private-diagnostic"}},
		{args: []string{"read", "../synthetic-private-diagnostic"}, out: sender},
		{args: []string{"read", "service-key", "--json"}, out: sender},
		{args: []string{"read", "--bundle", "service-key", "other", "--json"}, out: sender},
		{args: tooMany, out: sender},
		{args: []string{"read", "--bundle", "service-key", "service-key"}, out: sender},
		{args: []string{"read", "--bundle", "service-key", "../synthetic-private-diagnostic"}, out: sender},
		{args: []string{"read", "--bundle", "service-key", "other"}, out: regular},
		{args: []string{"read", "service-key", "other"}, out: sender},
		{args: []string{"read", "service-key", "--from-entity", "../synthetic-private-diagnostic"}, out: sender},
		{args: []string{"read", "service-key", "--from-entity="}, out: sender},
		{args: []string{"read", "service-key"}, out: regular},
		{args: []string{"read", "service-key"}},
	} {
		opts := &options{}
		var stderr bytes.Buffer
		root := secretsTestRoot(t, opts, client)
		root.SetIn(tc.in)
		err := executeCLIEntry(root, opts, append([]string{"secrets"}, tc.args...), tc.out, &stderr)
		if err == nil || strings.Contains(err.Error()+stderr.String(), "synthetic-private-diagnostic") {
			t.Fatal("unsafe input was accepted or included in diagnostics")
		}
	}
	if requests.Load() != 0 {
		t.Fatal("unsafe command made an OpenBao request")
	}
}

func TestSecretsUncertainCreationIsNotReplayed(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusTemporaryRedirect, http.StatusOK} {
		var calls atomic.Int32
		client := secretsTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.Header().Set("Location", "http://other-host/redirected")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"errors":["synthetic-private-diagnostic"]}`)
		})
		session := secretsSession{client: client, entityID: secretsTestEntity, token: secretsTestToken}
		version, err := session.add(t.Context(), "example", []byte("synthetic-credential"))
		if version != 0 || err == nil || calls.Load() != 1 || strings.Contains(err.Error(), "synthetic-private-diagnostic") {
			t.Error("creation was reported, replayed or returned store diagnostics")
		}
	}
	client := secretsTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"errors":["no handler for route"]}`)
	})
	session := secretsSession{client: client, entityID: secretsTestEntity, token: secretsTestToken}
	if _, err := session.list(t.Context()); !errors.Is(err, errSecretsStore) {
		t.Error("missing mount looked like an empty namespace")
	}
}

func secretsTestPipe(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	receiver, sender, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = receiver.Close(); _ = sender.Close() })
	return receiver, sender
}

func runSecretsFixtureCLI(t *testing.T, client *http.Client, args []string, input []byte, pipeOutput bool) (string, string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	var out io.Writer = &stdout
	var receiver *os.File
	if pipeOutput {
		var sender *os.File
		receiver, sender = secretsTestPipe(t)
		out = sender
	}
	opts := &options{}
	root := secretsTestRoot(t, opts, client)
	if input != nil {
		reader, writer := secretsTestPipe(t)
		if _, err := writer.Write(input); err != nil {
			t.Fatal(err)
		}
		_ = writer.Close()
		root.SetIn(reader)
	}
	err := executeCLIEntry(root, opts, append([]string{"secrets"}, args...), out, &stderr)
	if pipeOutput {
		_ = out.(*os.File).Close()
		if _, readErr := stdout.ReadFrom(receiver); readErr != nil {
			t.Fatal(readErr)
		}
	}
	return stdout.String(), stderr.String(), err
}

func TestSecretsOutageLeavesOrdinaryFileReadsAvailable(t *testing.T) {
	t.Setenv("OPENCLAW_SHELL", "")
	secretsTestProfile(t, "worker-a", secretsTestEntity)
	client := secretsUnixClient(filepath.Join(t.TempDir(), "absent.sock"))
	if stdout, _, err := runSecretsFixtureCLI(t, client, []string{"status", "--json"}, nil, false); err == nil || stdout != "" {
		t.Fatal("an unavailable vault must not report profile readiness")
	}
	if stdout, _, err := runSecretsFixtureCLI(t, client, []string{"read", "sample"}, nil, true); err == nil || stdout != "" {
		t.Fatal("an unavailable vault must fail without delivering bytes")
	}
	original := filepath.Join(t.TempDir(), "sample")
	if err := os.WriteFile(original, []byte("ordinary file"), 0600); err != nil {
		t.Fatal(err)
	}
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/files/content" {
			t.Error("ordinary file read reached an unexpected route")
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, original)
	}))
	defer files.Close()
	fileClient, err := localclient.NewHTTP(files.URL)
	if err != nil {
		t.Fatal(err)
	}
	var content bytes.Buffer
	if err := fileClient.ReadFile(t.Context(), "", "box", "sample", 0, 0, &content); err != nil || content.String() != "ordinary file" {
		t.Fatal("ordinary file bytes were unavailable during the vault outage")
	}
}
