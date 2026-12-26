package session

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mert574/regent/internal/rex"
)

const (
	newOut    = `{"session_id":"session:s1","initial_windows":[{"window_id":"window:w1","block_ids":["block:b1"],"revision":1}]}`
	windowOut = `{"window_id":"window:w2","block_ids":["block:b2"],"revision":2}`
	noRecord  = `{"records":[]}`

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
// inputs are the format outputs in the same way, claudeEmpty when there are
// none.
type fakeRex struct {
	statuses    []string
	screens     []string
	inputs      []string
	inputsSeen  int
	failFormat  int               // the format call, counted from 1, that fails
	remote      map[string]string // files on the server for cp, path under the home folder -> content
	stderr      map[string]string // subcommand -> stderr, the call then fails
	noSession   bool              // the server has no session until rex new runs
	inspect     string            // the output of session inspect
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
	// window and session take a second word, like "window new".
	if (sub == "window" || sub == "session") && len(args) > 1 {
		sub += " " + args[slices.Index(args, sub)+1]
	}
	if msg, ok := f.stderr[sub]; ok {
		return nil, []byte(msg), errors.New("exit status 3")
	}
	switch sub {
	case "new":
		f.noSession = false
		return []byte(newOut), nil, nil
	case "window new":
		return []byte(windowOut), nil, nil
	case "session inspect":
		return []byte(f.inspect), nil, nil
	case "block":
		if slices.Contains(args, "format") {
			f.inputsSeen++
			if f.inputsSeen == f.failFormat {
				return nil, []byte("Error: connection reset"), errors.New("exit status 1")
			}
			screen := claudeEmpty
			if len(f.inputs) > 0 {
				screen = f.inputs[min(f.inputsSeen, len(f.inputs))-1]
			}
			out, err := json.Marshal(map[string]string{"content": screen})
			return out, nil, err
		}
		i := min(f.statusSeen, len(f.statuses)-1)
		f.statusSeen++
		return []byte(f.statuses[i]), nil, nil
	case "capture":
		i := min(f.screensSeen, len(f.screens)-1)
		f.screensSeen++
		return []byte(f.screens[i]), nil, nil
	case "cp":
		if f.noSession {
			return nil, []byte("Error: the server has no session to hold the copy's block; create one with rex new"), errors.New("exit status 3")
		}
		pattern, dir := strings.TrimPrefix(args[len(args)-2], ":"), args[len(args)-1]
		copied := false
		for name, content := range f.remote {
			if ok, _ := path.Match(pattern, name); ok {
				if err := os.WriteFile(filepath.Join(dir, path.Base(name)), []byte(content), 0o600); err != nil {
					return nil, nil, err
				}
				copied = true
			}
		}
		if !copied {
			return nil, []byte("Error: not found: /home/me/" + pattern + " matches nothing"), errors.New("exit status 1")
		}
	}
	return nil, nil, nil
}

func (f *fakeRex) control() *Control {
	return &Control{
		rex: &rex.Client{Exec: f.exec},
		sleep: func(ctx context.Context, d time.Duration) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			f.sleeps = append(f.sleeps, d)
			return nil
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

func subcommands(calls [][]string) []string {
	var out []string
	for _, args := range calls {
		out = append(out, subcommand(args))
	}
	return out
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

func TestCreateClaudeCommandLine(t *testing.T) {
	f := &fakeRex{}
	prompt := "fix the bug in `main.go`\nand say \"done\" $HOME"
	got, err := f.control().Create(context.Background(), StartRequest{
		Server: "https://work", UniqueLabel: "regent-abc123", Label: "fix-bug", Window: "lead", Folder: "/src/app", Provider: Claude, Prompt: prompt,
		Env: map[string]string{"REGENT_SENDER": "abc123"},
	})
	if err != nil {
		t.Fatal(err)
	}
	id := got.CLISessionID
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(id) {
		t.Fatalf("CLISessionID = %q, want a version 4 UUID", id)
	}
	if got != (Created{RexSession: "session:s1", RexBlock: "block:b1", CLISessionID: id}) {
		t.Fatalf("got %+v", got)
	}
	// Create does not wait for the CLI, so it only makes and renames the session.
	if len(f.calls) != 2 {
		t.Fatalf("calls = %q", f.calls)
	}
	wantCall(t, f.calls[0], "-S", "https://work", "new", "regent-abc123", "--window", "lead", "-c", "/src/app", "--json", "--env", "REGENT_SENDER=abc123", "--",
		"claude", "--disallowedTools", "AskUserQuestion", "--session-id", id, prompt)
	wantCall(t, f.calls[1], "-S", "https://work", "session", "rename", "session:s1", "fix-bug")
}

func TestCreateTab(t *testing.T) {
	f := &fakeRex{}
	got, err := f.control().Create(context.Background(), StartRequest{
		Server: "hub", UniqueLabel: "regent-abc123", Label: "fix-bug", Window: "worker: fix-bug", ParentSession: "session:p1",
		Folder: "/src/app", Provider: Codex,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != (Created{RexSession: "session:p1", RexWindow: "window:w2", RexBlock: "block:b2"}) {
		t.Fatalf("got %+v", got)
	}
	if len(f.calls) != 2 {
		t.Fatalf("calls = %q", f.calls)
	}
	wantCall(t, f.calls[0], "-S", "hub", "window", "new", "-s", "session:p1", "regent-abc123", "--focus=false", "-c", "/src/app", "--json", "--",
		"codex", "-c", `projects={"/src/app"={trust_level="trusted"}}`, "-c", "check_for_update_on_startup=false")
	wantCall(t, f.calls[1], "-S", "hub", "window", "rename", "window:w2", "worker: fix-bug", "-s", "session:p1")
}

func TestCreateTabFallsBackToASessionWhenTheParentIsGone(t *testing.T) {
	f := &fakeRex{stderr: map[string]string{"window new": `Error: session target "session:p1" not found`}}
	got, err := f.control().Create(context.Background(), StartRequest{
		UniqueLabel: "regent-abc123", Label: "fix-bug", Window: "worker: fix-bug", ParentSession: "session:p1", Provider: Codex,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != (Created{RexSession: "session:s1", RexBlock: "block:b1"}) {
		t.Fatalf("got %+v, want a session of its own", got)
	}
	if want := []string{"window", "new", "session"}; !slices.Equal(subcommands(f.calls), want) {
		t.Fatalf("calls = %q", f.calls)
	}
}

// A tab that failed must not take the parent session with it.
func TestCreateTabClosesOnlyTheTabWhenRexFails(t *testing.T) {
	f := &fakeRex{stderr: map[string]string{"window new": "Error: request timed out"}}
	_, err := f.control().Create(context.Background(), StartRequest{
		UniqueLabel: "regent-abc123", ParentSession: "session:p1", Provider: Claude, Prompt: "say hi",
	})
	if err == nil || !strings.Contains(err.Error(), "request timed out") {
		t.Fatalf("err = %v", err)
	}
	if len(f.calls) != 2 {
		t.Fatalf("calls = %q", f.calls)
	}
	wantCall(t, f.calls[1], "window", "close", "regent-abc123", "-s", "session:p1")
}

func TestCreateKeepsTheSessionWhenTheRenameFails(t *testing.T) {
	f := &fakeRex{stderr: map[string]string{"session rename": "Error: rename went wrong"}}
	got, err := f.control().Create(context.Background(), StartRequest{UniqueLabel: "regent-abc123", Label: "fix-bug", Provider: Codex})
	if err != nil {
		t.Fatal(err)
	}
	if got.RexBlock != "block:b1" || got.LabelErr == nil || !strings.Contains(got.LabelErr.Error(), "rename went wrong") {
		t.Fatalf("got %+v", got)
	}
}

// The CLI in the tab window:w2 renamed the whole session and its tab.
func TestKeepLabelsRenamesBack(t *testing.T) {
	f := &fakeRex{inspect: `{"label":"write-pong","windows":[{"window_id":"window:w1","label":"lead"},{"window_id":"window:w2","label":"pong"}]}`}
	changed, err := f.control().KeepLabels(context.Background(), "hub", "session:s1", "fix-bug", "window:w2", "worker: tests")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"write-pong -> fix-bug", "pong -> worker: tests"}; !reflect.DeepEqual(changed, want) {
		t.Fatalf("changed = %q, want %q", changed, want)
	}
	if len(f.calls) != 3 {
		t.Fatalf("calls = %q", f.calls)
	}
	wantCall(t, f.calls[0], "-S", "hub", "session", "inspect", "session:s1", "--json")
	wantCall(t, f.calls[1], "-S", "hub", "session", "rename", "session:s1", "fix-bug")
	wantCall(t, f.calls[2], "-S", "hub", "window", "rename", "window:w2", "worker: tests", "-s", "session:s1")
}

func TestKeepLabelsChangesNothingWhenTheLabelsAreRight(t *testing.T) {
	f := &fakeRex{inspect: `{"label":"fix-bug","windows":[{"window_id":"window:w1","label":"lead"}]}`}
	changed, err := f.control().KeepLabels(context.Background(), "hub", "session:s1", "fix-bug", "", "lead")
	if err != nil || changed != nil {
		t.Fatalf("changed = %q, err = %v", changed, err)
	}
	if got := subcommands(f.calls); !reflect.DeepEqual(got, []string{"session"}) {
		t.Fatalf("calls = %q", f.calls)
	}
}

func TestCreateCodexCommandLine(t *testing.T) {
	f := &fakeRex{}
	got, err := f.control().Create(context.Background(), StartRequest{UniqueLabel: "regent-abc123", Folder: `/src/my "app"\x`, Provider: Codex, Prompt: "hello there"})
	if err != nil {
		t.Fatal(err)
	}
	wantCall(t, f.calls[0], "new", "regent-abc123", "-c", `/src/my "app"\x`, "--json", "--",
		"codex", "-c", `projects={"/src/my \"app\"\\x"={trust_level="trusted"}}`, "-c", "check_for_update_on_startup=false", "hello there")
	if got.CLISessionID != "" {
		t.Fatalf("CLISessionID = %q", got.CLISessionID)
	}
}

func TestCreateWithAModel(t *testing.T) {
	f := &fakeRex{}
	got, err := f.control().Create(context.Background(), StartRequest{UniqueLabel: "l", Folder: "/src/app", Provider: Claude, Model: "opus", Prompt: "say hi"})
	if err != nil {
		t.Fatal(err)
	}
	wantCall(t, f.calls[0], "new", "l", "-c", "/src/app", "--json", "--",
		"claude", "--disallowedTools", "AskUserQuestion", "--session-id", got.CLISessionID, "--model", "opus", "say hi")

	if _, err := f.control().Create(context.Background(), StartRequest{UniqueLabel: "l", Folder: "/src/app", Provider: Codex, Model: "gpt-5", Prompt: "say hi"}); err != nil {
		t.Fatal(err)
	}
	wantCall(t, f.calls[2], "new", "l", "-c", "/src/app", "--json", "--",
		"codex", "-c", `projects={"/src/app"={trust_level="trusted"}}`, "-c", "check_for_update_on_startup=false", "-m", "gpt-5", "say hi")
}

func TestCreateEmptyPromptLeavesTheArgumentOut(t *testing.T) {
	f := &fakeRex{}
	if _, err := f.control().Create(context.Background(), StartRequest{UniqueLabel: "l", Folder: "/src/app", Provider: Codex}); err != nil {
		t.Fatal(err)
	}
	wantCall(t, f.calls[0], "new", "l", "-c", "/src/app", "--json", "--",
		"codex", "-c", `projects={"/src/app"={trust_level="trusted"}}`, "-c", "check_for_update_on_startup=false")
}

func TestCreateRefusesBadInput(t *testing.T) {
	for _, req := range []StartRequest{
		{UniqueLabel: "l", Provider: Claude, Prompt: "--help me"},
		{UniqueLabel: "l", Provider: Codex, Prompt: "logout"},
		{UniqueLabel: "l", Provider: "gemini", Prompt: "say hi"}} {
		f := &fakeRex{}
		if _, err := f.control().Create(context.Background(), req); err == nil {
			t.Fatalf("%+v: no error", req)
		}
		if len(f.calls) != 0 {
			t.Fatalf("%+v: rex was called: %q", req, f.calls)
		}
	}
}

func TestCreateKillsByLabelWhenRexNewFails(t *testing.T) {
	f := &fakeRex{stderr: map[string]string{"new": "Error: request timed out", "kill": "Error: kill went wrong"}}
	_, err := f.control().Create(context.Background(), StartRequest{Server: "hub", UniqueLabel: "regent-abc123", Provider: Claude, Prompt: "say hi"})
	if err == nil || !strings.Contains(err.Error(), "request timed out") || !strings.Contains(err.Error(), "kill went wrong") {
		t.Fatalf("err = %v, want both failures in it", err)
	}
	wantCall(t, f.calls[len(f.calls)-1], "-S", "hub", "kill", "regent-abc123")
}

func TestCreateKillsByLabelAfterCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := &fakeRex{}
	_, err := f.control().Create(ctx, StartRequest{UniqueLabel: "regent-abc123", Provider: Claude, Prompt: "say hi"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	// The fake fails every call that gets a cancelled context and does not note it.
	if len(f.calls) != 1 {
		t.Fatalf("calls = %q", f.calls)
	}
	wantCall(t, f.calls[0], "kill", "regent-abc123")
}

func TestAwaitReadyTimeoutReturnsStarting(t *testing.T) {
	f := &fakeRex{statuses: []string{noRecord}}
	status, actions, err := f.control().AwaitReady(context.Background(), "", "block:b1")
	if err != nil {
		t.Fatal(err)
	}
	if status != (Status{State: "starting"}) || len(actions) != 0 {
		t.Fatalf("got %+v, %q", status, actions)
	}
	if f.slept() != 30*time.Second {
		t.Fatalf("slept %v", f.slept())
	}
}

func TestAwaitReadyAnswersStartupPrompts(t *testing.T) {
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
		status, actions, err := f.control().AwaitReady(context.Background(), "hub", "block:b1")
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if status.State != "working" {
			t.Fatalf("%s: state = %q", tc.name, status.State)
		}
		if !reflect.DeepEqual(f.keys(), tc.wantKeys) {
			t.Fatalf("%s: keys = %q", tc.name, f.keys())
		}
		if !reflect.DeepEqual(actions, []string{tc.wantAction}) {
			t.Fatalf("%s: actions = %q", tc.name, actions)
		}
		// The screen is read before the first key.
		wantCall(t, f.calls[2], "-S", "hub", "capture", "-b", "block:b1", "--trim", "--unwrap")
		wantCall(t, f.calls[len(f.calls)-2], "-S", "hub", "send-key", "-b", "block:b1", "enter")
	}
}

func TestAwaitReadySendsNoKeyAtOtherPrompts(t *testing.T) {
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
		status, actions, err := f.control().AwaitReady(context.Background(), "", "block:b1")
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if status.UpdatedAt = (time.Time{}); status != (Status{State: "blocked", BlockedKind: "question", BlockedID: tc.id}) {
			t.Fatalf("%s: got %+v", tc.name, status)
		}
		if len(f.keys()) != 0 || len(actions) != 0 {
			t.Fatalf("%s: keys %q, actions %q", tc.name, f.keys(), actions)
		}
	}
}

func TestAwaitReadyStopsPressingWhenTheCursorDoesNotMove(t *testing.T) {
	f := &fakeRex{statuses: []string{blocked("startup/hooks", "permission")}, screens: []string{hooksOnReview}}
	status, actions, err := f.control().AwaitReady(context.Background(), "", "block:b1")
	if err != nil {
		t.Fatal(err)
	}
	if status.UpdatedAt = (time.Time{}); status != (Status{State: "blocked", BlockedKind: "permission", BlockedID: "startup/hooks"}) {
		t.Fatalf("got %+v", status)
	}
	if !reflect.DeepEqual(f.keys(), []string{"down"}) || len(actions) != 0 {
		t.Fatalf("keys = %q, actions = %q", f.keys(), actions)
	}
}

func TestAwaitReadyAnswersAPromptOnce(t *testing.T) {
	f := &fakeRex{statuses: []string{blocked("", "permission")}, screens: []string{claudeTrustOnYes}}
	status, _, err := f.control().AwaitReady(context.Background(), "", "block:b1")
	if err != nil {
		t.Fatal(err)
	}
	if status.UpdatedAt = (time.Time{}); status != (Status{State: "blocked", BlockedKind: "permission"}) {
		t.Fatalf("got %+v", status)
	}
	if !reflect.DeepEqual(f.keys(), []string{"enter"}) || f.slept() != 30*time.Second {
		t.Fatalf("keys = %q, slept %v", f.keys(), f.slept())
	}
}

func TestAwaitReadyLeavesTheKillToTheCaller(t *testing.T) {
	cases := map[string]string{
		"Error: connecting to Rex server: no such host": "no such host",
		`Error: block target "block:b1" not found`:      "exited right after start",
	}
	for stderr, want := range cases {
		f := &fakeRex{stderr: map[string]string{"block": stderr}}
		_, _, err := f.control().AwaitReady(context.Background(), "", "block:b1")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v, want %q in it", err, want)
		}
		if f.count("kill") != 0 {
			t.Fatalf("calls = %q, want no kill", f.calls)
		}
	}
}

func TestSendTypesTheTagAndTheTextInOneWrite(t *testing.T) {
	cases := map[string]string{
		"one line":  "[lead abc123] one line",
		"one\ntwo":  "[lead abc123] \x1b[200~one\ntwo\x1b[201~",
		"one\rtwo":  "[lead abc123] \x1b[200~one\rtwo\x1b[201~",
		"one\r\n\n": "[lead abc123] \x1b[200~one\r\n\n\x1b[201~",
	}
	for text, want := range cases {
		f := &fakeRex{}
		if err := f.control().Send(context.Background(), "hub", "block:b1", Claude, "[lead abc123]", text); err != nil {
			t.Fatal(err)
		}
		if len(f.calls) != 3 {
			t.Fatalf("%q: calls = %q", text, f.calls)
		}
		wantCall(t, f.calls[0], "-S", "hub", "block", "call", "-b", "block:b1", "format", `{"format":"vt","extra_cursor":true}`)
		wantCall(t, f.calls[1], "-S", "hub", "send", "-b", "block:b1", "--", want)
		wantCall(t, f.calls[2], "-S", "hub", "send-key", "-b", "block:b1", "enter")
		if len(f.sleeps) != 0 {
			t.Fatalf("slept %v", f.sleeps)
		}
	}
}

func TestSendWithoutATagTypesTheTextAlone(t *testing.T) {
	for _, text := range []string{"/goal the tests pass, or you have asked your lead a question", "-do the thing"} {
		f := &fakeRex{}
		if err := f.control().Send(context.Background(), "", "block:b1", Claude, "", text); err != nil {
			t.Fatal(err)
		}
		if len(f.calls) != 3 {
			t.Fatalf("calls = %q", f.calls)
		}
		wantCall(t, f.calls[1], "send", "-b", "block:b1", "--", text)
		wantCall(t, f.calls[2], "send-key", "-b", "block:b1", "enter")
	}
}

func TestSendCodexWaitsBeforeEnter(t *testing.T) {
	f := &fakeRex{inputs: []string{codexEmpty, codexWith("[main] hello")}}
	if err := f.control().Send(context.Background(), "", "block:b1", Codex, "[main]", "hello"); err != nil {
		t.Fatal(err)
	}
	wantCall(t, f.calls[1], "send", "-b", "block:b1", "--", "[main] hello")
	wantCall(t, f.calls[2], "block", "call", "-b", "block:b1", "format", `{"format":"vt","extra_cursor":true}`)
	wantCall(t, f.calls[3], "send-key", "-b", "block:b1", "enter")
	if !reflect.DeepEqual(f.sleeps, []time.Duration{2 * time.Second}) {
		t.Fatalf("sleeps = %v", f.sleeps)
	}
}

func TestSendCodexLeavesALineTheUserEditedInThePause(t *testing.T) {
	f := &fakeRex{inputs: []string{codexEmpty, codexWith("[main] hellox")}}
	err := f.control().Send(context.Background(), "", "block:b1", Codex, "[main]", "hello")
	if !errors.Is(err, ErrTypedNotSent) || f.count("send-key") != 0 {
		t.Fatalf("err = %v, calls = %q, want ErrTypedNotSent and no key", err, f.calls)
	}
}

func TestSendCodexReportsAFailedReadAfterTyping(t *testing.T) {
	f := &fakeRex{inputs: []string{codexEmpty}, failFormat: 2}
	err := f.control().Send(context.Background(), "", "block:b1", Codex, "[main]", "hello")
	if !errors.Is(err, ErrTypedNotSent) || f.count("send-key") != 0 {
		t.Fatalf("err = %v, calls = %q, want ErrTypedNotSent and no key", err, f.calls)
	}
}

func TestSendTypesNothingWhileTheInputLineHasText(t *testing.T) {
	cases := map[string]Provider{claudeTyped: Claude, codexTyped: Codex, "no input line\x1b[1;1H\n": Claude}
	for input, provider := range cases {
		f := &fakeRex{inputs: []string{input}}
		err := f.control().Send(context.Background(), "", "block:b1", provider, "[main]", "hello")
		if !errors.Is(err, ErrInputBusy) || len(f.calls) != 1 {
			t.Fatalf("%q: err = %v, calls = %q", input, err, f.calls)
		}
	}
}

func TestSendRefusesEmptyTextAndEscape(t *testing.T) {
	for _, text := range []string{"", "one\x1b[201~two\nthree"} {
		f := &fakeRex{}
		if err := f.control().Send(context.Background(), "", "block:b1", Claude, "[main]", text); err == nil || len(f.calls) != 0 {
			t.Fatalf("%q: err = %v, calls = %q", text, err, f.calls)
		}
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
		at := got.UpdatedAt
		got.UpdatedAt = time.Time{}
		if got != tc.want {
			t.Fatalf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
		// The time is the one of the record that won.
		if tc.want.State == "done" && at.Format(time.RFC3339) != late {
			t.Fatalf("%s: UpdatedAt = %v, want %s", tc.name, at, late)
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
	if err := f.control().Stop(context.Background(), "hub", "session:s1", ""); err != nil {
		t.Fatal(err)
	}
	wantCall(t, f.calls[0], "-S", "hub", "kill", "session:s1")
}

func TestStopTab(t *testing.T) {
	f := &fakeRex{stderr: map[string]string{"window close": `Error: window target "window:w2" not found`}}
	if err := f.control().Stop(context.Background(), "hub", "session:p1", "window:w2"); err != nil {
		t.Fatal(err)
	}
	wantCall(t, f.calls[0], "-S", "hub", "window", "close", "window:w2", "-s", "session:p1")
}

func TestStopAlreadyGone(t *testing.T) {
	f := &fakeRex{stderr: map[string]string{"kill": `Error: session target "session:s1" not found`}}
	if err := f.control().Stop(context.Background(), "", "session:s1", ""); err != nil {
		t.Fatal(err)
	}
}

func TestStopOtherFailureIsAnError(t *testing.T) {
	f := &fakeRex{stderr: map[string]string{"kill": "Error: connecting to Rex server: no such host"}}
	if err := f.control().Stop(context.Background(), "https://nope", "session:s1", ""); err == nil {
		t.Fatal("no error")
	}
}
