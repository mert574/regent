package main

import (
	"reflect"
	"slices"
	"testing"

	"github.com/mert574/regent/internal/registry"
	"github.com/mert574/regent/internal/session"
)

// While a session works and when its turn ends, the watcher asks for the
// labels that start gave. A tab gets the label of the session that owns its
// Rex session.
func TestWatchKeepsTheLabels(t *testing.T) {
	e := newEnv(t)
	lead := watched("aaaaaa", registry.KindLead, "")
	lead.Name = "fix-login"
	tab := watched("bbbbbb", registry.KindWorker, "aaaaaa")
	tab.Name, tab.RexSession, tab.RexWindow = "tests", lead.RexSession, "window:b"
	remote := watched("cccccc", registry.KindWorker, "aaaaaa")
	remote.Name, remote.Host = "remote-tests", "personal"
	typed := watched("dddddd", registry.KindLead, "")
	typed.Name, typed.Driver = "typed", registry.DriverUser
	busy := watched("eeeeee", registry.KindLead, "")
	busy.Name = "busy"
	old := watched("ffffff", registry.KindLead, "")
	idle := watched("gggggg", registry.KindLead, "")
	idle.Name = "idle"
	e.seed(lead, tab, remote, typed, busy, old, idle)
	for _, id := range []string{"aaaaaa", "bbbbbb", "cccccc", "dddddd", "ffffff"} {
		e.state(id, session.StateDone)
	}
	e.state("eeeeee", session.StateWorking)
	e.state("gggggg", session.StateIdle)
	w, _ := e.watcher()

	w.tick(ctx)
	slices.Sort(e.fake.labels)
	want := []string{
		"session:aaaaaa fix-login |  lead",
		"session:aaaaaa fix-login | window:b worker: tests",
		"session:cccccc fix-login |  worker: remote-tests",
		"session:eeeeee busy |  lead",
	}
	if !reflect.DeepEqual(e.fake.labels, want) {
		t.Fatalf("labels\n got %q\nwant %q", e.fake.labels, want)
	}
}

// The user may rename the session by hand while typing in the lead or in
// main, so a tab in it leaves the session alone.
func TestWatchLeavesTheLabelsWhenTheUserDrivesTheOwner(t *testing.T) {
	e := newEnv(t)
	lead := watched("aaaaaa", registry.KindLead, "")
	lead.Name, lead.Driver = "fix-login", registry.DriverUser
	tab := watched("bbbbbb", registry.KindWorker, "aaaaaa")
	tab.Name, tab.RexSession, tab.RexWindow = "tests", lead.RexSession, "window:b"
	main := watched("cccccc", registry.KindMain, "")
	main.Name = "orchestrator"
	e.seed(lead, tab, main)
	e.state("aaaaaa", session.StateWorking)
	e.state("bbbbbb", session.StateDone)
	e.state("cccccc", session.StateDone)
	w, _ := e.watcher()

	w.tick(ctx)
	if len(e.fake.labels) != 0 {
		t.Fatalf("labels = %q", e.fake.labels)
	}
}
