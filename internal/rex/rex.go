// Package rex is a small client for the rex command line tool.
//
// Rex is a terminal multiplexer. A Rex server keeps sessions. Each session has
// terminal blocks that programs run in. This package starts sessions, types
// into blocks, reads their screen and asks for the status that a program
// reports. It runs the rex binary once for every call.
//
// Every method takes a server argument, which is passed to rex as -S and names
// the Rex server to use. An empty server means the server on this machine.
package rex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

// ErrNotFound is returned when the session, block or file that a call names
// does not exist, for example after the session was killed. Check for it with
// errors.Is.
var ErrNotFound = errors.New("rex: not found")

// rex 1.0.1 prints `Error: block target "block:..." not found`, the same for
// a session or a window, and exits with 3. For a copy it prints
// `Error: not found: PATH matches nothing` and exits with 1.
var notFoundRE = regexp.MustCompile(`(block|session|window) target ".*" not found|not found: .* matches nothing`)

// ErrNoSession is returned by Copy when the server has no session. A copy
// runs in a block that a session on the server has to hold. Check for it
// with errors.Is.
var ErrNoSession = errors.New("rex: the server has no session")

// rex 1.0.1 prints `Error: the server has no session to hold the copy's
// block; create one with rex new` and exits with 3.
var noSessionRE = regexp.MustCompile(`has no session to hold`)

// Client runs rex commands. Create one with New.
type Client struct {
	// Exec runs the rex binary with args and returns what it wrote to stdout
	// and stderr. Tests can replace it to run without a Rex server.
	Exec func(ctx context.Context, args []string) (stdout, stderr []byte, err error)
}

// New returns a Client that runs the rex binary at bin. The value is a path or
// a name on PATH.
//
// The rex commands run without REX_BLOCK. Inside a Rex block that variable
// makes rex look for -b only in the session of that block, so a regent call
// from a block would find no other session's block.
func New(bin string) *Client {
	return &Client{Exec: func(ctx context.Context, args []string) ([]byte, []byte, error) {
		var stdout, stderr bytes.Buffer
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "REX_BLOCK=") })
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		return stdout.Bytes(), stderr.Bytes(), err
	}}
}

// Session holds the ids of the terminal that NewSession or NewWindow
// started.
type Session struct {
	ID     string // the session that holds the terminal, for Kill
	Window string // the window that holds the terminal, for CloseWindow
	Block  string // the terminal block, for every other call
}

// Record is one status report from a program in a block. A block can have more
// than one.
type Record struct {
	// ID names what the record is about, for example "startup/hooks" for a
	// prompt the program shows at startup. Many records have no id.
	ID string `json:"id"`
	// State is "idle", "working", "done", "blocked" or "error".
	State string `json:"state"`
	// Kind says what a blocked program waits for. It is "permission",
	// "question" or "auth".
	Kind string `json:"kind"`
	// UpdatedAt is the time the program last reported this record.
	UpdatedAt time.Time `json:"updated_at"`
}

// window is the part of the JSON output of rex that describes one window.
type window struct {
	WindowID string   `json:"window_id"`
	BlockIDs []string `json:"block_ids"`
}

// NewSession makes a session named label and runs command in it, with dir as
// the working directory and env added to its environment. The first window of
// the session gets the label windowLabel. An empty windowLabel leaves the
// choice to Rex. The arguments of command reach the program unchanged. An
// empty dir is the home folder.
//
// Rex saves env with the session. Its help says not to pass secrets this way.
func (c *Client) NewSession(ctx context.Context, server, label, windowLabel, dir string, env map[string]string, command []string) (Session, error) {
	args := []string{"new", label}
	if windowLabel != "" {
		args = append(args, "--window", windowLabel)
	}
	out, err := c.run(ctx, server, terminalArgs(args, dir, env, command)...)
	if err != nil {
		return Session{}, err
	}
	var created struct {
		SessionID      string   `json:"session_id"`
		InitialWindows []window `json:"initial_windows"`
	}
	if err := json.Unmarshal(out, &created); err != nil {
		return Session{}, fmt.Errorf("rex new: reading output: %w", err)
	}
	if created.SessionID == "" || len(created.InitialWindows) == 0 || len(created.InitialWindows[0].BlockIDs) == 0 {
		return Session{}, fmt.Errorf("rex new: no session or block id in output: %s", bytes.TrimSpace(out))
	}
	w := created.InitialWindows[0]
	return Session{ID: created.SessionID, Window: w.WindowID, Block: w.BlockIDs[0]}, nil
}

// NewWindow makes a window named label in session and runs command in it,
// with dir as the working directory and env added to its environment. The
// window opens as a tab in the background, so it does not take the keyboard
// from the window the user types in. The other arguments work as in
// NewSession.
//
// A session that does not exist is ErrNotFound.
func (c *Client) NewWindow(ctx context.Context, server, session, label, dir string, env map[string]string, command []string) (Session, error) {
	args := []string{"window", "new", "-s", session, label, "--focus=false"}
	out, err := c.run(ctx, server, terminalArgs(args, dir, env, command)...)
	if err != nil {
		return Session{}, err
	}
	var created window
	if err := json.Unmarshal(out, &created); err != nil {
		return Session{}, fmt.Errorf("rex window new: reading output: %w", err)
	}
	if created.WindowID == "" || len(created.BlockIDs) == 0 {
		return Session{}, fmt.Errorf("rex window new: no window or block id in output: %s", bytes.TrimSpace(out))
	}
	return Session{ID: session, Window: created.WindowID, Block: created.BlockIDs[0]}, nil
}

