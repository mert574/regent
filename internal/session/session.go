// Package session starts Claude Code and Codex sessions inside Rex and steers
// them from the outside.
//
// Rex is a terminal multiplexer. Every session started here is one Rex session
// with one terminal block. The CLI runs in that block. A Control starts the
// CLI, types into it, reads its screen and state and kills it.
//
// The methods take the Rex server to talk to. An empty server means the Rex
// server on this machine.
//
// The CLI keeps the permission mode that is set up on its machine. This
// package passes no flag that changes it.
package session

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/mert574/regent/internal/rex"
)

// Provider names the CLI that runs in a session.
type Provider string

// The supported providers.
const (
	Claude Provider = "claude" // Claude Code
	Codex  Provider = "codex"  // Codex CLI
)

// ParseProvider turns the name "claude" or "codex" into a Provider. Any other
// name is an error.
func ParseProvider(s string) (Provider, error) {
	switch p := Provider(s); p {
	case Claude, Codex:
		return p, nil
	}
	return "", fmt.Errorf("unknown provider %q, want claude or codex", s)
}

// The values of Status.State.
const (
	StateStarting = "starting" // the CLI has not reported a state yet
	StateIdle     = "idle"     // the CLI waits for input
	StateWorking  = "working"  // the CLI works on a message
	StateDone     = "done"     // the CLI finished its work on a message
	StateBlocked  = "blocked"  // the CLI waits for an answer to a prompt
	StateError    = "error"    // the CLI reported an error
	StateGone     = "gone"     // the terminal block no longer exists
)

// Status says what a session is doing.
type Status struct {
	// State is one of the State constants.
	State string
	// BlockedKind says what the CLI waits for when State is StateBlocked. It
	// is "permission", "question" or "auth". In every other state it is empty.
	BlockedKind string
	// BlockedID is the id Rex gives to the prompt the CLI waits at, for
	// example "startup/hooks". Some prompts have no id.
	BlockedID string
}

// StartRequest describes the session that Start makes.
type StartRequest struct {
	// Server is the Rex server to start the session on.
	Server string
	// Label is the name of the new Rex session.
	Label string
	// Folder is the working directory of the CLI. Start tells Codex to trust
	// it.
	Folder string
	// Provider is the CLI to run.
	Provider Provider
	// Prompt is the first message for the CLI. With an empty Prompt the CLI
	// starts and waits for input. A Prompt that starts with "-" or has only
	// one word is refused, because the CLI would read it as a flag or as a
	// subcommand.
	Prompt string
}

// Started is the result of Start.
type Started struct {
	// RexSession is the id of the Rex session. Pass it to Stop.
	RexSession string
	// RexBlock is the id of the terminal block the CLI runs in. Pass it to
	// Send, Status and Transcript.
	RexBlock string
	// CLISessionID is the id the CLI itself knows the session by. Claude gets
	// a new one from Start. Codex takes no id at start, so for Codex it is
	// empty.
	CLISessionID string
	// Status is the state of the session at the time Start returned.
	Status Status
	// Actions lists the startup prompts that Start answered, with one short
	// line for each answer.
	Actions []string
}

const (
	pollInterval    = 500 * time.Millisecond
	startTimeout    = 30 * time.Second
	redrawDelay     = 300 * time.Millisecond
	maxPromptReads  = 8
	promptLines     = 15
	codexEnterDelay = 2 * time.Second
	killTimeout     = 10 * time.Second
)

// startupPrompt is a prompt that Start answers on its own.
type startupPrompt struct {
	title  string // text that must also be on the screen, empty for none
	choice string // the line to pick
	action string // the line for Started.Actions
}

// The key is the id of the blocked record. Claude gives its trust prompt no id.
var startupPrompts = map[string]startupPrompt{
	"startup/hooks": {choice: "Trust all and continue", action: "trusted the Codex hooks"},
	"startup/trust": {choice: "Trust and continue", action: "trusted the folder"},
	"":              {title: "Trust this folder?", choice: "Yes, I trust this folder", action: "trusted the folder"},
}

// Control starts and steers sessions. Create one with New.
//
// A Control keeps nothing about the sessions it started. One Control can serve
// any number of sessions and its methods can be called at the same time from
// several goroutines.
type Control struct {
	rex   *rex.Client
	sleep func(ctx context.Context, d time.Duration) error
}

