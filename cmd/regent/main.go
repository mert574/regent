// Command regent starts and steers AI coding sessions through Rex.
//
// Usage:
//
//	regent start --host H --provider claude|codex --folder DIR [--kind worker] [--parent ID] PROMPT...
//	regent ls [-a]
//	regent send ID TEXT...
//	regent stop ID...
//
// The README has the config file format and an example for each command.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/mert574/regent/internal/session"
)

func main() {
	// A cron timeout sends SIGTERM and a closed ssh sends SIGHUP.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr, func(rexBin string) control {
		return session.New(rexBin)
	})
	stop()
	os.Exit(code)
}
