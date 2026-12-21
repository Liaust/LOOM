package loomcli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func connectionTestProfile(t *testing.T, name string) (string, []byte) {
	t.Helper()
	t.Setenv("OPENCLAW_SHELL", "")
	home := t.TempDir()
	config := []byte(fmt.Sprintf(`profile_context:
  environment:
    LOOM_RUNTIME_PROFILE: %s
  loom:
    permissions: {}
auth:
  token: synthetic-do-not-display
`, name))
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), config, 0600); err != nil {
		t.Fatal(err)
	}
	return home, config
}

func executeConnections(args ...string) (string, error) {
	root := NewRootCommand()
	var output bytes.Buffer
	root.SetOut(&output)
	root.SetErr(&output)
	root.SetArgs(append([]string{"connections"}, args...))
	err := root.Execute()
	return output.String(), err
}

func TestConnectionsSeparateNativeProfiles(t *testing.T) {
	t.Chdir(t.TempDir())
	home, _ := connectionTestProfile(t, "second")
	other, _ := connectionTestProfile(t, "first")
	_, config := connectionTestProfile(t, "specialist")
	t.Setenv("HERMES_HOME", home)
	t.Setenv("LOOM_RUNTIME_PROFILE", "second")
	if _, err := executeConnections("add", "cli", "twenty", "--account", "business"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HERMES_HOME", other)
	t.Setenv("LOOM_RUNTIME_PROFILE", "first")
	if out, err := executeConnections("list"); err != nil || strings.Contains(out, "business") {
		t.Fatalf("wrong inventory %s: %v", out, err)
	}
	state := t.TempDir()
	dir := filepath.Join(state, "agents", "specialist", "agent", "loom")
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0700); err != nil {
		t.Fatal(err)
	}
	config = append(config, "mcp_servers:\n  mistaken-hermes-entry: {command: fixture}\n"...)
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), config, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HERMES_HOME", "")
	t.Setenv("LOOM_RUNTIME_PROFILE", "")
	t.Setenv("OPENCLAW_SHELL", "exec")
	t.Setenv("OPENCLAW_STATE_DIR", state)
	t.Setenv("PATH", filepath.Join(dir, "bin"))
	if _, err := executeConnections("add", "cli", "citations"); err != nil {
		t.Fatal(err)
	}
	if out, err := executeConnections("list"); err != nil || !strings.Contains(out, "citations") || strings.Contains(out, "business") || strings.Contains(out, "mistaken-hermes-entry") {
		t.Fatalf("wrong specialist inventory %s: %v", out, err)
	}
}

