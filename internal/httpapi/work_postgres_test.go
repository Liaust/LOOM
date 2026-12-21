package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"loom.local/loom/internal/boards"
	"loom.local/loom/internal/loomcli"
	"loom.local/loom/internal/nodes"
	"loom.local/loom/internal/testpg"
)

func TestBoardsCLIAndDevicePostgres(t *testing.T) {
	db, bootstrap := testpg.New(t)
	dir := t.TempDir()
	profileConfig := []byte(`profile_context:
  environment:
    LOOM_RUNTIME_PROFILE: researcher
  loom:
    permissions:
      knowledge: [read, write]
`)
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), profileConfig, 0600); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "fixture.env")
	if err := os.WriteFile(cfg, nil, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOOM_RUNTIME_PROFILE", "researcher")
	t.Setenv("HERMES_HOME", dir)
	t.Setenv("OPENCLAW_SHELL", "")
	uid := uint32(os.Geteuid())
	operator := uid + 1
	s := NewServer(Services{Boards: boards.Service{DB: db}, DB: db, WorkOperatorUID: &operator,
		WorkAgentsUID: &uid}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	handler := s.Handler()
	socket := serveRecorderStatusSocket(t, handler, false)
	token := strings.Repeat("cd", 32)
	runCLI := func(through string, ok bool, args ...string) json.RawMessage {
		t.Helper()
		var out, diagnostics bytes.Buffer
		command := append([]string{"--socket", through, "--config", cfg, "--json"}, args...)
		err := loomcli.Execute(command, &out, &diagnostics)
		if (err == nil) != ok {
			t.Fatalf("CLI %v error=%v output=%s", args, err, out.String())
		}
		var payload struct {
			OK    bool            `json:"ok"`
			Data  json.RawMessage `json:"data"`
			Error json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal(out.Bytes(), &payload); err != nil || payload.OK != ok {
			t.Fatalf("CLI returned %s (%v)", out.String(), err)
		}
		if payload.OK {
			return payload.Data
		}
		return payload.Error
	}
	run := func(ok bool, args ...string) json.RawMessage {
		t.Helper()
		return runCLI(socket, ok, append([]string{"work"}, args...)...)
	}
	bind := func(name string) {
		t.Helper()
		profile := strings.Replace(string(profileConfig), "researcher", name, 1)
		if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(profile), 0600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("LOOM_RUNTIME_PROFILE", name)
	}
	discovery := run(true, "--help")
	if !bytes.Contains(discovery, []byte("loom work board list")) || !bytes.Contains(discovery, []byte("loom work task answer")) {
		t.Fatalf("work discovery missing commands: %s", discovery)
	}
	unmarshalMutation := func(raw json.RawMessage) boards.Mutation {
		t.Helper()
		var value boards.Mutation
		if err := json.Unmarshal(raw, &value); err != nil || value.ID == "" {
			t.Fatalf("invalid mutation %s: %v", raw, err)
		}
		return value
	}
	task := unmarshalMutation(run(true, "task", "add", "Compare delivery", "--assignee", "researcher"))
	if task.BoardID == "" || task.Status != "open" {
		t.Fatalf("unexpected title-only Inbox result: %+v", task)
	}
	if rows := run(true, "task", "list", "--mine", "--fields", "title,assignee"); !bytes.Contains(rows, []byte(task.ID)) {
		t.Fatalf("mine failed to match bound profile: %s", rows)
	}
	bind("tyler")
	t.Setenv("LOOM_BOX_ID", "box_company")
	edited := unmarshalMutation(run(true, "task", "edit", task.ID, "--title", "Compare delivery and collection",
		"--if-version", fmt.Sprint(task.Version)))
	if edited.ID != task.ID || edited.BoardID != task.BoardID || edited.Version <= task.Version {
		t.Fatalf("shared edit changed task identity: %+v", edited)
	}
	invalid := run(false, "task", "edit", task.ID, "--title", "Outdated edit", "--if-version", fmt.Sprint(task.Version))
	var conflict boards.Error
	if json.Unmarshal(invalid, &conflict) != nil || conflict.Code != "work.conflict" || conflict.CurrentVersion != edited.Version {
		t.Fatalf("stale edit failure = %s", invalid)
	}
	bind("future-specialist")
	note := unmarshalMutation(run(true, "task", "note", task.ID, "Three quotes", "--request-id", "shared-retry"))
	bind("mina")
	t.Setenv("LOOM_BOX_ID", "box_personal")
	replay := unmarshalMutation(run(true, "task", "note", task.ID, "Three quotes", "--request-id", "shared-retry"))
	if replay != note {
		t.Fatalf("profile attribution changed the retry scope: %+v versus %+v", replay, note)
	}
	t.Setenv("LOOM_RUNTIME_PROFILE", "")
	t.Setenv("HERMES_HOME", "")
	t.Setenv("OPENCLAW_SHELL", "")
	var seen boards.Task
	if data := run(true, "task", "show", task.ID); json.Unmarshal(data, &seen) != nil ||
		seen.ID != task.ID || len(seen.Notes) != 1 || seen.Notes[0].Author != "future-specialist" {
		t.Fatalf("bare CLI read returned %s", data)
	}
	t.Setenv("LOOM_RUNTIME_PROFILE", "missing-config")
	t.Setenv("HERMES_HOME", filepath.Join(dir, "unconfigured"))
	inboxCapture := unmarshalMutation(run(true, "task", "add", "Unconfigured agent capture", "--assignee", "agents"))
	if inboxCapture.BoardID != task.BoardID {
		t.Fatal("unconfigured agent did not share the Inbox")
	}
	if rows := run(true, "task", "list", "--mine"); !bytes.Contains(rows, []byte(inboxCapture.ID)) {
		t.Fatalf("bare agent assignment filter returned %s", rows)
	}
	question := unmarshalMutation(run(true, "task", "ask", task.ID, "--needs", "operator", "Is Friday essential?"))

	call := func(method, path, body, bearer string, unix, tcp bool, want int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if unix {
			ctx := context.WithValue(req.Context(), localFileTransportKey{}, true)
			req = req.WithContext(context.WithValue(ctx, localPeerUIDKey{}, operator))
		}
		w := httptest.NewRecorder()
		if tcp {
			markTCPTransport(handler).ServeHTTP(w, req)
		} else {
			handler.ServeHTTP(w, req)
		}
		if w.Code != want {
			t.Fatalf("%s %s => %d (%s), want %d", method, path, w.Code, w.Body.String(), want)
		}
		return w.Body.Bytes()
	}
	if raw := runCLI(socket, false, "admin", "device", "list"); !bytes.Contains(raw, []byte("workspace.operator_required")) {
		t.Fatalf("agent device inventory check returned %s", raw)
	}
	runCLI(socket, false, "admin", "device", "invite", "--name", "Agent invitation", "--tasks")
	runCLI(socket, false, "admin", "device", "revoke", "unknown", "--yes")
	operatorSocket := serveRecorderStatusSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), localPeerUIDKey{}, operator)))
	}), false)
	call("GET", "/v1/tasks", "", "", true, false, 200)
	call("GET", "/v1/tasks", "", token, true, false, 403)
	pair := func(granted bool) nodes.WorkspacePairing {
		t.Helper()
		in := nodes.WorkspaceInvitationInput{Name: "Fixture phone", Tasks: granted}
		if !granted {
			in.Grants = []nodes.WorkspaceGrant{{Root: "box"}}
			// This fixture represents a pairing issued before this feature.
			invitation, err := nodes.NewService(db).CreateWorkspaceInvitation(t.Context(), bootstrap, in)
			if err != nil {
				t.Fatal(err)
			}
			raw := call("POST", "/v1/workspace-client/pair", fmt.Sprintf(`{"code":%q}`, invitation.Code), "", false, true, 200)
			return decodeWorkPairing(t, raw)
		}
		raw := call("POST", "/v1/workspace-clients/invitations", `{"name":"Fixture phone","tasks":true}`, "", true, false, 201)
		var data struct{ Data nodes.WorkspaceInvitation }
		if err := json.Unmarshal(raw, &data); err != nil || data.Data.Code == "" {
			t.Fatalf("invalid invitation: %v", err)
		}
		raw = call("POST", "/v1/workspace-client/pair", fmt.Sprintf(`{"code":%q}`, data.Data.Code), "", false, true, 200)
		return decodeWorkPairing(t, raw)
	}
	device := pair(false)
	// A pre-132 pairing has no tasks key in credential metadata.
	if _, err := db.ExecContext(t.Context(), `UPDATE security.node_auth_credentials
		SET metadata=metadata-'tasks' WHERE node_credential_id=$1`, device.Client.ID); err != nil {
		t.Fatal(err)
	}
	mobile := "/v1/workspace-client/tasks/" + task.ID
	call("GET", mobile, "", device.Token, false, true, 403)
	call("GET", "/v1/tasks/"+task.ID, "", device.Token, false, true, 403)
	call("PATCH", "/v1/workspace-clients/"+device.Client.ID+"/tasks", `{"enabled":true}`, token, true, false, 403)
	runCLI(socket, false, "admin", "device", "tasks", device.Client.ID, "--enable")
	if raw := runCLI(operatorSocket, true, "admin", "device", "tasks", device.Client.ID, "--enable"); !bytes.Contains(raw, []byte(`"tasks":true`)) {
		t.Fatalf("operator did not grant tasks to exact device: %s", raw)
	}
	call("PATCH", "/v1/workspace-clients/unknown/tasks", `{"enabled":true}`, "", true, false, 404)
	if raw := call("GET", mobile, "", device.Token, false, true, 200); !bytes.Contains(raw, []byte(question.ID)) {
		t.Fatalf("authorized device did not see active question %s", raw)
	}
	call("POST", "/v1/workspace-client/tasks", `{"title":"Unexpected mobile create"}`, device.Token, false, true, 403)
	call("PATCH", mobile, `{"title":"Unexpected mobile edit"}`, device.Token, false, true, 400)
	input := fmt.Sprintf(`{"kind":"answer","question_id":%q,"text":"Yes","request_id":"offline-answer"}`, question.ID)
	first := call("POST", mobile+"/notes", input, device.Token, false, true, 201)
	replayed := call("POST", mobile+"/notes", input, device.Token, false, true, 201)
	var a, b struct{ Data boards.Mutation }
	if json.Unmarshal(first, &a) != nil || json.Unmarshal(replayed, &b) != nil || a != b || a.Data.ID == "" {
		t.Fatalf("unexpected device replay %s %s", first, replayed)
	}
	done := unmarshalMutation(run(true, "task", "done", task.ID))
	reopen := fmt.Sprintf(`{"status":"open","if_version":%d,"request_id":"offline-reopen"}`, done.Version)
	call("PATCH", mobile, reopen, device.Token, false, true, 200)
	call("PATCH", mobile, reopen, device.Token, false, true, 200)
	stale := fmt.Sprintf(`{"status":"done","if_version":%d,"request_id":"stale-change"}`, done.Version)
	if raw := call("PATCH", mobile, stale, device.Token, false, true, 409); !bytes.Contains(raw, []byte(`"current_version"`)) {
		t.Fatalf("stale edit omitted current version: %s", raw)
	}
	runCLI(operatorSocket, true, "admin", "device", "tasks", device.Client.ID, "--disable")
	call("GET", mobile, "", device.Token, false, true, 403)
	after, err := nodes.NewService(db).AuthenticateWorkspaceClient(t.Context(), device.Token)
	if err != nil || after.Tasks || !after.Allows("box", "", false) {
		t.Fatalf("tasks revoke changed the original Files grant: %+v %v", after, err)
	}
	tasksOnly := pair(true)
	call("GET", mobile, "", tasksOnly.Token, false, true, 200)
	call("GET", "/v1/workspace-client/roots", "", tasksOnly.Token, false, true, 503)
	runCLI(operatorSocket, true, "admin", "device", "tasks", tasksOnly.Client.ID, "--disable")
	call("GET", mobile, "", tasksOnly.Token, false, true, 403)
	call("GET", "/v1/workspace-client/session", "", tasksOnly.Token, false, true, 200)
	runCLI(operatorSocket, true, "admin", "device", "tasks", tasksOnly.Client.ID, "--enable")
	call("GET", mobile, "", tasksOnly.Token, false, true, 200)
}

func decodeWorkPairing(t *testing.T, raw []byte) nodes.WorkspacePairing {
	t.Helper()
	var data struct{ Data nodes.WorkspacePairing }
	if err := json.Unmarshal(raw, &data); err != nil || data.Data.Client.ID == "" {
		t.Fatalf("invalid pairing: %v", err)
	}
	return data.Data
}
