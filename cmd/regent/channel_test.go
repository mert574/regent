package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/mert574/regent/internal/channel"
	"github.com/mert574/regent/internal/config"
	"github.com/mert574/regent/internal/registry"
	"github.com/mert574/regent/internal/session"
)

type fakeChannel struct {
	incoming [][]channel.Message // one batch for every Receive call
	onEmpty  func()              // runs when Receive has no batch left
	sendErr  error               // Send returns it together with the id
	sent     []string
	buttons  []string // the actions under every sent text, see buttonsText
	menu     []channel.Action
}

// Send gives the first text the id "m1", the second one "m2" and so on.
func (f *fakeChannel) Send(_ context.Context, text string, actions ...channel.Action) ([]string, error) {
	f.sent = append(f.sent, text)
	f.buttons = append(f.buttons, buttonsText(actions))
	return []string{fmt.Sprintf("m%d", len(f.sent))}, f.sendErr
}

func (f *fakeChannel) SetMenu(_ context.Context, actions ...channel.Action) error {
	f.menu = actions
	return nil
}

// buttonsText writes actions as "Label=Text" with ", " between them.
func buttonsText(actions []channel.Action) string {
	var parts []string
	for _, a := range actions {
		parts = append(parts, a.Label+"="+a.Text)
	}
	return strings.Join(parts, ", ")
}

func (f *fakeChannel) Receive(ctx context.Context) ([]channel.Message, error) {
	if len(f.incoming) == 0 {
		f.onEmpty()
		return nil, ctx.Err()
	}
	batch := f.incoming[0]
	f.incoming = f.incoming[1:]
	return batch, nil
}

