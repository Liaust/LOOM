package serviceregistry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	openBaoFixtureValue = "synthetic-credential"
	openBaoFixtureToken = "synthetic-bearer"
	openBaoFixtureBody  = `{
		"request_id":"fixture","lease_id":"","renewable":false,"lease_duration":0,
		"wrap_info":null,"warnings":null,"auth":null,"mount_type":"kv",
		"data":{
			"data":{"password":"synthetic-credential","extra":"unselected-fixture"},
			"metadata":{"created_time":"2026-01-01T00:00:00Z","custom_metadata":null,
			            "deletion_time":"","destroyed":false,"version":7}
		}
	}`
)

type openBaoVerifyFunc func(context.Context, []byte, string, []string) error

func (verify openBaoVerifyFunc) VerifyApplicationRuntimeCredential(ctx context.Context, value []byte, account string, scopes []string) error {
	return verify(ctx, value, account, scopes)
}

func openBaoBindingFixture() ApplicationOpenBaoBinding {
	return ApplicationOpenBaoBinding{
		Owner: ApplicationOwner{
			ProjectID: "project_01ARZ3NDEKTSV4RRFFQ69G5FAV",
			NodeID:    "node_01ARZ3NDEKTSV4RRFFQ69G5FAV",
			Resource:  "fixture",
		},
		Source:        "fixture-ref-7",
		Mount:         "fixture-kv",
		Path:          "applications/reviewed",
		Field:         "password",
		Version:       7,
		GrantRevision: "grant-7",
		Account:       "fixture@example.test",
		Scopes:        []string{"fixture.write", "fixture.read"},
	}
}

func openBaoLeaseFixture(b ApplicationOpenBaoBinding) ApplicationOpenBaoLease {
	now := time.Now()
	return ApplicationOpenBaoLease{
		GrantRevision: b.GrantRevision, Version: b.Version, NotBefore: now.Add(-time.Minute),
		GrantExpiresAt: now.Add(time.Minute), Token: openBaoFixtureToken, TokenExpiresAt: now.Add(time.Minute),
	}
}

func openBaoVerifierFixture(_ context.Context, value []byte, account string, scopes []string) error {
	if string(value) != openBaoFixtureValue || account != "fixture@example.test" ||
		!slices.Equal(scopes, []string{"fixture.read", "fixture.write"}) {
		return errors.New("synthetic verifier denial: " + openBaoFixtureValue)
	}
	return nil
}

func openBaoSocketFixture(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	// Keep the socket name below sockaddr_un's path limit on macOS and Linux.
	dir, err := os.MkdirTemp("/tmp", "loom-openbao-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "bao.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: time.Second}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		_ = server.Serve(listener)
	}()
	t.Cleanup(func() {
		_ = server.Close()
		<-stopped
	})
	return socket
}

func openBaoWriteFixture(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	io.WriteString(w, body)
}

func TestApplicationOpenBaoExactRead(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://proxy.invalid")
	t.Setenv("BAO_ADDR", "http://unselected.invalid")
	t.Setenv("BAO_TOKEN", "unselected-bearer")
	b := openBaoBindingFixture()
	var requests atomic.Int32
	socket := openBaoSocketFixture(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet || r.RequestURI != "/v1/fixture-kv/data/applications/reviewed?version=7" ||
			r.Host != "localhost" || r.Header.Get("X-Vault-Token") != openBaoFixtureToken || r.Header.Get("Authorization") != "" {
			t.Error("request escaped the fixed route or token boundary")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		openBaoWriteFixture(w, openBaoFixtureBody)
	})
	lease := openBaoLeaseFixture(b)
	leaseCalls := 0
	resolver, err := newApplicationOpenBaoResolver(socket, b, func(ctx context.Context, owner ApplicationOwner, source string) (ApplicationOpenBaoLease, error) {
		leaseCalls++
		if _, ok := ctx.Deadline(); !ok || owner != b.Owner || source != b.Source {
			t.Error("lease source received an unbounded or different dispatch")
		}
		return lease, nil
	}, openBaoVerifyFunc(openBaoVerifierFixture))
	if err != nil {
		t.Fatal(err)
	}
	b.Scopes[0] = "changed-after-construction"
	value, err := resolver.ResolveApplicationCredential(t.Context(), b.Owner, b.Source)
	defer clear(value)
	if err != nil || string(value) != openBaoFixtureValue || leaseCalls != 2 || requests.Load() != 1 {
		t.Fatal("expected one exact read between current lease checks", err, leaseCalls, requests.Load())
	}
	for _, private := range []any{b, lease, resolver} {
		raw, err := json.Marshal(private)
		formatted := fmt.Sprintf("%v %+v %#v", private, private, private)
		for _, marker := range []string{b.Path, b.Account, b.Source, openBaoFixtureToken, socket} {
			if err != nil || strings.Contains(string(raw), marker) || strings.Contains(formatted, marker) {
				t.Fatal("private startup input appeared in formatted or serialized state")
			}
		}
	}
}

