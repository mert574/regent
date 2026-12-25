package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mert574/regent/internal/config"
	"github.com/mert574/regent/internal/registry"
	"github.com/mert574/regent/internal/session"
)

const (
	workServer     = "https://work-mac.example.ts.net"
	personalServer = "https://personal-mac.example.ts.net"
)

var ctx = context.Background()

type fakeControl struct {
	mu sync.Mutex

	started  fakeStarted
	onStart  func()                    // runs before Create returns
	statuses map[string]session.Status // by block
	down     map[string]bool           // by server

	startReqs []session.StartRequest
	asked     []string
	sent      []string
	stopped   []string
}

// fakeStarted is what the fake returns from Create and AwaitReady together.
type fakeStarted struct {
	RexSession, RexBlock, CLISessionID string
	Status                             session.Status
	Actions                            []string
}

func (f *fakeControl) Create(_ context.Context, req session.StartRequest) (session.Created, error) {
	f.startReqs = append(f.startReqs, req)
	if f.onStart != nil {
		f.onStart()
	}
	s := f.started
	return session.Created{RexSession: s.RexSession, RexBlock: s.RexBlock, CLISessionID: s.CLISessionID}, nil
}

func (f *fakeControl) AwaitReady(context.Context, string, string) (session.Status, []string, error) {
	return f.started.Status, f.started.Actions, nil
}

func (f *fakeControl) Send(_ context.Context, server, block string, p session.Provider, _, text string) error {
	f.sent = append(f.sent, fmt.Sprintf("%s %s %s %s", server, block, p, text))
	return nil
}

func (f *fakeControl) Status(_ context.Context, server, block string) (session.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, block)
	if f.down[server] {
		return session.Status{}, errors.New("host does not answer")
	}
	return f.statuses[block], nil
}

func (f *fakeControl) Stop(ctx context.Context, server, rexSession string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.down[server] {
		return errors.New("host does not answer")
	}
	f.stopped = append(f.stopped, server+" "+rexSession)
	return nil
}

type env struct {
	t          *testing.T
	fake       *fakeControl
	configPath string
	dbPath     string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	e := &env{
		t:          t,
		fake:       &fakeControl{},
		configPath: filepath.Join(dir, "config.toml"),
		dbPath:     filepath.Join(dir, "data", "regent.db"),
	}
	body := fmt.Sprintf(`db = %q

[hosts.work]
server    = %q
providers = ["claude"]

[hosts.personal]
server    = %q
providers = ["codex"]
`, e.dbPath, workServer, personalServer)
	if err := os.WriteFile(e.configPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return e
}

// regent runs one command line, with --config added after the command name.
func (e *env) regent(args ...string) (stdout, stderr string, code int) {
	e.t.Helper()
	if len(args) > 0 {
		args = append([]string{args[0], "--config", e.configPath}, args[1:]...)
	}
	var out, errOut bytes.Buffer
	code = run(ctx, args, &out, &errOut, func(string) control { return e.fake })
	return out.String(), errOut.String(), code
}

func (e *env) mustRun(args ...string) string {
	e.t.Helper()
	stdout, stderr, code := e.regent(args...)
	if code != 0 {
		e.t.Fatalf("regent %v: exit %d, stderr %q", args, code, stderr)
	}
	return stdout
}

func (e *env) store() *registry.Store {
	e.t.Helper()
	st, err := registry.Open(e.dbPath)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { st.Close() })
	return st
}

func (e *env) seed(sessions ...registry.Session) {
	e.t.Helper()
	st := e.store()
	for _, s := range sessions {
		if err := st.Create(ctx, s); err != nil {
			e.t.Fatal(err)
		}
	}
}