func TestConnectionsNativeClientsAreNotRun(t *testing.T) {
	home, _ := connectionTestProfile(t, "example")
	t.Setenv("HERMES_HOME", home)
	t.Setenv("LOOM_RUNTIME_PROFILE", "example")
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	t.Setenv("FIXTURE_EXECUTED", filepath.Join(t.TempDir(), "executed"))
	for _, name := range []string{"fixture-cli", "ssh"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n: > \"$FIXTURE_EXECUTED\"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"add", "cli", "fixture-cli", "--account", "example-work"},
		{"add", "cli", "missing-cli"},
		{"add", "ssh", "example-host"},
	} {
		if _, err := executeConnections(args...); err != nil {
			t.Fatal(err)
		}
	}
	out, err := executeConnections("list", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var report struct {
		Connections []struct {
			Name          string `json:"name"`
			ClientStatus  string `json:"client_status"`
			Availability  string `json:"availability"`
			AccountStatus string `json:"account_status"`
		} `json:"connections"`
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"fixture-cli": "installed", "missing-cli": "missing", "example-host": "installed"}
	if len(report.Connections) != len(want) {
		t.Fatalf("unexpected connections: %+v", report.Connections)
	}
	for _, row := range report.Connections {
		if row.ClientStatus != want[row.Name] || row.Availability != "unverified" || row.AccountStatus != "unverified" {
			t.Fatalf("unexpected client evidence: %+v", row)
		}
	}
	if _, err := os.Stat(os.Getenv("FIXTURE_EXECUTED")); !os.IsNotExist(err) || strings.Contains(out, bin) {
		t.Fatal("inventory ran a client or disclosed a client path")
	}
}

func TestConnectionCLIInputAndPaging(t *testing.T) {
	home, _ := connectionTestProfile(t, "example")
	t.Setenv("HERMES_HOME", home)
	t.Setenv("LOOM_RUNTIME_PROFILE", "example")
	run := func(input string, args ...string) (string, error) {
		t.Helper()
		opts := &options{}
		root := newRootCommand(opts)
		root.SetIn(strings.NewReader(input))
		var output bytes.Buffer
		err := executeCLIEntry(root, opts, append([]string{"connections", "--json"}, args...), &output, &output)
		return output.String(), err
	}
	for _, name := range []string{"a", "b", "c"} {
		body := fmt.Sprintf(`{"kind":"cli","name":%q,"purpose":"Fixture"}`, name)
		if out, err := run(body, "add", "--input", "-"); err != nil || !strings.Contains(out, `"ok":true`) {
			t.Fatalf("add with JSON input: %v %s", err, out)
		}
	}
	for _, input := range []string{`{"kind":"cli","name":"wrong","extra":true}`, `{"kind":"cli","name":"wrong"} {}`} {
		if out, err := run(input, "add", "--input", "-"); ExitCode(err) != 2 || strings.Contains(out, "wrong") {
			t.Fatalf("bad input was applied or echoed: %v %s", err, out)
		}
	}
	if _, err := run(`{"kind":"cli","name":"wrong"}`, "add", "--input", "-", "--account", "other"); ExitCode(err) != 2 {
		t.Fatalf("accepted conflicting arguments: %v", err)
	}

	out, err := run("", "list", "--limit", "2", "--fields", "purpose")
	var page struct {
		OK   bool                `json:"ok"`
		Data []map[string]string `json:"data"`
		Meta cliPageMeta         `json:"meta"`
	}
	if err != nil || json.Unmarshal([]byte(out), &page) != nil || !page.OK || page.Meta.NextCursor == nil || len(page.Data) != 2 {
		t.Fatalf("bad first page: %v %s", err, out)
	}
	for i, id := range []string{"cli:a", "cli:b"} {
		row := page.Data[i]
		if row["id"] != id || row["purpose"] != "Fixture" || len(row) != 4 {
			t.Fatalf("bad field projection: %v", row)
		}
	}
	cursor := *page.Meta.NextCursor
	out, err = run("", "list", "--limit", "2", "--fields", "purpose", "--cursor", cursor)
	if err != nil || !strings.Contains(out, `"id":"cli:c"`) || !strings.Contains(out, `"next_cursor":null`) || strings.Contains(out, "cli:b") {
		t.Fatalf("bad continuation: %v %s", err, out)
	}
	other, _ := connectionTestProfile(t, "second")
	t.Setenv("HERMES_HOME", other)
	t.Setenv("LOOM_RUNTIME_PROFILE", "second")
	if out, err := run("", "list", "--cursor", cursor); ExitCode(err) != 2 || strings.Contains(out, cursor) {
		t.Fatalf("cross-profile cursor accepted or disclosed: %v %s", err, out)
	}
}

func TestConnectionsOwnMetadata(t *testing.T) {
	home, config := connectionTestProfile(t, "example")
	other, _ := connectionTestProfile(t, "second")
	t.Setenv("HERMES_HOME", home)
	t.Setenv("LOOM_RUNTIME_PROFILE", "example")

	run := func(args ...string) string {
		t.Helper()
		out, err := executeConnections(args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := run("list"); !strings.Contains(out, "No connections listed") {
		t.Fatal(out)
	}
	if _, err := os.Stat(filepath.Join(home, connectionInventoryLock)); !os.IsNotExist(err) {
		t.Fatalf("list created a lock or failed to inspect it: %v", err)
	}
	run("add", "cli", "twenty", "--account", "example-work", "--purpose", "Customer records")
	run("add", "ssh", "fixture-host", "--account", "reader")
	run("correct", "cli", "twenty", "--account", "example-new")
	for _, args := range [][]string{
		{"add", "cli", "twenty"},
		{"add", "ssh", "user@server"},
		{"add", "mcp", "server", "--account", "https://example.test/"},
		{"add", "cli", "sample", "--purpose", "token=synthetic-secret"},
		{"correct", "cli", "twenty"},
		{"list", "--identity", "second"},
	} {
		if _, err := executeConnections(args...); err == nil {
			t.Fatalf("unexpected success: %v", args)
		}
	}

	t.Chdir(t.TempDir())
	out := run("list", "--json", "--config", "unrelated.yaml", "--box", "other")
	for _, want := range []string{`"profile":"example"`, `"name":"twenty"`, `"name":"fixture-host"`, `"account":"example-new"`, `"purpose":"Customer records"`, `"availability":"unverified"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %s in %s", want, out)
		}
	}
	if strings.Contains(out, "example-work") || strings.Contains(out, "synthetic-do-not-display") {
		t.Fatal(out)
	}
	t.Setenv("LOOM_RUNTIME_PROFILE", "second")
	if _, err := executeConnections("list"); err == nil {
		t.Fatal("mismatched selector read another profile")
	}
	t.Setenv("HERMES_HOME", other)
	if out := run("list", "--json"); !strings.Contains(out, `"connections":[]`) {
		t.Fatal(out)
	}
	t.Setenv("HERMES_HOME", home)
	t.Setenv("LOOM_RUNTIME_PROFILE", "example")
	run("forget", "cli", "twenty")
	if out := run("list"); strings.Contains(out, "twenty") || !strings.Contains(out, "fixture-host") {
		t.Fatal(out)
	}
	if saved, err := os.ReadFile(filepath.Join(home, "config.yaml")); err != nil || !bytes.Equal(saved, config) {
		t.Fatalf("native profile config changed: %v", err)
	}
	for _, name := range []string{connectionInventoryFile, connectionInventoryLock} {
		info, err := os.Stat(filepath.Join(home, name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Fatalf("%s has permissions %s", name, info.Mode().Perm())
		}
	}
}

func TestConnectionsConcurrentDeclarations(t *testing.T) {
	home, _ := connectionTestProfile(t, "example")
	t.Setenv("HERMES_HOME", home)
	t.Setenv("LOOM_RUNTIME_PROFILE", "example")

	const writers = 8
	errs := make(chan error, writers)
	for n := range writers {
		go func() {
			_, err := executeConnections("add", "cli", fmt.Sprintf("example-%d", n))
			errs <- err
		}()
	}
	for range writers {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	out, err := executeConnections("list")
	if err != nil || strings.Count(out, "cli example-") != writers {
		t.Fatalf("lost declarations: %v\n%s", err, out)
	}
}

func TestConnectionsPreservesAmbiguousState(t *testing.T) {
	home, _ := connectionTestProfile(t, "example")
	t.Setenv("HERMES_HOME", home)
	t.Setenv("LOOM_RUNTIME_PROFILE", "example")
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, connectionInventoryFile)
	for _, original := range []string{
		"broken: [",
		fmt.Sprintf("version: 1\nprofile: second\nhost: %q\nconnections: []\n", host),
		fmt.Sprintf("version: 1\nprofile: example\nhost: %q\nconnections: []\n", host+"-other"),
		fmt.Sprintf("version: 1\nprofile: example\nhost: %q\nconnections:\n  - {kind: cli, name: example}\n  - {kind: cli, name: example}\n", host),
	} {
		if err := os.WriteFile(path, []byte(original), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := executeConnections("add", "cli", "safe"); err == nil {
			t.Fatal("ambiguous state was accepted")
		}
		if saved, err := os.ReadFile(path); err != nil || string(saved) != original {
			t.Fatalf("metadata was replaced: %v", err)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	other, _ := connectionTestProfile(t, "second")
	if err := os.Symlink(filepath.Join(other, "config.yaml"), path); err != nil {
		t.Fatal(err)
	}
	if _, err := executeConnections("list"); err == nil {
		t.Fatal("list accepted a symlinked inventory")
	}
}

func TestConnectionsNativeMCPNames(t *testing.T) {
	home, config := connectionTestProfile(t, "example")
	t.Setenv("HERMES_HOME", home)
	t.Setenv("LOOM_RUNTIME_PROFILE", "example")
	t.Setenv("PATH", t.TempDir())
	writeConfig := func(mcp string) {
		t.Helper()
		contents := append(bytes.Clone(config), mcp...)
		if err := os.WriteFile(filepath.Join(home, "config.yaml"), contents, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig(`mcp_servers:
  example-crm:
    url: https://example.test/never-contact
    headers: {Authorization: synthetic-private-option}
  disabled-fixture:
    command: never-run-me
    enabled: false
  stale-fixture: {command: also-never-run}
  "bad@name": {command: never-run-invalid}
`)
	if _, err := executeConnections("add", "mcp", "example-crm", "--account", "example-account"); err != nil {
		t.Fatal(err)
	}

	type result struct {
		Name          string `json:"name"`
		Declared      bool   `json:"declared"`
		Account       string `json:"account"`
		NativeConfig  string `json:"native_config"`
		Availability  string `json:"availability"`
		AccountStatus string `json:"account_status"`
	}
	list := func() []result {
		t.Helper()
		out, err := executeConnections("list", "--json")
		if err != nil {
			t.Fatal(err)
		}
		for _, forbidden := range []string{"example.test", "private-option", "never-run", "bad@name", "synthetic-do-not-display"} {
			if strings.Contains(out, forbidden) {
				t.Fatal("output included private options or an invalid name")
			}
		}
		var report struct {
			Connections []result `json:"connections"`
		}
		if err := json.Unmarshal([]byte(out), &report); err != nil {
			t.Fatal(err)
		}
		return report.Connections
	}
	rows := list()
	if len(rows) != 3 || rows[0] != (result{
		Name: "disabled-fixture", NativeConfig: "disabled", Availability: "unverified", AccountStatus: "unverified",
	}) || rows[1] != (result{
		Name: "example-crm", Declared: true, Account: "example-account", NativeConfig: "configured", Availability: "unverified", AccountStatus: "unverified",
	}) || rows[2].Name != "stale-fixture" {
		t.Fatalf("unexpected inventory: %+v", rows)
	}
	if _, err := executeConnections("forget", "mcp", "example-crm"); err != nil {
		t.Fatal(err)
	}
	rows = list()
	if len(rows) != 3 || rows[1].Name != "example-crm" || rows[1].Declared || rows[1].Account != "" {
		t.Fatalf("forget changed native configuration or retained declared metadata: %+v", rows)
	}
	writeConfig("mcp_servers:\n  example-crm: {url: https://example.test/never-contact}\n")
	rows = list()
	if len(rows) != 1 || rows[0] != (result{
		Name: "example-crm", NativeConfig: "configured", Availability: "unverified", AccountStatus: "unverified",
	}) {
		t.Fatalf("forgotten metadata or removed native names persisted: %+v", rows)
	}
}
