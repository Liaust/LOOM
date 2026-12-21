package main

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"go.etcd.io/bbolt"
)

func TestInspectExistingJournal(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Chmod(".", 0700); err != nil {
		t.Fatal(err)
	}
	binding := bindingInput{
		RootID: strings.Repeat("1", 64), Channel: "12345678-4321-1234-4321-123456789abc",
		HumanPubkey: strings.Repeat("2", 64), ServicePubkey: strings.Repeat("3", 64),
		BoxID: "box_synthetic", AssignmentID: "assignment_fixture",
	}
	input, err := json.Marshal(map[string]bindingInput{"binding": binding})
	if err != nil {
		t.Fatal(err)
	}
	var out, diagnostics bytes.Buffer
	if code := run([]string{"inspect"}, bytes.NewReader(input), &out, &diagnostics); code != 1 || out.Len() != 0 {
		t.Fatalf("inspect unexpectedly opened a missing journal: %d", code)
	}
	if _, err := os.Stat(journalFile); !os.IsNotExist(err) {
		t.Fatalf("inspect created a journal: %v", err)
	}
	seedArchivedClaim(t, binding)
	before, err := os.ReadFile(journalFile)
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	diagnostics.Reset()
	if code := run([]string{"inspect"}, bytes.NewReader(input), &out, &diagnostics); code != 0 {
		t.Fatalf("inspect returned %d: %s", code, diagnostics.String())
	}
	var got receipt
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status != "in_flight" || got.RootID != binding.RootID || got.Claim == nil || got.Claim.ID != 2 ||
		got.Claim.SuccessorAssignmentID != "assignment_archived" || len(got.Claim.Replies) != 1 ||
		got.Claim.Replies[0].Content != "Synthetic unresolved reply" {
		t.Fatalf("unexpected archived receipt: %+v", got)
	}
	binding.AssignmentID = "assignment_unrelated"
	input, err = json.Marshal(map[string]bindingInput{"binding": binding})
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	diagnostics.Reset()
	if code := run([]string{"inspect"}, bytes.NewReader(input), &out, &diagnostics); code != 1 || out.Len() != 0 ||
		diagnostics.String() != "loom-buzz-thread: invalid_or_unknown_binding\n" {
		t.Fatalf("inspect exposed a different assignment's archive: %d, %d, %q", code, out.Len(), diagnostics.String())
	}
	after, err := os.ReadFile(journalFile)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("inspect modified the journal: %v", err)
	}
}

func seedArchivedClaim(t *testing.T, binding bindingInput) {
	t.Helper()
	db, err := bbolt.Open(journalFile, 0600, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = db.Update(func(tx *bbolt.Tx) error {
		bucket, err := tx.CreateBucket([]byte("buzz-thread-journal-v1"))
		if err != nil {
			return err
		}
		// Use the original Bolt record fields so this test reads older journals.
		thread, err := json.Marshal(map[string]any{
			"Binding": map[string]string{
				"RootID": binding.RootID, "Channel": binding.Channel, "HumanPubKey": binding.HumanPubkey,
				"ServicePubKey": binding.ServicePubkey, "BoxID": binding.BoxID, "AssignmentID": binding.AssignmentID,
			},
			"Seen": map[string]any{binding.RootID: map[string]string{"Digest": strings.Repeat("4", 64)}},
			"Active": map[string]any{
				"ID": 2, "SuccessorAssignmentID": "assignment_archived",
				"Replies": []map[string]any{{"ID": strings.Repeat("5", 64), "Content": "Synthetic unresolved reply", "Parent": binding.RootID}},
			},
		})
		if err != nil {
			return err
		}
		return bucket.Put([]byte(binding.RootID), thread)
	})
	closeErr := db.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("seed archived journal: %v, %v", err, closeErr)
	}
}

func TestInspectRejectsRetiredActions(t *testing.T) {
	for _, action := range []string{"bind", "preview", "claim", "claim-prefix", "mark-bound", "finish"} {
		var out, diagnostics bytes.Buffer
		code := run([]string{action}, refusedInput{t}, &out, &diagnostics)
		if code != 2 || out.Len() != 0 || diagnostics.String() != "loom-buzz-thread: usage: loom-buzz-thread inspect\n" {
			t.Fatalf("retired action %s reached the journal: %d, %q", action, code, diagnostics.String())
		}
	}
}

type refusedInput struct{ t *testing.T }

func (r refusedInput) Read([]byte) (int, error) {
	r.t.Fatal("retired journal action read from stdin")
	return 0, nil
}
