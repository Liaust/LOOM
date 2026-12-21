package managedmcp

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"loom.local/loom/internal/policy"
)

// TestManagedReadThroughAgentgateway uses the published gateway binary and the
// repository route renderer. Its loopback connector and signer are disposable.
func TestManagedReadThroughAgentgateway(t *testing.T) {
	binary := os.Getenv("LOOM_TEST_AGENTGATEWAY")
	if binary == "" {
		t.Skip("set LOOM_TEST_AGENTGATEWAY to the pinned standalone binary")
	}
	if !filepath.IsAbs(binary) {
		t.Fatal("LOOM_TEST_AGENTGATEWAY must be an absolute executable path")
	}
	nix, err := exec.LookPath("nix-instantiate")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	fixture := newReadFixture(t)
	var revoked, forwardedBearer atomic.Bool
	var requests atomic.Int32
	mcpHandler := fixtureAccountHTTP(t, fixture, &revoked)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "" {
			forwardedBearer.Store(true)
		}
		mcpHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(backend.Close)
	_, backendPort, err := net.SplitHostPort(backend.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	gw := startFixtureGateway(t, ctx, binary, nix, backendPort)
	token := gw.token(t, fixture.route, fixture.route.AccountBinding.ActorID)
	client := connectFixtureMCP(t, ctx, gw.endpoint, token)
	if tools := listedTools(t, client); len(tools) != 1 || tools[0].Name != readAccountTool {
		t.Fatal("gateway did not expose exactly the approved read tool")
	}
	result := callRead(t, client, nil)
	if result.IsError {
		t.Fatal("gateway rejected the approved read")
	}
	requireTextResult(t, result, `{"status":"verified","receipt_ref":"`+fixtureReceipt+`"}`)
	if hermes := os.Getenv("LOOM_TEST_HERMES"); hermes != "" {
		t.Run("HermesDiscovery", func(t *testing.T) {
			probeFixtureMCPWithHermes(t, ctx, hermes, gw.endpoint, token)
		})
	}
	// A gateway HTTP 403 closes the SDK transport. Keep the approved session
	// alive so revocation is exercised on a previously successful connection.
	deniedClient := connectFixtureMCP(t, ctx, gw.endpoint, token)
	beforeDenied := requests.Load()
	if result, err := deniedClient.CallTool(ctx, &mcp.CallToolParams{Name: "unlisted_fixture_tool"}); err == nil && (result == nil || !result.IsError) {
		t.Fatal("unlisted tool invocation reached the caller as a success")
	}
	wrong := gw.token(t, fixture.route, "fixture-other-worker")
	if wrongClient, err := dialFixtureMCP(ctx, gw.endpoint, wrong); err == nil {
		wrongClient.Close()
		t.Fatal("a different profile initialized the protected route")
	}
	if requests.Load() != beforeDenied || fixture.lookups.Load() != 1 || forwardedBearer.Load() {
		t.Fatal("a denied request reached the backend, the read repeated, or the bearer was forwarded")
	}

	revoked.Store(true)
	assertRevokedMCPRead(t, client, connectFixtureMCP(t, ctx, gw.endpoint, token))
	if fixture.preps.Load() != 1 || fixture.lookups.Load() != 1 || forwardedBearer.Load() {
		t.Fatal("revocation must stop new effects on existing and new clients")
	}
}

func TestManagedReadThroughHTTPAdapter(t *testing.T) {
	fixture := newReadFixture(t)
	var revoked atomic.Bool
	backend := httptest.NewServer(fixtureAccountHTTP(t, fixture, &revoked))
	t.Cleanup(backend.Close)
	if hermes := os.Getenv("LOOM_TEST_HERMES"); hermes != "" {
		probeFixtureMCPWithHermes(t, t.Context(), hermes, backend.URL, "fixture-native-client")
	}
	session := connectFixtureMCP(t, t.Context(), backend.URL, "")
	if tools := listedTools(t, session); len(tools) != 1 || tools[0].Name != readAccountTool {
		t.Fatal("HTTP adapter did not expose the prebound read")
	}
	requireTextResult(t, callRead(t, session, nil), `{"status":"verified","receipt_ref":"`+fixtureReceipt+`"}`)
	revoked.Store(true)
	assertRevokedMCPRead(t, session, connectFixtureMCP(t, t.Context(), backend.URL, ""))
	if fixture.lookups.Load() != 1 {
		t.Fatal("the HTTP adapter performed an effect after revocation")
	}
}

func assertRevokedMCPRead(t *testing.T, sessions ...*mcp.ClientSession) {
	t.Helper()
	for _, session := range sessions {
		if len(listedTools(t, session)) != 0 {
			t.Fatal("revoked grant still exposed the read")
		}
		requireToolError(t, callRead(t, session, nil), "managed_account.denied")
	}
}

func fixtureAccountHTTP(t *testing.T, fixture *readFixture, revoked *atomic.Bool) http.Handler {
	t.Helper()
	server, err := NewServer(fixture.route, func(ctx context.Context, route RouteBinding) (Authority, error) {
		authority, err := fixture.load(ctx, route)
		if revoked.Load() {
			authority.Inputs.Grant.Status = policy.GrantRevoked
		}
		return authority, err
	}, fixture.prepare)
	if err != nil {
		t.Fatal(err)
	}
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{
		Stateless: true, JSONResponse: true,
	})
}

