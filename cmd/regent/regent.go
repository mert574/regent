package main

import (
	"cmp"
	"context"
	"embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/mert574/regent/internal/channel"
	"github.com/mert574/regent/internal/config"
	"github.com/mert574/regent/internal/registry"
	"github.com/mert574/regent/internal/session"
)

const usage = `regent starts and steers AI coding sessions through Rex.

Usage:
  regent start --host H --provider claude|codex --folder DIR [--kind worker] [--name NAME] [--goal COND] [--model NAME] BRIEF...
  regent ls [-a]
  regent hosts
  regent read ID
  regent send [--prompt NAME] ID [TEXT...]
  regent stop ID...
  regent notify [--session ID] [--option TEXT]... TEXT...
  regent bridge
  regent orchestrator
  regent watch [--every 10s]
  regent drive ID
  regent job add --cron SPEC [--host H] --provider claude|codex --folder DIR --prompt NAME JOB
  regent job ls
  regent job rm JOB...
  regent job run JOB
  regent job tick

Every command takes --config FILE. The default is $REGENT_CONFIG, then
$XDG_CONFIG_HOME/regent/config.toml, then ~/.config/regent/config.toml.
An ID can be shortened to a prefix that only one session has.
notify and bridge read telegram.toml from the folder of the config file.
The text of notify is Markdown. Each --option is a button that types its
text into the session.

A call from inside a session that regent started comes from that session.
Any other call comes from main. A lead, a worker or a job can start only a
worker, and only on a model without "fable" in its name. For claude it has
to pass --model.

orchestrator starts the chat you talk to, a session of kind main, with the
[orchestrator] table of the config. When one is live it prints its id.
watch passes the answer of a finished session to its parent and starts the
waiting jobs. A session the user typed in gets nothing from regent until
"regent drive ID" hands it back. Only main can run these three.

A job starts a session with a named prompt at the times of its cron spec.
SPEC has the five cron fields in local time. It can also be a word like
@daily or @every 2h. CRON_TZ=Zone in front of the fields sets the time zone.
A timer has to run "regent job tick" every minute, because that command
starts the jobs. Only main can add, remove and run jobs.
`

const (
	// stateStopped is the state stop saves. Rex never reports it.
	stateStopped = "stopped"
	// statusTimeout is how long a command waits for one answer of Rex. ls and
	// send ask for the state of a session. The start of the waiting jobs asks
	// for those states too and asks each host whether it is up.
	statusTimeout = 5 * time.Second
	// saveTimeout is how long one step may take that has to run after a
	// signal too. Those steps save the record of a new session, stop it and
	// save how the run of a job ended.
	saveTimeout = 10 * time.Second
	// turnEndTimeout is how long a read of a done session waits for the
	// transcript to show the end of the turn. A Stop hook can delay that
	// end by several seconds.
	turnEndTimeout = 10 * time.Second
	// inputWait is how long send waits for the user to send or clear a line
	// that is half typed in the session. It stays under the two minutes an
	// agent's shell tool waits for a command.
	inputWait = 90 * time.Second
	// startInputWait is the same wait for the goal and the first message of
	// a new session. Nobody has typed there yet, so it only covers a CLI that
	// has not drawn its input line yet and keeps the start short.
	startInputWait = 10 * time.Second
	// senderEnv is the variable that holds the token of a session. Codex
	// hides variables with KEY, SECRET or TOKEN in the name from its shell.
	senderEnv = "REGENT_SENDER"
	// goalSuffix lets a session stop at a question without missing its goal.
	goalSuffix = ", or you have asked a question and wait for the answer"
)

// The role texts have {{id}} and {{parent}} where the id of the session and
// the tag of its parent go.
//
//go:embed roles/*.md
var roles embed.FS

// errUsage means the message is already printed and the exit code is 2.
var errUsage = errors.New("usage")

// inputRetry is the pause between two looks at the input line of a session.
// Tests make it shorter.
var inputRetry = 2 * time.Second

// errHostFull is the error start wraps when the host already has all the
// live sessions it may have. Check for it with errors.Is. A job whose start
// fails with it waits for the host.
var errHostFull = errors.New("host is full")