func TestApplicationOpenBaoInvalidBinding(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*ApplicationOpenBaoBinding)
	}{
		{"owner", func(b *ApplicationOpenBaoBinding) { b.Owner = ApplicationOwner{} }},
		{"nonopaque-reference", func(b *ApplicationOpenBaoBinding) { b.Source = "pass://share/item/password" }},
		{"blank-mount", func(b *ApplicationOpenBaoBinding) { b.Mount = "" }},
		{"absolute", func(b *ApplicationOpenBaoBinding) { b.Mount = "/unselected" }},
		{"traversal", func(b *ApplicationOpenBaoBinding) { b.Path = "reviewed/../unselected" }},
		{"escaped-slash", func(b *ApplicationOpenBaoBinding) { b.Path = "reviewed%2funselected" }},
		{"repeated-slash", func(b *ApplicationOpenBaoBinding) { b.Path = "reviewed//unselected" }},
		{"query", func(b *ApplicationOpenBaoBinding) { b.Path = "reviewed?version=0" }},
		{"blank-field", func(b *ApplicationOpenBaoBinding) { b.Field = "" }},
		{"latest-version", func(b *ApplicationOpenBaoBinding) { b.Version = 0 }},
		{"blank-grant", func(b *ApplicationOpenBaoBinding) { b.GrantRevision = "" }},
		{"wildcard-account", func(b *ApplicationOpenBaoBinding) { b.Account = "*" }},
		{"duplicate-scope", func(b *ApplicationOpenBaoBinding) { b.Scopes = []string{"exact", "exact"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := openBaoBindingFixture()
			tc.edit(&b)
			resolver, err := NewApplicationOpenBaoResolver(b, func(context.Context, ApplicationOwner, string) (ApplicationOpenBaoLease, error) {
				t.Fatal("construction contacted the lease source")
				return ApplicationOpenBaoLease{}, nil
			}, openBaoVerifyFunc(openBaoVerifierFixture))
			if resolver != nil || err == nil || err.Error() != "application.credential.source_invalid" {
				t.Fatal("invalid binding accepted", err)
			}
		})
	}
}

func TestApplicationOpenBaoAdmission(t *testing.T) {
	var requests atomic.Int32
	socket := openBaoSocketFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		openBaoWriteFixture(w, openBaoFixtureBody)
	})
	b := openBaoBindingFixture()
	for _, tc := range []struct {
		name string
		edit func(*ApplicationOpenBaoLease)
		want string
	}{
		{"revoked", func(l *ApplicationOpenBaoLease) { l.Revoked = true }, "resolver_unavailable"},
		{"delayed", func(l *ApplicationOpenBaoLease) { l.NotBefore = time.Now().Add(time.Minute) }, "resolver_unavailable"},
		{"expired", func(l *ApplicationOpenBaoLease) { l.GrantExpiresAt = time.Now().Add(-time.Second) }, "resolver_unavailable"},
		{"stale-binding", func(l *ApplicationOpenBaoLease) { l.GrantRevision = "different-grant" }, "resolver_unavailable"},
		{"stale-version", func(l *ApplicationOpenBaoLease) { l.Version++ }, "resolver_unavailable"},
		{"expired-token", func(l *ApplicationOpenBaoLease) { l.TokenExpiresAt = time.Now().Add(-time.Second) }, "session_unavailable"},
		{"unsafe-token", func(l *ApplicationOpenBaoLease) { l.Token += "\r\n" }, "session_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lease := openBaoLeaseFixture(b)
			tc.edit(&lease)
			resolver, err := newApplicationOpenBaoResolver(socket, b, func(context.Context, ApplicationOwner, string) (ApplicationOpenBaoLease, error) {
				return lease, nil
			}, openBaoVerifyFunc(openBaoVerifierFixture))
			if err != nil {
				t.Fatal(err)
			}
			otherOwner := b.Owner
			otherOwner.Resource = "other"
			for _, q := range []struct {
				owner  ApplicationOwner
				source string
				want   string
			}{
				{otherOwner, b.Source, "source_invalid"},
				{b.Owner, b.Source + "/unselected", "source_invalid"},
				{b.Owner, b.Source, tc.want},
			} {
				value, err := resolver.ResolveApplicationCredential(t.Context(), q.owner, q.source)
				if value != nil || err == nil || err.Error() != "application.credential."+q.want {
					t.Fatal("unauthorized read was not rejected by admission", err)
				}
			}
		})
	}
	if requests.Load() != 0 {
		t.Fatal("admission failure reached the Unix listener")
	}
}

