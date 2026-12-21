package loomcli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestAuthWhoami(t *testing.T) {
	t.Setenv("OPENCLAW_SHELL", "")
	home := t.TempDir()
	config := `auth:
  token: synthetic-do-not-display
profile_context:
  environment:
    LOOM_RUNTIME_PROFILE: example
    LOOM_BOX_KEY: sandbox
  loom:
    permissions:
      reference: [search, read]
      crm: [read]
`
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HERMES_HOME", home)
	t.Chdir(t.TempDir())

	for _, tt := range []struct {
		name, profile string
		args          []string
		want          string
		wantError     bool
	}{
		{
			name: "text", profile: "example",
			want: "Profile: example\nBox: sandbox\nPermissions:\n  crm: read\n  reference: read, search\n",
		},
		{
			name: "JSON and unrelated root flags", profile: "example",
			args: []string{"--json", "--box", "other", "--config", "other.yaml"},
			want: "{\"profile\":\"example\",\"box\":\"sandbox\",\"permissions\":{\"crm\":[\"read\"],\"reference\":[\"read\",\"search\"]}}\n",
		},
		{
			name: "unbound text",
			want: "Profile: unbound\nPermissions: none\n",
		},
		{
			name: "unbound JSON for mismatched selector", profile: "other",
			args: []string{"--json"},
			want: "{\"profile\":\"unbound\",\"permissions\":{}}\n",
		},
		{name: "profile flag rejected", profile: "example", args: []string{"--profile", "other"}, wantError: true},
		{name: "profile argument rejected", profile: "example", args: []string{"other"}, wantError: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("LOOM_RUNTIME_PROFILE", tt.profile)
			root := NewRootCommand()
			var out bytes.Buffer
			root.SetOut(&out)
			root.SetArgs(append([]string{"auth", "whoami"}, tt.args...))
			if err := root.Execute(); (err != nil) != tt.wantError {
				t.Fatalf("execute error = %v, want error %v", err, tt.wantError)
			}
			if len(tt.args) > 0 && tt.args[0] == "--json" && !tt.wantError {
				var reply struct {
					OK          bool                `json:"ok"`
					Data        json.RawMessage     `json:"data"`
					Profile     string              `json:"profile"`
					Box         string              `json:"box,omitempty"`
					Permissions map[string][]string `json:"permissions"`
				}
				if err := json.Unmarshal(out.Bytes(), &reply); err != nil || !reply.OK || string(reply.Data)+"\n" != tt.want {
					t.Fatalf("bad identity envelope: %v %s", err, out.String())
				}
				legacy, err := json.Marshal(struct {
					Profile     string              `json:"profile"`
					Box         string              `json:"box,omitempty"`
					Permissions map[string][]string `json:"permissions"`
				}{reply.Profile, reply.Box, reply.Permissions})
				if err != nil || string(legacy)+"\n" != tt.want {
					t.Fatalf("legacy reader sees a different identity: %v %s", err, legacy)
				}
				return
			}
			if got := out.String(); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}