// control is the part of session.Control the commands use. Tests put a fake
// in its place.
type control interface {
	Create(ctx context.Context, req session.StartRequest) (session.Created, error)
	AwaitReady(ctx context.Context, server, block string) (session.Status, []string, error)
	Send(ctx context.Context, server, block string, p session.Provider, tag, text string) error
	Status(ctx context.Context, server, block string) (session.Status, error)
	Ping(ctx context.Context, server string) error
	LastAnswer(ctx context.Context, req session.ReadRequest) (session.Answer, error)
	Stop(ctx context.Context, server, rexSession, rexWindow string) error
	KeepLabels(ctx context.Context, server, rexSession, sessionLabel, rexWindow, windowLabel string) ([]string, error)
}

// app holds what every command needs.
type app struct {
	cfg   *config.Config
	store *registry.Store
	ctl   control
	out   io.Writer
	// from says who runs the command. The command line sets it once, from
	// REGENT_SENDER only. Code that passes on a text of the user works on a
	// copy of app with from set to fromUser. The code that starts a job
	// session works on a copy with from set to main with no id, so the
	// session has no parent.
	from sender
	// inputWait is how long send and start keep trying while the input
	// line of the session holds text. Zero means one try. The watcher
	// uses zero and tries again on its next tick.
	inputWait time.Duration
}

// sender says who a text comes from.
type sender struct {
	// tag goes at the very start of every text the sender types into a
	// session, so the session knows who the text is from. No flag can change
	// it.
	tag string
	// id is the id of the session that sends. It is empty for the operator
	// and for fromUser. A session that starts another one becomes its parent.
	id string
	// kind is the kind of the session that sends. It is empty for the
	// operator and for fromUser, who may start any kind like main does.
	kind registry.Kind
}

// fromUser is the user who writes through a channel, like a chat app, while
// away from the computer. No flag, no environment variable and no record in
// the registry leads to it. Only code in this program can use it.
var fromUser = sender{tag: "[user]"}

// senderFor returns the sender for a call that comes from the session s. The
// zero Session is the operator at a shell, who counts as main. The tag is
// "[main]" or has the id in it, so it is never the tag of fromUser.
func senderFor(s registry.Session) sender {
	if s.Kind == "" || s.Kind == registry.KindMain {
		return sender{tag: "[main]", id: s.ID, kind: s.Kind}
	}
	return sender{tag: fmt.Sprintf("[%s %s]", s.Kind, s.ID), id: s.ID, kind: s.Kind}
}

