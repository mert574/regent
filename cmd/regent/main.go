// Command regent starts and steers AI coding sessions through Rex.
//
// Usage:
//
//	regent start --host H --provider claude|codex --folder DIR [--kind worker] [--goal COND] BRIEF...
//	regent ls [-a]
//	regent hosts
//	regent read ID
//	regent send [--prompt NAME] ID [TEXT...]
//	regent stop ID...
//
// A session that regent started has its token in the REGENT_SENDER variable.
// A call with that variable set comes from that session. A call without it
// comes from the operator and counts as main.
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
	code := run(ctx, os.Args[1:], os.Getenv(senderEnv), os.Stdout, os.Stderr, func(rexBin string) control {
		return session.New(rexBin)
	})
	stop()
	os.Exit(code)
}
