package loomcli

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestSecretsOpenBaoRestart(t *testing.T) {
	vault, policy := newTestOpenBao(t)
	store := filepath.Join(vault.dir, "store")
	client := vault.client
	stop := vault.start(t, store, "")

	var bootstrap struct {
		Keys []string `json:"keys_base64"`
		Root string   `json:"root_token"`
	}
	secretsOpenBaoAPI(t, client, "", http.MethodPost, "sys/init", map[string]int{"secret_shares": 1, "secret_threshold": 1}, &bootstrap, 200)
	if len(bootstrap.Keys) != 1 || bootstrap.Keys[0] == "" || bootstrap.Root == "" {
		t.Fatal("disposable initialization omitted its recovery material")
	}
	unseal := func() {
		t.Helper()
		var state struct {
			Initialized bool `json:"initialized"`
			Sealed      bool `json:"sealed"`
		}
		secretsOpenBaoAPI(t, client, "", http.MethodGet, "sys/seal-status", nil, &state, 200)
		if !state.Initialized || !state.Sealed {
			t.Fatal("expected initialized cold storage to start sealed")
		}
		secretsOpenBaoAPI(t, client, "", http.MethodPost, "sys/unseal", map[string]string{"key": bootstrap.Keys[0]}, &state, 200)
		if state.Sealed {
			t.Fatal("held share did not unseal the disposable store")
		}
	}
	unseal()
	admin := func(method, path string, input, result any, status int) {
		t.Helper()
		secretsOpenBaoAPI(t, client, bootstrap.Root, method, path, input, result, status)
	}
	post := func(path string, input any) { admin(http.MethodPost, path, input, nil, http.StatusNoContent) }
	provision := secretsOpenBaoProvisioner(t, client, bootstrap.Root, policy)
	ownerHome, owner := provision("fixture-owner")
	recipientHome, recipient := provision("fixture-recipient")
	selectProfile := func(home, name string) {
		t.Setenv("HERMES_HOME", home)
		t.Setenv("LOOM_RUNTIME_PROFILE", name)
	}
	cli := func(input string, pipe, success bool, args ...string) string {
		t.Helper()
		var value []byte
		if input != "" {
			value = []byte(input)
		}
		out, stderr, err := runSecretsFixtureCLI(t, client, args, value, pipe)
		if success && (err != nil || stderr != "") || !success && (err == nil || out != "") {
			t.Fatalf("unexpected result for %s", args[0])
		}
		return out
	}
	selectProfile(ownerHome, owner.Profile)
	const canary = "disposable binary\x00value\n"
	if cli(canary, false, true, "add", "canary", "--stdin") != "canary 1\n" {
		t.Fatal("owner did not receive a creation receipt")
	}
	var login struct {
		Auth struct {
			EntityID string `json:"entity_id"`
			Token    string `json:"client_token"`
			TTL      int    `json:"lease_duration"`
			Uses     int    `json:"num_uses"`
		} `json:"auth"`
	}
	secretsOpenBaoAPI(t, client, "", http.MethodPost, "auth/approle/login", owner.secretsAppRole, &login, http.StatusOK)
	if login.Auth.EntityID != owner.EntityID || login.Auth.Token == "" || login.Auth.TTL <= 60 || login.Auth.Uses != 0 {
		t.Fatal("fixture did not receive a normal multi-use OpenBao token")
	}
	ownerSession := secretsSession{client: client, entityID: owner.EntityID, token: login.Auth.Token}
	secretsOpenBaoAPI(t, client, ownerSession.token, http.MethodPost, "auth/token/revoke-self", nil, nil, http.StatusForbidden)
	for range 2 {
		value, err := ownerSession.read(t.Context(), "", "canary")
		if err != nil || string(value) != canary {
			t.Fatal("the same native token could not read the canary repeatedly")
		}
	}
	cli("", false, true, "add", "generated", "--generate")
	if generated, err := base64.RawURLEncoding.DecodeString(cli("", true, true, "read", "generated")); err != nil || len(generated) != 32 {
		t.Fatal("generated credential did not round-trip")
	}
	cli("replacement", false, false, "add", "canary", "--stdin")
	if cli("", false, true, "list") != "canary\ngenerated\n" {
		t.Fatal("owner aliases were not listed")
	}
	tokenCount := func() int {
		t.Helper()
		var result struct {
			Data struct {
				Keys []string `json:"keys"`
			} `json:"data"`
		}
		admin("LIST", "auth/token/accessors", nil, &result, http.StatusOK)
		return len(result.Data.Keys)
	}
	bundleArgs := []string{"read", "--bundle"}
	for i := range 10 {
		alias := fmt.Sprintf("bundle-%02d", i)
		if _, err := ownerSession.add(t.Context(), alias, []byte(canary)); err != nil {
			t.Fatal("could not prepare a disposable bundle entry")
		}
		bundleArgs = append(bundleArgs, alias)
	}
	before := tokenCount()
	var bundle map[string][]byte
	if err := json.Unmarshal([]byte(cli("", true, true, bundleArgs...)), &bundle); err != nil || len(bundle) != 10 {
		t.Fatal("the native bundle did not deliver ten entries")
	}
	for _, alias := range bundleArgs[2:] {
		if string(bundle[alias]) != canary {
			t.Fatal("the native bundle did not preserve the requested bytes")
		}
	}
	if tokenCount() != before+1 {
		t.Fatal("ten native reads did not use exactly one new service token")
	}

	stop()
	stop = vault.start(t, store, "")
	cli("", true, false, "read", "canary")
	unseal()
	t.Chdir(t.TempDir())
	if cli("", true, true, "read", "canary") != canary {
		t.Fatal("canary did not survive restart and a fresh CLI invocation in a different folder")
	}

	selectProfile(recipientHome, recipient.Profile)
	if cli("", false, true, "list", "--json") != "[]\n" {
		t.Fatal("second profile could see owner aliases")
	}
	cli("", true, false, "read", "canary", "--from-entity", owner.EntityID)
	ownerData := "loom-profile-secrets/data/profiles/" + owner.EntityID + "/"
	ownerMeta := "loom-profile-secrets/metadata/profiles/" + owner.EntityID + "/"
	checkACL := func(method, path string, input any) {
		t.Helper()
		login, err := openSecretsSession(t.Context(), recipient, client)
		if err != nil {
			t.Fatal("could not obtain a disposable recipient token")
		}
		secretsOpenBaoAPI(t, client, login.token, method, path, input, nil, http.StatusForbidden)
	}
	checkACL(http.MethodGet, ownerData+"canary", nil)
	checkACL("LIST", ownerMeta, nil)
	write := map[string]any{"options": map[string]int{"cas": 0}, "data": map[string]string{"value_b64": "Zml4dHVyZQ=="}}
	checkACL(http.MethodPost, ownerData+"canary", write)
	checkACL(http.MethodPost, ownerData+"other", write)
	cli("second value", false, true, "add", "canary", "--stdin")
	if cli("", true, true, "read", "canary") != "second value" {
		t.Fatal("same alias in a second profile did not resolve independently")
	}

	setRecipientPolicies := func(policies []string) {
		t.Helper()
		path := "identity/entity/id/" + recipient.EntityID
		post(path, map[string][]string{"policies": policies})
		var entity struct {
			Data struct {
				ID       string   `json:"id"`
				Policies []string `json:"policies"`
			} `json:"data"`
		}
		admin(http.MethodGet, path, nil, &entity, http.StatusOK)
		if entity.Data.ID != recipient.EntityID || !slices.Equal(entity.Data.Policies, policies) {
			t.Fatal("recipient entity did not retain the expected policies")
		}
	}
	const policyName = "fixture-exact-entry"
	post("sys/policies/acl/"+policyName, map[string]string{"policy": fmt.Sprintf("path %q { capabilities = [\"read\"] }", ownerData+"canary")})
	setRecipientPolicies([]string{policyName})
	if cli("", true, true, "read", "canary", "--from-entity", owner.EntityID) != canary {
		t.Fatal("operator grant did not deliver the original entry")
	}
	sharedSession, err := openSecretsSession(t.Context(), recipient, client)
	if err != nil {
		t.Fatal("could not obtain a disposable recipient token")
	}
	if value, err := sharedSession.read(t.Context(), owner.EntityID, "canary"); err != nil || string(value) != canary {
		t.Fatal("recipient token could not read the granted entry")
	}
	checkACL(http.MethodGet, ownerData+"generated", nil)
	checkACL("LIST", ownerMeta, nil)
	checkACL(http.MethodPost, ownerData+"canary", write)
	setRecipientPolicies([]string{})
	if value, err := sharedSession.read(t.Context(), owner.EntityID, "canary"); !errors.Is(err, errSecretsRead) || value != nil {
		t.Fatal("withdrawing the grant did not deny the already-issued recipient token")
	}
	cli("", true, false, "read", "canary", "--from-entity", owner.EntityID)
	checkACL(http.MethodGet, ownerData+"canary", nil)
	wrong := recipient
	wrong.EntityID = owner.EntityID
	writeSecretsFixtureBinding(t, recipientHome, wrong)
	cli("", true, false, "read", "canary")
	post("auth/token/revoke-self", nil)
	bootstrap.Root = ""

	stop()
	restore := filepath.Join(vault.dir, "restore")
	if err := os.CopyFS(restore, os.DirFS(store)); err != nil {
		t.Fatal("could not copy the stopped disposable store")
	}
	vault.start(t, restore, "")
	unseal()
	selectProfile(ownerHome, owner.Profile)
	if cli("", true, true, "read", "canary") != canary {
		t.Fatal("cold recovery could not read the canary from the separate backup copy")
	}
}