// run runs one command line and returns the exit code. That is 0 on success,
// 1 when the command failed and 2 when the command line is wrong. A wrong
// command line has no command, an unknown command or flag, or a missing
// argument.
//
// senderToken is the value of REGENT_SENDER. It is empty for the operator.
// newControl returns the control for a rex binary. openChannel returns the
// channel whose settings are next to the config file. Tests pass fakes for
// both.
func run(ctx context.Context, args []string, senderToken string, stdout, stderr io.Writer,
	newControl func(rexBin string) control, openChannel func(configFile string) (channel.Channel, error)) int {
	err := dispatch(ctx, args, senderToken, stdout, stderr, newControl, openChannel)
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
// opens the registry, finds out who is calling and runs the command. It
// opens the channel only for notify and bridge.
func dispatch(ctx context.Context, args []string, senderToken string, stdout, stderr io.Writer,
	newControl func(rexBin string) control, openChannel func(configFile string) (channel.Channel, error)) error {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return errUsage
	}
	name, args := args[0], args[1:]
	switch name {
	case "start", "ls", "hosts", "read", "send", "stop", "notify", "bridge", "orchestrator", "watch", "drive":
	case "job":
		if len(args) == 0 || !slices.Contains([]string{"add", "ls", "rm", "run", "tick"}, args[0]) {
			fmt.Fprintf(stderr, "regent: job needs add, ls, rm, run or tick\n\n%s", usage)
			return errUsage
		}
		name, args = "job "+args[0], args[1:]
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
	var promptName, cronSpec string
	var notifySession string
	var options []string
	var every time.Duration
	switch name {
	case "start":
		fs.StringVar(&opts.host, "host", "", "host `name` from the config")
		fs.StringVar(&opts.provider, "provider", "", "claude or codex")
		fs.StringVar(&opts.folder, "folder", "", "working `dir` on the host")
		fs.StringVar(&opts.kind, "kind", string(registry.KindWorker), "main, lead, worker or job")
		fs.StringVar(&opts.name, "name", "", "short `name` of the task, like fix-login. Its Rex session or tab gets it as the label")
		fs.StringVar(&opts.goal, "goal", "", "`condition` the session checks before it stops")
		fs.StringVar(&opts.model, "model", "", "model `name` for the CLI, by default the CLI picks")
	case "ls":
		fs.BoolVar(&all, "a", false, "show stopped and gone sessions too")
	case "watch":
		fs.DurationVar(&every, "every", watchEvery, "how long to wait between two looks at the sessions")
	case "send":
		fs.StringVar(&promptName, "prompt", "", "send the prompt file `name`.md in place of a text")
	case "job add":
		fs.StringVar(&cronSpec, "cron", "", "cron `spec` with five fields in local time. A word like @daily or @every 2h works too")
		fs.StringVar(&opts.host, "host", "", "host `name` from the config. Without it regent picks a host when the job runs")
		fs.StringVar(&opts.provider, "provider", "", "claude or codex")
		fs.StringVar(&opts.folder, "folder", "", "working `dir` on the host")
		fs.StringVar(&promptName, "prompt", "", "the prompt file `name`.md is the brief of the session")
	case "notify":
		fs.StringVar(&notifySession, "session", "", "`id` of the session the text is about, by default the session that calls")
		fs.Func("option", "`text` of a button under the message, a tap sends it to the session (repeatable)", func(text string) error {
			options = append(options, text)
			return nil
		})
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return errUsage
	}

	problem := ""
	switch {
	case name == "start" && opts.folder == "":
		problem = "start needs --folder"
	case name == "start" && strings.ContainsAny(opts.goal, "\r\n"):
		// A text with a line break goes in as a paste, and a CLI does not run
		// a pasted /goal as a command.
		problem = "the goal must be one line"
	case name == "read" && fs.NArg() != 1:
		problem = "read needs one ID"
	case name == "drive" && fs.NArg() != 1:
		problem = "drive needs one ID"
	case name == "watch" && every <= 0:
		problem = "--every must be more than 0"
	case strings.Contains(promptName, "/"):
		problem = "the name of a prompt has no / in it"
	case name == "send" && promptName != "" && fs.NArg() != 1:
		problem = "send --prompt needs an ID and takes no text"
	case name == "send" && promptName == "" && fs.NArg() < 2:
		problem = "send needs an ID and the text"
	case name == "send" && strings.HasPrefix(fs.Arg(1), "--"):
		problem = "flags go before the ID"
	case name == "stop" && fs.NArg() == 0:
		problem = "stop needs at least one ID"
	case name == "job add" && (cronSpec == "" || opts.folder == "" || promptName == ""):
		problem = "job add needs --cron, --folder and --prompt"
	case name == "job add" && (fs.NArg() != 1 || fs.Arg(0) == "" || strings.ContainsFunc(fs.Arg(0), unicode.IsSpace)):
		problem = "job add needs one JOB name of one word"
	case name == "job rm" && fs.NArg() == 0:
		problem = "job rm needs at least one JOB"
	case name == "job run" && fs.NArg() != 1:
		problem = "job run needs one JOB"
	case name == "notify" && strings.TrimSpace(strings.Join(fs.Args(), " ")) == "":
		problem = "notify needs the text"
	case name == "notify" && slices.ContainsFunc(fs.Args(), isNotifyFlag):
		// flag stops at the first word of the text, so a later flag would go
		// out as text.
		problem = "flags go before the text"
	}
	if problem != "" {
		fmt.Fprintln(stderr, "regent:", problem)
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
	var caller registry.Session
	if senderToken != "" {
		if caller, err = store.ByToken(ctx, senderToken); err != nil {
			return fmt.Errorf("%s: %w", senderEnv, err)
		}
	}
	a := &app{cfg: cfg, store: store, ctl: newControl(cfg.Rex), out: stdout, from: senderFor(caller), inputWait: inputWait}
	// A job session has no parent, so a child that runs a job would start
	// more than a worker.
	if strings.HasPrefix(name, "job ") && name != "job ls" && a.from.kind.StartsOnlyWorkers() {
		return fmt.Errorf("a %s can run only job ls", a.from.kind)
	}

	switch name {
	case "start":
		opts.brief = strings.Join(fs.Args(), " ")
		_, err := a.start(ctx, opts)
		return err
	case "ls":
		return a.ls(ctx, all)
	case "hosts":
		return a.hosts(ctx)
	case "read":
		return a.read(ctx, fs.Arg(0))
	case "send":
		text := strings.Join(fs.Args()[1:], " ")
		if promptName != "" {
			if text, err = a.prompt(promptName); err != nil {
				return err
			}
		}
		return a.send(ctx, fs.Arg(0), text)
	case "notify", "bridge":
		ch, err := openChannel(*configPath)
		if err != nil {
			return err
		}
		if name == "bridge" {
			return a.bridge(ctx, ch, stderr)
		}
		return a.notify(ctx, ch, notifySession, strings.Join(fs.Args(), " "), options)
	case "stop":
		return a.stop(ctx, fs.Args())
	case "orchestrator":
		return a.orchestrator(ctx)
	case "watch":
		return a.watch(ctx, every, stderr, func() (channel.Channel, error) { return openChannel(*configPath) })
	case "drive":
		return a.drive(ctx, fs.Arg(0))
	case "job add":
		return a.jobAdd(ctx, registry.Job{
			Name:     fs.Arg(0),
			Cron:     cronSpec,
			Host:     opts.host,
			Provider: opts.provider,
			Folder:   opts.folder,
			Prompt:   promptName,
		})
	case "job ls":
		return a.jobLs(ctx)
	case "job rm":
		return a.jobRm(ctx, fs.Args())
	case "job run":
		return a.jobRun(ctx, fs.Arg(0))
	default:
		return a.jobTick(ctx)
	}
}

// prompt returns the text of the named prompt. That is the file NAME.md in
// the prompts folder, without the line breaks at its end.
func (a *app) prompt(name string) (string, error) {
	data, err := os.ReadFile(filepath.Join(a.cfg.Prompts, name+".md"))
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(data), "\r\n"), nil
}

// hostAndProvider returns the host and the provider with the given names. It
// returns an error when one of them is unknown and when the host does not
// allow the provider.
func (a *app) hostAndProvider(name, providerName string) (config.Host, session.Provider, error) {
	host, err := a.cfg.Host(name)
	if err != nil {
		return config.Host{}, "", err
	}
	provider, err := session.ParseProvider(providerName)
	if err != nil {
		return config.Host{}, "", err
	}
	if !host.Allows(string(provider)) {
		return config.Host{}, "", fmt.Errorf("host %q does not allow %s, it allows %s",
			host.Name, provider, strings.Join(host.Providers, " and "))
	}
	return host, provider, nil
}

// isNotifyFlag reports whether word is a flag of notify, like "--option",
// "-session" or "--option=Yes".
func isNotifyFlag(word string) bool {
	if !strings.HasPrefix(word, "-") {
		return false
	}
	name, _, _ := strings.Cut(strings.TrimLeft(word, "-"), "=")
	return name == "option" || name == "session" || name == "config"
}

// startOptions are the flags of start and the brief that follows them.
type startOptions struct {
	host, provider, folder, kind, name, goal, model, brief string
}

// slugWords and slugLen limit the names that slug makes.
const (
	slugWords = 4
	slugLen   = 30
)

// slug makes a short name from text, like "fix-the-login-page" from "Fix
// the login page!". It lowercases text, keeps the runs of a-z and 0-9 as
// words and joins the first few with dashes. It returns "" when text has no
// such word.
func slug(text string) string {
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
	out := ""
	for _, w := range words[:min(len(words), slugWords)] {
		switch {
		case out == "":
			out = w[:min(len(w), slugLen)]
		case len(out)+1+len(w) <= slugLen:
			out += "-" + w
		default:
			return out
		}
	}
	return out
}

// start starts a session on a host and prints its id, its state and the
// startup prompts that were answered. It returns the id. A session that runs
// start becomes the parent. A start by the operator or by fromUser has no
// parent.
//
// A lead, a worker or a job can start only a worker, and never on a model
// with "fable" in its name. For Claude it has to name the model. Main, the
// operator and fromUser can start any kind on any model.
//
// A worker whose parent runs on the same host opens as a tab in the Rex
// session of its parent. Every other session gets a Rex session of its own.
// Its label is the name of the session. A worker on another host than its
// parent takes the name of the parent, when the parent record has one. The
// name is a slug of o.name. Without it start makes one from the goal, else
// from the first words of the brief, else it takes the kind.
//
// The record is saved as soon as Rex has made the session. When the start
// fails after that, start stops the Rex session and saves the state "stopped".
// When the stop fails too, the state stays as it is.
//
// The first message of the session is the tag of the sender, the role text
// for the kind and the brief. A session of kind job gets only the tag and
// the brief, so the saved prompt of the job is all it reads.
//
// The goal goes in as a /goal command once the CLI is up. When the CLI is not
// ready for input by then, start sends nothing. For Claude it prints a line
// that says so. For Codex the first message is still missing at that point,
// so the start fails.
func (a *app) start(ctx context.Context, o startOptions) (string, error) {
	host, provider, err := a.hostAndProvider(o.host, o.provider)
	if err != nil {
		return "", err
	}
	kind, err := registry.ParseKind(o.kind)
	if err != nil {
		return "", err
	}
	// A lead that passes --kind main by habit would get a child that sends
	// as [main].
	if a.from.kind.StartsOnlyWorkers() {
		switch {
		case kind != registry.KindWorker:
			return "", fmt.Errorf("a %s can start only a worker", a.from.kind)
		case strings.Contains(strings.ToLower(o.model), "fable"):
			return "", fmt.Errorf("a %s can not start a session on %s, only main can", a.from.kind, o.model)
		// Without a model Claude can pick Fable as its default.
		case provider == session.Claude && o.model == "":
			return "", fmt.Errorf("a %s has to pass --model for claude, like --model opus", a.from.kind)
		}
	}

	live, err := a.store.List(ctx, false)
	if err != nil {
		return "", err
	}
	onHost, children := 0, 0
	var parent *registry.Session
	for i, s := range live {
		if s.Host == host.Name {
			onHost++
		}
		if a.from.id != "" && s.ParentID == a.from.id {
			children++
		}
		if a.from.id != "" && s.ID == a.from.id {
			parent = &live[i]
		}
	}
	switch {
	case onHost >= host.MaxSessions:
		return "", fmt.Errorf("%w: host %q has %d live sessions and its cap is %d, stop one first", errHostFull, host.Name, onHost, host.MaxSessions)
	case children >= a.cfg.MaxChildren:
		return "", fmt.Errorf("session %s has %d live children and the cap is %d, stop one first", a.from.id, children, a.cfg.MaxChildren)
	}

	id, token := registry.NewID(), registry.NewToken()
	message := o.brief
	if kind != registry.KindJob {
		role, err := roles.ReadFile("roles/" + string(kind) + ".md")
		if err != nil {
			return "", err
		}
		message = strings.NewReplacer("{{id}}", id, "{{parent}}", a.from.tag).Replace(string(role)) + "\n" + message
		if a.cfg.Handbook != "" {
			message = "Read the handbook in " + a.cfg.Handbook + " before anything else. It has the rules for all your work.\n\n" + message
		}
	}
	message = strings.TrimSpace(message)

	// Claude takes /goal in the middle of a turn, so it gets the message as
	// its launch prompt and the goal after that. A message sent after the
	// goal would wait in its queue until the goal is met. Codex reads /goal
	// as plain text while it works, so it starts with no prompt and gets the
	// goal first.
	sendLater := o.goal != "" && provider == session.Codex
	prompt := ""
	if message != "" && !sendLater {
		prompt = a.from.tag + " " + message
	}
	// The name reaches rex as an argument, so a leading "-" would be a flag.
	name := cmp.Or(slug(o.name), slug(o.goal), slug(o.brief), string(kind))
	req := session.StartRequest{
		Server:      host.Server,
		UniqueLabel: "regent-" + id,
		Label:       sessionLabel(kind, name, host.Name, parent),
		Window:      windowLabel(kind, name),
		Folder:      o.folder,
		Provider:    provider,
		Model:       o.model,
		Prompt:      prompt,
		Env:         map[string]string{senderEnv: token},
	}
	if kind == registry.KindWorker && parent != nil && parent.Host == host.Name {
		req.ParentSession = parent.RexSession
	}
	created, err := a.ctl.Create(ctx, req)
	if err != nil {
		return "", err
	}

	// The Rex session runs now. A signal that cancels ctx must not stop the
	// steps that save the record or stop the session.
	detached := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	}
	saveCtx, cancel := detached()
	defer cancel()
	err = a.store.Create(saveCtx, registry.Session{
		ID:           id,
		Host:         host.Name,
		Folder:       o.folder,
		Provider:     string(provider),
		Model:        o.model,
		Name:         name,
		RexSession:   created.RexSession,
		RexWindow:    created.RexWindow,
		RexBlock:     created.RexBlock,
		CLISessionID: created.CLISessionID,
		State:        session.StateStarting,
		Kind:         kind,
		ParentID:     a.from.id,
		Driver:       registry.DriverHub,
		Token:        token,
	})
	if err != nil {
		return "", errors.Join(err, a.ctl.Stop(saveCtx, host.Server, created.RexSession, created.RexWindow))
	}

	status, actions, err := a.ctl.AwaitReady(ctx, host.Server, created.RexBlock)
	// A text typed now would answer the prompt the CLI waits at.
	notReady := status.State == session.StateBlocked || status.State == session.StateStarting
	switch {
	case err != nil || o.goal == "":
	case !notReady:
		// The CLI may not have drawn its input line yet, or may still show the goal.
		wait := min(a.inputWait, startInputWait)
		err = whenInputEmpty(ctx, wait, func() error {
			return a.ctl.Send(ctx, host.Server, created.RexBlock, provider, "", "/goal "+o.goal+goalSuffix)
		})
		if err == nil && sendLater && message != "" {
			err = whenInputEmpty(ctx, wait, func() error {
				return a.ctl.Send(ctx, host.Server, created.RexBlock, provider, a.from.tag, message)
			})
		}
	case sendLater:
		err = fmt.Errorf("session %s is %s after the wait, so the goal and the first message were not sent",
			id, stateText(status.State, status.BlockedKind))
	}
	saveCtx, cancel = detached()
	defer cancel()
	if err != nil {
		// A session that is still up keeps its state, so ls asks Rex about it
		// again and the caps still count it.
		if stopErr := a.ctl.Stop(saveCtx, host.Server, created.RexSession, created.RexWindow); stopErr != nil {
			return "", errors.Join(err, stopErr)
		}
		return "", errors.Join(err, a.store.SetState(saveCtx, id, stateStopped, ""))
	}
	if err := a.store.SetState(saveCtx, id, status.State, status.BlockedKind); err != nil {
		return "", err
	}

	line := id + " " + stateText(status.State, status.BlockedKind)
	if status.BlockedID != "" {
		line += " " + status.BlockedID
	}
	fmt.Fprintln(a.out, line)
	for _, action := range actions {
		fmt.Fprintln(a.out, "  "+action)
	}
	if o.goal != "" && notReady {
		fmt.Fprintln(a.out, "  the goal was not set")
	}
	if created.LabelErr != nil {
		fmt.Fprintf(a.out, "  the Rex label stays regent-%s: %v\n", id, created.LabelErr)
	}
	return id, nil
}

