package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"

	"loom.local/loom/internal/workspacefiles"
)

const watchObservationHeader = "X-Loom-Watch-Observation"
const shallowWatchObservation = "shallow-v1"

func observesWatch(r *http.Request) bool {
	values := r.Header.Values(watchObservationHeader)
	return r.Method == http.MethodPost && len(values) == 1 && values[0] == shallowWatchObservation
}

type fileWatchEvent struct {
	Paths        []string           `json:"paths"`
	Type         string             `json:"type"`
	Observations *map[string]string `json:"observations,omitempty"`
	*workspacefiles.ApplicationWatchBinding
}

func (s Server) handleFileWatch(w http.ResponseWriter, r *http.Request) {
	files, cid, ok := s.filesTransport(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		s.writeError(w, cid, 405, "method.not_allowed", "files", "watch", "Use GET or POST.", nil)
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		s.writeFileError(w, cid, workspacefiles.ErrInvalidPath)
		return
	}
	if query.Has("cursor") {
		s.handleFileWatchChanges(w, r, cid, query, s.readFileWatchChanges)
		return
	}
	var (
		paths   []string
		binding *workspacefiles.ApplicationWatchBinding
	)
	root := query.Get("root")
	valid := false
	if applicationWatchQuery(query) {
		if local, _ := r.Context().Value(localFileTransportKey{}).(bool); !local {
			s.writeError(w, cid, 403, "files.local_transport_required", "files", "transport", "Application notifications require the existing local Unix socket.", nil)
			return
		}
		binding, paths, valid = parseApplicationWatch(w, r, query)
	} else if r.Method == http.MethodPost {
		var input struct {
			Root  string   `json:"root"`
			Paths []string `json:"paths"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024*1024))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) == nil && decoder.Decode(&struct{}{}) == io.EOF {
			root, paths, valid = input.Root, input.Paths, true
		}
	} else {
		valid = len(query.Get("paths")) <= 65536 && json.Unmarshal([]byte(query.Get("paths")), &paths) == nil && len(paths) <= 64
	}
	if !valid {
		s.writeFileError(w, cid, workspacefiles.ErrInvalidPath)
		return
	}
	if _, ok := w.(http.Flusher); !ok {
		s.writeError(w, cid, 503, "files.watch_unavailable", "files", "watch", "Streaming is unavailable.", nil)
		return
	}
	ctx, cancel := withWatchDrain(r.Context())
	defer cancel()
	if ctx.Err() != nil {
		return
	}
	stream := watchStream{writer: w}
	defer stream.finish()
	var observed func([]string) map[string]string
	if binding == nil && observesWatch(r) {
		if err := checkFileOperationRoot(ctx, files, root, false); err != nil {
			s.writeFileError(w, cid, err)
			return
		}
		observed = watchDirectoryObservation(ctx, files, root)
	}
	notify := func(changed []string, initial bool) error {
		if !stream.started {
			w.Header().Set("Cache-Control", "no-store")
		}
		event := fileWatchFrame(changed, initial, observed)
		event.ApplicationWatchBinding = binding
		raw, _ := json.Marshal(event)
		return stream.write(ctx, raw)
	}
	if binding == nil {
		err = files.Watch(ctx, root, paths, notify)
	} else {
		err = files.WatchApplication(ctx, *binding, paths, notify)
	}
	if err != nil && !stream.started && ctx.Err() == nil {
		s.writeFileError(w, cid, err)
	}
}

// Only the first frame carries observations. A changed hint invalidates that
// folder's prior observation, even if the notification stream later ends.
func fileWatchFrame(paths []string, initial bool, observe func([]string) map[string]string) fileWatchEvent {
	event := fileWatchEvent{Paths: paths, Type: "changed"}
	if initial {
		event.Type = "ready"
	}
	if observe == nil {
		return event
	}
	event.Paths = make([]string, len(paths))
	for i, path := range paths {
		if path != "." {
			event.Paths[i] = path
		}
	}
	if initial {
		sampled := observe(event.Paths)
		event.Observations = &sampled
	}
	return event
}

func watchDirectoryObservation(ctx context.Context, files *workspacefiles.Service, root string) func([]string) map[string]string {
	return func(paths []string) map[string]string {
		return files.ObserveWatchDirectories(ctx, root, paths)
	}
}
