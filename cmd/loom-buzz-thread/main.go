package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"loom.local/loom/internal/assignments/buzzthread"
)

const journalFile = "threads.db"

type receipt struct {
	Status string        `json:"status"`
	RootID string        `json:"root_id"`
	Claim  *claimReceipt `json:"claim,omitempty"`
}

type claimReceipt struct {
	ID                    uint64       `json:"id"`
	SuccessorAssignmentID string       `json:"successor_assignment_id"`
	Replies               []projection `json:"replies"`
}

func main() {
	// Report a closed stdout pipe as a failed archive read.
	signal.Ignore(syscall.SIGPIPE)
	_ = os.Stdin.SetReadDeadline(time.Now().Add(10 * time.Second))
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, in io.Reader, out, stderr io.Writer) int {
	if len(args) != 1 || args[0] != "inspect" {
		return fail(stderr, 2, "usage: loom-buzz-thread inspect")
	}
	binding, err := readBinding(in)
	if err != nil {
		return fail(stderr, 2, "invalid_input")
	}
	journal, err := buzzthread.OpenReadOnly(journalFile)
	if err != nil {
		return journalFailure(stderr, err)
	}
	claim, err := journal.InFlight(binding)
	closeErr := journal.Close()
	if err != nil {
		return journalFailure(stderr, err)
	}
	result := receipt{RootID: binding.RootID, Status: "idle"}
	if claim != nil {
		result.Status = "in_flight"
		result.Claim = privateClaim(claim)
	}
	if closeErr != nil || json.NewEncoder(out).Encode(result) != nil {
		return fail(stderr, 3, "receipt_unavailable")
	}
	return 0
}

func privateClaim(claim *buzzthread.Claim) *claimReceipt {
	replies := make([]projection, 0, len(claim.Replies))
	for _, reply := range claim.Replies {
		replies = append(replies, projection{
			ID: reply.ID, Pubkey: reply.PubKey, Content: reply.Content,
			CreatedAt: reply.CreatedAt, Milliseconds: reply.Milliseconds,
			Root: reply.Root, Parent: reply.Parent, Plain: reply.Plain,
		})
	}
	return &claimReceipt{ID: claim.ID, SuccessorAssignmentID: claim.SuccessorAssignmentID, Replies: replies}
}

func journalFailure(w io.Writer, err error) int {
	switch err {
	case buzzthread.ErrBinding:
		return fail(w, 1, "invalid_or_unknown_binding")
	case buzzthread.ErrPrivatePath:
		return fail(w, 1, "private_path_required")
	default:
		return fail(w, 1, "journal_unavailable")
	}
}

func fail(w io.Writer, code int, message string) int {
	fmt.Fprintln(w, "loom-buzz-thread:", message)
	return code
}
