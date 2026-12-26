package session

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	claudeID   = "11111111-2222-4333-8444-555555555555"
	codexID    = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	wantAnswer = "All 12 tests pass.\nDONE: ran go test, nothing is open."
)

// The Codex fixture starts at this time.
var codexStart = time.Date(2026, 12, 25, 20, 16, 0, 400_000_000, time.UTC)

func fixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// rollout returns the path Codex gives a transcript and a transcript with no
// answer in it.
func rollout(id, folder string, start time.Time) (string, string) {
	name := start.Local().Format(".codex/sessions/2006/01/02/rollout-2006-01-02T15-04-05-") + id + ".jsonl"
	meta := `{"type":"session_meta","payload":{"id":"` + id + `","cwd":"` + folder + `","timestamp":"` + start.UTC().Format(time.RFC3339Nano) + `"}}` + "\n"
	return name, meta
}

// copyDir returns the folder that the cp call wrote to.
func copyDir(args []string) string {
	return strings.TrimSuffix(args[len(args)-1], "/")
}

func TestLastAnswerClaude(t *testing.T) {
	f := &fakeRex{remote: map[string]string{
		".claude/projects/-work-project/" + claudeID + ".jsonl":                   fixture(t, "claude.jsonl"),
		".claude/projects/-work-other/99999999-2222-4333-8444-555555555555.jsonl": `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"another session"}]}}`,
	}}
	got, err := f.control().LastAnswer(context.Background(), ReadRequest{Server: "hub", Provider: Claude, CLISessionID: claudeID})
	if err != nil {
		t.Fatal(err)
	}
	if got != (Answer{Text: wantAnswer, CLISessionID: claudeID}) {
		t.Fatalf("got %+v", got)
	}
	if len(f.calls) != 1 {
		t.Fatalf("calls = %q", f.calls)
	}
	dir := copyDir(f.calls[0])
	wantCall(t, f.calls[0], "-S", "hub", "cp", ":.claude/projects/*/"+claudeID+".jsonl", dir+"/")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the temp folder %s is still there", dir)
	}
}

