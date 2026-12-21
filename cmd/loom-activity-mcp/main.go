// Command loom-activity-mcp exposes the standalone recorder over operator stdio.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"loom.local/loom/internal/loommcp"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stderr, loommcp.RunHostActivityStdio)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stderr io.Writer, serve func(context.Context) error) int {
	if len(args) != 0 {
		fmt.Fprintln(stderr, "loom-activity-mcp: no command-line arguments are supported.")
		return 2
	}
	if err := serve(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintln(stderr, "loom-activity-mcp: Host Activity session unavailable.")
		return 1
	}
	return 0
}
