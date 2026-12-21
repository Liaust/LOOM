package serviceregistry

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	pc "loom.local/loom/internal/projectcontracts"
)

const (
	applicationOpenBaoSocketPath  = "/run/openbao/openbao.sock"
	applicationOpenBaoTimeout     = 5 * time.Second
	applicationOpenBaoMaxResponse = 512 * 1024
	applicationOpenBaoMaxValue    = 64 * 1024
)

var (
	applicationOpenBaoPathSegment = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	applicationOpenBaoToken       = regexp.MustCompile(`^[!-~]+$`)
)

// ApplicationOpenBaoBinding is a protected startup input for exactly one
// owner and opaque source. The route owner must issue a new source and grant
// revision for a changed binding, including a change of KV version.
type ApplicationOpenBaoBinding struct {
	Owner         ApplicationOwner `json:"-"`
	Source        string           `json:"-"`
	Mount         string           `json:"-"`
	Path          string           `json:"-"`
	Field         string           `json:"-"`
	Version       int64            `json:"-"`
	GrantRevision string           `json:"-"`
	Account       string           `json:"-"`
	Scopes        []string         `json:"-"`
	// Set together only by the protected helper's startup wiring.
	credentialRef  string
	credentialPath string
}

func (ApplicationOpenBaoBinding) Format(out fmt.State, _ rune) {
	io.WriteString(out, "ApplicationOpenBaoBinding{redacted}")
}

// ApplicationOpenBaoLease is a current authorization and OpenBao token
// snapshot. Token renewal is independent of the grant and KV version.
type ApplicationOpenBaoLease struct {
	GrantRevision  string    `json:"-"`
	Version        int64     `json:"-"`
	NotBefore      time.Time `json:"-"`
	GrantExpiresAt time.Time `json:"-"`
	Revoked        bool      `json:"-"`
	Token          string    `json:"-"`
	TokenExpiresAt time.Time `json:"-"`
}

func (ApplicationOpenBaoLease) Format(out fmt.State, _ rune) {
	io.WriteString(out, "ApplicationOpenBaoLease{redacted}")
}

// ApplicationOpenBaoLeaseSource reads current protected grant and token state
// on each call. It must honor context cancellation and reflect revocation
// before returning. It never authenticates or renews on the resolver's behalf.
type ApplicationOpenBaoLeaseSource func(context.Context, ApplicationOwner, string) (ApplicationOpenBaoLease, error)

type applicationOpenBaoResolver struct {
	binding ApplicationOpenBaoBinding
	lease   ApplicationOpenBaoLeaseSource
	verify  ApplicationRuntimeCredentialVerifier
	client  *http.Client
	target  string
}

func (*applicationOpenBaoResolver) Format(out fmt.State, _ rune) {
	io.WriteString(out, "applicationOpenBaoResolver{redacted}")
}

// NewApplicationOpenBaoResolver opts a protected helper into one approved
// route. The verifier must independently check the credential's effective
// account and exact scopes at the selected upstream provider, honor the
// context, and treat the supplied bytes as read-only and call-scoped.
func NewApplicationOpenBaoResolver(binding ApplicationOpenBaoBinding, lease ApplicationOpenBaoLeaseSource, verifier ApplicationRuntimeCredentialVerifier) (ApplicationCredentialResolver, error) {
	return newApplicationOpenBaoResolver(applicationOpenBaoSocketPath, binding, lease, verifier)
}

func newApplicationOpenBaoResolver(socket string, binding ApplicationOpenBaoBinding, lease ApplicationOpenBaoLeaseSource, verifier ApplicationRuntimeCredentialVerifier) (ApplicationCredentialResolver, error) {
	if lease == nil || verifier == nil {
		return nil, applicationError("credential.resolver_unavailable")
	}
	if !binding.valid() {
		return nil, applicationError("credential.source_invalid")
	}
	binding.Scopes = slices.Clone(binding.Scopes)
	slices.Sort(binding.Scopes)
	if len(slices.Compact(binding.Scopes)) != len(binding.Scopes) {
		return nil, applicationError("credential.source_invalid")
	}

	target := url.URL{
		Scheme:   "http",
		Host:     "localhost",
		Path:     "/v1/" + binding.Mount + "/data/" + binding.Path,
		RawQuery: "version=" + strconv.FormatInt(binding.Version, 10),
	}
	dialer := net.Dialer{}
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", socket)
			},
			DisableKeepAlives:      true,
			DisableCompression:     true,
			MaxResponseHeaderBytes: 16 * 1024,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &applicationOpenBaoResolver{binding: binding, lease: lease, verify: verifier, client: client, target: target.String()}, nil
}

