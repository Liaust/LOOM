package loomcli

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"loom.local/loom/internal/identity"
)

const (
	secretsTestEntity = "11111111-2222-4333-8444-555555555555"
	secretsTestOther  = "22222222-3333-4444-8555-666666666666"
	secretsTestToken  = "synthetic-session"
)

func secretsTestProfile(t *testing.T, name, entity string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HERMES_HOME", home)
	t.Setenv("LOOM_RUNTIME_PROFILE", name)
	settings := "profile_context:\n  environment:\n    LOOM_RUNTIME_PROFILE: " + name + "\n  loom:\n    permissions: {}\n"
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	binding, err := json.Marshal(secretsBinding{Profile: name, EntityID: entity,
		secretsAppRole: secretsAppRole{RoleID: name, SecretID: "synthetic-role-proof"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, secretsBindingFile), binding, 0600); err != nil {
		t.Fatal(err)
	}
	return home
}

func secretsTestClient(t *testing.T, handler http.HandlerFunc) *http.Client {
	t.Helper()
	// Use a short directory name to keep the Unix address within macOS limits.
	dir, err := os.MkdirTemp("", "loom-bao-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "bao.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: handler}}
	server.Start()
	t.Cleanup(server.Close)
	return secretsUnixClient(socket)
}

func secretsTestLogin(w http.ResponseWriter, entity, token string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"auth": map[string]any{
		"entity_id": entity, "client_token": token,
		"lease_duration": 600, "num_uses": 0, "policies": []string{"arbitrary-native-policy"},
	}})
}

func TestSecretsProfileBinding(t *testing.T) {
	for _, tc := range []struct {
		name   string
		alter  func(*testing.T, string)
		entity string
		token  string
		want   error
	}{
		{name: "normal multi-use token", entity: secretsTestEntity, token: secretsTestToken},
		{name: "wrong entity", entity: secretsTestOther, token: secretsTestToken, want: errSecretsLogin},
		{name: "missing entity", token: secretsTestToken, want: errSecretsLogin},
		{name: "missing token", entity: secretsTestEntity, want: errSecretsLogin},
		{name: "invalid token header", entity: secretsTestEntity, token: "unsafe\nheader", want: errSecretsLogin},
		{name: "missing registration", alter: func(t *testing.T, _ string) {
			t.Setenv("LOOM_RUNTIME_PROFILE", "unbound")
		}, want: errSecretsBinding},
		{name: "missing binding", alter: func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}, want: errSecretsBinding},
		{name: "open binding permissions", alter: func(t *testing.T, path string) {
			if err := os.Chmod(path, 0640); err != nil {
				t.Fatal(err)
			}
		}, want: errSecretsBinding},
		{name: "symlink binding", alter: func(t *testing.T, path string) {
			if err := os.Rename(path, path+".original"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(path+".original", path); err != nil {
				t.Fatal(err)
			}
		}, want: errSecretsBinding},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := secretsTestProfile(t, "worker-a", secretsTestEntity)
			if tc.alter != nil {
				tc.alter(t, filepath.Join(home, secretsBindingFile))
			}
			var calls atomic.Int32
			client := secretsTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var role secretsAppRole
				if r.Method != http.MethodPost || r.URL.Path != "/v1/auth/approle/login" || r.Header.Get("X-Vault-Token") != "" ||
					json.NewDecoder(r.Body).Decode(&role) != nil || role.RoleID != "worker-a" || role.SecretID != "synthetic-role-proof" {
					t.Error("unexpected AppRole request")
					http.Error(w, "denied", http.StatusForbidden)
					return
				}
				secretsTestLogin(w, tc.entity, tc.token)
			})
			binding, err := readSecretsBinding(identity.ResolveRuntimeProfile())
			var session secretsSession
			if err == nil {
				session, err = openSecretsSession(t.Context(), binding, client)
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("login error = %v, want %v", err, tc.want)
			}
			if tc.want == errSecretsBinding {
				if calls.Load() != 0 {
					t.Error("unbound profile reached OpenBao")
				}
			} else if calls.Load() != 1 {
				t.Error("expected one login attempt")
			}
			if tc.want == nil && (session.entityID != secretsTestEntity || session.token != secretsTestToken) {
				t.Error("verified session was not retained")
			}
			if tc.want != nil && session.token != "" {
				t.Error("failed verification retained a token")
			}
		})
	}
}
