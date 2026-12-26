// Package session starts Claude Code and Codex sessions inside Rex and steers
// them from the outside.
//
// Rex is a terminal multiplexer. Every session started here is one terminal
// block in a Rex session of its own or in a new tab of a Rex session that
// already runs. The CLI runs in that block. A Control starts the
// CLI, types into it, reads its screen, its state and its last answer and
// kills it.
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
	// UpdatedAt is the time the CLI last reported its state. A second turn
	// that ends in the same state has a new UpdatedAt. It is zero before
	// the first report.
	UpdatedAt time.Time
}

// StartRequest describes the session that Create makes.
type StartRequest struct {
	// Server is the Rex server to start the session on.
	Server string
	// UniqueLabel is a label that no other Rex session or window on the
	// server has, like "regent-abc123". Create makes the session or tab
	// with this label and renames it once Rex reports that it runs. When
	// the start fails, Create closes what has this label, so it never
	// touches another session.
	UniqueLabel string
	// Label is the label the Rex session gets once it runs. It is not used
	// when the CLI opens as a tab in ParentSession.
	Label string
	// Window is the label of the window the CLI runs in. For a tab it is
	// the label of the tab.
	Window string
	// ParentSession is the id of a Rex session on Server. When it is set,
	// the CLI opens as a new tab in that session, and the tab does not take
	// the keyboard from the window the user types in. When that session no
	// longer exists, Create makes a new session as if ParentSession were
	// empty.
	ParentSession string
	// Folder is the working directory of the CLI. Create tells Codex to trust
	// it.
	Folder string
	// Provider is the CLI to run.
	Provider Provider
	// Model is the model the CLI runs, like "opus" for Claude. It goes to
	// the CLI unchanged. Empty means the default model of the CLI.
	Model string
	// Prompt is the first message for the CLI. With an empty Prompt the CLI
	// starts and waits for input. A Prompt that starts with "-" or has only
	// one word is refused, because the CLI would read it as a flag or as a
	// subcommand.
	Prompt string
	// Env holds variables to add to the environment of the CLI. Rex saves
	// them with the session.
	Env map[string]string
}

// Created is the result of Create.
type Created struct {
	// RexSession is the id of the Rex session. For a tab it is the id of
	// the parent session. Pass it to Stop.
	RexSession string
	// RexWindow is the id of the tab the CLI runs in when Create opened one
	// in StartRequest.ParentSession. It is empty when the CLI has a Rex
	// session of its own. Pass it to Stop.
	RexWindow string
	// RexBlock is the id of the terminal block the CLI runs in. Pass it to
	// AwaitReady, Send, Status and Transcript.
	RexBlock string
	// CLISessionID is the id the CLI itself knows the session by. Claude gets
	// a new one from Create. Codex makes its own id later, so for Codex it
	// is empty. LastAnswer finds it.
	CLISessionID string
	// LabelErr is the error of the rename to StartRequest.Label or
	// StartRequest.Window. The session or tab then keeps
	// StartRequest.UniqueLabel. The CLI runs either way.
	LabelErr error
}

// ReadRequest names the session that LastAnswer reads.
type ReadRequest struct {
	// Server is the Rex server the session runs on.
	Server string
	// Provider is the CLI of the session.
	Provider Provider
	// CLISessionID is the id from Created or from an earlier Answer. It can
	// be empty for a Codex session. LastAnswer then finds the session by
	// Folder and StartedAt.
	CLISessionID string
	// Folder is the working directory the session was started in.
	Folder string
	// StartedAt is the time the session was started.
	StartedAt time.Time
	// TakenIDs are the CLI session ids that other sessions already have. A
	// search by Folder and StartedAt skips their transcripts, so two Codex
	// sessions that start in one folder at the same time are not mixed up.
	TakenIDs []string
	// AwaitEnd is how long LastAnswer waits for the transcript to show the
	// end of the last turn. Rex can report a session done a moment before the
	// CLI writes its last lines, so a read right then can see an answer from
	// the middle of the turn. Set it when Rex reports the session done. Zero
	// reads the transcript once.
	AwaitEnd time.Duration
}

