package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"loom.local/loom/internal/assignments/buzztransport"
)

func main() {
	// The protected caller closes stdin after the JSON object. Set a deadline
	// on descriptors that support one.
	_ = os.Stdin.SetReadDeadline(time.Now().Add(10 * time.Second))
	os.Exit(run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) int {
	if len(args) != 1 || (args[0] != "read" && args[0] != "thread") {
		fmt.Fprintln(stderr, "usage: loom-buzz-read {read|thread}")
		return 2
	}
	var origin buzztransport.InboxOrigin
	if host, set := os.LookupEnv("LOOM_BUZZ_SIGNED_HOST"); set {
		var err error
		origin, err = buzztransport.NewInboxOrigin(host)
		if err != nil {
			fmt.Fprintln(stderr, "loom-buzz-read: invalid LOOM_BUZZ_SIGNED_HOST")
			return 2
		}
	}
	err := origin.RunMailbox(ctx, args[0], in, out)
	if err == nil {
		return 0
	}
	fmt.Fprintln(stderr, "loom-buzz-read:", err)
	switch {
	case errors.Is(err, buzztransport.ErrMailboxInput):
		return 2
	case errors.Is(err, buzztransport.ErrMailboxOutput):
		return 3
	default:
		return 1
	}
}
