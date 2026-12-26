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
	if got.Text != wantAnswer || got.CLISessionID != claudeID {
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
	if got.Text != wantAnswer || got.CLISessionID != codexID {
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
	if got.Text != wantAnswer || got.CLISessionID != codexID {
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

// A lead and its worker started in one folder a second apart. The id of the
// lead is taken, so the worker gets its own transcript.
func TestLastAnswerSkipsTakenSessions(t *testing.T) {
	const leadID = "00000000-0000-4000-8000-00000000000a"
	lead, leadMeta := rollout(leadID, "/work/app", codexStart)
	worker, workerMeta := rollout(codexID, "/work/app", codexStart.Add(time.Second))
	f := &fakeRex{remote: map[string]string{lead: leadMeta, worker: workerMeta}}
	req := ReadRequest{Provider: Codex, Folder: "/work/app", StartedAt: codexStart.Add(2 * time.Second)}

	if got, _ := f.control().LastAnswer(context.Background(), req); got.CLISessionID != leadID {
		t.Fatalf("with nothing taken got %q, want the older one %q", got.CLISessionID, leadID)
	}
	req.TakenIDs = []string{leadID}
	if got, _ := f.control().LastAnswer(context.Background(), req); got.CLISessionID != codexID {
		t.Fatalf("got %q, want %q", got.CLISessionID, codexID)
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
	if got.Text != wantAnswer || got.CLISessionID != codexID {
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
		if got.Text != "" || got.CLISessionID != tc.wantID {
			t.Fatalf("%s: got %+v", tc.name, got)
		}
	}
}

// Rex can report done before the CLI writes the end of the turn. The first
// copy then has the middle of the turn and every later copy has all of it.
func TestLastAnswerAwaitsTheTurnEnd(t *testing.T) {
	claudeName := ".claude/projects/-work-project/" + claudeID + ".jsonl"
	codexName, codexMeta := rollout(codexID, "/private/tmp/app", codexStart)
	claudeText := func(text string) string {
		return `{"type":"assistant","isSidechain":false,"message":{"role":"assistant","content":[{"type":"text","text":"` + text + `"}]}}` + "\n"
	}
	codexText := func(text string) string {
		return `{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` + text + `"}]}}` + "\n"
	}
	claudePrompt := `{"type":"user","isSidechain":false,"origin":{"kind":"human"},"message":{"role":"user","content":"run the tests"}}` + "\n"
	claudeEnd := `{"type":"system","subtype":"turn_duration","durationMs":4000}` + "\n"
	codexPrompt := `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"run the tests"}]}}` + "\n"
	codexStarted := `{"type":"event_msg","payload":{"type":"task_started"}}` + "\n"
	codexEnd := `{"type":"event_msg","payload":{"type":"task_complete"}}` + "\n"

	// A task notification starts a turn with no typed message.
	claudeNotified := claudePrompt + claudeText("first answer") + claudeEnd +
		`{"type":"user","isSidechain":false,"origin":{"kind":"task-notification"},"message":{"role":"user","content":"a task finished"}}` + "\n"
	claudeMid := claudePrompt + claudeText("first answer") + claudeEnd + claudePrompt + claudeText("Running the tests now.")
	codexMid := codexMeta + codexStarted + codexPrompt + codexText("first answer") + codexEnd + codexStarted + codexPrompt
	claudeWait := ReadRequest{Provider: Claude, CLISessionID: claudeID, AwaitEnd: 10 * time.Second}
	cases := []struct {
		name          string
		file          string
		before, after string
		failFirstPoll bool
		req           ReadRequest
		want          string
		wantSleeps    int
	}{
		{"claude", claudeName, claudeMid, claudeMid + claudeText("All pass.") + claudeEnd, false,
			claudeWait, "All pass.", 1},
		{"codex found by folder", codexName, codexMid, codexMid + codexText("All pass.") + codexEnd, false,
			ReadRequest{Provider: Codex, Folder: "/tmp/app", StartedAt: codexStart, AwaitEnd: 10 * time.Second}, "All pass.", 1},
		{"no text before the end", claudeName, claudePrompt, claudePrompt + claudeText("All pass.") + claudeEnd, false,
			claudeWait, "All pass.", 1},
		{"a turn from a task notification", claudeName, claudeNotified, claudeNotified + claudeText("All pass.") + claudeEnd, false,
			claudeWait, "All pass.", 1},
		{"a copy fails once", claudeName, claudeMid, claudeMid + claudeText("All pass.") + claudeEnd, true,
			claudeWait, "All pass.", 2},
		{"no wait asked", claudeName, claudeMid, claudeMid + claudeText("All pass.") + claudeEnd, false,
			ReadRequest{Provider: Claude, CLISessionID: claudeID}, "Running the tests now.", 0},
	}
	for _, tc := range cases {
		f := &fakeRex{remote: map[string]string{tc.file: tc.before}}
		c := f.control()
		sleeps := 0
		c.sleep = func(ctx context.Context, _ time.Duration) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			sleeps++
			f.remote[tc.file] = tc.after
			f.stderr = nil
			if tc.failFirstPoll && sleeps == 1 {
				f.stderr = map[string]string{"cp": "Error: connection refused"}
			}
			return nil
		}
		got, err := c.LastAnswer(context.Background(), tc.req)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got.Text != tc.want || sleeps != tc.wantSleeps {
			t.Fatalf("%s: got %q after %d sleeps", tc.name, got.Text, sleeps)
		}
		// Every copy after the first one asks for the transcript by its id.
		poll := ":.claude/projects/*/" + claudeID + ".jsonl"
		if tc.req.Provider == Codex {
			poll = ":.codex/sessions/*/*/*/rollout-*-" + codexID + ".jsonl"
		}
		last := f.calls[len(f.calls)-1]
		if tc.wantSleeps > 0 {
			wantCall(t, last, "cp", poll, copyDir(last)+"/")
		}
	}
}

// The wait ends after AwaitEnd by the clock, so slow copies cannot stretch it.
func TestLastAnswerStopsWaitingAtTheTimeout(t *testing.T) {
	mid := `{"type":"assistant","isSidechain":false,"message":{"role":"assistant","content":[{"type":"text","text":"Running the tests now."}]}}` + "\n"
	f := &fakeRex{remote: map[string]string{".claude/projects/-work-project/" + claudeID + ".jsonl": mid}}
	c := f.control()
	c.sleep = sleep
	start := time.Now()
	got, err := c.LastAnswer(context.Background(), ReadRequest{Provider: Claude, CLISessionID: claudeID, AwaitEnd: 1200 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if got.Text != "Running the tests now." {
		t.Fatalf("got %+v", got)
	}
	if took := time.Since(start); took < time.Second || took > 2*time.Second {
		t.Fatalf("the read took %v", took)
	}
	// One copy to find it and one after each of the two sleeps that fit.
	if len(f.calls) != 3 {
		t.Fatalf("calls = %q", f.calls)
	}
}

// The fixtures have the shapes of real transcripts with a launch prompt, a
// typed message, a tagged one, a /goal with its continuation, a tagged paste
// and a paste.
func TestLastAnswerPrompts(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	name, _ := rollout(codexID, "/home/me", codexStart)
	tests := []struct {
		provider Provider
		id, path string
		fixture  string
		answer   string
		want     []Prompt
	}{
		{Claude, claudeID, ".claude/projects/-home-me/" + claudeID + ".jsonl", "claude-prompts.jsonl", "What would you like me to do with it?", []Prompt{
			{"[main] say only the word kiwi, run no tools", at("2026-12-26T09:46:40.100Z")},
			{"say only the word apple, run no tools", at("2026-12-26T09:47:04.741Z")},
			{"[lead abc123] say only the word pear, run no tools", at("2026-12-26T09:47:21.274Z")},
			{"[lead abc123] Reply with only the word two.\nThis second line is filler.", at("2026-12-26T09:47:50.000Z")},
			{"line one of a paste\nline two", at("2026-12-26T09:48:01.500Z")},
		}},
		{Codex, codexID, name, "codex-prompts.jsonl", "plum", []Prompt{
			{"[main] You are a session started by regent.", at("2026-12-26T09:42:50.834Z")},
			{"say only the word apple", at("2026-12-26T09:43:59.683Z")},
			{"[main] say only the word pear", at("2026-12-26T09:44:26.782Z")},
			{"/goal you said the word plum", at("2026-12-26T09:44:53.874Z")},
		}},
	}
	for _, tt := range tests {
		f := &fakeRex{remote: map[string]string{tt.path: fixture(t, tt.fixture)}}
		got, err := f.control().LastAnswer(context.Background(), ReadRequest{Provider: tt.provider, CLISessionID: tt.id})
		if err != nil || got.Text != tt.answer {
			t.Errorf("%s: answer %q, %v", tt.provider, got.Text, err)
		}
		if !reflect.DeepEqual(got.Prompts, tt.want) {
			t.Errorf("%s: prompts\n got %q\nwant %q", tt.provider, got.Prompts, tt.want)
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