func TestApplicationOpenBaoVerificationDenied(t *testing.T) {
	socket := openBaoSocketFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		openBaoWriteFixture(w, openBaoFixtureBody)
	})
	for _, selectBinding := range []func(*ApplicationOpenBaoBinding){
		func(b *ApplicationOpenBaoBinding) { b.Account = "other@example.test" },
		func(b *ApplicationOpenBaoBinding) { b.Scopes = []string{"fixture.read"} },
	} {
		b := openBaoBindingFixture()
		selectBinding(&b)
		lease := openBaoLeaseFixture(b)
		resolver, err := newApplicationOpenBaoResolver(socket, b, func(context.Context, ApplicationOwner, string) (ApplicationOpenBaoLease, error) {
			return lease, nil
		}, openBaoVerifyFunc(openBaoVerifierFixture))
		if err != nil {
			t.Fatal(err)
		}
		value, err := resolver.ResolveApplicationCredential(t.Context(), b.Owner, b.Source)
		if value != nil || err == nil || err.Error() != "application.credential.account_unavailable" {
			t.Fatal("upstream denial was not withheld and redacted", err)
		}
	}
}

func TestApplicationOpenBaoRejectsInvalidResponse(t *testing.T) {
	for _, tc := range []struct {
		name, from, to string
	}{
		{"duplicate-wrapper", `"request_id":"fixture"`, `"data":null,"request_id":"fixture"`},
		{"case-alias", `"request_id":"fixture"`, `"DATA":null,"request_id":"fixture"`},
		{"error-and-data", `"request_id":"fixture"`, `"errors":["synthetic-credential"],"request_id":"fixture"`},
		{"wrong-mount-type", `"mount_type":"kv"`, `"mount_type":"other"`},
		{"duplicate-data", `"data":{"password"`, `"data":null,"data":{"password"`},
		{"duplicate-field", `"password":"synthetic-credential"`, `"pass\u0077ord":"first","password":"synthetic-credential"`},
		{"duplicate-metadata", `"metadata":{`, `"metadata":null,"metadata":{`},
		{"duplicate-version", `"version":7`, `"version":9,"version":7`},
		{"nested-duplicate", `"extra":"unselected-fixture"`, `"extra":{"a":1,"a":2}`},
		{"incorrect-version", `"version":7`, `"version":8`},
		{"negative-version", `"version":7`, `"version":-7`},
		{"float-version", `"version":7`, `"version":7.0`},
		{"string-version", `"version":7`, `"version":"7"`},
		{"missing-version", `,"version":7`, ""},
		{"deleted", `"deletion_time":""`, `"deletion_time":"2026-01-01T00:00:00Z"`},
		{"bad-deletion-time", `"deletion_time":""`, `"deletion_time":"invalid"`},
		{"destroyed", `"destroyed":false`, `"destroyed":true`},
		{"missing-destroyed-flag", `"destroyed":false,`, ""},
		{"bad-custom-metadata", `"custom_metadata":null`, `"custom_metadata":{"name":false}`},
		{"missing-field", `"password"`, `"other"`},
		{"non-string-field", `"synthetic-credential"`, `{"password":"synthetic-credential"}`},
		{"malformed-surrogate", `"synthetic-credential"`, `"\ud800"`},
		{"unpaired-low-surrogate", `"synthetic-credential"`, `"\udc00"`},
		{"excess-field", openBaoFixtureValue, strings.Repeat("x", applicationOpenBaoMaxValue+1)},
		{"trailing-value", openBaoFixtureBody, openBaoFixtureBody + "{}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.Replace(openBaoFixtureBody, tc.from, tc.to, 1)
			if body == openBaoFixtureBody {
				t.Fatal("malformed-response fixture did not change")
			}
			socket := openBaoSocketFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				openBaoWriteFixture(w, body)
			})
			b := openBaoBindingFixture()
			resolver, err := newApplicationOpenBaoResolver(socket, b, func(context.Context, ApplicationOwner, string) (ApplicationOpenBaoLease, error) {
				return openBaoLeaseFixture(b), nil
			}, openBaoVerifyFunc(func(context.Context, []byte, string, []string) error {
				t.Error("invalid response reached the verifier")
				return nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			value, err := resolver.ResolveApplicationCredential(t.Context(), b.Owner, b.Source)
			if value != nil || err == nil || err.Error() != "application.credential.value_invalid" {
				t.Fatal("invalid response did not fail closed", err)
			}
		})
	}
}