// Answer is the result of LastAnswer.
type Answer struct {
	// Text is the last answer of the CLI.
	Text string
	// CLISessionID is the id the CLI knows the session by. Save it and pass it
	// in the next ReadRequest.
	CLISessionID string
	// Prompts are the messages that were typed into the CLI, oldest first.
	// The first message of the session is one of them. What the CLI adds on
	// its own is left out, like tool results, notes about the folder, the
	// output of commands and the message that keeps a Claude goal going.
	// Claude also leaves out a typed command like /goal. Codex saves it as
	// a plain message, so for Codex it is a prompt.
	Prompts []Prompt
}

// Prompt is one message that was typed into a CLI.
type Prompt struct {
	// Text is the message as the CLI saved it.
	Text string
	// At is the time the CLI saved it, by the clock of its machine.
	At time.Time
}

// ErrNoAnswer is returned by LastAnswer when the session has no answer yet.
var ErrNoAnswer = errors.New("session has not answered yet")

// ErrInputBusy is returned by Send when the input line of the CLI holds text
// or is not on the screen. Send then typed nothing.
var ErrInputBusy = errors.New("the input line of the session has text or is not on the screen, so nothing was sent")

// ErrTypedNotSent is returned by Send when the text went into the input line
// but Send did not press Enter, or does not know if the Enter arrived. The
// user changed the line before Enter, or a call to Rex failed after the text
// went in. The text may still be in the line. Do not send it again.
var ErrTypedNotSent = errors.New("the message was typed into the input line of the session but not sent")

// The markers around a bracketed paste.
const (
	pasteStart = "\x1b[200~"
	pasteEnd   = "\x1b[201~"
)

const (
	pollInterval    = 500 * time.Millisecond
	startTimeout    = 30 * time.Second
	redrawDelay     = 300 * time.Millisecond
	maxPromptReads  = 8
	promptLines     = 15
	codexEnterDelay = 2 * time.Second
	killTimeout     = 10 * time.Second
)

