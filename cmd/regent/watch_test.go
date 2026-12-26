package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mert574/regent/internal/channel"
	"github.com/mert574/regent/internal/config"
	"github.com/mert574/regent/internal/registry"
	"github.com/mert574/regent/internal/session"
)

// watcher returns a watcher on the files of the env and the buffer it logs
// to. Tailscale says every device is online.
func (e *env) watcher() (*watcher, *bytes.Buffer) {
	e.t.Helper()
	cfg, err := config.Load(e.configPath)
	if err != nil {
		e.t.Fatal(err)
	}
	a := &app{cfg: cfg, store: e.store(), ctl: e.fake, out: io.Discard, from: senderFor(registry.Session{})}
	var log bytes.Buffer
	w := newWatcher(a, &log, func() (channel.Channel, error) { return &e.ch, nil })
	w.peers = func(context.Context) (map[string]bool, error) { return map[string]bool{"laptop": true}, nil }
	return w, &log
}

// state makes Rex report state for the session with the given id. Each call
// is a new report with its own time.
func (e *env) state(id, state string) {
	if e.fake.statuses == nil {
		e.fake.statuses = map[string]session.Status{}
	}
	e.fake.statuses["block:"+id] = session.Status{State: state, UpdatedAt: time.Now()}
}

// watched returns a session for the watcher tests. Its CLI session id is its
// id, so the fake reads the answer that is set for it.
func watched(id string, kind registry.Kind, parent string) registry.Session {
	s := row(id, "work", session.StateWorking)
	s.Kind, s.ParentID, s.CLISessionID = kind, parent, id
	return s
}

// reads returns how often the transcript of the session was read.
func (e *env) reads(id string) int {
	n := 0
	for _, req := range e.fake.readReqs {
		if req.CLISessionID == id {
			n++
		}
	}
	return n
}

func (e *env) answer(id, text string, prompts ...session.Prompt) {
	if e.fake.answers == nil {
		e.fake.answers = map[string]session.Answer{}
	}
	e.fake.answers[id] = session.Answer{Text: text, CLISessionID: id, Prompts: prompts}
}

func TestWatchSendsTheAnswerToTheParent(t *testing.T) {
	e := newEnv(t)
	e.seed(watched("aaaaaa", registry.KindLead, ""), watched("bbbbbb", registry.KindWorker, "aaaaaa"))
	e.state("aaaaaa", session.StateWorking)
	e.state("bbbbbb", session.StateDone)
	e.answer("bbbbbb", "DONE: the tests pass", session.Prompt{Text: "[lead aaaaaa] run the tests", At: time.Now()})
	w, log := e.watcher()

	// The lead is busy, so the answer waits.
	w.tick(ctx)
	if len(e.fake.sent) != 0 {
		t.Fatalf("sent to a working parent: %+v", e.fake.sent)
	}
	e.state("aaaaaa", session.StateIdle)
	w.tick(ctx)
	want := sentText{workServer, "block:aaaaaa", session.Claude, "[worker bbbbbb]", "DONE: the tests pass"}
	if len(e.fake.sent) != 1 || e.fake.sent[0] != want {
		t.Fatalf("sent %+v, want %+v", e.fake.sent, want)
	}
	if got := e.reads("bbbbbb"); got != 1 {
		t.Errorf("%d reads of the worker, want 1", got)
	}
	if got := log.String(); !strings.HasSuffix(got, "\nregent: watch: sent answer of bbbbbb to aaaaaa\n") {
		t.Errorf("log = %q", got)
	}

	// Once is enough, also for a new watcher.
	w.tick(ctx)
	w2, _ := e.watcher()
	w2.tick(ctx)
	if len(e.fake.sent) != 1 {
		t.Errorf("sent again: %+v", e.fake.sent)
	}
	if got := e.get("bbbbbb"); got.Driver != registry.DriverHub {
		t.Errorf("driver = %q, the tagged prompt is not the user", got.Driver)
	}

	// A short turn between two ticks shows as a new done. The same text for
	// a new prompt is a new answer.
	e.state("bbbbbb", session.StateDone)
	e.answer("bbbbbb", "DONE: the tests pass",
		session.Prompt{Text: "[lead aaaaaa] run the tests", At: time.Now().Add(-time.Minute)},
		session.Prompt{Text: "[lead aaaaaa] run them again", At: time.Now()})
	w.tick(ctx)
	if len(e.fake.sent) != 2 || e.fake.sent[1] != want {
		t.Errorf("sent %+v, want the answer twice", e.fake.sent)
	}
}

