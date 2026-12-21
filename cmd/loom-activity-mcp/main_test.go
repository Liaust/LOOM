package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"

	"loom.local/loom/internal/loommcp"
)

func TestRunRejectsArgumentsBeforeServing(t *testing.T) {
	var stderr bytes.Buffer
	code := run(t.Context(), []string{"--socket", "private-fixture"}, &stderr, func(context.Context) error {
		t.Fatal("argument reached the server")
		return nil
	})
	if code != 2 || !strings.Contains(stderr.String(), "no command-line arguments") ||
		strings.Contains(stderr.String(), "private-fixture") {
		t.Fatal("unexpected argument rejection")
	}
}

func TestRunRedactsStartupFailure(t *testing.T) {
	var stderr bytes.Buffer
	code := run(t.Context(), nil, &stderr, func(context.Context) error { return errors.New("private-fixture") })
	if code != 1 || stderr.String() != "loom-activity-mcp: Host Activity session unavailable.\n" {
		t.Fatal("unexpected startup diagnostic")
	}
}

func TestRunRejectsUnsupportedPlatformOrNonRoot(t *testing.T) {
	if runtime.GOOS == "linux" && os.Getuid() == 0 && os.Geteuid() == 0 {
		t.Skip("real and effective root on Linux would reach the system binding")
	}
	var stderr bytes.Buffer
	if code := run(t.Context(), nil, &stderr, loommcp.RunHostActivityStdio); code != 1 {
		t.Fatal("unauthorized invocation passed startup")
	}
}