func (b ApplicationOpenBaoBinding) valid() bool {
	if !b.Owner.valid() || !applicationRevisionPattern.MatchString(b.Source) ||
		!applicationRevisionPattern.MatchString(b.GrantRevision) || b.Version <= 0 ||
		!applicationText(b.Field) || !utf8.ValidString(b.Field) || len(b.Field) > 128 ||
		!applicationText(b.Account) || !utf8.ValidString(b.Account) || b.Account == "*" || len(b.Account) > 256 ||
		len(b.Scopes) == 0 || len(b.Scopes) > 32 {
		return false
	}
	if (b.credentialRef != "" || b.credentialPath != "") &&
		(!applicationRef(b.credentialRef) || !applicationAbsolutePath(b.credentialPath) || strings.HasPrefix(b.credentialPath, "/nix/store/")) {
		return false
	}
	for _, path := range []string{b.Mount, b.Path} {
		if len(path) > 512 {
			return false
		}
		for segment := range strings.SplitSeq(path, "/") {
			if !applicationOpenBaoPathSegment.MatchString(segment) {
				return false
			}
		}
	}
	for _, scope := range b.Scopes {
		if !applicationText(scope) || !utf8.ValidString(scope) || scope == "*" ||
			len(scope) > 512 || strings.ContainsFunc(scope, unicode.IsSpace) {
			return false
		}
	}
	return true
}

func (r *applicationOpenBaoResolver) currentLease(ctx context.Context) (ApplicationOpenBaoLease, error) {
	if ctx.Err() != nil {
		return ApplicationOpenBaoLease{}, applicationError("credential.resolver_unavailable")
	}
	l, err := r.lease(ctx, r.binding.Owner, r.binding.Source)
	now := time.Now()
	if err != nil || ctx.Err() != nil || l.Revoked || l.GrantRevision != r.binding.GrantRevision ||
		l.Version != r.binding.Version || l.NotBefore.IsZero() || now.Before(l.NotBefore) || !now.Before(l.GrantExpiresAt) {
		return ApplicationOpenBaoLease{}, applicationError("credential.resolver_unavailable")
	}
	if len(l.Token) > 4096 || !applicationOpenBaoToken.MatchString(l.Token) || !now.Before(l.TokenExpiresAt) {
		return ApplicationOpenBaoLease{}, applicationError("credential.session_unavailable")
	}
	return l, nil
}

func (r *applicationOpenBaoResolver) ResolveApplicationCredential(ctx context.Context, owner ApplicationOwner, source string) ([]byte, error) {
	if r != nil && r.binding.credentialRef != "" {
		return nil, applicationError("credential.source_invalid")
	}
	value, _, err := r.resolve(ctx, owner, source)
	return value, err
}

func (r *applicationOpenBaoResolver) resolve(ctx context.Context, owner ApplicationOwner, source string) ([]byte, time.Time, error) {
	if ctx == nil || r == nil || r.client == nil {
		return nil, time.Time{}, applicationError("credential.resolver_unavailable")
	}
	if owner != r.binding.Owner || source != r.binding.Source {
		return nil, time.Time{}, applicationError("credential.source_invalid")
	}
	ctx, cancel := context.WithTimeout(ctx, applicationOpenBaoTimeout)
	defer cancel()
	lease, err := r.currentLease(ctx)
	if err != nil {
		return nil, time.Time{}, err
	}
	until := lease.GrantExpiresAt
	if lease.TokenExpiresAt.Before(until) {
		until = lease.TokenExpiresAt
	}
	ctx, cancelLease := context.WithDeadline(ctx, until)
	defer cancelLease()

	value, deletesAt, err := r.read(ctx, lease.Token)
	if err != nil {
		return nil, time.Time{}, err
	}
	deliver := false
	defer func() {
		if !deliver {
			clear(value)
		}
	}()
	if !deletesAt.IsZero() {
		var cancelVersion context.CancelFunc
		ctx, cancelVersion = context.WithDeadline(ctx, deletesAt)
		defer cancelVersion()
	}
	if ctx.Err() != nil {
		return nil, time.Time{}, applicationError("credential.resolver_unavailable")
	}
	if err := r.verify.VerifyApplicationRuntimeCredential(ctx, value, r.binding.Account, slices.Clone(r.binding.Scopes)); err != nil {
		return nil, time.Time{}, applicationError("credential.account_unavailable")
	}
	current, err := r.currentLease(ctx)
	if err != nil {
		return nil, time.Time{}, err
	}
	if current.Token != lease.Token {
		return nil, time.Time{}, applicationError("credential.session_unavailable")
	}
	deadline, _ := ctx.Deadline()
	if ctx.Err() != nil || !time.Now().Before(deadline) {
		return nil, time.Time{}, applicationError("credential.resolver_unavailable")
	}
	deliver = true
	return value, deletesAt, nil
}