func TestWatchKeepsTheAnswerWhileTheParentHasAHalfLine(t *testing.T) {
	e := newEnv(t)
	e.seed(watched("aaaaaa", registry.KindLead, ""), watched("bbbbbb", registry.KindWorker, "aaaaaa"))
	e.state("aaaaaa", session.StateIdle)
	e.state("bbbbbb", session.StateDone)
	e.answer("bbbbbb", "DONE: the tests pass", session.Prompt{Text: "[lead aaaaaa] run the tests", At: time.Now()})
	e.fake.busy = 1
	w, _ := e.watcher()
	// The watcher of the command line has the wait set. Its sends must not use it.
	w.a.inputWait = time.Hour

	w.tick(ctx)
	if len(e.fake.sent) != 0 || e.fake.busy != 0 {
		t.Fatalf("sent %+v, %d busy left, want one try and nothing sent", e.fake.sent, e.fake.busy)
	}
	w.tick(ctx)
	if len(e.fake.sent) != 1 || e.fake.sent[0].text != "DONE: the tests pass" {
		t.Fatalf("sent %+v, want the answer on the next tick", e.fake.sent)
	}
}

func TestWatchTypesAnAnswerOnceWhenTheUserEditsTheLine(t *testing.T) {
	e := newEnv(t)
	e.seed(watched("aaaaaa", registry.KindLead, ""), watched("bbbbbb", registry.KindWorker, "aaaaaa"))
	e.state("aaaaaa", session.StateIdle)
	e.state("bbbbbb", session.StateDone)
	e.answer("bbbbbb", "DONE: the tests pass", session.Prompt{Text: "[lead aaaaaa] run the tests", At: time.Now()})
	e.fake.edited = true
	w, log := e.watcher()

	w.tick(ctx)
	w.tick(ctx)
	if len(e.fake.sent) != 0 {
		t.Fatalf("sent %+v, want the answer typed once and never again", e.fake.sent)
	}
	if got := log.String(); !strings.Contains(got, "typed but not sent") {
		t.Errorf("log = %q", got)
	}
}