func TestApplicationOpenBaoPreservesValidUnicode(t *testing.T) {
	const want = "fixture\ufffd\U0001f600\\ud800"
	body := strings.Replace(openBaoFixtureBody, `"synthetic-credential"`, `"fixture\ufffd\ud83d\ude00\\ud800"`, 1)
	socket := openBaoSocketFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		openBaoWriteFixture(w, body)
	})
	b := openBaoBindingFixture()
	resolver, err := newApplicationOpenBaoResolver(socket, b, func(context.Context, ApplicationOwner, string) (ApplicationOpenBaoLease, error) {
		return openBaoLeaseFixture(b), nil
	}, openBaoVerifyFunc(func(_ context.Context, value []byte, _ string, _ []string) error {
		if string(value) != want {
			return errors.New("Unicode fixture changed")
		}
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	value, err := resolver.ResolveApplicationCredential(t.Context(), b.Owner, b.Source)
	defer clear(value)
	if err != nil || string(value) != want {
		t.Fatal("valid Unicode did not survive the exact read", err)
	}
}

func TestApplicationOpenBaoTransportFailure(t *testing.T) {
	b := openBaoBindingFixture()
	for _, tc := range []struct {
		name string
		send http.HandlerFunc
		want string
	}{
		{"redirect", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "/unselected")
			w.WriteHeader(http.StatusTemporaryRedirect)
		}, "resolver_unavailable"},
		{"token-rejected", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, openBaoFixtureToken)
		}, "session_unavailable"},
		{"version-missing", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		}, "value_invalid"},
		{"store-unavailable", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}, "resolver_unavailable"},
		{"conflicting-content-type", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Add("Content-Type", "application/json")
			w.Header().Add("Content-Type", "text/plain")
			io.WriteString(w, openBaoFixtureBody)
		}, "value_invalid"},
		{"oversized-length", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", fmt.Sprint(applicationOpenBaoMaxResponse+1))
			openBaoWriteFixture(w, openBaoFixtureBody)
		}, "value_invalid"},
		{"oversized-chunked", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.(http.Flusher).Flush()
			io.WriteString(w, strings.Repeat("x", applicationOpenBaoMaxResponse+1))
		}, "value_invalid"},
		{"truncated", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", fmt.Sprint(len(openBaoFixtureBody)+1))
			openBaoWriteFixture(w, openBaoFixtureBody)
		}, "resolver_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			socket := openBaoSocketFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if requests.Add(1) > 1 {
					t.Error("transport retried or followed a redirect")
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				tc.send(w, r)
			})
			resolver, err := newApplicationOpenBaoResolver(socket, b, func(context.Context, ApplicationOwner, string) (ApplicationOpenBaoLease, error) {
				return openBaoLeaseFixture(b), nil
			}, openBaoVerifyFunc(func(context.Context, []byte, string, []string) error {
				t.Error("unavailable transport reached the verifier")
				return nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			value, err := resolver.ResolveApplicationCredential(t.Context(), b.Owner, b.Source)
			if value != nil || err == nil || err.Error() != "application.credential."+tc.want || requests.Load() != 1 {
				t.Fatal("transport failure was retried or returned material", err, requests.Load())
			}
		})
	}

	missingSocket := filepath.Join(t.TempDir(), "missing.sock")
	resolver, err := newApplicationOpenBaoResolver(missingSocket, b, func(context.Context, ApplicationOwner, string) (ApplicationOpenBaoLease, error) {
		return openBaoLeaseFixture(b), nil
	}, openBaoVerifyFunc(openBaoVerifierFixture))
	if err != nil {
		t.Fatal(err)
	}
	value, err := resolver.ResolveApplicationCredential(t.Context(), b.Owner, b.Source)
	if value != nil || err == nil || err.Error() != "application.credential.resolver_unavailable" {
		t.Fatal("missing socket did not fail closed", err)
	}
}