func (r *applicationOpenBaoResolver) read(ctx context.Context, token string) ([]byte, time.Time, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.target, nil)
	if err != nil {
		return nil, time.Time{}, applicationError("credential.resolver_unavailable")
	}
	req.Header.Set("X-Vault-Token", token)
	req.Header.Set("Accept", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, time.Time{}, applicationError("credential.resolver_unavailable")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, time.Time{}, applicationError("credential.session_unavailable")
	case http.StatusNotFound, http.StatusGone:
		return nil, time.Time{}, applicationError("credential.value_invalid")
	default:
		return nil, time.Time{}, applicationError("credential.resolver_unavailable")
	}
	contentType := resp.Header.Values("Content-Type")
	if len(contentType) != 1 || len(resp.Header.Values("Content-Encoding")) != 0 ||
		resp.ContentLength > applicationOpenBaoMaxResponse {
		return nil, time.Time{}, applicationError("credential.value_invalid")
	}
	mediaType, _, err := mime.ParseMediaType(contentType[0])
	if err != nil || mediaType != "application/json" {
		return nil, time.Time{}, applicationError("credential.value_invalid")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, applicationOpenBaoMaxResponse+1))
	defer clear(body)
	if err != nil {
		return nil, time.Time{}, applicationError("credential.resolver_unavailable")
	}
	if len(body) > applicationOpenBaoMaxResponse || !applicationOpenBaoValidJSON(body) {
		return nil, time.Time{}, applicationError("credential.value_invalid")
	}
	return r.binding.decodeValue(body)
}

// Go's JSON decoder replaces unpaired surrogate escapes with U+FFFD.
// Check the escape pairs before decoding so valid text survives unchanged.
func applicationOpenBaoValidJSON(body []byte) bool {
	if !utf8.Valid(body) || !json.Valid(body) {
		return false
	}
	for {
		escape := bytes.IndexByte(body, '\\')
		if escape < 0 {
			return true
		}
		body = body[escape:]
		if body[1] != 'u' {
			body = body[2:]
			continue
		}
		code, _ := strconv.ParseUint(string(body[2:6]), 16, 16)
		body = body[6:]
		if code < 0xd800 || code > 0xdfff {
			continue
		}
		if code >= 0xdc00 || len(body) < 6 || !bytes.HasPrefix(body, []byte(`\u`)) {
			return false
		}
		low, _ := strconv.ParseUint(string(body[2:6]), 16, 16)
		if low < 0xdc00 || low > 0xdfff {
			return false
		}
		body = body[6:]
	}
}

func (b ApplicationOpenBaoBinding) decodeValue(body []byte) ([]byte, time.Time, error) {
	invalid := applicationError("credential.value_invalid")
	decoded, err := pc.DecodeDeclarationEvidenceJSON(body)
	root, ok := decoded.(map[string]any)
	if err != nil || !ok {
		return nil, time.Time{}, invalid
	}
	for key, value := range root {
		switch key {
		case "data", "request_id", "lease_id", "lease_duration", "renewable", "warnings":
		case "mount_type":
			if value != "kv" {
				return nil, time.Time{}, invalid
			}
		case "auth", "wrap_info":
			if value != nil {
				return nil, time.Time{}, invalid
			}
		default:
			return nil, time.Time{}, invalid
		}
	}
	data, _ := root["data"].(map[string]any)
	fields, _ := data["data"].(map[string]any)
	metadata, _ := data["metadata"].(map[string]any)
	if len(data) != 2 || fields == nil || metadata == nil {
		return nil, time.Time{}, invalid
	}
	version, _ := metadata["version"].(json.Number)
	destroyed, hasDestroyed := metadata["destroyed"].(bool)
	deletionTime, hasDeletionTime := metadata["deletion_time"].(string)
	createdTime, _ := metadata["created_time"].(string)
	created, err := time.Parse(time.RFC3339Nano, createdTime)
	if version.String() != strconv.FormatInt(b.Version, 10) || !hasDestroyed || destroyed ||
		!hasDeletionTime || err != nil || created.IsZero() {
		return nil, time.Time{}, invalid
	}
	for key, value := range metadata {
		switch key {
		case "version", "destroyed", "deletion_time", "created_time":
		case "custom_metadata":
			if value == nil {
				continue
			}
			custom, ok := value.(map[string]any)
			if !ok {
				return nil, time.Time{}, invalid
			}
			for _, entry := range custom {
				if _, ok := entry.(string); !ok {
					return nil, time.Time{}, invalid
				}
			}
		default:
			return nil, time.Time{}, invalid
		}
	}
	var deletesAt time.Time
	if deletionTime != "" {
		deletesAt, err = time.Parse(time.RFC3339Nano, deletionTime)
		if err != nil || !time.Now().Before(deletesAt) {
			return nil, time.Time{}, invalid
		}
	}
	field, _ := fields[b.Field].(string)
	if len(field) == 0 || len(field) > applicationOpenBaoMaxValue {
		return nil, time.Time{}, invalid
	}
	return []byte(field), deletesAt, nil
}
