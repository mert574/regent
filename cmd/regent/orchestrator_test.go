package main

import (
	"os"
	"strings"
	"testing"

	"github.com/mert574/regent/internal/registry"
	"github.com/mert574/regent/internal/session"
)

// appendConfig adds text to the end of the config file.
func (e *env) appendConfig(text string) {
	e.t.Helper()
	f, err := os.OpenFile(e.configPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		e.t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString("\n" + text); err != nil {
		e.t.Fatal(err)
	}
}

func TestOrchestrator(t *testing.T) {
	e := newEnv(t)
	e.fake.ready = session.Status{State: session.StateIdle}

	_, stderr, code := e.regent("orchestrator")
	if code != 1 || !strings.Contains(stderr, "no provider in [orchestrator]") {
		t.Errorf("no table: exit %d, stderr %q", code, stderr)
	}

	e.appendConfig("[orchestrator]\nhost = \"work\"\nprovider = \"claude\"\nfolder = \"/home/me\"\nmodel = \"fable\"\nprompt = \"routing\"\n")
	e.writePrompt("routing", "Send the photo tasks to the personal host.")
	out := e.mustRun("orchestrator")

	id := strings.Fields(out)[0]
	chat := e.get(id)
	if chat.Kind != registry.KindMain || chat.Host != "work" || chat.Folder != "/home/me" || chat.Model != "fable" || chat.ParentID != "" {
		t.Errorf("saved %+v", chat)
	}
	req := e.fake.createReqs[0]
	if !strings.Contains(req.Prompt, "your kind is main") || !strings.HasSuffix(req.Prompt, "\n\nSend the photo tasks to the personal host.") || req.Model != "fable" {
		t.Errorf("request = %+v", req)
	}

	// A live chat is kept.
	e.fake.statuses = map[string]session.Status{"block:1": {State: session.StateWorking}}
	if out := e.mustRun("orchestrator"); out != id+"\n" || len(e.fake.createReqs) != 1 {
		t.Errorf("live chat: output %q, %d starts", out, len(e.fake.createReqs))
	}

	// A chat that ended does not count.
	e.fake.statuses["block:1"] = session.Status{State: session.StateGone}
	e.mustRun("orchestrator")
	if len(e.fake.createReqs) != 2 {
		t.Errorf("gone chat: %d starts, want 2", len(e.fake.createReqs))
	}

	lead := row("aaaaaa", "work", "working")
	lead.Kind = registry.KindLead
	lead.Token = "the-token-of-the-lead"
	e.seed(lead)
	e.sender = lead.Token
	if _, stderr, code := e.regent("orchestrator"); code != 1 || !strings.Contains(stderr, "a lead can not run orchestrator") {
		t.Errorf("from a lead: exit %d, stderr %q", code, stderr)
	}
}