func TestApplicationOpenBaoRechecksLeaseBeforeDelivery(t *testing.T) {
	socket := openBaoSocketFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		openBaoWriteFixture(w, openBaoFixtureBody)
	})
	b := openBaoBindingFixture()
	for _, tc := range []struct {
		name string
		edit func(*ApplicationOpenBaoLease)
		want string
	}{
		{"revoked", func(l *ApplicationOpenBaoLease) { l.Revoked = true }, "resolver_unavailable"},
		{"grant-replaced", func(l *ApplicationOpenBaoLease) { l.GrantRevision = "new-grant" }, "resolver_unavailable"},
		{"version-rotated", func(l *ApplicationOpenBaoLease) { l.Version++ }, "resolver_unavailable"},
		{"grant-expired", func(l *ApplicationOpenBaoLease) { l.GrantExpiresAt = time.Now().Add(-time.Second) }, "resolver_unavailable"},
		{"token-expired", func(l *ApplicationOpenBaoLease) { l.TokenExpiresAt = time.Now().Add(-time.Second) }, "session_unavailable"},
		{"token-replaced", func(l *ApplicationOpenBaoLease) { l.Token = "replacement-fixture-token" }, "session_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lease := openBaoLeaseFixture(b)
			leaseCalls := 0
			var checked []byte
			resolver, err := newApplicationOpenBaoResolver(socket, b, func(context.Context, ApplicationOwner, string) (ApplicationOpenBaoLease, error) {
				leaseCalls++
				return lease, nil
			}, openBaoVerifyFunc(func(ctx context.Context, value []byte, account string, scopes []string) error {
				checked = value
				tc.edit(&lease)
				return openBaoVerifierFixture(ctx, value, account, scopes)
			}))
			if err != nil {
				t.Fatal(err)
			}
			value, err := resolver.ResolveApplicationCredential(t.Context(), b.Owner, b.Source)
			if value != nil || err == nil || err.Error() != "application.credential."+tc.want || leaseCalls != 2 {
				t.Fatal("changed lease crossed the delivery boundary", err, leaseCalls)
			}
			if len(checked) == 0 || !slices.Equal(checked, make([]byte, len(checked))) {
				t.Fatal("withheld material remained in the delivery buffer")
			}
		})
	}
}