func probeFixtureMCPWithHermes(t *testing.T, ctx context.Context, binary, endpoint, token string) {
	t.Helper()
	if !filepath.IsAbs(binary) {
		t.Fatal("LOOM_TEST_HERMES must be an absolute executable path")
	}
	home := t.TempDir()
	config, err := json.Marshal(map[string]any{"mcp_servers": map[string]any{"fixture-read": map[string]any{
		"url": endpoint, "headers": map[string]string{"Authorization": "Bearer ${LOOM_FIXTURE_MCP_BEARER}"},
		"tools": map[string][]string{"include": {readAccountTool}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), config, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, binary, "mcp", "test", "fixture-read")
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "HERMES_HOME=" + home, "PATH=" + os.Getenv("PATH"), "TERM=dumb",
		"NO_COLOR=1", "LOOM_FIXTURE_MCP_BEARER=" + token}
	out, err := cmd.Output()
	if err != nil || !strings.Contains(string(out), readAccountTool) || strings.Contains(string(out), token) {
		t.Fatalf("Hermes failed to discover the approved MCP tool or exposed the fixture bearer: %v", err)
	}
}

type fixtureGateway struct {
	endpoint string
	key      *ecdsa.PrivateKey
}

func startFixtureGateway(t *testing.T, ctx context.Context, binary, nix, backendPort string) fixtureGateway {
	t.Helper()
	reserved, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer reserved.Close()
	address := reserved.Addr().(*net.TCPAddr)
	home := t.TempDir()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	keySet := map[string]any{"keys": []any{map[string]string{
		"kid": "fixture", "kty": "EC", "crv": "P-256", "alg": "ES256", "use": "sig",
		"x": b64(key.X.FillBytes(make([]byte, 32))), "y": b64(key.Y.FillBytes(make([]byte, 32))),
	}}}
	publicKey, err := json.Marshal(keySet)
	if err != nil {
		t.Fatal(err)
	}
	jwks := filepath.Join(home, "jwks.json")
	if err := os.WriteFile(jwks, publicKey, 0600); err != nil {
		t.Fatal(err)
	}
	render := exec.CommandContext(ctx, nix, "--eval", "--strict", "--json", "../../nix/checks/agentgateway-route.nix",
		"--arg", "emitConfig", "true", "--argstr", "jwksFile", jwks,
		"--arg", "listenerPort", strconv.Itoa(address.Port), "--arg", "adapterPort", backendPort)
	config, err := render.Output()
	if err != nil {
		t.Fatalf("render disposable route: %v", err)
	}
	configPath := filepath.Join(home, "route.json")
	if err := os.WriteFile(configPath, config, 0600); err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(ctx, binary, "-f", configPath)
	command.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	logFile, err := os.Create(filepath.Join(home, "gateway.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	command.Stdout, command.Stderr = logFile, logFile
	if err := reserved.Close(); err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- command.Wait(); close(exited) }()
	t.Cleanup(func() {
		_ = command.Process.Kill()
		<-exited
	})
	retry := time.NewTicker(25 * time.Millisecond)
	defer retry.Stop()
	for {
		select {
		case <-ctx.Done():
			t.Fatal("disposable gateway listener did not become ready")
		case err := <-exited:
			t.Fatalf("disposable gateway exited: %v", err)
		case <-retry.C:
			conn, err := net.DialTimeout("tcp4", address.String(), 100*time.Millisecond)
			if err == nil {
				conn.Close()
				return fixtureGateway{endpoint: "http://" + address.String() + "/mcp", key: key}
			}
		}
	}
}

func (gateway fixtureGateway) token(t *testing.T, binding RouteBinding, caller string) string {
	t.Helper()
	a, issuer := binding.AccountBinding, binding.IssuerMapping
	now := time.Now()
	claims, err := json.Marshal(map[string]any{
		"iss": issuer.Issuer, "aud": issuer.Audience, "sub": issuer.Subject,
		"nbf": now.Add(-time.Second).Unix(), "exp": now.Add(time.Minute).Unix(),
		"loom_role": "worker", "loom_box": a.BoxID, "loom_caller": caller,
		"loom_provider": a.Account.ProviderID, "loom_account": a.Account.AccountID,
		"loom_binding": issuer.BindingID, "loom_revision": a.Revision,
	})
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	unsigned := b64([]byte(`{"alg":"ES256","kid":"fixture"}`)) + "." + b64(claims)
	digest := sha256.Sum256([]byte(unsigned))
	r, s, err := ecdsa.Sign(rand.Reader, gateway.key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	var signature [64]byte
	r.FillBytes(signature[:32])
	s.FillBytes(signature[32:])
	return unsigned + "." + b64(signature[:])
}

func connectFixtureMCP(t *testing.T, ctx context.Context, endpoint, token string) *mcp.ClientSession {
	t.Helper()
	session, err := dialFixtureMCP(ctx, endpoint, token)
	if err != nil {
		t.Fatalf("connect MCP client to the disposable endpoint: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func dialFixtureMCP(ctx context.Context, endpoint, token string) (*mcp.ClientSession, error) {
	return mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: endpoint, DisableStandaloneSSE: true, MaxRetries: -1,
		HTTPClient: &http.Client{Timeout: 4 * time.Second, Transport: fixtureBearerTransport{
			base: &http.Transport{}, token: token,
		}},
	}, nil)
}

type fixtureBearerTransport struct {
	base  *http.Transport
	token string
}

func (transport fixtureBearerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	if transport.token != "" {
		request.Header.Set("Authorization", "Bearer "+transport.token)
	}
	return transport.base.RoundTrip(request)
}