func TestWatchSendsToMainOrToTheUser(t *testing.T) {
	e := newEnv(t)
	e.appendConfig("[away]\ndevices = [\"laptop\"]\n")
	e.seed(watched("aaaaaa", registry.KindLead, ""))
	e.state("aaaaaa", session.StateDone)
	e.answer("aaaaaa", "QUESTION: which host?")

	// With no main the answer goes to the user and a reply goes into the lead.
	w, _ := e.watcher()
	w.tick(ctx)
	if len(e.ch.sent) != 1 || e.ch.sent[0] != "[aaaaaa] QUESTION: which host?" || e.linked("m1") != "aaaaaa" {
		t.Fatalf("channel got %q", e.ch.sent)
	}

	// With no input saved yet only the devices count.
	if w.isAway(ctx) {
		t.Error("away with no input saved and the laptop online")
	}
	online := w.peers
	w.peers = func(context.Context) (map[string]bool, error) { return map[string]bool{"laptop": false}, nil }
	if !w.isAway(ctx) {
		t.Error("at the computer with no input saved and the laptop offline")
	}
	w.peers = online
	devices := w.a.cfg.Away.Devices
	w.a.cfg.Away.Devices = nil
	if !w.isAway(ctx) {
		t.Error("at the computer with no input saved and no devices")
	}
	w.a.cfg.Away.Devices = devices

	e.seed(watched("cccccc", registry.KindMain, ""), watched("dddddd", registry.KindLead, ""))
	e.state("cccccc", session.StateIdle)
	e.state("dddddd", session.StateDone)
	e.answer("cccccc", "I started a lead.")
	e.answer("dddddd", "DONE: shipped")
	// The user typed into main a minute ago, inside the quiet time.
	if err := e.store().SetLastInput(ctx, "cccccc", time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	w.tick(ctx)
	want := sentText{workServer, "block:cccccc", session.Claude, "[lead dddddd]", "DONE: shipped\n\nThe user is at the computer. A question for the user goes in a QUESTION: line."}
	if len(e.fake.sent) != 1 || e.fake.sent[0] != want {
		t.Fatalf("sent %+v, want %+v", e.fake.sent, want)
	}

	// Every device offline means away. The answer of main goes nowhere.
	w.peers = func(context.Context) (map[string]bool, error) { return map[string]bool{"laptop": false}, nil }
	e.state("dddddd", session.StateWorking)
	w.tick(ctx)
	e.state("dddddd", session.StateDone)
	e.answer("dddddd", "DONE: shipped again")
	w.tick(ctx)
	if got := e.fake.sent[len(e.fake.sent)-1].text; got != "DONE: shipped again\n\nThe user is away. A question for the user goes through regent notify." || len(e.fake.sent) != 2 {
		t.Errorf("sent %+v", e.fake.sent)
	}

	// A failed Tailscale call counts as online.
	w.peers = func(context.Context) (map[string]bool, error) { return nil, errors.New("no tailscale") }
	if w.isAway(ctx) {
		t.Error("away after a failed Tailscale call")
	}
}

func TestWatchFindsTheUser(t *testing.T) {
	e := newEnv(t)
	e.seed(watched("aaaaaa", registry.KindLead, ""), watched("bbbbbb", registry.KindWorker, "aaaaaa"), watched("cccccc", registry.KindMain, ""))
	e.state("aaaaaa", session.StateIdle)
	e.state("bbbbbb", session.StateDone)
	e.state("cccccc", session.StateDone)
	start := time.Now().Add(-time.Hour)
	typed := start.Add(2 * time.Minute)
	e.answer("bbbbbb", "done with what you asked",
		session.Prompt{Text: "[lead aaaaaa] fix the parser", At: start},
		session.Prompt{Text: "/goal the tests pass, or you have asked a question and wait for the answer", At: start.Add(time.Minute)},
		session.Prompt{Text: "also fix the lexer", At: typed},
		session.Prompt{Text: "[user] and the docs", At: typed.Add(time.Minute)})
	e.answer("cccccc", "a lead runs", session.Prompt{Text: "start a lead for the parser", At: typed})
	w, log := e.watcher()

	w.tick(ctx)

	worker := e.get("bbbbbb")
	if worker.Driver != registry.DriverUser || !worker.LastInput.Equal(typed.Truncate(time.Millisecond)) {
		t.Errorf("worker = %q %v, want user %v", worker.Driver, worker.LastInput, typed)
	}
	if main := e.get("cccccc"); main.Driver != registry.DriverHub || main.LastInput.IsZero() {
		t.Errorf("main = %q %v, want the hub and the time of the input", main.Driver, main.LastInput)
	}
	if len(e.fake.sent) != 0 || len(e.ch.sent) != 0 {
		t.Errorf("sent %+v and %q, want nothing", e.fake.sent, e.ch.sent)
	}
	if !strings.Contains(log.String(), "bbbbbb: the user typed in it") {
		t.Errorf("log = %q", log.String())
	}

	// Handed back, the old typed message does not take it again.
	e.mustRun("drive", "bbbbbb")
	e.state("bbbbbb", session.StateWorking)
	w.tick(ctx)
	e.state("bbbbbb", session.StateDone)
	e.answer("bbbbbb", "the lexer works", session.Prompt{Text: "also fix the lexer", At: typed})
	w.tick(ctx)
	if got := e.get("bbbbbb").Driver; got != registry.DriverHub {
		t.Errorf("driver after drive = %q", got)
	}
	if len(e.fake.sent) != 1 || e.fake.sent[0].text != "the lexer works" {
		t.Errorf("sent %+v", e.fake.sent)
	}
}

func TestSendToASessionTheUserDrives(t *testing.T) {
	e := newEnv(t)
	lead := watched("aaaaaa", registry.KindLead, "")
	lead.Token = "the-token-of-the-lead"
	worker := watched("bbbbbb", registry.KindWorker, "aaaaaa")
	worker.Driver = registry.DriverUser
	e.seed(lead, worker)
	e.state("bbbbbb", session.StateIdle)

	e.sender = lead.Token
	if _, stderr, code := e.regent("send", "bbbbbb", "go on"); code != 1 || !strings.Contains(stderr, "the user drives session bbbbbb") {
		t.Errorf("from the lead: exit %d, stderr %q", code, stderr)
	}
	if _, stderr, code := e.regent("drive", "bbbbbb"); code != 1 || !strings.Contains(stderr, "a lead can not run drive") {
		t.Errorf("drive from the lead: exit %d, stderr %q", code, stderr)
	}
	e.sender = ""
	e.mustRun("send", "bbbbbb", "go on")
	if len(e.fake.sent) != 1 {
		t.Errorf("the operator could not send: %+v", e.fake.sent)
	}
}

func TestWatchErrorAndGone(t *testing.T) {
	e := newEnv(t)
	e.seed(watched("aaaaaa", registry.KindLead, ""), watched("bbbbbb", registry.KindWorker, "aaaaaa"), watched("cccccc", registry.KindWorker, "aaaaaa"))
	e.state("aaaaaa", session.StateWorking)
	e.state("bbbbbb", session.StateError)
	e.state("cccccc", session.StateGone)
	w, _ := e.watcher()

	w.tick(ctx)
	// The gone session is not listed any more, and its line still waits.
	e.state("aaaaaa", session.StateDone)
	w.tick(ctx)
	w.tick(ctx)

	var got []string
	for _, s := range e.fake.sent {
		got = append(got, s.tag+" "+s.text)
	}
	want := []string{
		"[worker bbbbbb] Session bbbbbb reported an error. Look at it in Rex.",
		"[worker cccccc] Session cccccc is gone. Its Rex block no longer exists.",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("sent\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := e.reads("bbbbbb") + e.reads("cccccc"); got != 0 {
		t.Errorf("read %d transcripts, want none", got)
	}
}

func TestWatchKeepsWaitingTextsOverARestart(t *testing.T) {
	e := newEnv(t)
	e.seed(watched("aaaaaa", registry.KindLead, ""), watched("bbbbbb", registry.KindWorker, "aaaaaa"),
		watched("cccccc", registry.KindWorker, "aaaaaa"), watched("dddddd", registry.KindWorker, "aaaaaa"))
	e.state("aaaaaa", session.StateWorking)
	e.state("bbbbbb", session.StateError)
	e.state("cccccc", session.StateGone)
	e.state("dddddd", session.StateDone)
	e.answer("dddddd", "DONE: d")
	first, _ := e.watcher()
	first.tick(ctx)
	// d answers again while no watcher runs.
	e.state("dddddd", session.StateDone)
	e.answer("dddddd", "DONE: d again")

	// A new watcher starts the way watch does, and the lead is free now.
	second, _ := e.watcher()
	if err := second.loadWaiting(ctx); err != nil {
		t.Fatal(err)
	}
	second.markOld(ctx)
	e.state("aaaaaa", session.StateIdle)
	for range 4 {
		second.tick(ctx)
	}
	// A third watcher has nothing left to send.
	sent := len(e.fake.sent)
	third, _ := e.watcher()
	if err := third.loadWaiting(ctx); err != nil {
		t.Fatal(err)
	}
	third.markOld(ctx)
	third.tick(ctx)
	if extra := e.fake.sent[sent:]; len(extra) != 0 {
		t.Errorf("the third watcher sent %+v", extra)
	}

	var got []string
	for _, s := range e.fake.sent {
		got = append(got, s.tag+" "+s.text)
	}
	want := []string{
		"[worker bbbbbb] Session bbbbbb reported an error. Look at it in Rex.",
		"[worker cccccc] Session cccccc is gone. Its Rex block no longer exists.",
		"[worker dddddd] DONE: d",
		"[worker dddddd] DONE: d again",
	}
	if !slices.Equal(got, want) {
		t.Errorf("sent\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if left, err := e.store().WaitingTexts(ctx); err != nil || len(left) != 0 {
		t.Errorf("still waiting %+v, %v", left, err)
	}
}

func TestWatchDropsTextsOfATakeoverOverARestart(t *testing.T) {
	e := newEnv(t)
	e.seed(watched("aaaaaa", registry.KindLead, ""), watched("bbbbbb", registry.KindWorker, "aaaaaa"),
		watched("cccccc", registry.KindWorker, "aaaaaa"), watched("mmmmmm", registry.KindMain, ""))
	e.state("aaaaaa", session.StateWorking)
	e.state("bbbbbb", session.StateDone)
	e.state("cccccc", session.StateDone)
	e.state("mmmmmm", session.StateIdle)
	e.answer("bbbbbb", "DONE: b")
	e.answer("cccccc", "DONE: c")
	first, _ := e.watcher()
	first.tick(ctx)

	// The user took over b and its parent, and the old watcher stopped before
	// it dropped the texts of b.
	st := e.store()
	for _, id := range []string{"aaaaaa", "bbbbbb"} {
		if err := st.SetDriver(ctx, id, registry.DriverUser); err != nil {
			t.Fatal(err)
		}
	}
	second, _ := e.watcher()
	if err := second.loadWaiting(ctx); err != nil {
		t.Fatal(err)
	}
	second.markOld(ctx)
	e.state("aaaaaa", session.StateIdle)
	for range 3 {
		second.tick(ctx)
	}

	if len(e.fake.sent) != 1 || e.fake.sent[0].block != "block:mmmmmm" ||
		!strings.HasPrefix(e.fake.sent[0].text, "DONE: c\n\n") {
		t.Errorf("sent %+v, want only the answer of c, to main", e.fake.sent)
	}
	if left, err := st.WaitingTexts(ctx); err != nil || len(left) != 0 {
		t.Errorf("still waiting %+v, %v", left, err)
	}
}

func TestWatchDeliveryOrder(t *testing.T) {
	e := newEnv(t)
	e.seed(watched("aaaaaa", registry.KindLead, ""), watched("bbbbbb", registry.KindWorker, "aaaaaa"), watched("cccccc", registry.KindWorker, "aaaaaa"))
	e.state("aaaaaa", session.StateWorking)
	e.state("bbbbbb", session.StateDone)
	e.state("cccccc", session.StateDone)
	e.answer("bbbbbb", "DONE: b")
	e.answer("cccccc", "DONE: c")
	w, _ := e.watcher()

	// The lead is busy. Then b fails, and its answer still waits before the line.
	w.tick(ctx)
	e.state("bbbbbb", session.StateError)
	w.tick(ctx)
	// One text per tick, because a parent with a text is busy.
	e.state("aaaaaa", session.StateIdle)
	var counts []int
	for range 4 {
		w.tick(ctx)
		counts = append(counts, len(e.fake.sent))
	}
	var got []string
	for _, s := range e.fake.sent {
		got = append(got, s.tag+" "+s.text)
	}
	want := []string{
		"[worker bbbbbb] DONE: b",
		"[worker bbbbbb] Session bbbbbb reported an error. Look at it in Rex.",
		"[worker cccccc] DONE: c",
	}
	if !slices.Equal(counts, []int{1, 2, 3, 3}) || !slices.Equal(got, want) {
		t.Errorf("sent after each tick %v\n%s\nwant one per tick\n%s", counts, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestWatchSkipsAParentTheUserDrives(t *testing.T) {
	e := newEnv(t)
	lead := watched("aaaaaa", registry.KindLead, "")
	lead.Driver = registry.DriverUser
	e.seed(lead, watched("bbbbbb", registry.KindWorker, "aaaaaa"))
	e.state("aaaaaa", session.StateIdle)
	e.state("bbbbbb", session.StateDone)
	e.answer("bbbbbb", "DONE: b")
	e.ch.sendErr = errors.New("telegram is down")
	w, log := e.watcher()

	// No main, so it goes to the channel. A failed send waits a minute.
	w.tick(ctx)
	w.tick(ctx)
	if len(e.ch.sent) != 1 || !strings.Contains(log.String(), "send bbbbbb to the user: telegram is down") {
		t.Fatalf("channel got %q, log %q", e.ch.sent, log.String())
	}
	e.ch.sendErr = nil
	w.pending["bbbbbb"][0].retryAt = time.Time{}
	w.tick(ctx)
	if len(e.ch.sent) != 2 || !strings.Contains(log.String(), "sent answer of bbbbbb to the user, because the user drives its parent aaaaaa") {
		t.Errorf("channel got %q, log %q", e.ch.sent, log.String())
	}
	if len(e.fake.sent) != 0 {
		t.Errorf("sent into the parent of the user: %+v", e.fake.sent)
	}
}

// A registry from before the watcher has answers that went out already.
func TestWatchSendsNothingOld(t *testing.T) {
	e := newEnv(t)
	e.seed(watched("aaaaaa", registry.KindLead, ""), watched("bbbbbb", registry.KindLead, ""), watched("cccccc", registry.KindWorker, "aaaaaa"))
	e.state("aaaaaa", session.StateDone)
	e.state("bbbbbb", session.StateError)
	e.state("cccccc", session.StateWorking)
	e.answer("aaaaaa", "DONE: an old job")
	w, _ := e.watcher()

	w.markOld(ctx)
	w.tick(ctx)
	if len(e.ch.sent) != 0 || len(e.fake.sent) != 0 {
		t.Fatalf("sent %q and %+v, want nothing", e.ch.sent, e.fake.sent)
	}

	// A new answer still goes out.
	e.state("cccccc", session.StateDone)
	e.answer("cccccc", "DONE: new")
	w.tick(ctx)
	if len(e.fake.sent) != 1 || e.fake.sent[0].text != "DONE: new" {
		t.Errorf("sent %+v", e.fake.sent)
	}
}

func TestWatchIsForMain(t *testing.T) {
	e := newEnv(t)
	lead := watched("aaaaaa", registry.KindLead, "")
	lead.Token = "the-token-of-the-lead"
	e.seed(lead)
	e.sender = lead.Token
	if _, stderr, code := e.regent("watch"); code != 1 || !strings.Contains(stderr, "a lead can not run watch") {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}
}

// A job session only asks. Its other answers, errors and its end go nowhere,
// and the watcher does not read them again.
func TestWatchJobOnlyAsks(t *testing.T) {
	e := newEnv(t)
	e.seed(watched("aaaaaa", registry.KindJob, ""), watched("bbbbbb", registry.KindJob, ""), watched("cccccc", registry.KindJob, ""))
	e.state("aaaaaa", session.StateDone)
	e.state("bbbbbb", session.StateDone)
	e.state("cccccc", session.StateError)
	e.answer("aaaaaa", "The nightly review found nothing.")
	e.answer("bbbbbb", "Two tests fail.\nQUESTION: fix them now?")
	w, _ := e.watcher()

	w.tick(ctx)
	if len(e.ch.sent) != 1 || e.ch.sent[0] != "[bbbbbb]\n\nTwo tests fail.\nQUESTION: fix them now?" {
		t.Errorf("channel got %q, want only the question", e.ch.sent)
	}
	if got := e.get("aaaaaa").Handled; !strings.HasPrefix(got, "answer:") {
		t.Errorf("handled = %q, want the marker of the answer", got)
	}
	if got := e.get("cccccc").Handled; got != "error" {
		t.Errorf("handled = %q, want error", got)
	}
}