// New returns a Control that runs the rex binary at rexBin. The value is a
// path or a name on PATH.
func New(rexBin string) *Control {
	return &Control{rex: rex.New(rexBin), sleep: sleep}
}

// Start runs the CLI of req.Provider in a new Rex session and waits until the
// CLI is up.
//
// Claude runs without its question dialog, so it asks its questions as plain
// text. Codex is told to trust req.Folder for this run. That saves nothing on
// the machine.
//
// Start waits up to 30 seconds for the CLI to report a state. In that time it
// answers three startup prompts. They are the prompt of Claude that asks to
// trust the folder, the same prompt of Codex and the Codex prompt about hooks.
// On each of them Start picks the choice that trusts. It answers a prompt at
// most once and adds a line to Started.Actions for every answer. Start leaves
// any other prompt alone and returns with the state "blocked".
//
// If the CLI reports nothing in time, Start returns the state "starting" with
// no error. The session keeps running and Status shows how it goes on.
//
// If Start fails, it kills the Rex session it made before it returns. The
// error names that session. When the kill fails too, the error says so.
func (c *Control) Start(ctx context.Context, req StartRequest) (Started, error) {
	switch {
	case strings.HasPrefix(req.Prompt, "-"):
		return Started{}, errors.New(`prompt must not start with "-", because the CLI would read it as a flag`)
	case req.Prompt != "" && !strings.ContainsFunc(req.Prompt, unicode.IsSpace):
		return Started{}, errors.New("prompt must have more than one word, because the CLI would read one word as a subcommand")
	}
	var command []string
	var cliSessionID string
	switch req.Provider {
	case Claude:
		cliSessionID = newUUID()
		// --disallowedTools takes every argument up to the next flag, so it must not be the last flag before the prompt.
		command = []string{"claude", "--disallowedTools", "AskUserQuestion", "--session-id", cliSessionID}
	case Codex:
		// The folder is a TOML string. Codex still asks when it is not the real path.
		folder := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(req.Folder)
		command = []string{"codex", "-c", `projects={"` + folder + `"={trust_level="trusted"}}`}
	default:
		return Started{}, fmt.Errorf("unknown provider %q, want claude or codex", req.Provider)
	}
	if req.Prompt != "" {
		command = append(command, req.Prompt)
	}

	// The kill has to run when ctx is cancelled too.
	kill := func(rexSession string) error {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), killTimeout)
		defer cancel()
		if err := c.Stop(ctx, req.Server, rexSession); err != nil {
			return fmt.Errorf("killing Rex session %s: %w", rexSession, err)
		}
		return nil
	}

	created, err := c.rex.NewSession(ctx, req.Server, req.Label, req.Folder, command)
	if err != nil {
		// Rex may have made the session before the call failed.
		return Started{}, errors.Join(err, kill(req.Label))
	}
	status, actions, err := c.waitForStart(ctx, req.Server, created.Block)
	if err != nil {
		err = fmt.Errorf("%s did not start in Rex session %s (%s): %w", req.Provider, req.Label, created.ID, err)
		return Started{}, errors.Join(err, kill(created.ID))
	}
	return Started{RexSession: created.ID, RexBlock: created.Block, CLISessionID: cliSessionID, Status: status, Actions: actions}, nil
}

// waitForStart polls until the CLI is past its startup prompts.
func (c *Control) waitForStart(ctx context.Context, server, block string) (Status, []string, error) {
	var actions []string
	answered := map[string]bool{}
	for waited := time.Duration(0); ; waited += pollInterval {
		records, err := c.rex.ProgramStatus(ctx, server, block)
		if errors.Is(err, rex.ErrNotFound) {
			return Status{}, nil, fmt.Errorf("the CLI exited right after start: %w", err)
		}
		if err != nil {
			return Status{}, nil, err
		}
		status := pickStatus(records)
		switch {
		case status.State == StateStarting:
		case status.State != StateBlocked:
			return status, actions, nil
		// Rex can still report the old record for a moment after the answer.
		case !answered[status.BlockedID]:
			prompt, known := startupPrompts[status.BlockedID]
			if !known {
				return status, actions, nil
			}
			chosen, err := c.choose(ctx, server, block, prompt)
			if err != nil {
				return Status{}, nil, err
			}
			if !chosen {
				return status, actions, nil
			}
			answered[status.BlockedID] = true
			actions = append(actions, prompt.action)
		}
		if waited >= startTimeout {
			return status, actions, nil
		}
		if err := c.sleep(ctx, pollInterval); err != nil {
			return Status{}, nil, err
		}
	}
}