// startupPrompt is a prompt that AwaitReady answers on its own.
type startupPrompt struct {
	title  string // text that must also be on the screen, empty for none
	choice string // the line to pick
	action string // the line AwaitReady returns for the answer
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

// Create runs the CLI of req.Provider in a new Rex session, or in a new tab
// of req.ParentSession, and returns at once. The CLI is still starting at
// that point. Call AwaitReady next.
//
// Claude runs without its question dialog, so it asks its questions as plain
// text. Codex is told to trust req.Folder for this run and to skip its update
// check. That saves nothing on the machine.
//
// When Rex reports a failure, the session or the tab may exist anyway. Create
// then makes one try to close what has req.UniqueLabel.
func (c *Control) Create(ctx context.Context, req StartRequest) (Created, error) {
	switch {
	case strings.HasPrefix(req.Prompt, "-"):
		return Created{}, errors.New(`prompt must not start with "-", because the CLI would read it as a flag`)
	case req.Prompt != "" && !strings.ContainsFunc(req.Prompt, unicode.IsSpace):
		return Created{}, errors.New("prompt must have more than one word, because the CLI would read one word as a subcommand")
	}
	var command []string
	var cliSessionID string
	switch req.Provider {
	case Claude:
		cliSessionID = newUUID()
		// --disallowedTools takes every argument up to the next flag, so it must not be the last flag before the prompt.
		command = []string{"claude", "--disallowedTools", "AskUserQuestion", "--session-id", cliSessionID}
		if req.Model != "" {
			command = append(command, "--model", req.Model)
		}
	case Codex:
		// The folder is a TOML string. Codex still asks when it is not the real path.
		folder := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(req.Folder)
		command = []string{"codex", "-c", `projects={"` + folder + `"={trust_level="trusted"}}`, "-c", "check_for_update_on_startup=false"}
		if req.Model != "" {
			command = append(command, "-m", req.Model)
		}
	default:
		return Created{}, fmt.Errorf("unknown provider %q, want claude or codex", req.Provider)
	}
	if req.Prompt != "" {
		command = append(command, req.Prompt)
	}

	if req.ParentSession != "" {
		created, err := c.createTab(ctx, req, command)
		// A parent session that is gone made nothing, so a new session is safe.
		if !errors.Is(err, rex.ErrNotFound) {
			created.CLISessionID = cliSessionID
			return created, err
		}
	}
	created, err := c.rex.NewSession(ctx, req.Server, req.UniqueLabel, req.Window, req.Folder, req.Env, command)
	if err != nil {
		return Created{}, c.cleanUp(ctx, req.Server, err, req.UniqueLabel, "")
	}
	labelErr := c.rex.RenameSession(ctx, req.Server, created.ID, req.Label)
	return Created{RexSession: created.ID, RexBlock: created.Block, CLISessionID: cliSessionID, LabelErr: labelErr}, nil
}

// createTab runs command in a new tab of req.ParentSession. A parent session
// that does not exist is rex.ErrNotFound.
func (c *Control) createTab(ctx context.Context, req StartRequest, command []string) (Created, error) {
	tab, err := c.rex.NewWindow(ctx, req.Server, req.ParentSession, req.UniqueLabel, req.Folder, req.Env, command)
	if errors.Is(err, rex.ErrNotFound) {
		return Created{}, err
	}
	if err != nil {
		return Created{}, c.cleanUp(ctx, req.Server, err, req.ParentSession, req.UniqueLabel)
	}
	labelErr := c.rex.RenameWindow(ctx, req.Server, tab.ID, tab.Window, req.Window)
	return Created{RexSession: tab.ID, RexWindow: tab.Window, RexBlock: tab.Block, LabelErr: labelErr}, nil
}

// cleanUp stops what a failed start may have made and returns err with the
// error of the stop added. rexSession and rexWindow work as in Stop, and
// either can be a label.
func (c *Control) cleanUp(ctx context.Context, server string, err error, rexSession, rexWindow string) error {
	// The stop has to run when ctx is cancelled too.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), killTimeout)
	defer cancel()
	if stopErr := c.Stop(ctx, server, rexSession, rexWindow); stopErr != nil {
		return errors.Join(err, fmt.Errorf("closing what the failed start made: %w", stopErr))
	}
	return err
}

// AwaitReady waits until the CLI in block is up. It returns the state of the
// session and one short line for every startup prompt it answered.
//
// AwaitReady asks Rex for the state twice a second and stops after 30 seconds
// of waiting between those calls. The calls take time too, so on a slow
// connection the whole wait is longer.
//
// While it waits, AwaitReady answers three startup prompts. They are the
// prompt of Claude that asks to trust the folder, the same prompt of Codex
// and the Codex prompt about hooks. On each of them it picks the choice that
// trusts. It answers a prompt at most once. It leaves any other prompt alone
// and returns with the state "blocked".
//
// If the CLI reports nothing in time, AwaitReady returns the state "starting"
// with no error. The session keeps running and Status shows how it goes on.
//
// AwaitReady never kills the session. After an error the caller does that
// with Stop.
func (c *Control) AwaitReady(ctx context.Context, server, block string) (Status, []string, error) {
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

// Send types a message into the CLI in block and presses Enter, so the CLI
// gets it as one message. The message is tag, one space and text. With an
// empty tag it is text alone, which a command such as /goal needs.
//
// Text with a line break is sent as a paste. That keeps the line break from
// sending the first lines early. The tag stands in front of the paste,
// because Claude stores a long paste inside a wrapper and the tag has to be
// the first thing in the stored message. Text with an escape character is
// refused, because that character could end the paste early.
//
// The whole message is typed in one write. A failed Send leaves no half
// message in the input box.
//
// The provider must be the one the session was started with, because Codex
// needs a short wait before Enter.
//
// Send reads the screen first and types nothing unless the input line of the
// CLI is empty. Otherwise it returns ErrInputBusy at once. The caller can try
// again later.
// A screen that shows no input line, like a dialog, is ErrInputBusy too.
//
// Codex needs a pause between the text and the Enter. After that pause Send
// reads the screen again and presses Enter only when the input line shows
// the message and nothing else. When the user typed in the meantime, Send
// leaves the line as it is and returns ErrTypedNotSent. So does any failure
// after the text went in. A key the user types between that last read and the
// Enter still goes in with the message. For Claude there is no second read,
// so that gap runs from the first read to the Enter, two calls to Rex.
//
// Send does not look at the state of the session.
func (c *Control) Send(ctx context.Context, server, block string, provider Provider, tag, text string) error {
	switch {
	case text == "":
		return errors.New("text is empty")
	case strings.Contains(text, "\x1b"):
		return errors.New("text holds an escape character")
	}
	screen, err := c.rex.Screen(ctx, server, block)
	if err != nil {
		return err
	}
	if !inputEmpty(screen, provider) {
		return ErrInputBusy
	}
	// Without bracketed paste a line break submits the text early.
	if strings.ContainsAny(text, "\r\n") {
		text = pasteStart + text + pasteEnd
	}
	if tag != "" {
		text = tag + " " + text
	}
	if err := c.rex.Send(ctx, server, block, text); err != nil {
		return err
	}
	if err := c.submit(ctx, server, block, provider, text); err != nil {
		return errors.Join(ErrTypedNotSent, err)
	}
	return nil
}

// submit presses Enter on the text that Send typed.
func (c *Control) submit(ctx context.Context, server, block string, provider Provider, text string) error {
	// Codex ignores an Enter that comes right after the text.
	if provider == Codex {
		if err := c.sleep(ctx, codexEnterDelay); err != nil {
			return err
		}
		screen, err := c.rex.Screen(ctx, server, block)
		if err != nil {
			return err
		}
		if !inputHolds(screen, provider, text) {
			return errors.New("the user changed the line before Enter")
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

// Ping reports whether the Rex server answers. It returns nil when it does.
// A session can start on a server only when that server answers. Pass a ctx
// with a timeout, because Rex waits about 10 seconds for an address that
// nothing listens on.
func (c *Control) Ping(ctx context.Context, server string) error {
	return c.rex.Ping(ctx, server)
}

// KeepLabels puts the labels of a Rex session back when the CLI in it
// renamed them. Rex's hook for agents can tell a CLI to rename its session,
// and the user finds a session by the label regent gave it.
//
// The Rex session rexSession gets the label sessionLabel. With a rexWindow,
// that tab of rexSession gets the label windowLabel too. It returns the
// labels it changed, each as "OLD -> NEW", and nil when both were right.
func (c *Control) KeepLabels(ctx context.Context, server, rexSession, sessionLabel, rexWindow, windowLabel string) ([]string, error) {
	label, windows, err := c.rex.Labels(ctx, server, rexSession)
	if err != nil {
		return nil, err
	}
	var changed []string
	if label != sessionLabel {
		if err := c.rex.RenameSession(ctx, server, rexSession, sessionLabel); err != nil {
			return changed, err
		}
		changed = append(changed, label+" -> "+sessionLabel)
	}
	if old, ok := windows[rexWindow]; ok && old != windowLabel {
		if err := c.rex.RenameWindow(ctx, server, rexSession, rexWindow, windowLabel); err != nil {
			return changed, err
		}
		changed = append(changed, old+" -> "+windowLabel)
	}
	return changed, nil
}

// Stop ends the CLI. With an empty rexWindow it kills the Rex session and
// every tab in it. With a rexWindow it closes only that tab of rexSession.
// Use the RexSession and RexWindow of Created. Stopping a session or a tab
// that is already gone is not an error.
func (c *Control) Stop(ctx context.Context, server, rexSession, rexWindow string) error {
	var err error
	if rexWindow != "" {
		err = c.rex.CloseWindow(ctx, server, rexSession, rexWindow)
	} else {
		err = c.rex.Kill(ctx, server, rexSession)
	}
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
		return Status{State: best.State, UpdatedAt: best.UpdatedAt}
	}
	return Status{State: StateBlocked, BlockedKind: best.Kind, BlockedID: best.ID, UpdatedAt: best.UpdatedAt}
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
