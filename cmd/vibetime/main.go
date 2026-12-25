// Command vibetime is the local time-tracking agent and harness hook entrypoint.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/IzieStratt/vibetime/internal/cli"
)

// version is set at release time: -ldflags "-X main.version={{.Version}}".
var version = "dev"

func main() {
	cli.Version = version
	// Ctrl-C, or SIGTERM from a service manager, cancels the context so `serve` stops its
	// HTTP server and closes the database cleanly instead of being killed mid-write.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli.RunContext(ctx, os.Args[1:], os.Stdin, os.Stderr)
	stop()
	os.Exit(code)
}