// bridge runs the bridge until it has handled msgs and returns the answers
// it sent. Every message comes from its own Receive call.
func (e *env) bridge(msgs ...channel.Message) []string {
	e.t.Helper()
	cfg, err := config.Load(e.configPath)
	if err != nil {
		e.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	for _, m := range msgs {
		e.ch.incoming = append(e.ch.incoming, []channel.Message{m})
	}
	e.ch.onEmpty = cancel
	before := len(e.ch.sent)

	// The app is the one dispatch makes for the operator. The bridge has to
	// switch the sender to the user by itself.
	var out, errOut bytes.Buffer
	a := &app{cfg: cfg, store: e.store(), ctl: e.fake, out: &out, from: senderFor(registry.Session{})}
	if err := a.bridge(ctx, &e.ch, &errOut); err != nil {
		e.t.Fatal(err)
	}
	if out.Len() > 0 || errOut.Len() > 0 {
		e.t.Errorf("the bridge printed %q and %q, want nothing", out.String(), errOut.String())
	}
	return e.ch.sent[before:]
}

// linked returns the session a message of the channel is linked to. It is
// empty when the message has no link.
func (e *env) linked(messageID string) string {
	e.t.Helper()
	id, err := e.store().MessageSession(ctx, channelName, messageID)
	if err != nil && !errors.Is(err, registry.ErrNotLinked) {
		e.t.Fatal(err)
	}
	return id
}

func TestNotify(t *testing.T) {
	e := newEnv(t)

	if out := e.mustRun("notify", "the", "build", "is", "green"); out != "notified\n" {
		t.Errorf("output = %q", out)
	}
	if want := []string{"the build is green"}; !slices.Equal(e.ch.sent, want) {
		t.Errorf("sent = %q, want %q", e.ch.sent, want)
	}
	if got := e.linked("m1"); got != "" {
		t.Errorf("a text with no session is linked to %q", got)
	}

	for _, args := range [][]string{{"notify"}, {"notify", " "}} {
		if _, stderr, code := e.regent(args...); code != 2 || !strings.Contains(stderr, "notify needs") {
			t.Errorf("%q: exit %d, stderr %q", args, code, stderr)
		}
	}
	if _, stderr, code := e.regent("notify", "--session", "ffffff", "hello"); code != 1 || !strings.Contains(stderr, "session not found") {
		t.Errorf("unknown session: exit %d, stderr %q", code, stderr)
	}
	if len(e.ch.sent) != 1 {
		t.Errorf("sent = %q, want only the first text", e.ch.sent)
	}
}

func TestNotifyFromASessionIsAboutThatSession(t *testing.T) {
	e := newEnv(t)
	worker := row("aaaaaa", "work", "working")
	worker.Token = "the-token-of-the-worker"
	e.seed(worker)
	e.sender = worker.Token

	e.mustRun("notify", "may", "I", "push?")

	if want := []string{"[aaaaaa] may I push?"}; !slices.Equal(e.ch.sent, want) {
		t.Errorf("sent = %q, want %q", e.ch.sent, want)
	}
	if got := e.linked("m1"); got != "aaaaaa" {
		t.Errorf("the message is linked to %q, want aaaaaa", got)
	}
}

func TestNotifyOptions(t *testing.T) {
	e := newEnv(t)
	e.seed(row("aaaaaa", "personal", "working"))
	e.fake.statuses = map[string]session.Status{"block:aaaaaa": {State: session.StateIdle}}

	e.mustRun("notify", "--session", "aaa", "--option", "Fix them", "--option", "Stop", "the", "tests", "fail")

	if want := []string{"[aaaaaa] the tests fail"}; !slices.Equal(e.ch.sent, want) {
		t.Errorf("sent = %q, want %q", e.ch.sent, want)
	}
	if want := "Fix them=send aaaaaa Fix them, Stop=send aaaaaa Stop"; e.ch.buttons[0] != want {
		t.Errorf("buttons = %q, want %q", e.ch.buttons[0], want)
	}

	// A tap on an option is typed into the session as a text of the user.
	answers := e.bridge(channel.Message{Text: "send aaaaaa Fix them"})
	if want := []string{"[aaaaaa] sent to aaaaaa"}; !slices.Equal(answers, want) {
		t.Errorf("answers = %q, want %q", answers, want)
	}
	if want := []sentText{{personalServer, "block:aaaaaa", session.Codex, "[user]", "Fix them"}}; !slices.Equal(e.fake.sent, want) {
		t.Errorf("typed = %+v, want %+v", e.fake.sent, want)
	}

	// An option needs a session. A call from the shell has none.
	if _, stderr, code := e.regent("notify", "--option", "Yes", "hello"); code != 1 || !strings.Contains(stderr, "an option needs a session") {
		t.Errorf("no session: exit %d, stderr %q", code, stderr)
	}
	for _, args := range [][]string{
		{"notify", "--session", "aaa", "hello", "--option", "Yes"},
		{"notify", "hello", "-session=aaa"},
	} {
		if _, stderr, code := e.regent(args...); code != 2 || !strings.Contains(stderr, "flags go before the text") {
			t.Errorf("%q: exit %d, stderr %q", args, code, stderr)
		}
	}
	// A dash in the text is no flag.
	e.mustRun("notify", "--session", "aaa", "use", "-v", "or", "--verbose")
	if len(e.ch.sent) != 3 || e.ch.sent[2] != "[aaaaaa] use -v or --verbose" {
		t.Errorf("sent = %q, want no message for a refused call", e.ch.sent)
	}
}

func TestNotifyLinksThePartThatWentOut(t *testing.T) {
	e := newEnv(t)
	e.seed(row("aaaaaa", "work", "working"))
	e.ch.sendErr = errors.New("the second part failed")

	_, stderr, code := e.regent("notify", "--session", "aaa", "a long text")

	if code != 1 || !strings.Contains(stderr, "the second part failed") {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}
	if got := e.linked("m1"); got != "aaaaaa" {
		t.Errorf("the part that went out is linked to %q, want aaaaaa", got)
	}
}

func TestReplyGoesIntoTheSession(t *testing.T) {
	e := newEnv(t)
	named := row("aaaaaa", "personal", "working")
	named.Name = "slack-mentions"
	e.seed(named, row("bbbbbb", "work", "working"))
	e.fake.statuses = map[string]session.Status{"block:aaaaaa": {State: session.StateIdle}}

	e.mustRun("notify", "--session", "aaa", "the", "tests", "failed")
	if want := []string{"[slack-mentions aaaaaa] the tests failed"}; !slices.Equal(e.ch.sent, want) {
		t.Errorf("sent = %q, want %q", e.ch.sent, want)
	}

	answers := e.bridge(channel.Message{ReplyTo: "m1", Text: "ls is not a command here"})
	if want := []string{"[slack-mentions aaaaaa] sent to aaaaaa"}; !slices.Equal(answers, want) {
		t.Errorf("answers = %q, want %q", answers, want)
	}
	if want := "Read=read aaaaaa, Stop=stop aaaaaa, Sessions=ls"; e.ch.buttons[1] != want {
		t.Errorf("buttons = %q, want %q", e.ch.buttons[1], want)
	}

	// The answer is linked too, so a reply to it reaches the same session.
	e.bridge(channel.Message{ReplyTo: "m2", Text: "run them again"})
	// A reply with no text, like a sticker, types nothing.
	if answers := e.bridge(channel.Message{ReplyTo: "m1"}); len(answers) != 1 || !strings.Contains(answers[0], "Commands:") {
		t.Errorf("answers to a sticker = %q, want the help text", answers)
	}
	want := []sentText{
		{personalServer, "block:aaaaaa", session.Codex, "[user]", "ls is not a command here"},
		{personalServer, "block:aaaaaa", session.Codex, "[user]", "run them again"},
	}
	if !slices.Equal(e.fake.sent, want) {
		t.Errorf("typed = %+v, want %+v", e.fake.sent, want)
	}
}

func TestBridgeCommands(t *testing.T) {
	e := newEnv(t)
	// Only bbbbbb has a name. The others are like records from before names
	// existed.
	named := row("bbbbbb", "personal", "idle")
	named.Name = "fix_login"
	e.seed(
		row("aaaaaa", "work", "working"),
		named,
		row("cccccc", "work", "working"),
		row("dddddd", "work", "stopped"),
	)
	e.fake.statuses = map[string]session.Status{
		"block:aaaaaa": {State: session.StateWorking},
		"block:bbbbbb": {State: session.StateIdle},
		"block:cccccc": {State: session.StateBlocked, BlockedKind: "permission"},
	}
	e.fake.answer = session.Answer{Text: "# Result\n\nall tests pass\n"}

	answers := e.bridge(
		// A reply to a message with no link is read as a command.
		channel.Message{ReplyTo: "77", Text: "/ls"},
		// A phone keyboard starts a message with a capital letter.
		channel.Message{Text: "Send bbb run the tests\n\nthen  commit"},
		channel.Message{Text: "send ccc hello"},
		channel.Message{Text: "stop aaa no_such"},
		channel.Message{Text: "hello there"},
		channel.Message{Text: "send bbb"},
		channel.Message{Text: "Ls -a"},
		channel.Message{Text: "read bbb"},
	)
	if len(answers) != 8 {
		t.Fatalf("answers = %q, want 8", answers)
	}

	// ls is a Markdown table. The last column is the age, which depends on
	// how fast the test runs.
	ls := strings.Split(answers[0], "\n")
	wantLs := []string{
		"| ID | Name | Kind | State | Host | Folder | Age |",
		"|---|---|---|---|---|---|---|",
		"| `aaaaaa` | - | worker | working | work | app | ",
		// The name is escaped like the folder.
		"| `bbbbbb` | fix\\_login | worker | idle | personal | app | ",
		"| `cccccc` | - | worker | blocked:permission | work | app | ",
	}
	if len(ls) != len(wantLs) {
		t.Fatalf("ls = %q, want %d lines", ls, len(wantLs))
	}
	for i, want := range wantLs {
		if !strings.HasPrefix(ls[i], want) {
			t.Errorf("ls line %d = %q, want it to start with %q", i, ls[i], want)
		}
	}
	if !strings.Contains(answers[6], "| `dddddd` | - | worker | stopped | work | app | ") {
		t.Errorf("ls -a = %q, want the stopped session too", answers[6])
	}
	wantAnswers := []string{
		"[fix\\_login bbbbbb] sent to bbbbbb",
		"[cccccc] session cccccc is blocked:permission, answer the prompt in Rex first",
		// The output and the error are plain text, so the "_" is escaped
		// and Markdown shows it as it is.
		"aaaaaa stopped\n\nsession not found: no\\_such",
	}
	if !slices.Equal(answers[1:4], wantAnswers) {
		t.Errorf("answers = %q, want %q", answers[1:4], wantAnswers)
	}
	for _, help := range answers[4:6] {
		if !strings.Contains(help, "send ID TEXT") || !strings.Contains(help, "A reply to a message about a session") {
			t.Errorf("help = %q", help)
		}
	}
	// The answer of a session is Markdown and goes out as it is.
	if want := "[fix\\_login bbbbbb]\n\n# Result\n\nall tests pass"; answers[7] != want {
		t.Errorf("answer to read = %q, want %q", answers[7], want)
	}

	// Every answer has the buttons for the next step, so only a free text
	// is typed.
	wantButtons := []string{
		// A button label is plain text, so the name is not escaped there.
		"aaaaaa working=read aaaaaa, fix_login bbbbbb idle=read bbbbbb, cccccc blocked:permission=read cccccc, Refresh=ls",
		"Read=read bbbbbb, Stop=stop bbbbbb, Sessions=ls",
		"Read=read cccccc, Stop=stop cccccc, Sessions=ls",
		"Sessions=ls",
		"Sessions=ls",
		"Sessions=ls",
		// aaaaaa was stopped by now. A stopped session has no button.
		"fix_login bbbbbb idle=read bbbbbb, cccccc blocked:permission=read cccccc, Refresh=ls -a",
		"Read=read bbbbbb, Stop=stop bbbbbb, Sessions=ls",
	}
	if !slices.Equal(e.ch.buttons, wantButtons) {
		t.Errorf("buttons = %q, want %q", e.ch.buttons, wantButtons)
	}
	if got, want := buttonsText(e.ch.menu), "List the sessions=ls, Show the commands=help"; got != want {
		t.Errorf("menu = %q, want %q", got, want)
	}

	want := []sentText{{personalServer, "block:bbbbbb", session.Codex, "[user]", "run the tests\n\nthen  commit"}}
	if !slices.Equal(e.fake.sent, want) {
		t.Errorf("typed = %+v, want %+v", e.fake.sent, want)
	}
	if want := []string{workServer + " session:aaaaaa"}; !slices.Equal(e.fake.stopped, want) {
		t.Errorf("stopped = %q, want %q", e.fake.stopped, want)
	}
	for messageID, want := range map[string]string{"m1": "", "m2": "bbbbbb", "m3": "cccccc", "m4": "", "m8": "bbbbbb"} {
		if got := e.linked(messageID); got != want {
			t.Errorf("answer %s is linked to %q, want %q", messageID, got, want)
		}
	}
}
