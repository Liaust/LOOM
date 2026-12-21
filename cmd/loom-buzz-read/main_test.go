package main

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
)

func TestRunRejectsArgumentsAndInputWithoutEchoingThem(t *testing.T) {
	t.Setenv("LOOM_BUZZ_SIGNED_HOST", "")
	if err := os.Unsetenv("LOOM_BUZZ_SIGNED_HOST"); err != nil {
		t.Fatal(err)
	}
	const private = "synthetic-private-input"
	for _, tc := range []struct {
		args []string
		in   string
		want string
	}{
		{nil, "", "usage: loom-buzz-read {read|thread}\n"},
		{[]string{"reply", private}, "", "usage: loom-buzz-read {read|thread}\n"},
		{[]string{"read"}, strings.Repeat(private, 4096), "loom-buzz-read: invalid mailbox input\n"},
		{[]string{"thread"}, "{}", "loom-buzz-read: invalid mailbox input\n"},
	} {
		var out, stderr bytes.Buffer
		got := run(context.Background(), tc.args, strings.NewReader(tc.in), &out, &stderr)
		if got != 2 || out.Len() != 0 || stderr.String() != tc.want {
			t.Errorf("expected a redacted diagnostic: exit=%d stdout=%d stderr=%d", got, out.Len(), stderr.Len())
		}
	}
}

func TestRunRejectsInvalidSignedHostBeforeStdin(t *testing.T) {
	for _, host := range []string{"", "private.example:443"} {
		t.Setenv("LOOM_BUZZ_SIGNED_HOST", host)
		for _, action := range []string{"read", "thread"} {
			var out, stderr bytes.Buffer
			got := run(context.Background(), []string{action}, unreadInput{t}, &out, &stderr)
			if got != 2 || out.Len() != 0 || stderr.String() != "loom-buzz-read: invalid LOOM_BUZZ_SIGNED_HOST\n" {
				t.Errorf("%s did not reject the host with a fixed diagnostic: exit=%d", action, got)
			}
		}
	}
}

type unreadInput struct{ t *testing.T }

func (in unreadInput) Read([]byte) (int, error) {
	in.t.Fatal("read protected stdin before validating the signed host")
	return 0, nil
}

func TestRunRejectsRetiredWritesBeforeStdin(t *testing.T) {
	for _, action := range []string{"reply", "notify", "plan-reply", "plan-notify"} {
		var out, stderr bytes.Buffer
		got := run(t.Context(), []string{action}, unreadInput{t}, &out, &stderr)
		if got != 2 || out.Len() != 0 || stderr.String() != "usage: loom-buzz-read {read|thread}\n" {
			t.Fatalf("%s did not reject the retired action: exit=%d, stdout=%d, stderr=%q", action, got, out.Len(), stderr.String())
		}
	}
}