// terminalArgs adds to args the flags that start a terminal and the command
// it runs.
func terminalArgs(args []string, dir string, env map[string]string, command []string) []string {
	if dir != "" {
		args = append(args, "-c", dir)
	}
	args = append(args, "--json")
	for _, name := range slices.Sorted(maps.Keys(env)) {
		args = append(args, "--env", name+"="+env[name])
	}
	return append(append(args, "--"), command...)
}

// RenameSession sets the label of session. Labels do not have to be unique,
// so pass the id of the session.
func (c *Client) RenameSession(ctx context.Context, server, session, label string) error {
	_, err := c.run(ctx, server, "session", "rename", session, label)
	return err
}

// RenameWindow sets the label of the window win in session.
func (c *Client) RenameWindow(ctx context.Context, server, session, win, label string) error {
	_, err := c.run(ctx, server, "window", "rename", win, label, "-s", session)
	return err
}

// Labels returns the label of session and the labels of its windows, by
// window id. Pass the id of the session, since labels do not have to be
// unique. A session that does not exist is ErrNotFound.
func (c *Client) Labels(ctx context.Context, server, session string) (label string, windows map[string]string, err error) {
	out, err := c.run(ctx, server, "session", "inspect", session, "--json")
	if err != nil {
		return "", nil, err
	}
	var inspected struct {
		Label   string `json:"label"`
		Windows []struct {
			WindowID string `json:"window_id"`
			Label    string `json:"label"`
		} `json:"windows"`
	}
	if err := json.Unmarshal(out, &inspected); err != nil {
		return "", nil, fmt.Errorf("rex session inspect: reading output: %w", err)
	}
	windows = map[string]string{}
	for _, w := range inspected.Windows {
		windows[w.WindowID] = w.Label
	}
	return inspected.Label, windows, nil
}

// CloseWindow closes the window win of session and ends every program that
// runs in it. win is the id or the label of the window. The session stays.
// A window that does not exist is ErrNotFound.
func (c *Client) CloseWindow(ctx context.Context, server, session, win string) error {
	_, err := c.run(ctx, server, "window", "close", win, "-s", session)
	return err
}

// Send types text into block. It adds no newline, so the program does not get
// the text as finished input. Press Enter with SendKey for that.
func (c *Client) Send(ctx context.Context, server, block, text string) error {
	_, err := c.run(ctx, server, "send", "-b", block, "--", text)
	return err
}

// SendKey presses key in block. Keys are named the way Rex names them, for
// example "enter", "down" or "ctrl+c".
func (c *Client) SendKey(ctx context.Context, server, block, key string) error {
	_, err := c.run(ctx, server, "send-key", "-b", block, key)
	return err
}

// Capture returns the screen of block and its scrollback as plain text.
// Trailing blank lines are removed and wrapped lines are joined.
func (c *Client) Capture(ctx context.Context, server, block string) (string, error) {
	out, err := c.run(ctx, server, "capture", "-b", block, "--trim", "--unwrap")
	return string(out), err
}

// Screen returns the visible screen of block as escape sequences that redraw
// it with its colors and styles. It has one line per row of the screen and no
// scrollback. The last line ends with a sequence that moves the cursor to
// where the program left it.
func (c *Client) Screen(ctx context.Context, server, block string) (string, error) {
	out, err := c.run(ctx, server, "block", "call", "-b", block, "format", `{"format":"vt","extra_cursor":true}`)
	if err != nil {
		return "", err
	}
	var screen struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal(out, &screen); err != nil {
		return "", fmt.Errorf("rex format: reading output: %w", err)
	}
	return screen.Content, nil
}

// ProgramStatus returns the status records of block. The list is empty until
// the program in the block reports for the first time.
func (c *Client) ProgramStatus(ctx context.Context, server, block string) ([]Record, error) {
	out, err := c.run(ctx, server, "block", "call", "-b", block, "program_status")
	if err != nil {
		return nil, err
	}
	var status struct {
		Records []Record `json:"records"`
	}
	if err := json.Unmarshal(out, &status); err != nil {
		return nil, fmt.Errorf("rex program_status: reading output: %w", err)
	}
	return status.Records, nil
}

// Copy copies the files on the server that match pattern into the local folder
// dir. The pattern is a path relative to the home folder on the server and can
// use *, ? and [...]. A pattern that matches no file is ErrNotFound. A server
// with no session is ErrNoSession.
func (c *Client) Copy(ctx context.Context, server, pattern, dir string) error {
	_, err := c.run(ctx, server, "cp", ":"+pattern, dir+"/")
	return err
}

// Ping asks the server for its list of sessions and drops the answer. It
// returns nil when the server answered. An address that nothing listens on
// makes rex wait about 10 seconds, so pass a ctx with a shorter timeout.
func (c *Client) Ping(ctx context.Context, server string) error {
	_, err := c.run(ctx, server, "ls")
	return err
}

// Kill ends session and every program that runs in it.
func (c *Client) Kill(ctx context.Context, server, session string) error {
	_, err := c.run(ctx, server, "kill", session)
	return err
}

func (c *Client) run(ctx context.Context, server string, args ...string) ([]byte, error) {
	if server != "" {
		args = append([]string{"-S", server}, args...)
	}
	stdout, stderr, err := c.Exec(ctx, args)
	if err == nil {
		return stdout, nil
	}
	msg := strings.TrimSpace(string(stderr))
	switch {
	case notFoundRE.MatchString(msg):
		return nil, fmt.Errorf("%w: %s", ErrNotFound, msg)
	case noSessionRE.MatchString(msg):
		return nil, fmt.Errorf("%w: %s", ErrNoSession, msg)
	}
	if msg == "" {
		return nil, fmt.Errorf("rex: %w", err)
	}
	return nil, fmt.Errorf("rex: %w: %s", err, msg)
}
