package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"loom.local/loom/internal/boards"
	"loom.local/loom/internal/inbox"
	"loom.local/loom/internal/nodes"
	"loom.local/loom/internal/notesworkspace"
	"loom.local/loom/internal/objects"
	"loom.local/loom/internal/objectstore"
	"loom.local/loom/internal/response"
	"loom.local/loom/internal/testpg"
)

func TestInboxCaptureFileAndReplayPostgres(t *testing.T) {
	db, _ := testpg.New(t)
	s, personal, _ := boxMutationFixture(t)
	s.services.DB = db
	s.services.Inbox = inbox.Store{DB: db}
	s.services.Boards = boards.Service{DB: db}
	s.services.RuntimeConfig.DataDir = filepath.Dir(personal)
	s.services.Objects = objects.NewService(db, objectstore.New(filepath.Join(filepath.Dir(personal), "objects")))
	operator := uint32(os.Geteuid())
	s.services.WorkOperatorUID = &operator
	device := nodes.WorkspaceClient{ID: "fixture-device", Name: "Fixture", Tasks: true, Grants: []nodes.WorkspaceGrant{{Root: "box", Writable: true}}}
	s.workspaceClientAuthenticate = func(_ context.Context, _ string) (nodes.WorkspaceClient, error) { return device, nil }
	handler := s.Handler()
	client := func(method, route string, body any, status int) *httptest.ResponseRecorder {
		t.Helper()
		var raw []byte
		if body != nil {
			if data, ok := body.([]byte); ok {
				raw = data
			} else {
				raw, _ = json.Marshal(body)
			}
		}
		r := httptest.NewRequest(method, "/v1/workspace-client/"+route, bytes.NewReader(raw))
		r.Header.Set("Authorization", "Bearer fixture")
		if method == http.MethodPut {
			r.Header.Set("X-LOOM-SHA256", fmt.Sprintf("sha256:%x", sha256.Sum256(raw)))
		}
		w := httptest.NewRecorder()
		markTCPTransport(handler).ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: got %d want %d: %s", method, route, w.Code, status, w.Body.String())
		}
		return w
	}
	local := func(method, route string, body any, status int) *httptest.ResponseRecorder {
		t.Helper()
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(method, "/v1/inbox"+route, bytes.NewReader(raw))
		ctx := context.WithValue(r.Context(), localFileTransportKey{}, true)
		r = r.WithContext(context.WithValue(ctx, localPeerUIDKey{}, operator))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: got %d want %d: %s", method, route, w.Code, status, w.Body.String())
		}
		return w
	}
	read := func(w *httptest.ResponseRecorder) inbox.Message {
		t.Helper()
		var result response.Envelope[inbox.Message]
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.Data.ID == "" {
			t.Fatalf("invalid message: %s: %v", w.Body.String(), err)
		}
		return result.Data
	}

	id := "636868f4-fda2-4c8e-b91b-32b3ddb35fae"
	folder := inbox.Directory + "/" + id
	for i, path := range []string{"Documents", inbox.Directory, folder} {
		var base response.Envelope[desktopNote]
		w := client(http.MethodGet, "note?root=box&directory=true&path="+path, nil, 200)
		if err := json.Unmarshal(w.Body.Bytes(), &base); err != nil || base.Data.File.ID == "" {
			t.Fatalf("invalid Inbox folder base: %s (%v)", w.Body.String(), err)
		}
		client(http.MethodPost, "note", desktopMutation{Root: "box", BoxID: "box_personal", Path: path,
			OperationID: device.OperationPrefix() + fmt.Sprint("folder", i), FileID: base.Data.File.ID, BaseID: base.Data.BaseID,
			Generation: base.Data.Generation, Kind: "edit", Directory: true}, 200)
	}

	sent := time.Date(2026, 1, 1, 12, 30, 0, 0, time.UTC)
	capture := inbox.Capture{ID: id, Root: "box", BoxID: "box_personal", Content: "Original private thought", TaskTitle: "Share only this title", SentAt: &sent}
	for i, payload := range [][]byte{[]byte("PDF one"), []byte("PDF two")} {
		uploadID := "desktop_upload_" + device.OperationPrefix()[len("desktop_"):] + fmt.Sprint(i)
		capture.Uploads = append(capture.Uploads, uploadID)
		intent := notesworkspace.UploadIntent{ID: uploadID, Root: "box", BoxID: "box_personal", Path: folder + "/sample.pdf",
			Size: int64(len(payload)), Hash: fmt.Sprintf("sha256:%x", sha256.Sum256(payload)), Collision: "keep_both"}
		client(http.MethodPost, "uploads?action=begin", intent, 200)
		client(http.MethodPost, "inbox", capture, 409)
		client(http.MethodPut, "uploads?action=chunk&offset=0&id="+uploadID, payload, 200)
		client(http.MethodPost, "uploads?action=complete&id="+uploadID, nil, 200)
	}
	first := read(client(http.MethodPost, "inbox", capture, 200))
	retry := read(client(http.MethodPost, "inbox", capture, 200))
	if !first.CreatedAt.Equal(sent) || len(first.Attachments) != 2 || first.Attachments[0].Name != "sample.pdf" || first.Attachments[1].Name != "sample.pdf" ||
		first.Attachments[0].File == nil || first.Attachments[1].File == nil || first.Attachments[0].File.Path == first.Attachments[1].File.Path ||
		len(first.Results) != 1 || first.Results[0].TaskID == "" || retry.Results[0].TaskID != first.Results[0].TaskID {
		t.Fatalf("capture/replay attachments or task: %+v", first)
	}
	taskID := first.Results[0].TaskID
	task, err := s.services.Boards.Task(t.Context(), taskID, "")
	if err != nil || task.Body != "" || len(task.Links) != 0 || task.Title != capture.TaskTitle {
		t.Fatalf("shared task disclosed private material or failed: %+v %v", task, err)
	}
	var count int
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM boards.tasks").Scan(&count); err != nil || count != 1 {
		t.Fatalf("task count %d: %v", count, err)
	}
	changed := capture
	changed.ShareTaskBody = true
	client(http.MethodPost, "inbox", changed, 409)
	changed = capture
	changed.Content = "changed"
	client(http.MethodPost, "inbox", changed, 409)
	client(http.MethodGet, "inbox/"+id+"?root="+companyFileRef+"&box_id=box_company", nil, 403)
	client(http.MethodGet, "inbox/"+id+"?root=box&box_id=box_company", nil, 403)
	device.Tasks = false
	if got := read(client(http.MethodGet, "inbox/"+id+"?root=box&box_id=box_personal", nil, 200)); len(got.Results) != 0 {
		t.Fatal("device without task grant received a shared task link")
	}
	device.Tasks = true

	original := first.Attachments[1].File.Path
	destination := "Documents/filed.pdf"
	if err := os.Rename(filepath.Join(personal, original), filepath.Join(personal, destination)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(personal, original), []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := read(local(http.MethodGet, "/"+id+"?box=personal", nil, 200)); got.Attachments[1].File != nil {
		t.Fatal("replaced original opened as a verified attachment")
	}
	index := 1
	filing := inbox.Filing{RequestID: "239b8907-3afb-4a05-acf7-a0138e81b357", Link: inbox.Link{Attachment: &index, File: &inbox.File{Root: "box", Path: destination}}}
	for i := 0; i < 2; i++ {
		msg := read(local(http.MethodPost, "/"+id+"?box=personal", filing, 200))
		if !msg.Filed || len(msg.Results) != 2 || msg.Results[1].File == nil || msg.Results[1].File.Path != destination || msg.Content != capture.Content {
			t.Fatalf("filing replay changed the original or destination: %+v", msg)
		}
	}
	actor := boards.Actor{Principal: "operator", Label: "operator"}
	title := "Filed tasks"
	board, err := s.services.Boards.WriteBoard(t.Context(), actor, "", boards.BoardInput{Title: &title})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.services.Boards.WriteTask(t.Context(), actor, taskID, boards.TaskInput{BoardID: board.ID, MutationRequest: boards.MutationRequest{IfVersion: task.Version}}); err != nil {
		t.Fatal(err)
	}
	if got := read(local(http.MethodGet, "/"+id+"?box=personal", nil, 200)); got.Results[0].TaskID != taskID {
		t.Fatal("task link changed when its board moved")
	}
	replacement := "Documents/moved-again.pdf"
	if err := os.Rename(filepath.Join(personal, destination), filepath.Join(personal, replacement)); err != nil {
		t.Fatal(err)
	}
	if got := read(local(http.MethodGet, "/"+id+"?box=personal", nil, 200)); got.Results[1].File != nil || got.Results[1].Label != "filed.pdf" {
		t.Fatal("stale result lost its retained label or fetched a missing path")
	}
	correct := inbox.Filing{RequestID: "3059cd97-d11f-489a-ab0a-a29fc64a4b16", Replace: filing.RequestID, Link: inbox.Link{Attachment: &index, File: &inbox.File{Root: "box", Path: replacement}}}
	msg := read(local(http.MethodPost, "/"+id+"?box=personal", correct, 200))
	if len(msg.Results) != 2 || msg.Results[1].File == nil || msg.Results[1].File.Path != replacement {
		t.Fatalf("corrected link: %+v", msg)
	}
	replayed := read(local(http.MethodPost, "/"+id+"?box=personal", filing, 200))
	if len(replayed.Results) != 2 || replayed.Results[1].ID != correct.RequestID {
		t.Fatal("a retried filing replaced a corrected link")
	}

	var page response.Envelope[inbox.Page]
	w := local(http.MethodGet, "?box=personal&unfiled=true", nil, 200)
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || len(page.Data.Messages) != 0 {
		t.Fatalf("filed message still in unfiled feed: %s", w.Body.String())
	}
	shared := inbox.Capture{ID: "ff24546e-65de-4e16-b168-460ffaf69895", Root: "box", BoxID: "box_personal", TaskTitle: "Review", Content: "Read ![file.pdf](inbox:1)\nSend comments.", ShareTaskBody: true}
	folder = inbox.Directory + "/" + shared.ID
	var base response.Envelope[desktopNote]
	if err := json.Unmarshal(client(http.MethodGet, "note?root=box&directory=true&path="+folder, nil, 200).Body.Bytes(), &base); err != nil {
		t.Fatal(err)
	}
	client(http.MethodPost, "note", desktopMutation{Root: "box", BoxID: "box_personal", Path: folder,
		OperationID: device.OperationPrefix() + "shared", FileID: base.Data.File.ID, BaseID: base.Data.BaseID,
		Generation: base.Data.Generation, Kind: "edit", Directory: true}, 200)
	payload := []byte("task attachment")
	uploadID := "desktop_upload_" + device.OperationPrefix()[len("desktop_"):] + "3"
	shared.Uploads = []string{uploadID}
	client(http.MethodPost, "uploads?action=begin", notesworkspace.UploadIntent{ID: uploadID, Root: "box", BoxID: "box_personal", Path: folder + "/file.pdf",
		Size: int64(len(payload)), Hash: fmt.Sprintf("sha256:%x", sha256.Sum256(payload)), Collision: "keep_both"}, 200)
	client(http.MethodPut, "uploads?action=chunk&offset=0&id="+uploadID, payload, 200)
	client(http.MethodPost, "uploads?action=complete&id="+uploadID, nil, 200)
	sentTask := read(client(http.MethodPost, "inbox", shared, 200))
	if len(sentTask.Results) != 1 {
		t.Fatal("missing shared task")
	}
	detail, err := s.services.Boards.Task(t.Context(), sentTask.Results[0].TaskID, "")
	if err != nil || detail.Body != shared.TaskBody() || detail.Title != shared.TaskTitle {
		t.Fatal("missing task body or title", err)
	}
	again := read(client(http.MethodPost, "inbox", shared, 200))
	if again.Results[0].TaskID != detail.ID {
		t.Fatal("task duplicated on retry")
	}

	for i, newID := range []string{"9d883bba-70ed-4849-a8e3-dc0d115db929", "2c943725-0fe6-4d30-baa7-52eb0c67cb1b"} {
		at := sent.Add(time.Duration(i+1) * time.Second)
		client(http.MethodPost, "inbox", inbox.Capture{ID: newID, Root: "box", BoxID: "box_personal", Content: "Another offline message", SentAt: &at}, 200)
	}
	firstPage, err := s.services.Inbox.List(t.Context(), "box_personal", "offline", false, "", 1)
	if err != nil || len(firstPage.Messages) != 1 || firstPage.NextCursor == "" {
		t.Fatalf("first page: %+v %v", firstPage, err)
	}
	secondPage, err := s.services.Inbox.List(t.Context(), "box_personal", "offline", false, firstPage.NextCursor, 1)
	if err != nil || len(secondPage.Messages) != 1 || secondPage.NextCursor != "" ||
		!firstPage.Messages[0].CreatedAt.After(secondPage.Messages[0].CreatedAt) {
		t.Fatalf("second page: %+v %v", secondPage, err)
	}

}
