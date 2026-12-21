package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"loom.local/loom/internal/assignments/buzztransport"
)

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) int {
	if len(args) != 1 || args[0] != "verify" {
		fmt.Fprintln(stderr, "command: expected_verify")
		return 2
	}
	var origin buzztransport.InboxOrigin
	if host, set := os.LookupEnv("LOOM_BUZZ_SIGNED_HOST"); set {
		var err error
		origin, err = buzztransport.NewInboxOrigin(host)
		if err != nil {
			fmt.Fprintln(stderr, "invalid LOOM_BUZZ_SIGNED_HOST")
			return 2
		}
	}
	if err := origin.VerifyInbox(ctx, in); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if _, err := fmt.Fprintln(out, `{"ok":true,"private":true,"members":2}`); err != nil {
		fmt.Fprintln(stderr, "output: write_failed")
		return 1
	}
	return 0
}
