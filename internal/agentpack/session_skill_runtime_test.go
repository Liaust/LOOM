package agentpack

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	nativeSkillDocs      = "search-loom-docs"
	nativeSkillKnowledge = "search-loom-knowledge"
	privateDescription   = "An edited private skill in a disposable profile."
)

func TestNativeSkillSelection(t *testing.T) {
	for _, runtime := range []struct {
		name, binaryVariable string
		check                func(*testing.T, string)
	}{
		{"Hermes", "LOOM_TEST_HERMES", checkHermesSkillSelection},
		{"OpenClaw", "LOOM_TEST_OPENCLAW", checkOpenClawSkillSelection},
	} {
		t.Run(runtime.name, func(t *testing.T) {
			binary := os.Getenv(runtime.binaryVariable)
			if binary == "" {
				t.Skipf("set %s to the native runtime executable", runtime.binaryVariable)
			}
			if !filepath.IsAbs(binary) {
				t.Fatal("runtime executable must be an absolute path")
			}
			runtime.check(t, binary)
		})
	}
}

func checkHermesSkillSelection(t *testing.T, binary string) {
	for _, profile := range []struct {
		name, selected string
		private        bool
	}{
		{"docs", nativeSkillDocs, false},
		{"knowledge", nativeSkillKnowledge, false},
		{"empty", "", false},
		{"private", nativeSkillDocs, true},
	} {
		t.Run(profile.name, func(t *testing.T) {
			home := t.TempDir()
			hermes := filepath.Join(home, "hermes")
			dirs := []string{}
			if profile.selected != "" {
				shared := filepath.Join(home, "shared")
				stageNativeSkill(t, shared, profile.selected)
				dirs = append(dirs, shared)
			}
			if profile.private {
				checkPrivateSkillUnchanged(t, filepath.Join(hermes, "skills"))
			}
			writeNativeSkillConfig(t, filepath.Join(hermes, "config.yaml"), map[string]any{
				"skills": map[string]any{"external_dirs": dirs},
			})
			out := runNativeSkillCLI(t, binary, home, []string{"HERMES_HOME=" + hermes}, "skills", "list", "--enabled")
			for _, name := range []string{nativeSkillDocs, nativeSkillKnowledge} {
				found := false
				for _, line := range strings.Split(string(out), "\n") {
					if !strings.Contains(line, name) {
						continue
					}
					external := strings.Contains(line, "external")
					if found || (profile.private && (external || !strings.Contains(line, "local"))) || (!profile.private && !external) {
						t.Fatalf("unexpected native source for %s", name)
					}
					found = true
				}
				if found != (profile.selected == name) {
					t.Fatalf("unexpected visibility for %s", name)
				}
			}
		})
	}
}

func checkOpenClawSkillSelection(t *testing.T, binary string) {
	home := t.TempDir()
	state := filepath.Join(home, "state")
	shared := filepath.Join(home, "shared")
	stageNativeSkill(t, shared, nativeSkillDocs)
	stageNativeSkill(t, shared, nativeSkillKnowledge)
	// Give CLI discovery its own local gateway address. No gateway is needed
	// for the native local skill inventory when this address is offline.
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	selections := map[string][]string{
		"docs": {nativeSkillDocs}, "knowledge": {nativeSkillKnowledge}, "empty": {}, "private": {nativeSkillDocs},
	}
	entries := make(map[string]any, len(selections))
	for profile, skills := range selections {
		workspace := filepath.Join(home, profile)
		if err := os.MkdirAll(workspace, 0700); err != nil {
			t.Fatal(err)
		}
		entries[profile] = map[string]any{"workspace": workspace, "skills": skills}
	}
	checkPrivateSkillUnchanged(t, filepath.Join(home, "private", "skills"))
	config := filepath.Join(state, "openclaw.json")
	writeNativeSkillConfig(t, config, map[string]any{
		"gateway": map[string]any{"mode": "local", "bind": "loopback", "port": port},
		"agents": map[string]any{
			"ownership": "explicit", "entries": entries,
			"defaults": map[string]any{"skills": []string{}, "systemAgent": map[string]string{"agentId": "docs"}},
		},
		"skills":  map[string]any{"load": map[string]any{"extraDirs": []string{shared}}},
		"plugins": map[string]any{"enabled": false},
	})
	env := []string{"OPENCLAW_STATE_DIR=" + state, "OPENCLAW_CONFIG_PATH=" + config}
	for profile, want := range selections {
		t.Run(profile, func(t *testing.T) {
			out := runNativeSkillCLI(t, binary, home, env, "skills", "list", "--agent", profile, "--json")
			var report struct {
				Skills []struct {
					Name         string `json:"name"`
					Description  string `json:"description"`
					ModelVisible bool   `json:"modelVisible"`
				} `json:"skills"`
			}
			if err := json.Unmarshal(out, &report); err != nil || report.Skills == nil {
				t.Fatal("native skill inventory did not return valid JSON")
			}
			var visible []string
			for _, skill := range report.Skills {
				if skill.ModelVisible {
					visible = append(visible, skill.Name)
					if gotPrivate := skill.Description == privateDescription; gotPrivate != (profile == "private") {
						t.Fatal("native visibility selected the wrong same-name copy")
					}
				}
			}
			if !slices.Equal(visible, want) {
				t.Fatalf("unexpected model-visible selection: %v", visible)
			}
		})
	}
}

func stageNativeSkill(t *testing.T, root, name string) {
	t.Helper()
	source := filepath.Join("..", "..", "ai-loom-pack", "skills", name)
	if err := os.CopyFS(filepath.Join(root, name), os.DirFS(source)); err != nil {
		t.Fatal(err)
	}
}

func checkPrivateSkillUnchanged(t *testing.T, root string) {
	t.Helper()
	file := filepath.Join(root, nativeSkillDocs, "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	contents := []byte("---\nname: " + nativeSkillDocs + "\ndescription: " + privateDescription + "\n---\n\nPrivate edits.\n")
	if err := os.WriteFile(file, contents, 0600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		got, err := os.ReadFile(file)
		if err != nil || !bytes.Equal(got, contents) {
			t.Fatal("native loader changed a private skill")
		}
	})
}

func writeNativeSkillConfig(t *testing.T, path string, config map[string]any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	contents, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, contents, 0600); err != nil {
		t.Fatal(err)
	}
}

func runNativeSkillCLI(t *testing.T, binary, home string, env []string, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = home
	cmd.Env = append([]string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "TERM=dumb", "COLUMNS=120", "NO_COLOR=1"}, env...)
	out, err := cmd.Output()
	if err != nil {
		if failure, ok := err.(*exec.ExitError); ok {
			t.Fatalf("native skill CLI: %v\n%s", err, failure.Stderr)
		}
		t.Fatal(err)
	}
	return out
}
