package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/mert574/regent/internal/config"
	"github.com/mert574/regent/internal/registry"
	"github.com/mert574/regent/internal/session"
)

const usage = `regent starts and steers AI coding sessions through Rex.

Usage:
  regent start --host H --provider claude|codex --folder DIR [--kind worker] [--parent ID] PROMPT...
  regent ls [-a]
  regent send ID TEXT...
  regent stop ID...

Every command takes --config FILE. The default is $REGENT_CONFIG, then
$XDG_CONFIG_HOME/regent/config.toml, then ~/.config/regent/config.toml.
An ID can be shortened to a prefix that only one session has.
`

const (
	// stateStopped is the state stop saves. Rex never reports it.
	stateStopped = "stopped"
	// statusTimeout is how long ls and send wait for the state of a session.
	statusTimeout = 5 * time.Second
	// saveTimeout is how long start may take to save the record of a new
	// session, or to stop the session when that fails.
	saveTimeout = 10 * time.Second
)

// errUsage means the message is already printed and the exit code is 2.
var errUsage = errors.New("usage")

// control is the part of session.Control the commands use. Tests put a fake
// in its place.
type control interface {
	Create(ctx context.Context, req session.StartRequest) (session.Created, error)
	AwaitReady(ctx context.Context, server, block string) (session.Status, []string, error)
	Send(ctx context.Context, server, block string, p session.Provider, tag, text string) error
	Status(ctx context.Context, server, block string) (session.Status, error)
	Stop(ctx context.Context, server, rexSession string) error
}

// app holds what every command needs.
type app struct {
	cfg   *config.Config
	store *registry.Store
	ctl   control
	out   io.Writer
}

// run runs one command line and returns the exit code. That is 0 on success,
// 1 when the command failed and 2 when the command line is wrong. A wrong
// command line has no command, an unknown command or flag, or a missing
// argument.
func run(ctx context.Context, args []string, stdout, stderr io.Writer, newControl func(rexBin string) control) int {
	err := dispatch(ctx, args, stdout, stderr, newControl)
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, errUsage):
		return 2
	}
	fmt.Fprintln(stderr, "regent:", err)
	return 1
}

