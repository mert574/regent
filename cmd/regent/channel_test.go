package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/mert574/regent/internal/channel"
	"github.com/mert574/regent/internal/registry"
)

type fakeChannel struct {
	sendErr error // Send returns it together with the id
	sent    []string
}

// Send gives the first text the id "m1", the second one "m2" and so on.
func (f *fakeChannel) Send(_ context.Context, text string) ([]string, error) {
	f.sent = append(f.sent, text)
	return []string{fmt.Sprintf("m%d", len(f.sent))}, f.sendErr
}

func (f *fakeChannel) Receive(context.Context) ([]channel.Message, error) {
	return nil, nil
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