func TestApplicationOpenBaoRotation(t *testing.T) {
	const renewedToken = "renewed-bearer-fixture"
	const nextValue = "rotated-credential-fixture"
	var requests atomic.Int32
	socket := openBaoSocketFixture(t, func(w http.ResponseWriter, r *http.Request) {
		attempt := requests.Add(1)
		switch {
		case attempt == 1 && r.URL.RawQuery == "version=7" && r.Header.Get("X-Vault-Token") == openBaoFixtureToken:
			openBaoWriteFixture(w, openBaoFixtureBody)
		case attempt == 2 && r.URL.RawQuery == "version=7" && r.Header.Get("X-Vault-Token") == renewedToken:
			openBaoWriteFixture(w, openBaoFixtureBody)
		case attempt == 3 && r.URL.RawQuery == "version=8" && r.Header.Get("X-Vault-Token") == renewedToken:
			openBaoWriteFixture(w, strings.NewReplacer(openBaoFixtureValue, nextValue, `"version":7`, `"version":8`).Replace(openBaoFixtureBody))
		default:
			t.Error("rotation used an unapproved version or bearer")
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	b := openBaoBindingFixture()
	lease := openBaoLeaseFixture(b)
	currentLease := func(context.Context, ApplicationOwner, string) (ApplicationOpenBaoLease, error) { return lease, nil }
	oldResolver, err := newApplicationOpenBaoResolver(socket, b, currentLease, openBaoVerifyFunc(openBaoVerifierFixture))
	if err != nil {
		t.Fatal(err)
	}
	read := func(resolver ApplicationCredentialResolver, source, want string) {
		t.Helper()
		value, err := resolver.ResolveApplicationCredential(t.Context(), b.Owner, source)
		defer clear(value)
		if err != nil || string(value) != want {
			t.Fatal("expected value from fresh authorized dispatch", err)
		}
	}
	read(oldResolver, b.Source, openBaoFixtureValue)
	lease.Token, lease.TokenExpiresAt = renewedToken, lease.TokenExpiresAt.Add(time.Minute)
	read(oldResolver, b.Source, openBaoFixtureValue)

	next := b
	next.Source, next.GrantRevision, next.Version = "fixture-ref-8", "grant-8", 8
	lease.GrantRevision, lease.Version = next.GrantRevision, next.Version
	if value, err := oldResolver.ResolveApplicationCredential(t.Context(), b.Owner, b.Source); value != nil || err == nil {
		t.Fatal("old binding could return a cached or rotated value", err)
	}
	nextResolver, err := newApplicationOpenBaoResolver(socket, next, currentLease, openBaoVerifyFunc(func(ctx context.Context, value []byte, account string, scopes []string) error {
		if string(value) != nextValue {
			return errors.New("wrong rotated fixture")
		}
		return openBaoVerifierFixture(ctx, []byte(openBaoFixtureValue), account, scopes)
	}))
	if err != nil {
		t.Fatal(err)
	}
	if value, err := nextResolver.ResolveApplicationCredential(t.Context(), b.Owner, b.Source); value != nil || err == nil {
		t.Fatal("new binding accepted the old opaque source", err)
	}
	read(nextResolver, next.Source, nextValue)
	if requests.Load() != 3 {
		t.Fatal("rotation did not use exactly three authorized requests", requests.Load())
	}
}

func TestApplicationOpenBaoRequestCancellation(t *testing.T) {
	started := make(chan struct{})
	socket := openBaoSocketFixture(t, func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	})
	b := openBaoBindingFixture()
	resolver, err := newApplicationOpenBaoResolver(socket, b, func(context.Context, ApplicationOwner, string) (ApplicationOpenBaoLease, error) {
		return openBaoLeaseFixture(b), nil
	}, openBaoVerifyFunc(openBaoVerifierFixture))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	type result struct {
		value []byte
		err   error
	}
	done := make(chan result, 1)
	go func() {
		value, err := resolver.ResolveApplicationCredential(ctx, b.Owner, b.Source)
		done <- result{value, err}
	}()
	select {
	case <-started:
	case <-t.Context().Done():
		t.Fatal("test cancelled before request arrived")
	case <-time.After(2 * time.Second):
		t.Fatal("request did not reach the Unix listener")
	}
	cancel()
	select {
	case response := <-done:
		if response.value != nil || response.err == nil || response.err.Error() != "application.credential.resolver_unavailable" {
			t.Fatal("cancelled request returned unexpected material or error", response.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("resolver did not release a cancelled Unix request")
	}
}

func TestApplicationOpenBaoVerificationDeadline(t *testing.T) {
	deletion := make(chan time.Time, 1)
	socket := openBaoSocketFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		expiresAt := time.Now().Add(2 * time.Second).UTC()
		deletion <- expiresAt
		body := strings.Replace(openBaoFixtureBody, `"deletion_time":""`, `"deletion_time":"`+expiresAt.Format(time.RFC3339Nano)+`"`, 1)
		openBaoWriteFixture(w, body)
	})
	b := openBaoBindingFixture()
	lease := openBaoLeaseFixture(b)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	verified := false
	resolver, err := newApplicationOpenBaoResolver(socket, b, func(context.Context, ApplicationOwner, string) (ApplicationOpenBaoLease, error) {
		return lease, nil
	}, openBaoVerifyFunc(func(ctx context.Context, value []byte, account string, scopes []string) error {
		deadline, ok := ctx.Deadline()
		if !ok || !deadline.Equal(<-deletion) {
			t.Error("verification deadline did not honor the scheduled KV deletion")
		}
		verified = true
		cancel()
		return openBaoVerifierFixture(ctx, value, account, scopes)
	}))
	if err != nil {
		t.Fatal(err)
	}
	value, err := resolver.ResolveApplicationCredential(ctx, b.Owner, b.Source)
	if value != nil || err == nil || err.Error() != "application.credential.resolver_unavailable" || !verified {
		t.Fatal("cancelled verification released material", err)
	}
}

func TestApplicationOpenBaoHelperMaterialization(t *testing.T) {
	runtime, host, q, publication := applicationTestRuntime(t)
	var requests atomic.Int32
	socket := openBaoSocketFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, openBaoFixtureToken)
			return
		}
		openBaoWriteFixture(w, openBaoFixtureBody)
	})
	b := openBaoBindingFixture()
	b.credentialRef = "fixture.auth"
	b.credentialPath = filepath.Join(host.root, "openbao-fixture")
	lease := openBaoLeaseFixture(b)
	resolver, err := newApplicationOpenBaoResolver(socket, b, func(context.Context, ApplicationOwner, string) (ApplicationOpenBaoLease, error) {
		return lease, nil
	}, openBaoVerifyFunc(openBaoVerifierFixture))
	if err != nil {
		t.Fatal(err)
	}
	runtime.Credentials = resolver
	installApplicationOpenBaoFixtureGrant(t, runtime, &q, publication, b)

	apply := func(r ApplicationRuntime, want string) {
		t.Helper()
		receipt, err := r.Execute(t.Context(), 1234, q)
		if want == "" && (err != nil || !receipt.Applied) || want != "" && (err == nil || err.Error() != "application."+want) {
			t.Fatalf("apply: expected %q, got %v", want, err)
		}
		raw, _ := json.Marshal(receipt)
		for _, private := range []string{b.credentialPath, b.Account, b.Source, openBaoFixtureToken, openBaoFixtureValue} {
			if strings.Contains(string(raw), private) {
				t.Fatal("private binding or material in receipt")
			}
		}
	}
	lease.Revoked = true
	apply(runtime, "credential.resolver_unavailable")
	if _, err := os.Lstat(b.credentialPath); !errors.Is(err, os.ErrNotExist) || requests.Load() != 0 {
		t.Fatal("revoked fresh grant reached the store or published material", err)
	}
	lease.Revoked = false
	apply(runtime, "credential.session_unavailable")
	if _, err := os.Lstat(b.credentialPath); !errors.Is(err, os.ErrNotExist) || requests.Load() != 1 {
		t.Fatal("denied helper read wrote material or retried", err)
	}
	apply(runtime, "")
	value, err := os.ReadFile(b.credentialPath)
	defer clear(value)
	info, statErr := os.Stat(b.credentialPath)
	if err != nil || string(value) != openBaoFixtureValue || statErr != nil || info.Mode().Perm() != 0600 || requests.Load() != 2 {
		t.Fatal("helper failed to preserve the value and private file custody", err, statErr)
	}
	apply(runtime, "")

	noResolver := runtime
	noResolver.Credentials = nil
	apply(noResolver, "credential.resolver_unavailable")
	fallback := &applicationCredentialFixture{}
	noResolver.Credentials = fallback
	apply(noResolver, "credential.resolver_unavailable")
	if fallback.calls != 0 {
		t.Fatal("fenced file fell back to another resolver")
	}
	lease.Version++
	apply(runtime, "credential.resolver_unavailable")
	lease.Version--
	lease.Revoked = true
	apply(runtime, "credential.resolver_unavailable")
	after, err := os.ReadFile(b.credentialPath)
	defer clear(after)
	infoAfter, statErr := os.Stat(b.credentialPath)
	if err != nil || statErr != nil || string(after) != openBaoFixtureValue || !os.SameFile(info, infoAfter) || requests.Load() != 2 || host.restarts != 1 {
		t.Fatal("replay overwrote saved material or dispatched an effect", err, statErr)
	}
}
