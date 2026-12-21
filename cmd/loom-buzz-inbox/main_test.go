package main

import (
	"bytes"
	"testing"
)

func TestRunRejectsInvalidSignedHostBeforeProtectedOperation(t *testing.T) {
	for _, host := range []string{"", "https://private.example"} {
		t.Setenv("LOOM_BUZZ_SIGNED_HOST", host)
		var out, stderr bytes.Buffer
		got := run(t.Context(), []string{"verify"}, unreadInput{t}, &out, &stderr)
		if got != 2 || out.Len() != 0 || stderr.String() != "invalid LOOM_BUZZ_SIGNED_HOST\n" {
			t.Errorf("verify did not reject the host with a fixed diagnostic: exit=%d, stdout=%d, stderr=%d", got, out.Len(), stderr.Len())
		}
	}
}

type unreadInput struct{ t *testing.T }

func (in unreadInput) Read([]byte) (int, error) {
	in.t.Fatal("read protected stdin before validating the signed host")
	return 0, nil
}

func TestRunRejectsRetiredProvisioning(t *testing.T) {
	for _, action := range []string{"initialize", "provision"} {
		var out, stderr bytes.Buffer
		got := run(t.Context(), []string{action}, unreadInput{t}, &out, &stderr)
		if got != 2 || out.Len() != 0 || stderr.String() != "command: expected_verify\n" {
			t.Fatalf("%s reached retired provisioning: exit=%d, stdout=%d, stderr=%q", action, got, out.Len(), stderr.String())
		}
	}
}
