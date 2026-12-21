package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

func TestLauncherRejectsAllArgumentsWithoutEcho(t *testing.T) {
	var stderr bytes.Buffer
	code := run(t.Context(), []string{"--socket", "fixture-private"}, &stderr, func(context.Context) error {
		t.Fatal("argument reached the server")
		return nil
	})
	if code != 2 || stderr.Len() == 0 || strings.Contains(stderr.String(), "fixture-private") {
		t.Fatal("launcher did not reject and redact arguments")
	}
}

func TestLauncherRedactsStartupFailure(t *testing.T) {
	var stderr bytes.Buffer
	code := run(t.Context(), nil, &stderr, func(context.Context) error {
		return errors.New("fixture-private")
	})
	if code != 1 || stderr.String() != "loom-mcp: Activity session unavailable.\n" {
		t.Fatal("launcher exposed startup details or omitted the safe diagnostic")
	}
}