func TestSecretsOpenBaoStaticRestart(t *testing.T) {
	vault, policy := newTestOpenBao(t)
	store := filepath.Join(vault.dir, "store")
	var sealKey [32]byte
	rand.Read(sealKey[:])
	defer clear(sealKey[:])
	writeSealFile := func(name string, key []byte) string {
		t.Helper()
		path := filepath.Join(vault.dir, name)
		if err := os.WriteFile(path, key, 0400); err != nil {
			t.Fatal("could not write a disposable seal file")
		}
		return path
	}
	sealFile := writeSealFile("original-seal", sealKey[:])
	stop := vault.start(t, store, sealFile)
	var bootstrap struct {
		Root     string   `json:"root_token"`
		Recovery []string `json:"recovery_keys_base64"`
	}
	secretsOpenBaoAPI(t, vault.client, "", http.MethodPost, "sys/init",
		map[string]int{"recovery_shares": 1, "recovery_threshold": 1}, &bootstrap, http.StatusOK)
	if bootstrap.Root == "" || len(bootstrap.Recovery) != 1 || bootstrap.Recovery[0] == "" {
		t.Fatal("static initialization did not produce the expected disposable recovery material")
	}
	// All starts must unseal with the file. Hold the share only for the cold clone.
	recoveryShare := bootstrap.Recovery[0]
	clear(bootstrap.Recovery)
	vault.waitForAutoUnseal(t)
	provision := secretsOpenBaoProvisioner(t, vault.client, bootstrap.Root, policy)
	_, owner := provision("fixture-static-owner")
	secretsOpenBaoAPI(t, vault.client, bootstrap.Root, http.MethodPost, "auth/token/revoke-self", nil, nil, http.StatusNoContent)
	bootstrap.Root = ""

	const canary = "disposable static vault canary\x00\n"
	out, stderr, err := runSecretsFixtureCLI(t, vault.client, []string{"add", "canary", "--stdin"}, []byte(canary), false)
	if err != nil || stderr != "" || out != "canary 1\n" {
		t.Fatal("could not create the disposable canary")
	}
	readCanary := func(wantReadable bool) {
		t.Helper()
		out, stderr, err := runSecretsFixtureCLI(t, vault.client, []string{"read", "canary"}, nil, true)
		if wantReadable {
			if err != nil || stderr != "" || out != canary {
				t.Fatal("static vault did not deliver the original canary")
			}
		} else if err == nil || out != "" || stderr != errSecretsLogin.Error()+"\n" {
			t.Fatal("static vault did not refuse delivery without the original seal")
		}
	}
	readCanary(true)
	stop()
	stop = vault.start(t, store, sealFile)
	vault.waitForAutoUnseal(t)
	t.Chdir(t.TempDir())
	readCanary(true)
	stop()

	restore := filepath.Join(vault.dir, "restore")
	if err := os.CopyFS(restore, os.DirFS(store)); err != nil {
		t.Fatal("could not copy the stopped static store")
	}
	if err := os.Remove(sealFile); err != nil {
		t.Fatal("could not remove the original disposable seal file")
	}
	missing := vault.launch(t, restore, sealFile, nil)
	select {
	case <-missing.stopped:
		if missing.process.ProcessState.Success() {
			t.Fatal("OpenBao accepted the missing static seal file")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("OpenBao did not reject the missing static seal file")
	}
	readCanary(false)

	wrongKey := sealKey
	wrongKey[0] ^= 1
	wrongSealFile := writeSealFile("wrong-seal", wrongKey[:])
	clear(wrongKey[:])
	unsealFailure := make(testOpenBaoUnsealFailure, 1)
	wrong := vault.launch(t, restore, wrongSealFile, unsealFailure)
	select {
	case <-unsealFailure:
		state := vault.sealStatus(t)
		if !state.Initialized || !state.Sealed {
			t.Fatal("wrong key did not leave the initialized store sealed")
		}
	case <-wrong.stopped:
		if wrong.process.ProcessState.Success() {
			t.Fatal("OpenBao exited successfully with the wrong seal key")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not observe OpenBao reject the wrong seal key")
	}
	readCanary(false)
	wrong.stop()

	// Restore using only the captured state and independent recovery inputs.
	recoverySealFile := writeSealFile("recovery-seal", sealKey[:])
	recovered := vault
	recovered.allowRootRecovery = true
	recovered.start(t, restore, recoverySealFile)
	recovered.waitForAutoUnseal(t)
	var attempt struct {
		Started  bool   `json:"started"`
		Required int    `json:"required"`
		Nonce    string `json:"nonce"`
		OTP      string `json:"otp"`
	}
	var complete struct {
		Complete bool   `json:"complete"`
		Nonce    string `json:"nonce"`
		Encoded  string `json:"encoded_token"`
	}
	var decoded struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	secretsOpenBaoAPI(t, recovered.client, "", http.MethodPost, "sys/generate-root/attempt", map[string]string{}, &attempt, http.StatusOK)
	if !attempt.Started || attempt.Required != 1 || attempt.Nonce == "" || attempt.OTP == "" {
		t.Fatal("cold clone did not start root recovery")
	}
	secretsOpenBaoAPI(t, recovered.client, "", http.MethodPost, "sys/generate-root/update", map[string]string{
		"key": recoveryShare, "nonce": attempt.Nonce,
	}, &complete, http.StatusOK)
	if !complete.Complete || complete.Nonce != attempt.Nonce || complete.Encoded == "" {
		t.Fatal("cold clone rejected the independent recovery share")
	}
	secretsOpenBaoAPI(t, recovered.client, "", http.MethodPost, "sys/decode-token", map[string]string{
		"encoded_token": complete.Encoded, "otp": attempt.OTP,
	}, &decoded, http.StatusOK)
	token := decoded.Data.Token
	session := secretsSession{client: recovered.client, token: token}
	got, err := session.read(t.Context(), owner.EntityID, "canary")
	if err != nil || string(got) != canary {
		t.Fatal("cold clone could not read the canary without a profile binding")
	}
	clear(got)
	secretsOpenBaoAPI(t, recovered.client, token, http.MethodPost, "auth/token/revoke-self", nil, nil, http.StatusNoContent)
	if got, err := session.read(t.Context(), owner.EntityID, "canary"); err == nil || len(got) != 0 {
		t.Fatal("cold clone still accepted the revoked temporary token")
	}
	readCanary(true)
}

// Observe the pinned server's failed unseal event without retaining or printing logs.
type testOpenBaoUnsealFailure chan struct{}

func (f testOpenBaoUnsealFailure) Write(data []byte) (int, error) {
	if bytes.Contains(data, []byte("failed to unseal core")) {
		select {
		case f <- struct{}{}:
		default:
		}
	}
	return len(data), nil
}

type testOpenBaoSealStatus struct {
	Type        string `json:"type"`
	Initialized bool   `json:"initialized"`
	Sealed      bool   `json:"sealed"`
}

func (v testOpenBao) sealStatus(t *testing.T) testOpenBaoSealStatus {
	t.Helper()
	var status testOpenBaoSealStatus
	secretsOpenBaoAPI(t, v.client, "", http.MethodGet, "sys/seal-status", nil, &status, http.StatusOK)
	return status
}

func (v testOpenBao) waitForAutoUnseal(t *testing.T) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		status := v.sealStatus(t)
		if status.Initialized && !status.Sealed {
			if status.Type != "static" {
				t.Fatal("auto-unsealed vault did not report the expected static seal")
			}
			return
		}
		select {
		case <-deadline.C:
			t.Fatal("disposable static vault did not unseal unattended")
		case <-ticker.C:
		}
	}
}

