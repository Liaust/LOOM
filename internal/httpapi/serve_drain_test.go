package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestServeDrainReleasesWatchesAndCompletesAdmittedWrites(t *testing.T) {
	for _, name := range []string{"unix file", "unix application", "tcp workspace"} {
		t.Run(name, func(t *testing.T) {
			transport, _, _ := strings.Cut(name, " ")
			var handler http.Handler
			target, body, token := "/v1/files/watch", `{"root":"box","paths":["."]}`, ""
			switch name {
			case "unix file":
				handler, _ = fileServerFixture(t)
			case "unix application":
				fixture, _, query := fileApplicationWatchFixture(t)
				handler = fixture
				target += "?" + query.Encode()
				body = `{"paths":["exports"]}`
			case "tcp workspace":
				handler, _, _ = workspaceFixture(t)
				target = "/v1/workspace-client/watch"
				body, token = `{"root":"box","paths":["Notes"]}`, "only-device-one"
			}

			admitted := make(chan bool, 1)
			release := make(chan struct{})
			client, base, stop, done, socket := startDrainTestServer(t, transport, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/write" {
					handler.ServeHTTP(w, r)
					return
				}
				unix, _ := r.Context().Value(localFileTransportKey{}).(bool)
				tcp, _ := r.Context().Value(tcpTransportKey{}).(bool)
				admitted <- (unix == (transport == "unix") && tcp == (transport == "tcp"))
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
				if r.Context().Err() == nil {
					w.WriteHeader(http.StatusCreated)
					_, _ = io.WriteString(w, "complete write receipt")
				}
			}))

			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+target, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			watch, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer watch.Body.Close()
			stream := bufio.NewReader(watch.Body)
			event, err := stream.ReadString('\n')
			if watch.StatusCode != http.StatusOK || err != nil || !strings.Contains(event, `"type":"ready"`) {
				t.Fatalf("watch readiness: status %d, event %q, err %v", watch.StatusCode, event, err)
			}
			if boundary, err := stream.ReadString('\n'); boundary != "\n" || err != nil {
				t.Fatalf("watch event boundary: %q, err %v", boundary, err)
			}

			type writeResult struct {
				status  int
				receipt string
				err     error
			}
			written := make(chan writeResult, 1)
			go func() {
				response, err := client.Post(base+"/write", "text/plain", strings.NewReader("save"))
				if err != nil {
					written <- writeResult{err: err}
					return
				}
				defer response.Body.Close()
				raw, err := io.ReadAll(response.Body)
				written <- writeResult{status: response.StatusCode, receipt: string(raw), err: err}
			}()
			if !waitForDrainTest(t, admitted) {
				t.Fatal("listener transport identity changed")
			}
			stop()
			if tail, err := io.ReadAll(stream); len(tail) != 0 || err != nil {
				t.Fatalf("watch did not end cleanly: %q, err %v", tail, err)
			}
			if response, err := client.Get(base + "/new"); err == nil {
				response.Body.Close()
				t.Fatalf("listener accepted new traffic after drain: HTTP %d", response.StatusCode)
			}
			select {
			case err := <-done:
				t.Fatalf("listener returned before the admitted write finished: %v", err)
			default:
			}
			close(release)
			if got := waitForDrainTest(t, written); got.err != nil || got.status != http.StatusCreated || got.receipt != "complete write receipt" {
				t.Fatalf("admitted write: %+v", got)
			}
			if err := waitForDrainTest(t, done); err != nil {
				t.Fatalf("graceful exit: %v", err)
			}
			if socket != "" {
				if _, err := os.Lstat(socket); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("Unix socket remains after drain: %v", err)
				}
			}
		})
	}
}

func TestServeDrainReportsTimeoutAndClosesUnixConnection(t *testing.T) {
	socket := drainTestSocket(t)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	entered, exited := make(chan struct{}), make(chan struct{})
	server := &http.Server{Handler: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		close(exited)
	})}
	var log bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&log, nil))
	done := make(chan error, 1)
	go func() { done <- serveDrain(ctx, listener, server, "unix", 50*time.Millisecond, logger) }()

	client := drainTestClient(t, socket)
	requestDone := make(chan error, 1)
	go func() {
		response, err := client.Post("http://unix/write", "text/plain", nil)
		if response != nil {
			response.Body.Close()
		}
		requestDone <- err
	}()
	waitForDrainTest(t, entered)
	stop()
	err = waitForDrainTest(t, done)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "unix listener drain") || strings.Contains(err.Error(), socket) {
		t.Fatalf("unexpected drain failure: %v", err)
	}
	if logged := log.String(); !strings.Contains(logged, "unix listener drain: context deadline exceeded") || strings.Contains(logged, socket) {
		t.Fatalf("unexpected drain log: %s", logged)
	}
	waitForDrainTest(t, exited)
	if err := waitForDrainTest(t, requestDone); err == nil {
		t.Fatal("timed-out request retained its connection")
	}
	if _, err := os.Lstat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Unix socket remains after timeout: %v", err)
	}
}

func TestServeDrainReportsBindFailuresWithoutEndpoints(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	addr := listener.Addr().String()
	err = ServeTCP(t.Context(), addr, nil, logger)
	if !errors.Is(err, syscall.EADDRINUSE) || !strings.Contains(err.Error(), "tcp listener bind") || strings.Contains(err.Error(), addr) {
		t.Fatalf("unexpected TCP bind failure: %v", err)
	}

	socket := drainTestSocket(t) + strings.Repeat("x", 128)
	err = ServeUnix(t.Context(), socket, nil, logger)
	if err == nil || !strings.Contains(err.Error(), "unix listener bind") || strings.Contains(err.Error(), socket) {
		t.Fatalf("unexpected Unix bind failure: %v", err)
	}
}

type drainTestLogger struct {
	slog.Handler
	address chan<- string
}

func (l drainTestLogger) Handle(ctx context.Context, record slog.Record) error {
	record.Attrs(func(attr slog.Attr) bool {
		if attr.Key == "listen_addr" || attr.Key == "socket_path" {
			l.address <- attr.Value.String()
			return false
		}
		return true
	})
	return l.Handler.Handle(ctx, record)
}

func startDrainTestServer(t *testing.T, transport string, handler http.Handler) (*http.Client, string, context.CancelFunc, <-chan error, string) {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	address, done := make(chan string, 1), make(chan error, 1)
	logger := slog.New(drainTestLogger{Handler: slog.NewTextHandler(io.Discard, nil), address: address})
	var socket string
	serve := ServeTCP
	bind := "127.0.0.1:0"
	if transport == "unix" {
		serve = ServeUnix
		socket = drainTestSocket(t)
		bind = socket
	}
	go func() {
		defer close(done)
		done <- serve(ctx, bind, handler, logger)
	}()
	t.Cleanup(func() {
		stop()
		waitForDrainTest(t, done)
	})
	select {
	case addr := <-address:
		if socket != "" {
			addr = "unix"
		}
		return drainTestClient(t, socket), "http://" + addr, stop, done, socket
	case err := <-done:
		t.Fatalf("listener failed to start: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("listener did not start")
	}
	return nil, "", nil, nil, ""
}

func drainTestSocket(t *testing.T) string {
	t.Helper()
	// Keep the socket path inside the Unix address length on macOS.
	dir, err := os.MkdirTemp("/tmp", "loom-drain-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "s")
}

func drainTestClient(t *testing.T, socket string) *http.Client {
	t.Helper()
	transport := &http.Transport{}
	if socket != "" {
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}
	}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: 5 * time.Second}
}

func waitForDrainTest[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for drain test")
		var zero T
		return zero
	}
}
