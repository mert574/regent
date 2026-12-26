// Command regent starts and steers AI coding sessions through Rex.
//
// Usage:
//
//	regent start --host H --provider claude|codex --folder DIR [--kind worker] [--goal COND] [--model NAME] BRIEF...
//	regent ls [-a]
//	regent hosts
//	regent read ID
//	regent send [--prompt NAME] ID [TEXT...]
//	regent stop ID...
//	regent notify [--session ID] [--option TEXT]... TEXT...
//	regent bridge
//	regent orchestrator
//	regent watch [--every 10s]
//	regent drive ID
//	regent job add --cron SPEC [--host H] --provider claude|codex --folder DIR --prompt NAME JOB
//	regent job ls
//	regent job rm JOB...
//	regent job run JOB
//	regent job tick
//
// A job starts a session with a named prompt at the times of its cron spec.
// A timer has to run "regent job tick" every minute, because that command
// starts the jobs. Only main can add, remove and run jobs.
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
	}, openTelegram)
	stop()
	os.Exit(code)
}