// choose answers a startup prompt. It moves the cursor down to the wanted
// choice and presses Enter. It reports false when the screen is not that
// prompt or the cursor never gets to the choice.
//
// A key typed at the wrong prompt changes settings on that machine, so every
// key is sent only after the screen was read.
func (c *Control) choose(ctx context.Context, server, block string, p startupPrompt) (bool, error) {
	pressedAt := ""
	for range maxPromptReads {
		screen, err := c.rex.Capture(ctx, server, block)
		if err != nil {
			return false, err
		}
		// The capture holds the scrollback too and an old prompt can be in it.
		lines := strings.Split(strings.TrimRight(screen, "\n"), "\n")
		lines = lines[max(0, len(lines)-promptLines):]
		if tail := strings.Join(lines, "\n"); !strings.Contains(tail, p.title) || !strings.Contains(tail, p.choice) {
			return false, nil
		}
		cursor := ""
		for _, line := range lines {
			if line = strings.TrimSpace(line); strings.HasPrefix(line, "›") || strings.HasPrefix(line, "❯") {
				cursor = line
			}
		}
		switch {
		case strings.Contains(cursor, p.choice):
			return true, c.rex.SendKey(ctx, server, block, "enter")
		// A slow screen still shows the cursor on the old line. A second
		// press would then move it one line too far.
		case cursor != pressedAt:
			if err := c.rex.SendKey(ctx, server, block, "down"); err != nil {
				return false, err
			}
			pressedAt = cursor
		}
		if err := c.sleep(ctx, redrawDelay); err != nil {
			return false, err
		}
	}
	return false, nil
}

// Send types text into the CLI in block and presses Enter, so the CLI gets it
// as one message. Text with more than one line is sent as a paste. That keeps
// a line break from sending the first lines early.
//
// The provider must be the one the session was started with, because Codex
// needs a short wait before Enter.
//
// Send does not look at the state of the session. Text sent to a blocked
// session goes to the prompt the CLI waits at.
func (c *Control) Send(ctx context.Context, server, block string, provider Provider, text string) error {
	if text == "" {
		return errors.New("text is empty")
	}
	// Without bracketed paste a newline can submit the text early.
	if strings.Contains(text, "\n") {
		text = "\x1b[200~" + text + "\x1b[201~"
	}
	if err := c.rex.Send(ctx, server, block, text); err != nil {
		return err
	}
	// Codex ignores an Enter that comes right after the text.
	if provider == Codex {
		if err := c.sleep(ctx, codexEnterDelay); err != nil {
			return err
		}
	}
	return c.rex.SendKey(ctx, server, block, "enter")
}

// Status reports what the session in block is doing. When the block no longer
// exists, Status returns the state "gone" with no error. An error means that
// Rex could not be asked, for example because the server is not reachable.
//
// Rex can hold more than one status record for a block. A blocked record wins
// over the others. Without one, the newest record wins.
func (c *Control) Status(ctx context.Context, server, block string) (Status, error) {
	records, err := c.rex.ProgramStatus(ctx, server, block)
	if errors.Is(err, rex.ErrNotFound) {
		return Status{State: StateGone}, nil
	}
	if err != nil {
		return Status{}, err
	}
	return pickStatus(records), nil
}

// Transcript returns the screen of the session in block as plain text, with
// everything that has scrolled off the top.
func (c *Control) Transcript(ctx context.Context, server, block string) (string, error) {
	return c.rex.Capture(ctx, server, block)
}

// Stop kills the Rex session and the CLI in it. Stopping a session that is
// already gone is not an error.
func (c *Control) Stop(ctx context.Context, server, rexSession string) error {
	err := c.rex.Kill(ctx, server, rexSession)
	if errors.Is(err, rex.ErrNotFound) {
		return nil
	}
	return err
}

func pickStatus(records []rex.Record) Status {
	if len(records) == 0 {
		return Status{State: StateStarting}
	}
	best := records[0]
	for _, r := range records[1:] {
		blocked, bestBlocked := r.State == StateBlocked, best.State == StateBlocked
		if blocked && !bestBlocked || blocked == bestBlocked && r.UpdatedAt.After(best.UpdatedAt) {
			best = r
		}
	}
	if best.State != StateBlocked {
		return Status{State: best.State}
	}
	return Status{State: StateBlocked, BlockedKind: best.Kind, BlockedID: best.ID}
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func newUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