// sessionLabel returns the label of the Rex session that a session of kind
// with name gets when it owns that Rex session on host. A worker on another
// host than its parent takes the name of the parent, when the parent has
// one. parent can be nil. A worker in a tab gets no Rex session of its own.
func sessionLabel(kind registry.Kind, name, host string, parent *registry.Session) string {
	if kind == registry.KindWorker && parent != nil && parent.Host != host && parent.Name != "" {
		return parent.Name
	}
	return name
}

// windowLabel returns the label of the window that a session of kind with
// name runs in. A lead can have several worker tabs, so a worker's window
// shows its name.
func windowLabel(kind registry.Kind, name string) string {
	switch kind {
	case registry.KindWorker:
		return "worker: " + name
	case registry.KindMain:
		return "orchestrator"
	case registry.KindJob:
		return name
	}
	return string(kind)
}

// ls asks Rex for the state of every live session at the same time, saves
// the states that changed and prints the table. A session whose host gave no
// answer keeps its saved state and gets a "?" after it.
func (a *app) ls(ctx context.Context, all bool) error {
	sessions, err := a.store.List(ctx, all)
	if err != nil {
		return err
	}
	fresh, err := a.refreshStates(ctx, sessions)
	if err != nil {
		return err
	}

	now := time.Now()
	tw := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tHOST\tPROVIDER\tKIND\tSTATE\tDRIVER\tPARENT\tFOLDER\tCHANGED")
	for i, s := range sessions {
		state := stateText(s.State, s.BlockedKind)
		if fresh[i] == nil && isLive(s.State) {
			state += "?"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", s.ID, cmp.Or(s.Name, "-"), s.Host, s.Provider, s.Kind,
			state, s.Driver, cmp.Or(s.ParentID, "-"), s.Folder, age(now.Sub(s.UpdatedAt)))
	}
	return tw.Flush()
}