func (e *env) get(id string) registry.Session {
	e.t.Helper()
	s, err := e.store().Get(ctx, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

func row(id, host, state string) registry.Session {
	provider := "claude"
	if host == "personal" {
		provider = "codex"
	}
	return registry.Session{
		ID:         id,
		Host:       host,
		Folder:     "/src/app",
		Provider:   provider,
		RexSession: "session:" + id,
		RexBlock:   "block:" + id,
		State:      state,
		Kind:       registry.KindWorker,
		Driver:     registry.DriverHub,
	}
}

// table maps the id of every row in the ls output to its columns. It leaves
// out the last column, because the age depends on how fast the test runs.
func table(t *testing.T, out string) map[string][]string {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if want := "ID HOST PROVIDER KIND STATE DRIVER PARENT FOLDER CHANGED"; strings.Join(strings.Fields(lines[0]), " ") != want {
		t.Fatalf("header = %q, want %q", lines[0], want)
	}
	rows := map[string][]string{}
	for _, line := range lines[1:] {
		fields := strings.Fields(line)
		rows[fields[0]] = fields[:len(fields)-1]
	}
	return rows
}

func TestStart(t *testing.T) {
	e := newEnv(t)
	e.fake.started = fakeStarted{
		RexSession:   "session:1",
		RexBlock:     "block:1",
		CLISessionID: "0b8e5c0e-1111-4222-8333-444455556666",
		Status:       session.Status{State: session.StateWorking},
		Actions:      []string{"pressed Enter on the trust prompt"},
	}

	out := e.mustRun("start", "--host", "work", "--provider", "claude", "--folder", "/src/app", "fix", "the bug")

	m := regexp.MustCompile(`^([0-9a-f]{6}) working\n  pressed Enter on the trust prompt\n$`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("output = %q", out)
	}
	id := m[1]

	wantReq := session.StartRequest{
		Server:   workServer,
		Label:    "regent-" + id,
		Folder:   "/src/app",
		Provider: session.Claude,
		Prompt:   "fix the bug",
	}
	if !reflect.DeepEqual(e.fake.startReqs, []session.StartRequest{wantReq}) {
		t.Errorf("start requests = %+v, want %+v", e.fake.startReqs, wantReq)
	}

	got := e.get(id)
	want := registry.Session{
		ID:           id,
		Host:         "work",
		Folder:       "/src/app",
		Provider:     "claude",
		RexSession:   "session:1",
		RexBlock:     "block:1",
		CLISessionID: "0b8e5c0e-1111-4222-8333-444455556666",
		State:        "working",
		Kind:         registry.KindWorker,
		Driver:       registry.DriverHub,
		CreatedAt:    got.CreatedAt,
		UpdatedAt:    got.UpdatedAt,
	}
	if got != want {
		t.Errorf("saved %+v\nwant  %+v", got, want)
	}
}

func TestStartBlocked(t *testing.T) {
	e := newEnv(t)
	e.fake.started = fakeStarted{
		RexSession: "session:1",
		RexBlock:   "block:1",
		Status:     session.Status{State: session.StateBlocked, BlockedKind: "question", BlockedID: "startup/update"},
		Actions:    []string{"trusted the Codex hooks"},
	}

	out := e.mustRun("start", "--host", "personal", "--provider", "codex", "--folder", "/src/app")

	m := regexp.MustCompile(`^([0-9a-f]{6}) blocked:question startup/update\n  trusted the Codex hooks\n$`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("output = %q", out)
	}
	if got := e.get(m[1]); got.State != "blocked" || got.BlockedKind != "question" {
		t.Errorf("saved state = %q %q", got.State, got.BlockedKind)
	}
}

func TestStartWithParent(t *testing.T) {
	e := newEnv(t)
	e.seed(row("abc123", "work", "working"))
	e.fake.started = fakeStarted{RexSession: "session:2", RexBlock: "block:2", Status: session.Status{State: session.StateIdle}}

	out := e.mustRun("start", "--host", "work", "--provider", "claude", "--folder", "/src/app", "--kind", "lead", "--parent", "abc")

	got := e.get(strings.Fields(out)[0])
	if got.ParentID != "abc123" || got.Kind != registry.KindLead {
		t.Errorf("parent = %q, kind = %q", got.ParentID, got.Kind)
	}
}

func TestStartChecks(t *testing.T) {
	tests := []struct {
		name string
		args []string
		code int
		want string
	}{
		{"no folder", []string{"--host", "work", "--provider", "claude"}, 2, "--folder"},
		{"provider not on the host", []string{"--host", "work", "--provider", "codex", "--folder", "/x"}, 1, "does not allow codex"},
		{"unknown parent", []string{"--host", "work", "--provider", "claude", "--folder", "/x", "--parent", "ffffff"}, 1, "session not found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			_, stderr, code := e.regent(append([]string{"start"}, tt.args...)...)
			if code != tt.code || !strings.Contains(stderr, tt.want) {
				t.Errorf("exit %d, stderr %q, want exit %d with %q", code, stderr, tt.code, tt.want)
			}
			if len(e.fake.startReqs) != 0 {
				t.Errorf("a session was started: %+v", e.fake.startReqs)
			}
		})
	}
}

// startWithSignal runs start with a context that is cancelled right after Rex
// made the session, like a signal that comes in at that moment.
func startWithSignal(t *testing.T, e *env, st *registry.Store) (stdout string, err error) {
	t.Helper()
	e.fake.started = fakeStarted{RexSession: "session:1", RexBlock: "block:1", Status: session.Status{State: session.StateWorking}}
	cfg, err := config.Load(e.configPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(ctx)
	e.fake.onStart = cancel
	var out bytes.Buffer
	a := &app{cfg: cfg, store: st, ctl: e.fake, out: &out}
	err = a.start(ctx, startOptions{host: "work", provider: "claude", folder: "/src/app", kind: "worker"})
	return out.String(), err
}

func TestStartSavesTheRecordAfterASignal(t *testing.T) {
	e := newEnv(t)

	out, err := startWithSignal(t, e, e.store())

	if err != nil {
		t.Fatal(err)
	}
	if got := e.get(strings.Fields(out)[0]); got.RexSession != "session:1" {
		t.Errorf("saved %+v", got)
	}
	if len(e.fake.stopped) != 0 {
		t.Errorf("stopped = %v, want none", e.fake.stopped)
	}
}

func TestStartStopsTheSessionWhenTheWriteFails(t *testing.T) {
	e := newEnv(t)
	st := e.store()
	st.Close()

	out, err := startWithSignal(t, e, st)

	if err == nil {
		t.Fatal("no error")
	}
	if want := []string{workServer + " session:1"}; !slices.Equal(e.fake.stopped, want) {
		t.Errorf("stopped = %v, want %v", e.fake.stopped, want)
	}
	if out != "" {
		t.Errorf("output = %q, want none", out)
	}
}

func TestLs(t *testing.T) {
	e := newEnv(t)
	blocked := row("bbbbbb", "personal", "blocked")
	blocked.BlockedKind = "permission"
	child := row("eeeeee", "work", "idle")
	child.ParentID = "aaaaaa"
	e.seed(
		row("aaaaaa", "work", "working"),
		blocked,
		row("cccccc", "work", "working"),
		row("dddddd", "work", "stopped"),
		child,
	)
	e.fake.statuses = map[string]session.Status{
		"block:aaaaaa": {State: session.StateDone},
		"block:cccccc": {State: session.StateGone},
		"block:eeeeee": {State: session.StateIdle},
	}
	e.fake.down = map[string]bool{personalServer: true}

	rows := table(t, e.mustRun("ls"))

	wantRows := map[string]string{
		"aaaaaa": "aaaaaa work claude worker done hub - /src/app",
		"bbbbbb": "bbbbbb personal codex worker blocked:permission? hub - /src/app",
		"cccccc": "cccccc work claude worker gone hub - /src/app",
		"eeeeee": "eeeeee work claude worker idle hub aaaaaa /src/app",
	}
	if len(rows) != len(wantRows) {
		t.Errorf("rows = %v", rows)
	}
	for id, want := range wantRows {
		if got := strings.Join(rows[id], " "); got != want {
			t.Errorf("row %s = %q, want %q", id, got, want)
		}
	}
	for _, block := range e.fake.asked {
		if block == "block:dddddd" {
			t.Error("ls asked Rex about a stopped session")
		}
	}

	if got := e.get("aaaaaa"); got.State != "done" {
		t.Errorf("aaaaaa saved as %q, want done", got.State)
	}
	if got := e.get("bbbbbb"); got.State != "blocked" || got.BlockedKind != "permission" {
		t.Errorf("bbbbbb saved as %q %q, want the old state", got.State, got.BlockedKind)
	}
	if got := e.get("cccccc"); got.State != "gone" {
		t.Errorf("cccccc saved as %q, want gone", got.State)
	}

	e.fake.asked = nil
	rows = table(t, e.mustRun("ls"))
	if len(rows) != 3 || rows["cccccc"] != nil || rows["dddddd"] != nil {
		t.Errorf("second ls rows = %v, want aaaaaa, bbbbbb and eeeeee", rows)
	}
	for _, block := range e.fake.asked {
		if block == "block:cccccc" {
			t.Error("ls asked Rex about a gone session")
		}
	}

	rows = table(t, e.mustRun("ls", "-a"))
	if len(rows) != 5 || rows["cccccc"][4] != "gone" || rows["dddddd"][4] != "stopped" {
		t.Errorf("ls -a rows = %v", rows)
	}
}

func TestSend(t *testing.T) {
	e := newEnv(t)
	e.seed(
		row("aaaaaa", "personal", "working"),
		row("bbbbbb", "work", "stopped"),
		row("cccccc", "work", "gone"),
		row("dddddd", "work", "working"),
		row("eeeeee", "work", "working"),
	)
	e.fake.statuses = map[string]session.Status{
		"block:aaaaaa": {State: session.StateIdle},
		"block:dddddd": {State: session.StateBlocked, BlockedKind: "permission"},
		"block:eeeeee": {State: session.StateGone},
	}

	if out := e.mustRun("send", "aaa", "run", "the tests"); out != "sent to aaaaaa\n" {
		t.Errorf("output = %q", out)
	}
	if want := []string{personalServer + " block:aaaaaa codex run the tests"}; !slices.Equal(e.fake.sent, want) {
		t.Errorf("sent = %v, want %v", e.fake.sent, want)
	}
	if got := e.get("aaaaaa").State; got != "idle" {
		t.Errorf("aaaaaa saved as %q, want the state Rex gave", got)
	}

	refused := map[string]string{
		"bbbbbb": "session bbbbbb is stopped",
		"cccccc": "session cccccc is gone",
		"dddddd": "session dddddd is blocked:permission, answer the prompt in Rex first",
		"eeeeee": "session eeeeee is gone",
	}
	for id, want := range refused {
		_, stderr, code := e.regent("send", id, "hello")
		if code != 1 || !strings.Contains(stderr, want) {
			t.Errorf("send %s: exit %d, stderr %q, want exit 1 with %q", id, code, stderr, want)
		}
	}
	if len(e.fake.sent) != 1 {
		t.Errorf("sent = %v, want only the first text", e.fake.sent)
	}
	if got := e.get("dddddd"); got.State != "blocked" || got.BlockedKind != "permission" {
		t.Errorf("dddddd saved as %q %q, want blocked permission", got.State, got.BlockedKind)
	}
	if got := e.get("eeeeee").State; got != "gone" {
		t.Errorf("eeeeee saved as %q, want gone", got)
	}

	if _, stderr, code := e.regent("send", "aaaaaa"); code != 2 || !strings.Contains(stderr, "send needs") {
		t.Errorf("send with no text: exit %d, stderr %q", code, stderr)
	}
}

func TestStop(t *testing.T) {
	e := newEnv(t)
	e.seed(
		row("aaaaaa", "work", "working"),
		row("bbbbbb", "personal", "idle"),
		row("cccccc", "work", "working"),
	)

	stdout, stderr, code := e.regent("stop", "aaaaaa", "ffffff", "bbb")

	if code != 1 || !strings.Contains(stderr, "session not found: ffffff") {
		t.Errorf("exit %d, stderr %q, want exit 1 for the unknown id", code, stderr)
	}
	if stdout != "aaaaaa stopped\nbbbbbb stopped\n" {
		t.Errorf("output = %q", stdout)
	}
	if want := []string{workServer + " session:aaaaaa", personalServer + " session:bbbbbb"}; !slices.Equal(e.fake.stopped, want) {
		t.Errorf("stopped = %v, want %v", e.fake.stopped, want)
	}
	for id, want := range map[string]string{"aaaaaa": "stopped", "bbbbbb": "stopped", "cccccc": "working"} {
		if got := e.get(id).State; got != want {
			t.Errorf("%s state = %q, want %q", id, got, want)
		}
	}
}

func TestStopKeepsTheStateWhenTheHostDoesNotAnswer(t *testing.T) {
	e := newEnv(t)
	e.seed(row("aaaaaa", "work", "working"))
	e.fake.down = map[string]bool{workServer: true}

	_, stderr, code := e.regent("stop", "aaaaaa")

	if code != 1 || !strings.Contains(stderr, "stop aaaaaa") {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}
	if got := e.get("aaaaaa").State; got != "working" {
		t.Errorf("state = %q, want working", got)
	}
}

func TestUsage(t *testing.T) {
	e := newEnv(t)

	stdout, stderr, code := e.regent()
	if code != 2 || stdout != "" || !strings.Contains(stderr, "regent start --host") {
		t.Errorf("no command: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}

	_, stderr, code = e.regent("restart")
	if code != 2 || !strings.Contains(stderr, `unknown command "restart"`) {
		t.Errorf("unknown command: exit %d, stderr %q", code, stderr)
	}

	stdout, _, code = e.regent("help")
	if code != 0 || !strings.Contains(stdout, "regent stop ID") {
		t.Errorf("help: exit %d, stdout %q", code, stdout)
	}
}

func TestAge(t *testing.T) {
	tests := map[time.Duration]string{
		59 * time.Second:          "59s",
		90 * time.Second:          "1m",
		3*time.Hour + time.Hour/2: "3h",
		50 * time.Hour:            "2d",
	}
	for d, want := range tests {
		if got := age(d); got != want {
			t.Errorf("age(%v) = %q, want %q", d, got, want)
		}
	}
}
