package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mert574/regent/internal/config"
	"github.com/mert574/regent/internal/registry"
	"github.com/mert574/regent/internal/session"
)

const (
	spareServer = "https://spare-mac.example.ts.net"
	tinyServer  = "https://tiny.example.ts.net"
)

var working = session.Status{State: session.StateWorking}

func (e *env) writePrompt(name, text string) {
	e.t.Helper()
	if err := os.MkdirAll(e.prompts, 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.prompts, name+".md"), []byte(text+"\n"), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

// addJob saves a job with the prompt "review". With due the time of its next
// run has come. Without it the next run is tomorrow.
func (e *env) addJob(name, host, provider string, due bool) {
	e.t.Helper()
	next := time.Now().Add(24 * time.Hour)
	if due {
		next = time.Now().Add(-time.Second)
	}
	err := e.store().AddJob(ctx, registry.Job{
		Name: name, Cron: "0 3 * * *", Host: host, Provider: provider, Folder: "/src/app", Prompt: "review", NextRun: next,
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) job(name string) registry.Job {
	e.t.Helper()
	jobs, err := e.store().Jobs(ctx, false)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, job := range jobs {
		if job.Name == name {
			return job
		}
	}
	e.t.Fatalf("no job %s", name)
	return registry.Job{}
}

// wait makes a job wait since the time since.
func (e *env) wait(name string, since time.Time) {
	e.t.Helper()
	if err := e.store().SetJobWaiting(ctx, name, since); err != nil {
		e.t.Fatal(err)
	}
}

func TestJobAdd(t *testing.T) {
	e := newEnv(t)
	e.writePrompt("review", "Review the open changes.")
	add := func(args ...string) []string { return append([]string{"job", "add"}, args...) }

	out := e.mustRun(add("--cron", "0 3 * * *", "--host", "work", "--provider", "claude", "--folder", "/src/app", "--prompt", "review", "nightly")...)

	if !regexp.MustCompile(`^nightly next run \d{4}-\d\d-\d\d 03:00\n$`).MatchString(out) {
		t.Errorf("output = %q", out)
	}
	got := e.job("nightly")
	want := registry.Job{Name: "nightly", Cron: "0 3 * * *", Host: "work", Provider: "claude", Folder: "/src/app", Prompt: "review", NextRun: got.NextRun}
	if got != want {
		t.Errorf("saved %+v\nwant  %+v", got, want)
	}
	next := got.NextRun.Local()
	if until := time.Until(next); until <= 0 || until > 25*time.Hour || next.Hour() != 3 || next.Minute() != 0 {
		t.Errorf("next run = %v, want the next 03:00 in local time", next)
	}

	e.mustRun(add("--cron", "*/5 * * * *", "--provider", "codex", "--folder", "/src/app", "--prompt", "review", "anywhere")...)
	if got := e.job("anywhere"); got.Host != "" || got.Provider != "codex" {
		t.Errorf("job with no host = %+v", got)
	}

	onWork := []string{"--cron", "0 3 * * *", "--host", "work", "--provider", "claude", "--folder", "/src/app", "--prompt", "review"}
	tests := []struct {
		name string
		args []string
		code int
		want string
	}{
		{"no cron", add("--provider", "claude", "--folder", "/x", "--prompt", "review", "j"), 2, "--cron"},
		{"no name", add(onWork...), 2, "one JOB name"},
		{"name of two words", add(append(slices.Clone(onWork), "two words")...), 2, "one word"},
		{"prompt with a slash", add("--cron", "0 3 * * *", "--provider", "claude", "--folder", "/x", "--prompt", "../review", "j"), 2, "has no /"},
		{"spec that does not parse", add("--cron", "61 * * * *", "--provider", "claude", "--folder", "/x", "--prompt", "review", "j"), 1, `cron spec "61 * * * *"`},
		{"spec with no time", add("--cron", "0 0 30 2 *", "--provider", "claude", "--folder", "/x", "--prompt", "review", "j"), 1, "names no time"},
		{"name taken", add(append(slices.Clone(onWork), "nightly")...), 1, "job exists already: nightly"},
		{"provider on no host", add("--cron", "0 3 * * *", "--provider", "gemini", "--folder", "/x", "--prompt", "review", "j"), 1, `no host allows the provider "gemini"`},
		{"provider not on the host", add("--cron", "0 3 * * *", "--host", "work", "--provider", "codex", "--folder", "/x", "--prompt", "review", "j"), 1, "does not allow codex"},
		{"no prompt file", add("--cron", "0 3 * * *", "--provider", "claude", "--folder", "/x", "--prompt", "nope", "j"), 1, "nope.md"},
		{"no job command", []string{"job"}, 2, "job needs add, ls, rm, run or tick"},
		{"unknown job command", []string{"job", "start"}, 2, "job needs add, ls, rm, run or tick"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, stderr, code := e.regent(tt.args...)
			if code != tt.code || !strings.Contains(stderr, tt.want) {
				t.Errorf("exit %d, stderr %q, want exit %d with %q", code, stderr, tt.code, tt.want)
			}
		})
	}
	if jobs, _ := e.store().Jobs(ctx, false); len(jobs) != 2 {
		t.Errorf("%d jobs saved, want 2", len(jobs))
	}
}

// Only main adds, removes and runs jobs. A job session has no parent, so a
// lead, a worker or a job that runs a job would start more than a worker.
func TestJobCommandsAreForMain(t *testing.T) {
	e := newEnv(t)
	e.writePrompt("review", "Review the open changes.")
	e.addJob("sync", "personal", "codex", true)
	lead, worker, job := row("aaaaaa", "work", "working"), row("bbbbbb", "work", "working"), row("cccccc", "work", "working")
	lead.Kind, lead.Token = registry.KindLead, "the-token-of-the-lead"
	worker.Token = "the-token-of-the-worker"
	job.Kind, job.Token = registry.KindJob, "the-token-of-the-job"
	e.seed(lead, worker, job)

	for _, caller := range []registry.Session{lead, worker, job} {
		e.sender = caller.Token
		for _, args := range [][]string{
			{"job", "add", "--cron", "0 3 * * *", "--provider", "codex", "--folder", "/src/app", "--prompt", "review", "more"},
			{"job", "rm", "sync"},
			{"job", "run", "sync"},
			{"job", "tick"},
		} {
			_, stderr, code := e.regent(args...)
			if want := fmt.Sprintf("a %s can run only job ls", caller.Kind); code != 1 || !strings.Contains(stderr, want) {
				t.Errorf("%s runs %v: exit %d, stderr %q, want exit 1 with %q", caller.Kind, args, code, stderr, want)
			}
		}
		if out := e.mustRun("job", "ls"); !strings.Contains(out, "sync") {
			t.Errorf("%s runs job ls: output %q", caller.Kind, out)
		}
	}

	jobs, _ := e.store().Jobs(ctx, false)
	if len(jobs) != 1 || !jobs[0].WaitingSince.IsZero() || len(e.fake.createReqs) != 0 {
		t.Errorf("jobs = %+v with %d sessions started, want the one job unchanged and 0", jobs, len(e.fake.createReqs))
	}
}

func TestJobLs(t *testing.T) {
	e := newEnv(t)
	st := e.store()
	next := time.Date(2027, 1, 2, 3, 0, 0, 0, time.Local)
	for _, job := range []registry.Job{
		{Name: "anywhere", Cron: "*/5 * * * *", Provider: "codex"},
		{Name: "broken", Cron: "0 3 * * *", Host: "work", Provider: "claude"},
		{Name: "nightly", Cron: "0 3 * * *", Host: "work", Provider: "claude"},
		{Name: "stuck", Cron: "0 3 * * 1", Host: "personal", Provider: "codex"},
	} {
		job.Folder, job.Prompt, job.NextRun = "/src/app", "review", next
		if err := st.AddJob(ctx, job); err != nil {
			t.Fatal(err)
		}
	}
	e.wait("stuck", time.Now().Add(-2*time.Hour))
	if err := errors.Join(
		st.SetJobResult(ctx, "nightly", "abc123", "abc123"),
		st.SetJobResult(ctx, "broken", "rex: exit status 1\nno such folder", ""),
	); err != nil {
		t.Fatal(err)
	}

	got := lines(e.mustRun("job", "ls"))

	want := []string{
		`NAME CRON HOST PROVIDER FOLDER PROMPT NEXT WAITING LAST RESULT`,
		`anywhere \*/5 \* \* \* \* - codex /src/app review 2027-01-02 03:00 - - -`,
		`broken 0 3 \* \* \* work claude /src/app review 2027-01-02 03:00 - \ds rex: exit status 1 no such folder`,
		`nightly 0 3 \* \* \* work claude /src/app review 2027-01-02 03:00 - \ds abc123`,
		`stuck 0 3 \* \* 1 personal codex /src/app review 2027-01-02 03:00 2h - -`,
	}
	if len(got) != len(want) {
		t.Fatalf("output has %d lines, want %d:\n%s", len(got), len(want), strings.Join(got, "\n"))
	}
	for i, line := range got {
		if !regexp.MustCompile("^" + want[i] + "$").MatchString(line) {
			t.Errorf("line %d = %q, want %q", i, line, want[i])
		}
	}
}

func TestJobRm(t *testing.T) {
	e := newEnv(t)
	e.addJob("a", "work", "claude", false)
	e.addJob("b", "work", "claude", false)
	e.addJob("c", "work", "claude", false)
	e.wait("b", time.Now())

	stdout, stderr, code := e.regent("job", "rm", "a", "nope", "b")

	if code != 1 || !strings.Contains(stderr, "job not found: nope") {
		t.Errorf("exit %d, stderr %q, want exit 1 for the unknown job", code, stderr)
	}
	if stdout != "a removed\nb removed\n" {
		t.Errorf("output = %q", stdout)
	}
	if jobs, _ := e.store().Jobs(ctx, false); len(jobs) != 1 || jobs[0].Name != "c" {
		t.Errorf("jobs left = %+v, want only c", jobs)
	}
	if _, stderr, code := e.regent("job", "rm"); code != 2 || !strings.Contains(stderr, "job rm needs") {
		t.Errorf("rm with no name: exit %d, stderr %q", code, stderr)
	}
}

func TestJobTick(t *testing.T) {
	e := newEnv(t)
	e.writePrompt("review", "Review the open changes.\nThen stop.")
	e.addJob("nightly", "work", "claude", true)
	e.addJob("later", "work", "claude", false)
	e.fake.ready = session.Status{State: session.StateWorking}

	out := e.mustRun("job", "tick")

	m := regexp.MustCompile(`^nightly started ([0-9a-f]{6})\n$`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("output = %q", out)
	}
	if got := e.get(m[1]); got.Host != "work" || got.Kind != registry.KindJob || got.ParentID != "" || got.Folder != "/src/app" {
		t.Errorf("session = %+v, want a job on work with no parent", got)
	}
	if len(e.fake.createReqs) != 1 {
		t.Fatalf("%d sessions started, want 1", len(e.fake.createReqs))
	}
	req := e.fake.createReqs[0]
	if req.Server != workServer || req.Provider != session.Claude || req.Folder != "/src/app" {
		t.Errorf("request = %+v", req)
	}
	if want := "[main] Review the open changes.\nThen stop."; req.Prompt != want {
		t.Errorf("prompt = %q, want %q", req.Prompt, want)
	}
	job := e.job("nightly")
	if !job.WaitingSince.IsZero() || job.LastResult != m[1] || time.Since(job.LastRun) > time.Minute {
		t.Errorf("job after the run = %+v, want no wait and the session id as the result", job)
	}
	if next := job.NextRun.Local(); !next.After(time.Now()) || next.Hour() != 3 || next.Minute() != 0 {
		t.Errorf("next run = %v, want the next 03:00", next)
	}
	if later := e.job("later"); !later.LastRun.IsZero() || !later.WaitingSince.IsZero() {
		t.Errorf("the job that is not due changed: %+v", later)
	}

	// The next tick has no job that is due, so it asks no host.
	if out := e.mustRun("job", "tick"); out != "" {
		t.Errorf("second tick printed %q", out)
	}
	if want := []string{workServer}; len(e.fake.createReqs) != 1 || !slices.Equal(e.fake.pinged, want) {
		t.Errorf("after the second tick: %d sessions, pinged %v, want 1 and %v", len(e.fake.createReqs), e.fake.pinged, want)
	}
}

func TestJobTickWaitsForTheHost(t *testing.T) {
	e := newEnv(t)
	e.writePrompt("review", "Review the open changes.")
	e.addJob("sync", "personal", "codex", true)
	e.fake.ready = session.Status{State: session.StateIdle}
	e.fake.down = map[string]bool{personalServer: true}

	if out := e.mustRun("job", "tick"); out != "" {
		t.Errorf("tick with the host down printed %q", out)
	}
	first := e.job("sync")
	if first.WaitingSince.IsZero() || !first.NextRun.After(time.Now()) || !first.LastRun.IsZero() {
		t.Fatalf("job = %+v, want a waiting job with a next run after now", first)
	}

	// The next run comes while the job still waits.
	if err := e.store().SetJobDue(ctx, "sync", first.NextRun, time.Now().Add(-time.Second), time.Now()); err != nil {
		t.Fatal(err)
	}
	e.mustRun("job", "tick")
	jobs, _ := e.store().Jobs(ctx, false)
	if len(jobs) != 1 || !jobs[0].WaitingSince.Equal(first.WaitingSince) || !jobs[0].NextRun.After(time.Now()) {
		t.Errorf("jobs = %+v, want one job that waits since %v", jobs, first.WaitingSince)
	}
	if len(e.fake.createReqs) != 0 || len(e.fake.pinged) != 2 {
		t.Fatalf("%d sessions started and %d pings, want 0 and 2", len(e.fake.createReqs), len(e.fake.pinged))
	}

	e.fake.down = nil
	out := e.mustRun("job", "tick")
	if !regexp.MustCompile(`^sync started [0-9a-f]{6}\n$`).MatchString(out) {
		t.Errorf("tick with the host back printed %q", out)
	}
	for range 2 {
		if out := e.mustRun("job", "tick"); out != "" {
			t.Errorf("a later tick printed %q", out)
		}
	}
	if all, _ := e.store().List(ctx, true); len(all) != 1 || len(e.fake.createReqs) != 1 {
		t.Errorf("%d sessions saved and %d started, want 1 and 1", len(all), len(e.fake.createReqs))
	}
	if got := e.job("sync"); !got.WaitingSince.IsZero() || got.LastResult != e.newest().ID {
		t.Errorf("job after the run = %+v", got)
	}
}

// A job session has no parent, also when a session of kind main runs the job.
func TestJobRun(t *testing.T) {
	e := newEnv(t)
	e.writePrompt("review", "Review the open changes.")
	main := row("aaaaaa", "work", "working")
	main.Kind = registry.KindMain
	main.Token = "the-token-of-main"
	e.seed(main)
	e.sender = main.Token
	e.addJob("sync", "personal", "codex", false)
	e.fake.ready = session.Status{State: session.StateIdle}
	e.fake.statuses = map[string]session.Status{"block:aaaaaa": working, "block:1": {State: session.StateIdle}}
	before := e.job("sync")

	out := e.mustRun("job", "run", "sync")

	m := regexp.MustCompile(`^sync started ([0-9a-f]{6})\n$`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("output = %q", out)
	}
	if got := e.get(m[1]); got.ParentID != "" || got.Kind != registry.KindJob || got.Host != "personal" {
		t.Errorf("session = %+v, want a job with no parent", got)
	}
	if prompt, want := e.fake.createReqs[0].Prompt, "[main] Review the open changes."; prompt != want {
		t.Errorf("prompt = %q, want %q with no role text", prompt, want)
	}
	if got := e.job("sync"); !got.NextRun.Equal(before.NextRun) || got.LastResult != m[1] {
		t.Errorf("job = %+v, want the same next run and the session id as the result", got)
	}

	e.fake.down = map[string]bool{personalServer: true}
	out = e.mustRun("job", "run", "sync")
	if want := "sync waits: host \"personal\" does not answer: connection refused\n"; out != want {
		t.Errorf("run with the host down printed %q, want %q", out, want)
	}
	if got := e.job("sync"); got.WaitingSince.IsZero() || got.LastResult != m[1] || len(e.fake.createReqs) != 1 {
		t.Errorf("job = %+v with %d sessions started, want a waiting job and 1", got, len(e.fake.createReqs))
	}

	tests := []struct {
		args []string
		code int
		want string
	}{
		{[]string{"job", "run", "nope"}, 1, "job not found: nope"},
		{[]string{"job", "run"}, 2, "job run needs one JOB"},
	}
	for _, tt := range tests {
		if _, stderr, code := e.regent(tt.args...); code != tt.code || !strings.Contains(stderr, tt.want) {
			t.Errorf("%v: exit %d, stderr %q, want exit %d with %q", tt.args, code, stderr, tt.code, tt.want)
		}
	}
}

// addHosts adds two hosts for Codex to the config. The host spare takes 4
// sessions and the host tiny takes 1.
func (e *env) addHosts() {
	e.t.Helper()
	hosts := `
[hosts.spare]
server       = "` + spareServer + `"
providers    = ["codex", "claude"]

[hosts.tiny]
server       = "` + tinyServer + `"
providers    = ["codex"]
max_sessions = 1
`
	f, err := os.OpenFile(e.configPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		e.t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(hosts); err != nil {
		e.t.Fatal(err)
	}
}

// busy returns a Codex session on host that works.
func busy(id, host string) registry.Session {
	s := row(id, host, "working")
	s.Provider = "codex"
	return s
}

// A job session stays live after its work. The next run of the job stops it,
// so a host with room for one session can run the job again.
func TestJobRunStopsItsLastSession(t *testing.T) {
	e := newEnv(t)
	e.writePrompt("review", "Review the open changes.")
	e.addHosts()
	e.seed(busy("aaaaaa", "tiny"))
	e.addJob("nightly", "tiny", "codex", false)
	if err := e.store().SetJobResult(ctx, "nightly", "aaaaaa", "aaaaaa"); err != nil {
		t.Fatal(err)
	}
	e.fake.ready = working
	e.fake.statuses = map[string]session.Status{"block:aaaaaa": {State: session.StateDone}, "block:1": working}

	out := e.mustRun("job", "run", "nightly")

	m := regexp.MustCompile(`^aaaaaa stopped\nnightly started ([0-9a-f]{6})\n$`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("output = %q", out)
	}
	if want := []string{tinyServer + " session:aaaaaa"}; !slices.Equal(e.fake.stopped, want) || e.get("aaaaaa").State != "stopped" {
		t.Errorf("stopped = %v with aaaaaa %q, want %v and stopped", e.fake.stopped, e.get("aaaaaa").State, want)
	}
	if got := e.job("nightly"); got.LastSession != m[1] {
		t.Errorf("last session = %q, want %q", got.LastSession, m[1])
	}

	// The new session still works, so the next run leaves it alone. The
	// host has no room for a second session and the job waits.
	if out := e.mustRun("job", "run", "nightly"); out != "nightly waits: host \"tiny\" is full\n" {
		t.Errorf("run next to a working session printed %q", out)
	}
	if len(e.fake.stopped) != 1 || e.get(m[1]).State != "working" {
		t.Errorf("stopped = %v with %s %q, want the working session left alone", e.fake.stopped, m[1], e.get(m[1]).State)
	}
}

// A job that waits idle for a live worker keeps its session, also when the
// worker is below one that is gone.
func TestJobRunKeepsALastSessionWithWorkers(t *testing.T) {
	e := newEnv(t)
	e.writePrompt("review", "Review the open changes.")
	e.addHosts()
	gone := busy("bbbbbb", "personal")
	gone.ParentID, gone.State = "aaaaaa", "gone"
	worker := busy("cccccc", "personal")
	worker.ParentID = "bbbbbb"
	e.seed(busy("aaaaaa", "tiny"), gone, worker)
	e.addJob("nightly", "tiny", "codex", false)
	if err := e.store().SetJobResult(ctx, "nightly", "aaaaaa", "aaaaaa"); err != nil {
		t.Fatal(err)
	}
	e.fake.statuses = map[string]session.Status{"block:aaaaaa": {State: session.StateIdle}, "block:cccccc": working}

	e.mustRun("job", "run", "nightly")

	if len(e.fake.stopped) != 0 || e.get("aaaaaa").State != "idle" || e.get("cccccc").State != "working" {
		t.Errorf("stopped = %v, aaaaaa %q, cccccc %q, want nothing stopped", e.fake.stopped, e.get("aaaaaa").State, e.get("cccccc").State)
	}
}

func TestWaitingJobsPickTheHost(t *testing.T) {
	e := newEnv(t)
	e.writePrompt("review", "Review the open changes.")
	e.addHosts()
	e.seed(busy("aaaaaa", "personal"), busy("bbbbbb", "personal"), busy("cccccc", "spare"), busy("dddddd", "tiny"))
	e.fake.ready = session.Status{State: session.StateIdle}
	e.fake.statuses = map[string]session.Status{
		"block:aaaaaa": working, "block:bbbbbb": working, "block:cccccc": working, "block:dddddd": working, "block:1": working,
	}
	at := time.Now().Add(-time.Hour)
	// The job "second" waits longest, so it gets its host first.
	e.addJob("first", "", "codex", false)
	e.wait("first", at.Add(time.Minute))
	e.addJob("second", "", "codex", false)
	e.wait("second", at)
	e.addJob("third", "tiny", "codex", false)
	e.wait("third", at.Add(2*time.Minute))

	out := lines(e.mustRun("job", "tick"))

	// tiny is full. spare has 1 session and personal has 2, so the first start
	// goes to spare. Then both have 2 and personal is first by name.
	if len(out) != 2 || !strings.HasPrefix(out[0], "second started ") || !strings.HasPrefix(out[1], "first started ") {
		t.Fatalf("output = %q", out)
	}
	if len(e.fake.createReqs) != 2 || e.fake.createReqs[0].Server != spareServer || e.fake.createReqs[1].Server != personalServer {
		t.Errorf("started on %+v, want spare and then personal", e.fake.createReqs)
	}
	// A host is asked once. A full host is not asked.
	if want := []string{personalServer, spareServer}; !slices.Equal(e.fake.pinged, want) {
		t.Errorf("pinged = %v, want %v", e.fake.pinged, want)
	}
	if got := e.job("third"); got.WaitingSince.IsZero() || !got.LastRun.IsZero() {
		t.Errorf("the job on the full host = %+v, want it to wait", got)
	}

	if out := e.mustRun("job", "run", "third"); out != "third waits: host \"tiny\" is full\n" {
		t.Errorf("run on the full host printed %q", out)
	}

	// The session on tiny ended in Rex and nobody ran ls since. The tick asks
	// Rex itself, so the place is free.
	e.fake.statuses["block:dddddd"] = session.Status{State: session.StateGone}
	if out := e.mustRun("job", "tick"); !strings.HasPrefix(out, "third started ") {
		t.Errorf("tick after the session on tiny ended printed %q", out)
	}
	if got := e.fake.createReqs[len(e.fake.createReqs)-1].Server; got != tinyServer || e.get("dddddd").State != session.StateGone {
		t.Errorf("started on %q with dddddd %q, want tiny and gone", got, e.get("dddddd").State)
	}
}

// start counts the sessions again. Another regent process can take the last
// place on the host between the count of the job code and that one.
func TestJobWaitsAgainWhenTheHostFillsUp(t *testing.T) {
	e := newEnv(t)
	e.writePrompt("review", "Review the open changes.")
	e.seed(row("aaaaaa", "work", "working"), row("bbbbbb", "work", "working"))
	e.fake.statuses = map[string]session.Status{"block:aaaaaa": working, "block:bbbbbb": working, "block:cccccc": working}
	e.addJob("nightly", "work", "claude", false)
	e.wait("nightly", time.Now().Add(-time.Hour))
	before := e.job("nightly")
	st := e.store()
	e.fake.onPing = func() {
		if err := st.Create(ctx, row("cccccc", "work", "working")); err != nil {
			t.Error(err)
		}
	}

	out := e.mustRun("job", "run", "nightly")

	if want := "nightly waits: host \"work\" is full\n"; out != want {
		t.Errorf("output = %q, want %q", out, want)
	}
	if got := e.job("nightly"); !got.WaitingSince.Equal(before.WaitingSince) || !got.LastRun.IsZero() || len(e.fake.createReqs) != 0 {
		t.Errorf("job = %+v with %d sessions started, want it to wait since %v and 0", got, len(e.fake.createReqs), before.WaitingSince)
	}
}

// A signal that stops the start does not use up the run.
func TestJobWaitsAgainAfterASignal(t *testing.T) {
	e := newEnv(t)
	e.writePrompt("review", "Review the open changes.")
	e.addJob("nightly", "work", "claude", false)
	e.wait("nightly", time.Now().Add(-time.Hour))
	before := e.job("nightly")
	cfg, err := config.Load(e.configPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(ctx)
	e.fake.onCreate = cancel
	a := &app{cfg: cfg, store: e.store(), ctl: e.fake, out: &bytes.Buffer{}, from: senderFor(registry.Session{})}

	_, err = a.startWaitingJobs(ctx)

	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context canceled", err)
	}
	if got := e.job("nightly"); !got.WaitingSince.Equal(before.WaitingSince) || !got.LastRun.IsZero() || got.LastResult != "" {
		t.Errorf("job = %+v, want it to wait since %v with no result", got, before.WaitingSince)
	}
	if got := e.newest(); got.State != "stopped" || len(e.fake.stopped) != 1 {
		t.Errorf("session = %+v with %d stops, want it stopped", got, len(e.fake.stopped))
	}
}

// With no rex binary no host can answer. The tick must fail, because a tick
// that only waits prints nothing.
func TestJobTickFailsWithNoRexBinary(t *testing.T) {
	e := newEnv(t)
	e.writePrompt("review", "Review the open changes.")
	e.addJob("nightly", "work", "claude", true)
	e.addJob("sync", "personal", "codex", true)
	e.fake.pingErr = fmt.Errorf("rex: %w", &exec.Error{Name: "rex", Err: exec.ErrNotFound})

	_, stderr, code := e.regent("job", "tick")

	if code != 1 || !strings.Contains(stderr, "executable file not found") {
		t.Errorf("exit %d, stderr %q, want exit 1 with the error of rex", code, stderr)
	}
	if len(e.fake.pinged) != 1 || len(e.fake.createReqs) != 0 {
		t.Errorf("%d pings and %d sessions started, want 1 and 0", len(e.fake.pinged), len(e.fake.createReqs))
	}
	for _, name := range []string{"nightly", "sync"} {
		if got := e.job(name); got.WaitingSince.IsZero() || !got.LastRun.IsZero() {
			t.Errorf("job %s = %+v, want it to wait", name, got)
		}
	}
}

// Two regent processes can work on the same waiting job. The one that claims
// it starts the session.
func TestWaitingJobClaimedByAnotherProcess(t *testing.T) {
	e := newEnv(t)
	e.writePrompt("review", "Review the open changes.")
	e.addJob("sync", "personal", "codex", true)
	st := e.store()
	e.fake.onPing = func() {
		if ok, err := st.ClaimJob(ctx, "sync"); err != nil || !ok {
			t.Errorf("the other process could not claim the job: %v, %v", ok, err)
		}
	}

	if out := e.mustRun("job", "tick"); out != "" {
		t.Errorf("output = %q", out)
	}
	if len(e.fake.createReqs) != 0 {
		t.Errorf("a session was started for a job another process claimed: %+v", e.fake.createReqs)
	}
}

// A start that fails after the host answered ends the run.
func TestJobStartFails(t *testing.T) {
	e := newEnv(t)
	e.writePrompt("review", "Review the open changes.")
	e.addJob("sync", "personal", "codex", true)
	e.addJob("lost", "work", "claude", true)
	e.fake.createErr = errors.New("rex: no such folder")

	stdout, stderr, code := e.regent("job", "tick")

	if code != 1 || stdout != "" || !strings.Contains(stderr, "job sync: rex: no such folder") || !strings.Contains(stderr, "job lost: rex: no such folder") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	for _, name := range []string{"sync", "lost"} {
		if got := e.job(name); !got.WaitingSince.IsZero() || got.LastResult != "rex: no such folder" || got.LastRun.IsZero() {
			t.Errorf("job %s = %+v, want no wait and the error as the result", name, got)
		}
	}

	// The prompt file is read when the job runs.
	if err := os.Remove(filepath.Join(e.prompts, "review.md")); err != nil {
		t.Fatal(err)
	}
	e.fake.createErr = nil
	_, stderr, code = e.regent("job", "run", "sync")
	if code != 1 || !strings.Contains(stderr, "review.md") || !strings.Contains(e.job("sync").LastResult, "review.md") {
		t.Errorf("run with no prompt file: exit %d, stderr %q, result %q", code, stderr, e.job("sync").LastResult)
	}
	if len(e.fake.createReqs) != 2 {
		t.Errorf("%d start calls, want the 2 that failed", len(e.fake.createReqs))
	}
}
