package identity

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestRuntimeProfileIdentity(t *testing.T) {
	t.Setenv("OPENCLAW_SHELL", "")
	const profileConfig = `profile_context:
  environment:
    LOOM_RUNTIME_PROFILE: NAME
    LOOM_BOX_KEY: sandbox
  loom:
    permissions: PERMISSIONS
`
	root := t.TempDir()
	writeProfile := func(t *testing.T, dir, config string) string {
		t.Helper()
		home := filepath.Join(root, dir)
		if err := os.MkdirAll(home, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(config), 0600); err != nil {
			t.Fatal(err)
		}
		return home
	}
	config := func(name, permissions string) string {
		return strings.NewReplacer("NAME", name, "PERMISSIONS", permissions).Replace(profileConfig)
	}
	alpha := writeProfile(t, "alpha", config("alpha", "{crm: [read]}"))
	beta := writeProfile(t, "beta", config("beta", "{reference: [search, read, read]}"))
	researcher := writeProfile(t, "researcher", config("researcher", "{}"))
	duplicate := writeProfile(t, "duplicated", config("duplicate", "{crm: [read], crm: [change]}"))
	wildcard := writeProfile(t, "wildcard", config("wildcard", "{crm: ['*']}"))
	owner := writeProfile(t, "owner", config("owner", "{crm: [read]}"))
	unregistered := writeProfile(t, "unregistered", "profile_context: {}")
	symlinked := filepath.Join(root, "symlinked")
	if err := os.Mkdir(symlinked, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(alpha, "config.yaml"), filepath.Join(symlinked, "config.yaml")); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		label, selector, dir string
		want                 RuntimeProfile
	}{
		{"assistant with CRM", "alpha", alpha, RuntimeProfile{"alpha", "sandbox", map[string][]string{"crm": {"read"}}, alpha}},
		{"assistant with reference", "beta", beta, RuntimeProfile{"beta", "sandbox", map[string][]string{"reference": {"read", "search"}}, beta}},
		{"researcher with zero permissions", "researcher", researcher, RuntimeProfile{"researcher", "sandbox", map[string][]string{}, researcher}},
		{"ordinary shell with ambient Hermes home", "", alpha, RuntimeProfile{}},
		{"inherited parent selector", "alpha", beta, RuntimeProfile{}},
		{"unknown profile", "unknown", unregistered, RuntimeProfile{}},
		{"relative configuration", "alpha", "alpha", RuntimeProfile{}},
		{"missing configuration", "alpha", filepath.Join(root, "missing"), RuntimeProfile{}},
		{"conflicting permissions", "duplicate", duplicate, RuntimeProfile{}},
		{"wildcard permission", "wildcard", wildcard, RuntimeProfile{}},
		{"owner is reserved", "owner", owner, RuntimeProfile{}},
		{"config pointing to another profile", "alpha", symlinked, RuntimeProfile{}},
	} {
		t.Run(tt.label, func(t *testing.T) {
			t.Setenv("LOOM_RUNTIME_PROFILE", tt.selector)
			t.Setenv("HERMES_HOME", tt.dir)
			t.Setenv("LOOM_BOX_KEY", "wrong")
			if got := ResolveRuntimeProfile(); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %#v, want %#v", got, tt.want)
			}
		})
	}
	t.Run("reads current permissions", func(t *testing.T) {
		t.Setenv("LOOM_RUNTIME_PROFILE", "alpha")
		t.Setenv("HERMES_HOME", alpha)
		if got := ResolveRuntimeProfile(); len(got.Permissions["crm"]) != 1 {
			t.Fatalf("expected the initial CRM permission, got %#v", got)
		}
		writeProfile(t, "alpha", config("alpha", "{}"))
		if got := ResolveRuntimeProfile(); got.Name != "alpha" || len(got.Permissions) != 0 {
			t.Fatalf("expected permission removal on the next read, got %#v", got)
		}
	})
}

func TestRuntimeProfileIdentitySpecialist(t *testing.T) {
	state := t.TempDir()
	profile := filepath.Join(state, "agents", "researcher", "agent", "loom")
	bin := filepath.Join(profile, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	registration := "profile_context:\n  environment: {LOOM_RUNTIME_PROFILE: researcher}\n  loom: {permissions: {catalog: [read]}}\n"
	if err := os.WriteFile(filepath.Join(profile, "config.yaml"), []byte(registration), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENCLAW_STATE_DIR", state)
	t.Setenv("OPENCLAW_SHELL", "exec")
	t.Setenv("LOOM_RUNTIME_PROFILE", "")
	t.Setenv("HERMES_HOME", "")
	t.Setenv("PATH", "/usr/bin:"+bin)
	t.Chdir(t.TempDir())
	got := ResolveRuntimeProfile()
	if got.Name != "researcher" || got.Home != profile || !reflect.DeepEqual(got.Permissions["catalog"], []string{"read"}) {
		t.Fatalf("wrong registered specialist: %#v", got)
	}
	t.Chdir(profile)
	for _, tt := range []struct{ key, value string }{
		{"PATH", "/usr/bin:./bin"},
		{"PATH", bin + ":" + filepath.Join(state, "agents", "second", "agent", "loom", "bin")},
		{"HERMES_HOME", profile},
		{"LOOM_RUNTIME_PROFILE", "different"},
		{"OPENCLAW_SHELL", "tui-local"},
		{"OPENCLAW_SHELL", ""},
		{"OPENCLAW_STATE_DIR", ""},
		{"OPENCLAW_STATE_DIR", "//"},
	} {
		t.Run(tt.key, func(t *testing.T) {
			t.Setenv(tt.key, tt.value)
			if got := ResolveRuntimeProfile(); !reflect.DeepEqual(got, RuntimeProfile{}) {
				t.Fatalf("expected unbound, got %#v", got)
			}
		})
	}
}
