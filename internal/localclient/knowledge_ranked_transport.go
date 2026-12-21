package localclient

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"

	"loom.local/loom/internal/boxregistry"
	loomerrors "loom.local/loom/internal/errors"
	"loom.local/loom/internal/identity"
	"loom.local/loom/internal/response"
)

func protectedKnowledgeRequest[T any](c Client, ctx context.Context, cid, path string, input any) (response.Envelope[T], error) {
	if c.SocketPath == "" || c.BaseURL != "http://loom" || c.client == nil {
		return response.Envelope[T]{}, loomerrors.New("knowledge.notes_ranked_local_required", "knowledge", "notes_search", "Use the authenticated local Unix socket.")
	}
	if c.allBoxes || !boxregistry.IsBoxRef("box:"+c.boxContext) {
		return response.Envelope[T]{}, loomerrors.New("knowledge.notes_ranked_invalid_box", "knowledge", "notes_search", "Select exactly one canonical Box ID.")
	}
	token, ok := readKnowledgeCredential(identity.ResolveRuntimeProfile(), c.SocketPath)
	if !ok {
		return response.Envelope[T]{}, loomerrors.New("knowledge.notes_ranked_binding_required", "knowledge", "notes_search", "This profile needs a private Knowledge binding for the configured socket.")
	}
	// Use a fresh Unix-only client for the protected credential, even if a
	// caller modified the original Client's exported address fields.
	parent, err := os.Lstat(filepath.Dir(c.SocketPath))
	if err != nil || !parent.IsDir() || parent.Mode().Perm()&0022 != 0 {
		return response.Envelope[T]{}, knowledgeSocketError()
	}
	info, err := os.Lstat(c.SocketPath)
	if err != nil || info.Mode()&os.ModeSocket == 0 {
		return response.Envelope[T]{}, knowledgeSocketError()
	}
	client := New(c.SocketPath).WithBoxContext(c.boxContext, false)
	transport := client.client.Transport.(*http.Transport)
	transport.DisableKeepAlives = true
	client.client.Transport = knowledgeBearerTransport{Transport: transport, token: token}
	client.client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	out, err := doJSON[T](client, ctx, http.MethodPost, path, cid, input)
	if err == nil {
		return out, nil
	}
	// Error bodies and redirect diagnostics can reflect request data.
	var requestErr *RequestError
	if errors.As(err, &requestErr) {
		return response.Envelope[T]{}, &RequestError{
			StatusCode: requestErr.StatusCode,
			Method:     http.MethodPost,
			Path:       path,
		}
	}
	return response.Envelope[T]{}, knowledgeSocketError()
}

type knowledgeBearerTransport struct {
	*http.Transport
	token string
}

func (t knowledgeBearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+t.token)
	return t.Transport.RoundTrip(req)
}

func knowledgeSocketError() error {
	return loomerrors.New("knowledge.notes_ranked_unavailable", "knowledge", "notes_search", "Could not complete the request over the configured Knowledge Unix socket.")
}
