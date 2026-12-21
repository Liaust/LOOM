package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"

	"loom.local/loom/internal/workspacefiles"
)

func applicationWatchQuery(query url.Values) bool {
	if query.Has("view_revision") {
		return true
	}
	for _, root := range query["root"] {
		if workspacefiles.IsApplicationRoot(root) {
			return true
		}
	}
	return false
}

func parseApplicationWatch(w http.ResponseWriter, r *http.Request, query url.Values) (*workspacefiles.ApplicationWatchBinding, []string, bool) {
	for key, values := range query {
		if len(values) != 1 || values[0] == "" {
			return nil, nil, false
		}
		switch key {
		case "root", "box_id", "project_id", "view_revision":
		case "paths":
			if r.Method != http.MethodGet {
				return nil, nil, false
			}
		default:
			return nil, nil, false
		}
	}
	binding := &workspacefiles.ApplicationWatchBinding{
		Root: query.Get("root"), BoxID: query.Get("box_id"),
		ProjectID: query.Get("project_id"), ViewRevision: query.Get("view_revision"),
	}
	if !workspacefiles.IsApplicationRoot(binding.Root) || binding.BoxID == "" || binding.ProjectID == "" || binding.ViewRevision == "" {
		return nil, nil, false
	}
	headers := r.Header.Values("X-Loom-Box")
	if len(headers) > 1 || len(headers) == 1 && headers[0] != binding.BoxID {
		return nil, nil, false
	}
	var input []*string
	if r.Method == http.MethodGet {
		raw := query.Get("paths")
		if r.ContentLength != 0 || len(r.TransferEncoding) != 0 || len(raw) > 65536 ||
			json.Unmarshal([]byte(raw), &input) != nil || len(input) > 64 {
			return nil, nil, false
		}
	} else {
		var ok bool
		input, ok = parseApplicationWatchBody(json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024*1024)))
		if !ok {
			return nil, nil, false
		}
	}
	if len(input) == 0 || len(input) > 4096 {
		return nil, nil, false
	}
	paths := make([]string, 0, len(input))
	for _, path := range input {
		if path == nil {
			return nil, nil, false
		}
		paths = append(paths, *path)
	}
	return binding, paths, true
}

func parseApplicationWatchBody(decoder *json.Decoder) ([]*string, bool) {
	// The body is a single paths field. Reading its tokens also rejects any
	// repeated JSON keys, including identical second values.
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, false
	}
	var paths []*string
	if key, err := decoder.Token(); err != nil || key != "paths" || decoder.Decode(&paths) != nil {
		return nil, false
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return nil, false
	}
	_, err := decoder.Token()
	return paths, err == io.EOF
}