// dispatch parses the flags of the command in args[0], loads the config,
// opens the registry and runs the command.
func dispatch(ctx context.Context, args []string, stdout, stderr io.Writer, newControl func(rexBin string) control) error {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return errUsage
	}
	name, args := args[0], args[1:]
	switch name {
	case "start", "ls", "send", "stop":
	case "help", "-h", "-help", "--help":
		fmt.Fprint(stdout, usage)
		return nil
	default:
		fmt.Fprintf(stderr, "regent: unknown command %q\n\n%s", name, usage)
		return errUsage
	}

	fs := flag.NewFlagSet("regent "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", config.DefaultPath(), "config `file`")
	var opts startOptions
	var all bool
	switch name {
	case "start":
		fs.StringVar(&opts.host, "host", "", "host `name` from the config")
		fs.StringVar(&opts.provider, "provider", "", "claude or codex")
		fs.StringVar(&opts.folder, "folder", "", "working `dir` on the host")
		fs.StringVar(&opts.kind, "kind", string(registry.KindWorker), "main, lead or worker")
		fs.StringVar(&opts.parent, "parent", "", "`id` of the session that starts this one")
	case "ls":
		fs.BoolVar(&all, "a", false, "show stopped and gone sessions too")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return errUsage
	}

	missing := ""
	switch {
	case name == "start" && opts.folder == "":
		missing = "start needs --folder"
	case name == "send" && fs.NArg() < 2:
		missing = "send needs an ID and the text"
	case name == "stop" && fs.NArg() == 0:
		missing = "stop needs at least one ID"
	}
	if missing != "" {
		fmt.Fprintln(stderr, "regent:", missing)
		return errUsage
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	store, err := registry.Open(cfg.DB)
	if err != nil {
		return err
	}
	defer store.Close()
	a := &app{cfg: cfg, store: store, ctl: newControl(cfg.Rex), out: stdout}

	switch name {
	case "start":
		opts.prompt = strings.Join(fs.Args(), " ")
		return a.start(ctx, opts)
	case "ls":
		return a.ls(ctx, all)
	case "send":
		return a.send(ctx, fs.Arg(0), strings.Join(fs.Args()[1:], " "))
	default:
		return a.stop(ctx, fs.Args())
	}
}

// startOptions are the flags of start and the prompt that follows them.
type startOptions struct {
	host, provider, folder, kind, parent, prompt string
}

// start starts a session on a host, saves its record and prints the id, the
// state and the startup prompts that were answered. When the record can not
// be saved it stops the Rex session again.
func (a *app) start(ctx context.Context, o startOptions) error {
	host, err := a.cfg.Host(o.host)
	if err != nil {
		return err
	}
	provider, err := session.ParseProvider(o.provider)
	if err != nil {
		return err
	}
	if !host.Allows(string(provider)) {
		return fmt.Errorf("host %q does not allow %s, it allows %s",
			host.Name, provider, strings.Join(host.Providers, " and "))
	}
	kind, err := registry.ParseKind(o.kind)
	if err != nil {
		return err
	}
	parentID := ""
	if o.parent != "" {
		parent, err := a.store.Get(ctx, o.parent)
		if err != nil {
			return fmt.Errorf("parent: %w", err)
		}
		parentID = parent.ID
	}

	id := registry.NewID()
	created, err := a.ctl.Create(ctx, session.StartRequest{
		Server:   host.Server,
		Label:    "regent-" + id,
		Folder:   o.folder,
		Provider: provider,
		Prompt:   o.prompt,
	})
	if err != nil {
		return err
	}

	// The Rex session runs now. A signal that cancels ctx must not stop the
	// write, or the cleanup when a later step fails.
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	status, actions, err := a.ctl.AwaitReady(ctx, host.Server, created.RexBlock)
	if err != nil {
		return errors.Join(err, a.ctl.Stop(saveCtx, host.Server, created.RexSession))
	}
	err = a.store.Create(saveCtx, registry.Session{
		ID:           id,
		Host:         host.Name,
		Folder:       o.folder,
		Provider:     string(provider),
		RexSession:   created.RexSession,
		RexBlock:     created.RexBlock,
		CLISessionID: created.CLISessionID,
		State:        status.State,
		BlockedKind:  status.BlockedKind,
		Kind:         kind,
		ParentID:     parentID,
		Driver:       registry.DriverHub,
	})
	if err != nil {
		return errors.Join(err, a.ctl.Stop(saveCtx, host.Server, created.RexSession))
	}

	line := id + " " + stateText(status.State, status.BlockedKind)
	if status.BlockedID != "" {
		line += " " + status.BlockedID
	}
	fmt.Fprintln(a.out, line)
	for _, action := range actions {
		fmt.Fprintln(a.out, "  "+action)
	}
	return nil
}

// ls asks Rex for the state of every live session at the same time, saves
// the states that changed and prints the table. A session whose host gave no
// answer keeps its saved state and gets a "?" after it.
func (a *app) ls(ctx context.Context, all bool) error {
	sessions, err := a.store.List(ctx, all)
	if err != nil {
		return err
	}

	// A nil entry means Rex gave no answer for that session.
	fresh := make([]*session.Status, len(sessions))
	var wg sync.WaitGroup
	for i, s := range sessions {
		if !isLive(s.State) {
			continue
		}
		wg.Go(func() {
			host, err := a.cfg.Host(s.Host)
			if err != nil {
				return
			}
			ctx, cancel := context.WithTimeout(ctx, statusTimeout)
			defer cancel()
			if status, err := a.ctl.Status(ctx, host.Server, s.RexBlock); err == nil {
				fresh[i] = &status
			}
		})
	}
	wg.Wait()

	now := time.Now()
	tw := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tHOST\tPROVIDER\tKIND\tSTATE\tDRIVER\tPARENT\tFOLDER\tCHANGED")
	for i, s := range sessions {
		unsure := ""
		switch status := fresh[i]; {
		case status == nil && isLive(s.State):
			unsure = "?"
		case status != nil && (status.State != s.State || status.BlockedKind != s.BlockedKind):
			if err := a.store.SetState(ctx, s.ID, status.State, status.BlockedKind); err != nil {
				return err
			}
			s.State, s.BlockedKind, s.UpdatedAt = status.State, status.BlockedKind, now
		}
		parent := s.ParentID
		if parent == "" {
			parent = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", s.ID, s.Host, s.Provider, s.Kind,
			stateText(s.State, s.BlockedKind)+unsure, s.Driver, parent, s.Folder, age(now.Sub(s.UpdatedAt)))
	}
	return tw.Flush()
}

// send types text into a session and presses Enter. It asks Rex for the
// state first and saves it. A blocked session gets no text, because the text
// and the Enter would answer the prompt it waits at.
func (a *app) send(ctx context.Context, id, text string) error {
	s, err := a.store.Get(ctx, id)
	if err != nil {
		return err
	}
	if !isLive(s.State) {
		return fmt.Errorf("session %s is %s", s.ID, s.State)
	}
	host, err := a.cfg.Host(s.Host)
	if err != nil {
		return err
	}
	statusCtx, cancel := context.WithTimeout(ctx, statusTimeout)
	defer cancel()
	status, err := a.ctl.Status(statusCtx, host.Server, s.RexBlock)
	if err != nil {
		return err
	}
	if err := a.store.SetState(ctx, s.ID, status.State, status.BlockedKind); err != nil {
		return err
	}
	switch status.State {
	case session.StateGone:
		return fmt.Errorf("session %s is gone", s.ID)
	case session.StateBlocked:
		return fmt.Errorf("session %s is %s, answer the prompt in Rex first",
			s.ID, stateText(status.State, status.BlockedKind))
	}
	if err := a.ctl.Send(ctx, host.Server, s.RexBlock, session.Provider(s.Provider), "", text); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "sent to", s.ID)
	return nil
}

// stop stops every session in ids. It goes on after a failure and returns
// all the errors together.
func (a *app) stop(ctx context.Context, ids []string) error {
	var errs []error
	for _, id := range ids {
		errs = append(errs, a.stopOne(ctx, id))
	}
	return errors.Join(errs...)
}

// stopOne kills the Rex session and saves the state "stopped". The state is
// left as it is when Rex can not be reached.
func (a *app) stopOne(ctx context.Context, id string) error {
	s, err := a.store.Get(ctx, id)
	if err != nil {
		return err
	}
	host, err := a.cfg.Host(s.Host)
	if err != nil {
		return err
	}
	if err := a.ctl.Stop(ctx, host.Server, s.RexSession); err != nil {
		return fmt.Errorf("stop %s: %w", s.ID, err)
	}
	if err := a.store.SetState(ctx, s.ID, stateStopped, ""); err != nil {
		return err
	}
	fmt.Fprintln(a.out, s.ID, stateStopped)
	return nil
}

// isLive reports whether a session in this state still exists in Rex.
func isLive(state string) bool {
	return state != stateStopped && state != session.StateGone
}

// stateText returns the state as the commands print it. A blocked session
// with a kind is "blocked:" followed by the kind.
func stateText(state, blockedKind string) string {
	if state == session.StateBlocked && blockedKind != "" {
		return state + ":" + blockedKind
	}
	return state
}

// age formats d in its largest whole unit, like "40s", "5m", "3h" or "2d".
func age(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}