func TestLastAnswerCodexWithID(t *testing.T) {
	name, _ := rollout(codexID, "/private/tmp/app", codexStart)
	f := &fakeRex{remote: map[string]string{name: fixture(t, "codex.jsonl")}}
	// With an id, the folder and the start time play no part.
	got, err := f.control().LastAnswer(context.Background(), ReadRequest{Provider: Codex, CLISessionID: codexID, Folder: "/somewhere/else", StartedAt: codexStart.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if got != (Answer{Text: wantAnswer, CLISessionID: codexID}) {
		t.Fatalf("got %+v", got)
	}
	wantCall(t, f.calls[0], "cp", ":.codex/sessions/*/*/*/rollout-*-"+codexID+".jsonl", copyDir(f.calls[0])+"/")
}

func TestLastAnswerFindsTheCodexSession(t *testing.T) {
	// regent noted the start 3 seconds after Codex did.
	startedAt := codexStart.Add(3 * time.Second)
	right, _ := rollout(codexID, "/private/tmp/app", codexStart)
	older, olderMeta := rollout("00000000-0000-4000-8000-000000000001", "/private/tmp/app", codexStart.Add(-20*time.Second))
	// Another folder with the same last part, started a moment earlier.
	other, otherMeta := rollout("00000000-0000-4000-8000-000000000002", "/private/elsewhere/app", codexStart.Add(-time.Second))
	later, laterMeta := rollout("00000000-0000-4000-8000-000000000003", "/private/tmp/app", codexStart.Add(90*time.Second))
	f := &fakeRex{remote: map[string]string{right: fixture(t, "codex.jsonl"), older: olderMeta, other: otherMeta, later: laterMeta}}

	got, err := f.control().LastAnswer(context.Background(), ReadRequest{Provider: Codex, Folder: "/tmp/app/", StartedAt: startedAt})
	if err != nil {
		t.Fatal(err)
	}
	if got != (Answer{Text: wantAnswer, CLISessionID: codexID}) {
		t.Fatalf("got %+v", got)
	}
	// It looks at three minutes, from 5 seconds before the start.
	if len(f.calls) != 3 {
		t.Fatalf("calls = %q", f.calls)
	}
	for i, call := range f.calls {
		minute := startedAt.Add(-5*time.Second + time.Duration(i)*time.Minute)
		wantCall(t, call, "cp", minute.Local().Format(":.codex/sessions/2006/01/02/rollout-2006-01-02T15-04-*.jsonl"), copyDir(call)+"/")
	}
}

func TestLastAnswerFindsASessionFromTheMinuteBefore(t *testing.T) {
	codexNoted := time.Date(2026, 12, 25, 11, 59, 58, 0, time.UTC)
	name, meta := rollout(codexID, "/work/app", codexNoted)
	f := &fakeRex{remote: map[string]string{name: meta}}
	got, err := f.control().LastAnswer(context.Background(), ReadRequest{Provider: Codex, Folder: "/work/app", StartedAt: codexNoted.Add(4 * time.Second)})
	if !errors.Is(err, ErrNoAnswer) || got.CLISessionID != codexID {
		t.Fatalf("got %+v, %v", got, err)
	}
	// The search of the whole day would be a fourth call.
	if len(f.calls) != 3 {
		t.Fatalf("calls = %q", f.calls)
	}
}

func TestLastAnswerLooksAtTheWholeDayNext(t *testing.T) {
	startedAt := codexStart.Add(-2 * time.Second)
	// The file name is 10 minutes off, as with a clock that is wrong.
	name, _ := rollout(codexID, "/private/tmp/app", codexStart.Add(10*time.Minute))
	f := &fakeRex{remote: map[string]string{name: fixture(t, "codex.jsonl")}}
	got, err := f.control().LastAnswer(context.Background(), ReadRequest{Provider: Codex, Folder: "/tmp/app", StartedAt: startedAt})
	if err != nil {
		t.Fatal(err)
	}
	if got != (Answer{Text: wantAnswer, CLISessionID: codexID}) {
		t.Fatalf("got %+v", got)
	}
	last := f.calls[len(f.calls)-1]
	wantCall(t, last, "cp", startedAt.Local().Format(":.codex/sessions/2006/01/02/rollout-*.jsonl"), copyDir(last)+"/")
	if len(f.calls) != 4 {
		t.Fatalf("calls = %q", f.calls)
	}
}

func TestLastAnswerNoAnswerYet(t *testing.T) {
	name, meta := rollout(codexID, "/private/tmp/app", codexStart)
	noText := `{"type":"assistant","isSidechain":false,"message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_01","name":"Bash","input":{}}]}}` + "\n"
	cases := []struct {
		name   string
		remote map[string]string
		req    ReadRequest
		wantID string
	}{
		{"claude has no transcript", nil, ReadRequest{Provider: Claude, CLISessionID: claudeID}, claudeID},
		{"claude has no text", map[string]string{".claude/projects/-work-project/" + claudeID + ".jsonl": noText}, ReadRequest{Provider: Claude, CLISessionID: claudeID}, claudeID},
		{"codex has no transcript", nil, ReadRequest{Provider: Codex, Folder: "/tmp/app", StartedAt: codexStart}, ""},
		{"codex found but silent", map[string]string{name: meta}, ReadRequest{Provider: Codex, Folder: "/tmp/app", StartedAt: codexStart}, codexID},
	}
	for _, tc := range cases {
		f := &fakeRex{remote: tc.remote}
		got, err := f.control().LastAnswer(context.Background(), tc.req)
		if !errors.Is(err, ErrNoAnswer) {
			t.Fatalf("%s: err = %v", tc.name, err)
		}
		if got != (Answer{CLISessionID: tc.wantID}) {
			t.Fatalf("%s: got %+v", tc.name, got)
		}
	}
}

// rex cp needs a session on the server. LastAnswer opens a short one for the
// copies and kills it after.
func TestLastAnswerOpensASessionForTheCopy(t *testing.T) {
	name, meta := rollout(codexID, "/private/tmp/app", codexStart)
	answer := `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"all done"}]}}` + "\n"
	f := &fakeRex{noSession: true, remote: map[string]string{name: meta + answer}}
	got, err := f.control().LastAnswer(context.Background(), ReadRequest{Server: "hub", Provider: Codex, Folder: "/tmp/app", StartedAt: codexStart})
	if err != nil || got.Text != "all done" {
		t.Fatalf("got %+v, %v", got, err)
	}
	var subs []string
	for _, call := range f.calls {
		subs = append(subs, subcommand(call))
	}
	// The search copies three minutes, and only the first copy fails.
	if want := []string{"cp", "new", "cp", "cp", "cp", "kill"}; !reflect.DeepEqual(subs, want) {
		t.Fatalf("calls = %q", f.calls)
	}
	newCall := f.calls[1]
	if !strings.HasPrefix(newCall[3], "regent-copy-") || !reflect.DeepEqual(newCall[4:], []string{"--json", "--", "sleep", "600"}) {
		t.Errorf("rex new = %q", newCall)
	}
	wantCall(t, f.calls[5], "-S", "hub", "kill", "session:s1")
}

func TestLastAnswerCopyFailureIsAnError(t *testing.T) {
	f := &fakeRex{stderr: map[string]string{"cp": "Error: connecting to Rex server: no such host"}}
	_, err := f.control().LastAnswer(context.Background(), ReadRequest{Provider: Claude, CLISessionID: claudeID})
	if err == nil || errors.Is(err, ErrNoAnswer) {
		t.Fatalf("err = %v", err)
	}
}