// refreshStates asks Rex for the state of every live session in sessions at
// the same time. It saves the states that changed and puts them into
// sessions.
//
// The result has the status Rex gave for each session, in the same order.
// An entry is nil when the session is not live or its host gave no answer.
// Such a session keeps its saved state.
func (a *app) refreshStates(ctx context.Context, sessions []registry.Session) ([]*session.Status, error) {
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
	for i := range sessions {
		s := &sessions[i]
		if status := fresh[i]; status != nil && (status.State != s.State || status.BlockedKind != s.BlockedKind) {
			if err := a.store.SetState(ctx, s.ID, status.State, status.BlockedKind); err != nil {
				return nil, err
			}
			s.State, s.BlockedKind, s.UpdatedAt = status.State, status.BlockedKind, now
		}
	}
	return fresh, nil
}

// hosts prints every host with its providers, its live sessions out of its
// cap and its note. The count comes from the saved states. ls brings those up
// to date.
func (a *app) hosts(ctx context.Context) error {
	live, err := a.store.List(ctx, false)
	if err != nil {
		return err
	}
	count := map[string]int{}
	for _, s := range live {
		count[s.Host]++
	}
	tw := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "HOST\tPROVIDERS\tSESSIONS\tNOTE")
	for _, name := range slices.Sorted(maps.Keys(a.cfg.Hosts)) {
		h := a.cfg.Hosts[name]
		fmt.Fprintf(tw, "%s\t%s\t%d/%d\t%s\n", name, strings.Join(h.Providers, ","), count[name], h.MaxSessions, h.Note)
	}
	return tw.Flush()
}

