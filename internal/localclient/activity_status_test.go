package localclient

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestActivityRecorderStatusClientRequiresLocalUnscopedTransport(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the remote transport received a recorder status request")
	}))
	defer server.Close()
	remote, err := NewHTTP(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "synthetic.sock")
	local := New(socket)
	impostor := remote
	impostor.SocketPath = socket
	for _, tt := range []struct {
		name   string
		client Client
		code   string
	}{
		{"remote", remote, "activity.recorder_local_required"},
		{"remote with a socket field", impostor, "activity.recorder_local_required"},
		{"zero client", Client{}, "activity.recorder_local_required"},
		{"Box selection", local.WithBoxContext("box-fixture", false), "request.invalid_query"},
		{"all Boxes", local.WithBoxContext("", true), "request.invalid_query"},
		{"missing socket", local, "activity.recorder_unavailable"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.client.ActivityRecorderStatus(t.Context(), "test")
			if err == nil || !strings.Contains(err.Error(), tt.code) || strings.Contains(err.Error(), socket) {
				t.Fatalf("error %v, want %s and no path", err, tt.code)
			}
		})
	}
}