func writeSecretsFixtureBinding(t *testing.T, home string, binding secretsBinding) {
	t.Helper()
	raw, err := json.Marshal(binding)
	if err != nil || os.WriteFile(filepath.Join(home, secretsBindingFile), raw, 0600) != nil {
		t.Fatal("could not write disposable profile binding")
	}
}

type testOpenBao struct {
	binary            string
	dir               string
	socket            string
	client            *http.Client
	allowRootRecovery bool
}

func newTestOpenBao(t *testing.T) (testOpenBao, []byte) {
	t.Helper()
	binary := os.Getenv("LOOM_TEST_OPENBAO_BIN")
	if binary == "" {
		t.Skip("set LOOM_TEST_OPENBAO_BIN to an existing OpenBao binary for disposable disk-backed acceptance")
	}
	if !filepath.IsAbs(binary) {
		t.Fatal("select OpenBao by absolute binary path")
	}
	policy, err := os.ReadFile("../../nix/files/openbao/loom-profile-secrets.hcl")
	if err != nil {
		t.Fatal(err)
	}
	// Use a short socket pathname and a private work directory. All server and
	// operator inputs in this test belong to the fixture.
	dir, err := os.MkdirTemp("", "loom-bao-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("OPENCLAW_SHELL", "")
	socket := filepath.Join(dir, "bao.sock")
	return testOpenBao{binary: binary, dir: dir, socket: socket, client: secretsUnixClient(socket)}, policy
}

func secretsOpenBaoProvisioner(t *testing.T, client *http.Client, root string, policy []byte) func(string) (string, secretsBinding) {
	t.Helper()
	admin := func(method, path string, input, result any, status int) {
		t.Helper()
		secretsOpenBaoAPI(t, client, root, method, path, input, result, status)
	}
	post := func(path string, input any) { admin(http.MethodPost, path, input, nil, http.StatusNoContent) }
	post("sys/auth/approle", map[string]string{"type": "approle"})
	post("sys/mounts/loom-profile-secrets", map[string]any{"type": "kv", "options": map[string]string{"version": "2"}})
	post("loom-profile-secrets/config", map[string]bool{"cas_required": true})
	const profilePolicy = "loom-profile-secrets"
	post("sys/policies/acl/"+profilePolicy, map[string]string{"policy": string(policy)})
	var auth struct {
		Data map[string]struct{ Accessor string } `json:"data"`
	}
	admin(http.MethodGet, "sys/auth", nil, &auth, 200)
	accessor := auth.Data["approle/"].Accessor
	if accessor == "" {
		t.Fatal("disposable AppRole accessor missing")
	}
	lookup := func(method, path, key string, input any) string {
		t.Helper()
		var result struct{ Data map[string]json.RawMessage }
		admin(method, path, input, &result, 200)
		var value string
		if json.Unmarshal(result.Data[key], &value) != nil || value == "" {
			t.Fatal("disposable enrollment omitted a required result")
		}
		return value
	}
	return func(profile string) (string, secretsBinding) {
		t.Helper()
		role := "auth/approle/role/" + profile
		post(role, map[string]any{
			"bind_secret_id": true, "token_policies": []string{profilePolicy}, "token_no_default_policy": true,
			"token_type": "service", "token_ttl": "10m", "secret_id_ttl": "15m",
		})
		id := lookup(http.MethodPost, "identity/entity", "id", map[string]string{"name": profile})
		roleID := lookup(http.MethodGet, role+"/role-id", "role_id", nil)
		admin(http.MethodPost, "identity/entity-alias", map[string]string{"name": roleID, "canonical_id": id, "mount_accessor": accessor}, nil, 200)
		secretID := lookup(http.MethodPost, role+"/secret-id", "secret_id", map[string]string{})
		binding := secretsBinding{Profile: profile, EntityID: id, secretsAppRole: secretsAppRole{RoleID: roleID, SecretID: secretID}}
		home := secretsTestProfile(t, profile, id)
		writeSecretsFixtureBinding(t, home, binding)
		return home, binding
	}
}

type testOpenBaoProcess struct {
	process *exec.Cmd
	stopped <-chan struct{}
	stop    func()
}

func (v testOpenBao) launch(t *testing.T, storage, sealFile string, log io.Writer) testOpenBaoProcess {
	t.Helper()
	if err := os.Remove(v.socket); err != nil && !os.IsNotExist(err) {
		t.Fatal("could not clear the disposable listener path")
	}
	config := filepath.Join(v.dir, "server.json")
	listener := map[string]any{"type": "unix", "address": v.socket}
	if v.allowRootRecovery {
		listener["disable_unauthed_generate_root_endpoints"] = false
	}
	settings := map[string]any{
		"ui": false, "disable_clustering": true, "api_addr": "unix://" + v.socket,
		"listener": map[string]any{"unix": listener},
		"storage":  map[string]any{"file": map[string]string{"path": storage}},
	}
	if sealFile != "" {
		settings["seal"] = map[string]any{"static": map[string]string{
			"current_key_id": "fixture-seal",
			"current_key":    "file://" + sealFile,
		}}
	}
	raw, err := json.Marshal(settings)
	if err != nil || os.WriteFile(config, raw, 0600) != nil {
		t.Fatal("could not write disposable server settings")
	}
	server := exec.Command(v.binary, "server", "-config", config)
	server.Dir = v.dir
	server.Env = []string{"HOME=" + v.dir, "PATH=" + os.Getenv("PATH")}
	server.Stdout = log
	server.Stderr = log
	if err := server.Start(); err != nil {
		t.Fatal("could not start the disposable OpenBao binary")
	}
	stopped := make(chan struct{})
	go func() { _ = server.Wait(); close(stopped) }()
	stop := func() {
		select {
		case <-stopped:
			return
		default:
		}
		_ = server.Process.Signal(os.Interrupt)
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			_ = server.Process.Kill()
			<-stopped
			t.Error("disposable OpenBao did not stop gracefully")
		}
	}
	t.Cleanup(stop)
	return testOpenBaoProcess{process: server, stopped: stopped, stop: stop}
}

func (v testOpenBao) start(t *testing.T, storage, sealFile string) func() {
	t.Helper()
	server := v.launch(t, storage, sealFile, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/v1/sys/init", nil)
		resp, err := v.client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return server.stop
			}
		}
		select {
		case <-server.stopped:
			t.Fatal("disposable OpenBao exited before serving its Unix listener")
		case <-ctx.Done():
			t.Fatal("disposable OpenBao Unix listener did not become ready")
		case <-ticker.C:
		}
	}
}

func secretsOpenBaoAPI(t *testing.T, client *http.Client, token, method, path string, input, result any, wantStatus int) {
	t.Helper()
	if result == nil {
		result = new(json.RawMessage)
	}
	session := secretsSession{client: client, token: token}
	status, err := session.request(t.Context(), method, "/v1/"+path, input, result)
	if err != nil || status != wantStatus {
		t.Fatalf("fixture API %s %s returned %d (%v), want %d", method, path, status, err, wantStatus)
	}
}