// read prints the last answer of a session, taken from the transcript of the
// CLI. For Codex the first read finds the session id of the CLI, and read
// saves it for the next time.
func (a *app) read(ctx context.Context, id string) error {
	s, err := a.store.Get(ctx, id)
	if err != nil {
		return err
	}
	// The read waits only for a done session, so it asks Rex for the state.
	sessions := []registry.Session{s}
	if _, err := a.refreshStates(ctx, sessions); err != nil {
		return err
	}
	answer, err := a.lastAnswer(ctx, sessions[0])
	if errors.Is(err, session.ErrNoAnswer) {
		return fmt.Errorf("session %s has not answered yet", s.ID)
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(a.out, strings.TrimRight(answer.Text, "\n"))
	return nil
}

// lastAnswer reads the transcript of s. It saves the session id of the CLI
// when the read found a new one. A read that has to find the session skips
// the ids that other sessions have. When s is done, the read waits for the
// end of the turn.
func (a *app) lastAnswer(ctx context.Context, s registry.Session) (session.Answer, error) {
	host, err := a.cfg.Host(s.Host)
	if err != nil {
		return session.Answer{}, err
	}
	var taken []string
	if s.CLISessionID == "" {
		all, err := a.store.List(ctx, true)
		if err != nil {
			return session.Answer{}, err
		}
		for _, other := range all {
			if other.ID != s.ID && other.CLISessionID != "" {
				taken = append(taken, other.CLISessionID)
			}
		}
	}
	var awaitEnd time.Duration
	if s.State == session.StateDone {
		awaitEnd = turnEndTimeout
	}
	answer, err := a.ctl.LastAnswer(ctx, session.ReadRequest{
		Server:       host.Server,
		Provider:     session.Provider(s.Provider),
		CLISessionID: s.CLISessionID,
		Folder:       s.Folder,
		StartedAt:    s.CreatedAt,
		TakenIDs:     taken,
		AwaitEnd:     awaitEnd,
	})
	if answer.CLISessionID != "" && answer.CLISessionID != s.CLISessionID {
		if err := a.store.SetCLISessionID(ctx, s.ID, answer.CLISessionID); err != nil {
			return answer, err
		}
	}
	return answer, err
}

// send types the tag of the sender and text into a session and presses
// Enter. It asks Rex for the state first and saves it. A blocked session gets
// no text, because the text and the Enter would answer the prompt it waits at.
//
// A session the user drives gets nothing from another session. The operator
// and fromUser are the user, so their text still goes in.
//
// While the input line of the session holds text, send tries again for up to
// a.inputWait and then gives up. Each try checks the session from the start,
// because it can be blocked or driven by the user by then.
func (a *app) send(ctx context.Context, id, text string) error {
	return whenInputEmpty(ctx, a.inputWait, func() error { return a.sendOnce(ctx, id, text) })
}

// whenInputEmpty runs try until it returns something other than
// session.ErrInputBusy or wait has passed.
func whenInputEmpty(ctx context.Context, wait time.Duration, try func() error) error {
	deadline := time.Now().Add(wait)
	for {
		err := try()
		if !errors.Is(err, session.ErrInputBusy) || !time.Now().Before(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(inputRetry):
		}
	}
}

func (a *app) sendOnce(ctx context.Context, id, text string) error {
	s, err := a.store.Get(ctx, id)
	if err != nil {
		return err
	}
	if !isLive(s.State) {
		return fmt.Errorf("session %s is %s", s.ID, s.State)
	}
	if s.Driver == registry.DriverUser && a.from.id != "" {
		return fmt.Errorf("the user drives session %s, so it gets nothing until the user hands it back", s.ID)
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
	if err := a.ctl.Send(ctx, host.Server, s.RexBlock, session.Provider(s.Provider), a.from.tag, text); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "sent to", s.ID)
	return nil
}

// stop stops every session in ids. It goes on after a failure and returns
// all the errors together.
func (a *app) stop(ctx context.Context, ids []string) error {
	var errs []error
	done := map[string]bool{}
	for _, id := range ids {
		errs = append(errs, a.stopOne(ctx, id, done))
	}
	return errors.Join(errs...)
}

// stopOne stops a session and all the live sessions it started, at any
// depth, and saves the state "stopped" for each. A session in a tab of
// another session loses only its tab. A session that owns its Rex session
// has it killed, and the tabs in it go too, so every live session in one of
// those tabs is saved as stopped as well. The states are left as they are
// when Rex can not be reached. A child that fails to stop does not keep the
// others from stopping.
//
// done holds the ids that this call of stop already stopped. stopOne skips
// them and adds the ids it stops.
func (a *app) stopOne(ctx context.Context, id string, done map[string]bool) error {
	s, err := a.store.Get(ctx, id)
	if err != nil || done[s.ID] {
		return err
	}
	host, err := a.cfg.Host(s.Host)
	if err != nil {
		return err
	}
	if err := a.ctl.Stop(ctx, host.Server, s.RexSession, s.RexWindow); err != nil {
		return fmt.Errorf("stop %s: %w", s.ID, err)
	}
	all, err := a.store.List(ctx, true)
	if err != nil {
		return err
	}
	stopped := []string{s.ID}
	if s.RexWindow == "" {
		for _, tab := range all {
			if isLive(tab.State) && tab.RexWindow != "" && tab.Host == s.Host && tab.RexSession == s.RexSession {
				stopped = append(stopped, tab.ID)
			}
		}
	}
	for _, id := range stopped {
		if err := a.store.SetState(ctx, id, stateStopped, ""); err != nil {
			return err
		}
		done[id] = true
		fmt.Fprintln(a.out, id, stateStopped)
	}
	var errs []error
	for _, child := range liveDescendants(all, stopped) {
		errs = append(errs, a.stopOne(ctx, child.ID, done))
	}
	return errors.Join(errs...)
}

// liveDescendants returns the nearest live sessions in all that the sessions
// in ids started, directly or through other sessions. A session that is
// stopped or gone is not returned, but the search goes on to the sessions it
// started, because those can still run. The search stops at a live session
// and does not return the sessions below it.
func liveDescendants(all []registry.Session, ids []string) []registry.Session {
	var found []registry.Session
	for len(ids) > 0 {
		var dead []string
		for _, s := range all {
			switch {
			case !slices.Contains(ids, s.ParentID):
			case isLive(s.State):
				found = append(found, s)
			default:
				dead = append(dead, s.ID)
			}
		}
		ids = dead
	}
	return found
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
