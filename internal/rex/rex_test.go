package rex

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

type fakeRex struct {
	args   []string
	stdout string
	stderr string
	err    error
}

func (f *fakeRex) client() *Client {
	return &Client{Exec: func(_ context.Context, args []string) ([]byte, []byte, error) {
		f.args = args
		return []byte(f.stdout), []byte(f.stderr), f.err
	}}
}

func TestNewSession(t *testing.T) {
	f := &fakeRex{stdout: `{"session_id":"session:s1","initial_windows":[{"window_id":"window:w1","block_ids":["block:b1"],"revision":1}]}`}
	env := map[string]string{"REGENT_SENDER": "abc123", "A": "two words"}
	got, err := f.client().NewSession(context.Background(), "https://hub", "regent-abc", "lead", "/work", env, []string{"claude", "--flag", "say 'hi' $HOME\nline two"})
	if err != nil {
		t.Fatal(err)
	}
	if got != (Session{ID: "session:s1", Window: "window:w1", Block: "block:b1"}) {
		t.Fatalf("got %+v", got)
	}
	want := []string{"-S", "https://hub", "new", "regent-abc", "--window", "lead", "-c", "/work", "--json", "--env", "A=two words", "--env", "REGENT_SENDER=abc123",
		"--", "claude", "--flag", "say 'hi' $HOME\nline two"}
	if !reflect.DeepEqual(f.args, want) {
		t.Fatalf("args\n got %q\nwant %q", f.args, want)
	}
}

func TestNewSessionBadOutput(t *testing.T) {
	for _, out := range []string{"not json", `{"session_id":"session:s1","initial_windows":[]}`, `{"initial_windows":[{"block_ids":["block:b1"]}]}`} {
		f := &fakeRex{stdout: out}
		if _, err := f.client().NewSession(context.Background(), "", "label", "", "/work", nil, []string{"claude"}); err == nil {
			t.Fatalf("no error for output %q", out)
		}
	}
}

// The JSON of window new has the window at the top level.
func TestNewWindow(t *testing.T) {
	f := &fakeRex{stdout: `{"window_id":"window:w2","block_ids":["block:b2"],"revision":2}`}
	got, err := f.client().NewWindow(context.Background(), "https://hub", "session:s1", "regent-abc", "/work",
		map[string]string{"REGENT_SENDER": "abc123"}, []string{"claude"})
	if err != nil {
		t.Fatal(err)
	}
	if got != (Session{ID: "session:s1", Window: "window:w2", Block: "block:b2"}) {
		t.Fatalf("got %+v", got)
	}
	want := []string{"-S", "https://hub", "window", "new", "-s", "session:s1", "regent-abc", "--focus=false", "-c", "/work", "--json",
		"--env", "REGENT_SENDER=abc123", "--", "claude"}
	if !reflect.DeepEqual(f.args, want) {
		t.Fatalf("args\n got %q\nwant %q", f.args, want)
	}

	f = &fakeRex{stdout: `{"window_id":"window:w2","block_ids":[]}`}
	if _, err := f.client().NewWindow(context.Background(), "", "session:s1", "x", "", nil, []string{"claude"}); err == nil {
		t.Fatal("no error for a window without a block")
	}
}

func TestProgramStatus(t *testing.T) {
	f := &fakeRex{stdout: `{"records":[{"id":"startup/hooks","state":"blocked","kind":"permission","app":"codex","effective_app":"codex","updated_at":"2026-12-25T21:43:50.541375+01:00","owner":{"pid":1,"name":"x"}}]}`}
	got, err := f.client().ProgramStatus(context.Background(), "", "block:b1")
	if err != nil {
		t.Fatal(err)
	}
	want := []Record{{ID: "startup/hooks", State: "blocked", Kind: "permission", UpdatedAt: got[0].UpdatedAt}}
	if !reflect.DeepEqual(got, want) || !got[0].UpdatedAt.Equal(time.Date(2026, 12, 25, 20, 43, 50, 541375000, time.UTC)) {
		t.Fatalf("got %+v", got)
	}
}

func TestPing(t *testing.T) {
	f := &fakeRex{stdout: "regent-abc123\n"}
	if err := f.client().Ping(context.Background(), "https://hub"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"-S", "https://hub", "ls"}; !reflect.DeepEqual(f.args, want) {
		t.Fatalf("args\n got %q\nwant %q", f.args, want)
	}
}

func TestNotFound(t *testing.T) {
	texts := []string{
		`Error: block target "block:00000000-0000-0000-0000-000000000000" not found`,
		`Error: block target "block:does-not-exist" not found: "block:does-not-exist" is not a valid block ID`,
		`Error: session target "nope" not found`,
		`Error: window target "window:01a2b231-4136-73ef-8f3f-23760af1a4a6" not found`,
		`Error: not found: /home/me/.claude/projects/*/no-such-id.jsonl matches nothing`,
	}
	for _, text := range texts {
		f := &fakeRex{stderr: text + "\n", err: errors.New("exit status 3")}
		if _, err := f.client().ProgramStatus(context.Background(), "", "block:b1"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%q: got %v", text, err)
		}
	}
}

func TestOtherFailureKeepsStderr(t *testing.T) {
	exit := errors.New("exit status 4")
	f := &fakeRex{stderr: "Error: connecting to Rex server: probing https://nope.invalid: no such host\n", err: exit}
	err := f.client().Kill(context.Background(), "https://nope.invalid", "session:s1")
	if errors.Is(err, ErrNotFound) || !errors.Is(err, exit) || !strings.Contains(err.Error(), "no such host") {
		t.Fatalf("got %v", err)
	}
}

// Inside a Rex block REX_BLOCK limits rex to the session of that block, so
// New leaves it out. env prints the environment it gets.
func TestNewRunsWithoutRexBlock(t *testing.T) {
	t.Setenv("REX_BLOCK", "block:caller")
	t.Setenv("REX_RUNTIME_DIR", "/run/rex")
	out, _, err := New("env").Exec(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if env := string(out); strings.Contains(env, "REX_BLOCK=") || !strings.Contains(env, "REX_RUNTIME_DIR=/run/rex") {
		t.Errorf("environment of rex:\n%s", env)
	}
}
