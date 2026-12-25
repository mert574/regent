package session

import (
	"context"
	"errors"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mert574/regent/internal/rex"
)

const (
	newOut   = `{"session_id":"session:s1","initial_windows":[{"window_id":"window:w1","block_ids":["block:b1"],"revision":1}]}`
	noRecord = `{"records":[]}`

	claudeTrustOnNo = ` Trust this folder?
 /home/me/src/webhooks
 Files here can run code without asking. Learn more
 ❯ No, exit
   Yes, I trust this folder
 enter to confirm · esc to cancel
`
	claudeTrustOnYes = ` Trust this folder?
 /home/me/src/webhooks
 Files here can run code without asking. Learn more
   No, exit
 ❯ Yes, I trust this folder
 enter to confirm · esc to cancel
`
	codexTrust = `  Folder access
  /tmp/app
  Trust this folder? Codex can read, edit, and run files here, subject to your
  permission settings. Folder settings can run code automatically, even
  without a model request. Continue only if you trust these files. Your trust
  decision will be saved.
› 1. Trust and continue
  2. Back to Agent Command Center
  enter continue · esc back · ^c quit
`
	hooksOnReview = "Hooks need review\n› 1. Review hooks\n  2. Trust all and continue\n  3. Continue without trusting (hooks won't run)\n"
	hooksOnTrust  = "Hooks need review\n  1. Review hooks\n› 2. Trust all and continue\n  3. Continue without trusting (hooks won't run)\n"

	early = "2026-12-25T21:00:00+01:00"
	late  = "2026-12-25T21:05:00+01:00"
)

func record(id, state, kind, updatedAt string) string {
	return `{"id":"` + id + `","state":"` + state + `","kind":"` + kind + `","updated_at":"` + updatedAt + `"}`
}

func records(recs ...string) string {
	return `{"records":[` + strings.Join(recs, ",") + `]}`
}

func one(state string) string {
	return records(record("", state, "", early))
}

func blocked(id, kind string) string {
	return records(record(id, "blocked", kind, early))
}

// fakeRex plays the rex binary. statuses are the program_status outputs and
// screens are the capture outputs, in order. The last one of each repeats.
type fakeRex struct {
	statuses    []string
	screens     []string
	stderr      map[string]string  // subcommand -> stderr, the call then fails
	cancel      context.CancelFunc // called by the first sleep
	calls       [][]string
	sleeps      []time.Duration
	statusSeen  int
	screensSeen int
}

func (f *fakeRex) exec(ctx context.Context, args []string) ([]byte, []byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	f.calls = append(f.calls, args)
	sub := subcommand(args)
	if msg, ok := f.stderr[sub]; ok {
		return nil, []byte(msg), errors.New("exit status 3")
	}
	switch sub {
	case "new":
		return []byte(newOut), nil, nil
	case "block":
		i := min(f.statusSeen, len(f.statuses)-1)
		f.statusSeen++
		return []byte(f.statuses[i]), nil, nil
	case "capture":
		i := min(f.screensSeen, len(f.screens)-1)
		f.screensSeen++
		return []byte(f.screens[i]), nil, nil
	}
	return nil, nil, nil
}

func (f *fakeRex) control() *Control {
	return &Control{
		rex: &rex.Client{Exec: f.exec},
		sleep: func(ctx context.Context, d time.Duration) error {
			f.sleeps = append(f.sleeps, d)
			if f.cancel != nil {
				f.cancel()
			}
			return ctx.Err()
		},
	}
}

// keys returns the keys sent with send-key, in order.
func (f *fakeRex) keys() []string {
	var keys []string
	for _, args := range f.calls {
		if subcommand(args) == "send-key" {
			keys = append(keys, args[len(args)-1])
		}
	}
	return keys
}

func (f *fakeRex) count(sub string) int {
	n := 0
	for _, args := range f.calls {
		if subcommand(args) == sub {
			n++
		}
	}
	return n
}

func (f *fakeRex) slept() time.Duration {
	var total time.Duration
	for _, d := range f.sleeps {
		total += d
	}
	return total
}

