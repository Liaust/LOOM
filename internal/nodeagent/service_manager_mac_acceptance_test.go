//go:build darwin

package nodeagent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"loom.local/loom/internal/capabilities"
	"loom.local/loom/internal/communication"
	"loom.local/loom/internal/routing"
)

func TestDisposableMacNativeServiceLifecycle(t *testing.T) {
	if os.Getenv("LOOM_RUN_SERVICE_MAC_ACCEPTANCE") != "1" {
		t.Skip("set LOOM_RUN_SERVICE_MAC_ACCEPTANCE=1 to run disposable launchd acceptance")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	root := t.TempDir()
	acceptanceRoot := filepath.Join(root, ".loom-acceptance", "service-registry")
	if err := os.MkdirAll(acceptanceRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	label := fmt.Sprintf("local.loom.service-registry-%d", os.Getpid())
	binaryPath := filepath.Join(acceptanceRoot, label)
	pidPath := filepath.Join(acceptanceRoot, "fixture.pid")
	logPath := filepath.Join(acceptanceRoot, "fixture.log")
	plistPath := filepath.Join(acceptanceRoot, label+".plist")
	sentinelPath := filepath.Join(acceptanceRoot, "unrelated.keep")
	port := freeLoopbackPort(t)

	runAcceptanceCommand(t, ctx, filepath.Join("..", ".."), "go", "build", "-o", binaryPath, "./cmd/loom-service-fixture")
	writeAcceptanceFile(t, sentinelPath, "native lifecycle fixture sentinel\n")
	writeAcceptanceFile(t, plistPath, launchAgentPlist(label, binaryPath, pidPath, logPath, port))

	domain := fmt.Sprintf("gui/%d", os.Getuid())
	target := domain + "/" + label
	runAcceptanceCommand(t, ctx, "", "/bin/launchctl", "bootstrap", domain, plistPath)
	cleaned := false
	t.Cleanup(func() {
		if !cleaned {
			_ = exec.Command("/bin/launchctl", "bootout", target).Run()
		}
	})
	firstPID := waitFixtureHealthy(t, ctx, port, pidPath, 0)

	runAcceptanceCommand(t, ctx, "", "/bin/launchctl", "print", target)
	runAcceptanceCommand(t, ctx, "", "/bin/launchctl", "kickstart", "-k", target)
	restartedPID := waitFixtureHealthy(t, ctx, port, pidPath, firstPID)
	waitProcessExit(t, firstPID)

	address := "macbook@fixture.service.stop"
	snapshot := routing.RemoteDispatchPayload{
		RouteID: "route_fixture", CapabilityCallID: "capability_call_fixture", CapabilityAddress: address, Operation: "capability:" + address,
		RuntimeBinding: &routing.RuntimeBindingSnapshot{RuntimeKind: capabilities.RuntimeKindServiceManager,
			Status: capabilities.RuntimeBindingStatusActive, RuntimeConfigJSON: json.RawMessage(`{"allowlist_key":"fixture","operation":"stop"}`)},
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	result, err := buildCapabilityResultInput(ctx, Config{NodeKey: "macbook"}, State{NodeID: "node_fixture"}, Store{}, communication.Message{PayloadJSON: raw})
	if err != nil || result.Payload.ErrorCode != retiredServiceOperationCode {
		t.Fatalf("old service action was not refused: %+v, %v", result.Payload, err)
	}
	if got := waitFixtureHealthy(t, ctx, port, pidPath, 0); got != restartedPID {
		t.Fatalf("old dispatch changed native process: %d != %d", got, restartedPID)
	}
	if _, err := os.Stat(sentinelPath); err != nil {
		t.Fatal(err)
	}

	runAcceptanceCommand(t, ctx, "", "/bin/launchctl", "bootout", target)
	cleaned = true
	waitProcessExit(t, restartedPID)
	if output, err := exec.Command("/bin/launchctl", "print", target).CombinedOutput(); err == nil {
		t.Fatalf("launch agent remained loaded: %s", output)
	}
	if err := os.RemoveAll(acceptanceRoot); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(acceptanceRoot); !os.IsNotExist(err) {
		t.Fatalf("fixture state remained after cleanup: %v", err)
	}
}

func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

func waitFixtureHealthy(t *testing.T, ctx context.Context, port int, pidPath string, previousPID int) int {
	t.Helper()
	url := fmt.Sprintf("http://127.0.0.1:%d/health", port)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		pid, err := readPIDIfPresent(pidPath)
		if err == nil && pid != 0 && pid != previousPID {
			request, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
			response, requestErr := http.DefaultClient.Do(request)
			if requestErr == nil {
				_, _ = io.Copy(io.Discard, response.Body)
				response.Body.Close()
				if response.StatusCode == http.StatusOK {
					return pid
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("fixture did not become healthy on port %d", port)
	return 0
}

func waitProcessExit(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err == syscall.ESRCH {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("process %d did not exit", pid)
}

func readPIDIfPresent(path string) (int, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(raw)))
}

func runAcceptanceCommand(t *testing.T, ctx context.Context, dir, name string, args ...string) {
	t.Helper()
	command := exec.CommandContext(ctx, name, args...)
	if dir != "" {
		command.Dir = dir
	}
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, output)
	}
}

func writeAcceptanceFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func launchAgentPlist(label, binaryPath, pidPath, logPath string, port int) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>%s</string><string>--listen</string><string>127.0.0.1:%d</string><string>--pid-file</string><string>%s</string><string>--log-file</string><string>%s</string></array>
<key>RunAtLoad</key><true/><key>KeepAlive</key><false/>
</dict></plist>
`, label, binaryPath, port, pidPath, logPath)
}