func subcommand(args []string) string {
	if args[0] == "-S" {
		return args[2]
	}
	return args[0]
}

func wantCall(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("call\n got %q\nwant %q", got, want)
	}
}

func TestStartClaudeCommandLine(t *testing.T) {
	f := &fakeRex{statuses: []string{one("working")}}
	prompt := "fix the bug in `main.go`\nand say \"done\" $HOME"
	got, err := f.control().Start(context.Background(), StartRequest{
		Server: "https://work", Label: "regent-abc123", Folder: "/src/app", Provider: Claude, Prompt: prompt,
	})
	if err != nil {
		t.Fatal(err)
	}
	id := got.CLISessionID
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(id) {
		t.Fatalf("CLISessionID = %q, want a version 4 UUID", id)
	}
	wantCall(t, f.calls[0], "-S", "https://work", "new", "regent-abc123", "-c", "/src/app", "--json", "--",
		"claude", "--disallowedTools", "AskUserQuestion", "--session-id", id, prompt)
	want := Started{RexSession: "session:s1", RexBlock: "block:b1", CLISessionID: id, Status: Status{State: "working"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	if len(f.sleeps) != 0 {
		t.Fatalf("slept %v", f.sleeps)
	}
}

func TestStartCodexCommandLine(t *testing.T) {
	f := &fakeRex{statuses: []string{one("working")}}
	got, err := f.control().Start(context.Background(), StartRequest{Label: "regent-abc123", Folder: `/src/my "app"\x`, Provider: Codex, Prompt: "hello there"})
	if err != nil {
		t.Fatal(err)
	}
	wantCall(t, f.calls[0], "new", "regent-abc123", "-c", `/src/my "app"\x`, "--json", "--",
		"codex", "-c", `projects={"/src/my \"app\"\\x"={trust_level="trusted"}}`, "hello there")
	if got.CLISessionID != "" {
		t.Fatalf("CLISessionID = %q", got.CLISessionID)
	}
}

func TestStartEmptyPromptLeavesTheArgumentOut(t *testing.T) {
	f := &fakeRex{statuses: []string{one("idle")}}
	got, err := f.control().Start(context.Background(), StartRequest{Label: "l", Folder: "/src/app", Provider: Codex})
	if err != nil {
		t.Fatal(err)
	}
	wantCall(t, f.calls[0], "new", "l", "-c", "/src/app", "--json", "--", "codex", "-c", `projects={"/src/app"={trust_level="trusted"}}`)
	if got.Status.State != "idle" {
		t.Fatalf("state = %q", got.Status.State)
	}
}

func TestStartRefusesBadInput(t *testing.T) {
	for _, req := range []StartRequest{
		{Label: "l", Provider: Claude, Prompt: "--help me"},
		{Label: "l", Provider: Codex, Prompt: "logout"},
		{Label: "l", Provider: "gemini", Prompt: "say hi"},
	} {
		f := &fakeRex{}
		if _, err := f.control().Start(context.Background(), req); err == nil {
			t.Fatalf("%+v: no error", req)
		}
		if len(f.calls) != 0 {
			t.Fatalf("%+v: rex was called: %q", req, f.calls)
		}
	}
}

func TestStartTimeoutReturnsStarting(t *testing.T) {
	f := &fakeRex{statuses: []string{noRecord}}
	got, err := f.control().Start(context.Background(), StartRequest{Label: "l", Provider: Claude, Prompt: "say hi"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != (Status{State: "starting"}) || got.RexSession != "session:s1" {
		t.Fatalf("got %+v", got)
	}
	if f.slept() != 30*time.Second {
		t.Fatalf("slept %v", f.slept())
	}
	if f.count("kill") != 0 {
		t.Fatal("session was killed on timeout")
	}
}

func TestStartAnswersStartupPrompts(t *testing.T) {
	cases := []struct {
		name       string
		id         string
		screens    []string
		wantKeys   []string
		wantAction string
	}{
		{"claude trust", "", []string{claudeTrustOnNo, claudeTrustOnYes}, []string{"down", "enter"}, "trusted the folder"},
		{"codex trust", "startup/trust", []string{codexTrust}, []string{"enter"}, "trusted the folder"},
		{"codex hooks", "startup/hooks", []string{hooksOnReview, hooksOnTrust}, []string{"down", "enter"}, "trusted the Codex hooks"},
		{"slow screen gets one press", "startup/hooks", []string{hooksOnReview, hooksOnReview, hooksOnReview, hooksOnTrust}, []string{"down", "enter"}, "trusted the Codex hooks"},
		{"prompt below old output", "", []string{strings.Repeat("old output\n", 40) + claudeTrustOnYes}, []string{"enter"}, "trusted the folder"},
	}
	for _, tc := range cases {
		f := &fakeRex{statuses: []string{noRecord, blocked(tc.id, "permission"), one("working")}, screens: tc.screens}
		got, err := f.control().Start(context.Background(), StartRequest{Server: "hub", Label: "l", Provider: Claude, Prompt: "say hi"})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got.Status.State != "working" {
			t.Fatalf("%s: state = %q", tc.name, got.Status.State)
		}
		if !reflect.DeepEqual(f.keys(), tc.wantKeys) {
			t.Fatalf("%s: keys = %q", tc.name, f.keys())
		}
		if !reflect.DeepEqual(got.Actions, []string{tc.wantAction}) {
			t.Fatalf("%s: actions = %q", tc.name, got.Actions)
		}
		// The screen is read before the first key.
		wantCall(t, f.calls[3], "-S", "hub", "capture", "-b", "block:b1", "--trim", "--unwrap")
		wantCall(t, f.calls[len(f.calls)-2], "-S", "hub", "send-key", "-b", "block:b1", "enter")
	}
}

func TestStartSendsNoKeyAtOtherPrompts(t *testing.T) {
	cases := []struct {
		name   string
		id     string
		screen string
	}{
		{"permission prompt", "", "Allow this command? (y/n)\n❯ 1. Yes\n  2. No\n"},
		{"claude trust without a cursor line", "", strings.ReplaceAll(claudeTrustOnNo, "❯", " ")},
		{"old claude trust in the scrollback", "", claudeTrustOnYes + strings.Repeat("later output\n", 40)},
		{"codex trust without an id", "", codexTrust},
		{"claude screen under the hooks id", "startup/hooks", claudeTrustOnYes},
		{"hooks screen under the trust id", "startup/trust", hooksOnTrust},
		{"update prompt", "startup/update", hooksOnTrust},
		{"unknown id", "startup/other", claudeTrustOnYes},
	}
	for _, tc := range cases {
		f := &fakeRex{statuses: []string{blocked(tc.id, "question")}, screens: []string{tc.screen}}
		got, err := f.control().Start(context.Background(), StartRequest{Label: "l", Provider: Codex, Prompt: "say hi"})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got.Status != (Status{State: "blocked", BlockedKind: "question", BlockedID: tc.id}) {
			t.Fatalf("%s: got %+v", tc.name, got.Status)
		}
		if len(f.keys()) != 0 || len(got.Actions) != 0 {
			t.Fatalf("%s: keys %q, actions %q", tc.name, f.keys(), got.Actions)
		}
	}
}

func TestStartStopsPressingWhenTheCursorDoesNotMove(t *testing.T) {
	f := &fakeRex{statuses: []string{blocked("startup/hooks", "permission")}, screens: []string{hooksOnReview}}
	got, err := f.control().Start(context.Background(), StartRequest{Label: "l", Provider: Codex, Prompt: "say hi"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != (Status{State: "blocked", BlockedKind: "permission", BlockedID: "startup/hooks"}) {
		t.Fatalf("got %+v", got.Status)
	}
	if !reflect.DeepEqual(f.keys(), []string{"down"}) || len(got.Actions) != 0 {
		t.Fatalf("keys = %q, actions = %q", f.keys(), got.Actions)
	}
}

func TestStartAnswersAPromptOnce(t *testing.T) {
	f := &fakeRex{statuses: []string{blocked("", "permission")}, screens: []string{claudeTrustOnYes}}
	got, err := f.control().Start(context.Background(), StartRequest{Label: "l", Provider: Claude})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != (Status{State: "blocked", BlockedKind: "permission"}) {
		t.Fatalf("got %+v", got.Status)
	}
	if !reflect.DeepEqual(f.keys(), []string{"enter"}) || f.slept() != 30*time.Second {
		t.Fatalf("keys = %q, slept %v", f.keys(), f.slept())
	}
}

func TestStartKillsTheSessionWhenTheWaitFails(t *testing.T) {
	f := &fakeRex{stderr: map[string]string{"block": "Error: connecting to Rex server: no such host"}}
	_, err := f.control().Start(context.Background(), StartRequest{Server: "hub", Label: "regent-abc123", Provider: Claude, Prompt: "say hi"})
	if err == nil || !strings.Contains(err.Error(), "regent-abc123 (session:s1)") {
		t.Fatalf("err = %v, want the label and the session id in it", err)
	}
	wantCall(t, f.calls[len(f.calls)-1], "-S", "hub", "kill", "session:s1")
}

func TestStartReportsAKillThatFailed(t *testing.T) {
	f := &fakeRex{stderr: map[string]string{"block": "Error: no such host", "kill": "Error: kill went wrong"}}
	_, err := f.control().Start(context.Background(), StartRequest{Label: "l", Provider: Claude, Prompt: "say hi"})
	if err == nil || !strings.Contains(err.Error(), "no such host") || !strings.Contains(err.Error(), "kill went wrong") {
		t.Fatalf("err = %v, want both failures in it", err)
	}
}

func TestStartSaysWhenTheCLIExited(t *testing.T) {
	f := &fakeRex{stderr: map[string]string{"block": `Error: block target "block:b1" not found`}}
	_, err := f.control().Start(context.Background(), StartRequest{Label: "l", Provider: Codex, Prompt: "say hi"})
	if err == nil || !strings.Contains(err.Error(), "exited right after start") {
		t.Fatalf("err = %v", err)
	}
	wantCall(t, f.calls[len(f.calls)-1], "kill", "session:s1")
}

func TestStartKillsByLabelWhenRexNewFails(t *testing.T) {
	f := &fakeRex{stderr: map[string]string{"new": "Error: request timed out"}}
	_, err := f.control().Start(context.Background(), StartRequest{Label: "regent-abc123", Provider: Claude, Prompt: "say hi"})
	if err == nil || !strings.Contains(err.Error(), "request timed out") {
		t.Fatalf("err = %v", err)
	}
	wantCall(t, f.calls[len(f.calls)-1], "kill", "regent-abc123")
}

func TestStartKillsTheSessionAfterCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := &fakeRex{statuses: []string{noRecord}, cancel: cancel}
	_, err := f.control().Start(ctx, StartRequest{Label: "l", Provider: Claude, Prompt: "say hi"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	// The fake fails every call that gets a cancelled context.
	wantCall(t, f.calls[len(f.calls)-1], "kill", "session:s1")
}

func TestSendClaude(t *testing.T) {
	f := &fakeRex{}
	if err := f.control().Send(context.Background(), "hub", "block:b1", Claude, "-do the thing"); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 2 {
		t.Fatalf("calls = %q", f.calls)
	}
	wantCall(t, f.calls[0], "-S", "hub", "send", "-b", "block:b1", "--", "-do the thing")
	wantCall(t, f.calls[1], "-S", "hub", "send-key", "-b", "block:b1", "enter")
	if len(f.sleeps) != 0 {
		t.Fatalf("slept %v", f.sleeps)
	}
}

func TestSendCodexWaitsBeforeEnter(t *testing.T) {
	f := &fakeRex{}
	if err := f.control().Send(context.Background(), "", "block:b1", Codex, "hello"); err != nil {
		t.Fatal(err)
	}
	wantCall(t, f.calls[0], "send", "-b", "block:b1", "--", "hello")
	wantCall(t, f.calls[1], "send-key", "-b", "block:b1", "enter")
	if !reflect.DeepEqual(f.sleeps, []time.Duration{2 * time.Second}) {
		t.Fatalf("sleeps = %v", f.sleeps)
	}
}

func TestSendWrapsNewlinesInBracketedPaste(t *testing.T) {
	f := &fakeRex{}
	if err := f.control().Send(context.Background(), "", "block:b1", Claude, "one\ntwo"); err != nil {
		t.Fatal(err)
	}
	wantCall(t, f.calls[0], "send", "-b", "block:b1", "--", "\x1b[200~one\ntwo\x1b[201~")
	wantCall(t, f.calls[1], "send-key", "-b", "block:b1", "enter")
}

func TestSendRefusesEmptyText(t *testing.T) {
	f := &fakeRex{}
	if err := f.control().Send(context.Background(), "", "block:b1", Claude, ""); err == nil || len(f.calls) != 0 {
		t.Fatalf("err = %v, calls = %q", err, f.calls)
	}
}

func TestStatusPicksTheRightRecord(t *testing.T) {
	cases := []struct {
		name string
		out  string
		want Status
	}{
		{"no record", noRecord, Status{State: "starting"}},
		{"one record", one("idle"), Status{State: "idle"}},
		{"kind is dropped when not blocked", records(record("", "working", "permission", late)), Status{State: "working"}},
		{"newest wins", records(record("", "working", "", early), record("", "done", "", late)), Status{State: "done"}},
		{"newest wins in any order", records(record("", "done", "", late), record("", "working", "", early)), Status{State: "done"}},
		{"blocked wins over newer", records(record("", "blocked", "question", early), record("", "working", "", late)), Status{State: "blocked", BlockedKind: "question"}},
		{"blocked wins when listed last", records(record("", "working", "", late), record("", "blocked", "auth", early)), Status{State: "blocked", BlockedKind: "auth"}},
		{"newest blocked wins", records(record("a", "blocked", "permission", early), record("b", "blocked", "question", late)), Status{State: "blocked", BlockedKind: "question", BlockedID: "b"}},
	}
	for _, tc := range cases {
		f := &fakeRex{statuses: []string{tc.out}}
		got, err := f.control().Status(context.Background(), "hub", "block:b1")
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got != tc.want {
			t.Fatalf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
		wantCall(t, f.calls[0], "-S", "hub", "block", "call", "-b", "block:b1", "program_status")
	}
}

func TestStatusGone(t *testing.T) {
	f := &fakeRex{stderr: map[string]string{"block": `Error: block target "block:b1" not found`}}
	got, err := f.control().Status(context.Background(), "", "block:b1")
	if err != nil || got != (Status{State: "gone"}) {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestStatusOtherFailureIsAnError(t *testing.T) {
	f := &fakeRex{stderr: map[string]string{"block": "Error: connecting to Rex server: no such host"}}
	if _, err := f.control().Status(context.Background(), "https://nope", "block:b1"); err == nil {
		t.Fatal("no error")
	}
}

func TestStop(t *testing.T) {
	f := &fakeRex{}
	if err := f.control().Stop(context.Background(), "hub", "session:s1"); err != nil {
		t.Fatal(err)
	}
	wantCall(t, f.calls[0], "-S", "hub", "kill", "session:s1")
}

func TestStopAlreadyGone(t *testing.T) {
	f := &fakeRex{stderr: map[string]string{"kill": `Error: session target "session:s1" not found`}}
	if err := f.control().Stop(context.Background(), "", "session:s1"); err != nil {
		t.Fatal(err)
	}
}

func TestStopOtherFailureIsAnError(t *testing.T) {
	f := &fakeRex{stderr: map[string]string{"kill": "Error: connecting to Rex server: no such host"}}
	if err := f.control().Stop(context.Background(), "https://nope", "session:s1"); err == nil {
		t.Fatal("no error")
	}
}
