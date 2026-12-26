package session

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mert574/regent/internal/rex"
)

// Codex writes the start time of a session a moment before regent notes its own.
const startSlack = 5 * time.Second

// LastAnswer returns the last answer of a session. It reads the transcript
// file that the CLI keeps on its own machine, which holds the full text of
// every answer.
//
// When the session has no answer yet, LastAnswer returns ErrNoAnswer. The
// Answer then still holds the session id if the transcript was found.
//
// Codex gives a session its id a few seconds after the first message. With an
// empty req.CLISessionID, LastAnswer looks for the Codex transcript that was
// started right after req.StartedAt in req.Folder. Codex names its
// transcripts by local time, so this needs both machines in the same time
// zone.
//
// The copy of the file needs a Rex session on that machine. When it has
// none, LastAnswer opens a short one named regent-copy-* and kills it after
// the copy.
//
// For Claude an answer is text that Claude wrote itself. The text of its
// subagents is left out. For Codex an answer is the message that closes a
// turn. The notes Codex writes while it works are left out.
//
// With req.AwaitEnd set, LastAnswer copies the transcript again until it
// shows the end of the last turn. Claude writes a turn_duration record there
// and Codex a task_complete or turn_aborted record. A copy that fails is
// tried again. When the record does not come within req.AwaitEnd,
// LastAnswer returns what the last good copy had.
//
// The Answer also has the messages that were typed into the CLI, with and
// without ErrNoAnswer.
func (c *Control) LastAnswer(ctx context.Context, req ReadRequest) (Answer, error) {
	dir, err := os.MkdirTemp("", "regent-")
	if err != nil {
		return Answer{}, err
	}
	defer os.RemoveAll(dir)

	byID := func(id string) string {
		if req.Provider == Claude {
			return ".claude/projects/*/" + id + ".jsonl"
		}
		return ".codex/sessions/*/*/*/rollout-*-" + id + ".jsonl"
	}
	// A search runs only when the one before it found no transcript.
	var searches [][]string
	switch started := req.StartedAt.Add(-startSlack).Local(); {
	case req.Provider == Claude || req.CLISessionID != "":
		searches = [][]string{{byID(req.CLISessionID)}}
	default:
		var minutes []string
		for i := range 3 {
			minute := started.Add(time.Duration(i) * time.Minute)
			minutes = append(minutes, minute.Format(".codex/sessions/2006/01/02/rollout-2006-01-02T15-04-*.jsonl"))
		}
		searches = [][]string{minutes, {started.Format(".codex/sessions/2006/01/02/rollout-*.jsonl")}}
	}

	// rex cp needs a session on the server to hold its block. When the
	// server has none, holder is a short one that lives only for the copies.
	holder := ""
	defer func() {
		if holder != "" {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), killTimeout)
			defer cancel()
			c.Stop(ctx, req.Server, holder, "")
		}
	}()
	copyFiles := func(ctx context.Context, pattern string) error {
		err := c.rex.Copy(ctx, req.Server, pattern, dir)
		if !errors.Is(err, rex.ErrNoSession) || holder != "" {
			return err
		}
		// sleep ends the session on its own if the kill fails.
		created, err := c.rex.NewSession(ctx, req.Server, "regent-copy-"+newUUID()[:8], "", "", nil, []string{"sleep", "600"})
		if err != nil {
			return fmt.Errorf("opening a Rex session for the copy: %w", err)
		}
		holder = created.ID
		return c.rex.Copy(ctx, req.Server, pattern, dir)
	}

	var found *transcript
	for _, patterns := range searches {
		for _, pattern := range patterns {
			if err := copyFiles(ctx, pattern); err != nil && !errors.Is(err, rex.ErrNotFound) {
				return Answer{}, err
			}
		}
		paths, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
		for _, path := range paths {
			t, err := readTranscript(path)
			if err != nil {
				return Answer{}, err
			}
			// Codex notes the real path, so /tmp/app on a Mac reads /private/tmp/app.
			if req.CLISessionID == "" && (t.startedAt.Before(req.StartedAt.Add(-startSlack)) ||
				!strings.HasSuffix(t.folder, filepath.Clean(req.Folder)) || slices.Contains(req.TakenIDs, t.id)) {
				continue
			}
			if found == nil || t.startedAt.Before(found.startedAt) {
				found = &t
			}
		}
		if found != nil {
			break
		}
	}
	if found == nil {
		return Answer{CLISessionID: req.CLISessionID}, ErrNoAnswer
	}
	id := cmp.Or(req.CLISessionID, found.id)

	waitCtx, cancel := context.WithTimeout(ctx, req.AwaitEnd)
	defer cancel()
	for !found.ended && c.sleep(waitCtx, pollInterval) == nil {
		// The read must see the new copy only, never the old one. A failed
		// copy is tried again at the next poll.
		os.Remove(found.path)
		if copyFiles(waitCtx, byID(id)) != nil {
			continue
		}
		if t, err := readTranscript(found.path); err == nil {
			found = &t
		}
	}

	answer := Answer{Text: found.answer, CLISessionID: id, Prompts: found.prompts}
	if answer.Text == "" {
		return answer, ErrNoAnswer
	}
	return answer, nil
}

// transcript is what LastAnswer needs from one transcript file. Only Codex
// writes the id, the folder and the start time into the file.
type transcript struct {
	path      string
	id        string
	folder    string
	startedAt time.Time
	answer    string // empty when the CLI has not answered yet
	prompts   []Prompt
	ended     bool // the last turn has its end record
}

func readTranscript(path string) (transcript, error) {
	f, err := os.Open(path)
	if err != nil {
		return transcript{}, err
	}
	defer f.Close()

	t := transcript{path: path}
	// Lines can be far longer than a bufio.Scanner allows.
	for r := bufio.NewReader(f); ; {
		raw, readErr := r.ReadBytes('\n')
		var line struct {
			Type        string `json:"type"`
			Subtype     string `json:"subtype"` // Claude
			Timestamp   string `json:"timestamp"`
			IsSidechain bool   `json:"isSidechain"` // Claude sets it on the lines of a subagent
			Origin      struct {
				Kind string `json:"kind"`
			} `json:"origin"` // Claude
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"` // Claude
			Payload struct {
				Type      string          `json:"type"`
				Role      string          `json:"role"`
				Phase     string          `json:"phase"`
				Content   json.RawMessage `json:"content"`
				ID        string          `json:"id"`
				Cwd       string          `json:"cwd"`
				Timestamp string          `json:"timestamp"`
			} `json:"payload"` // Codex
		}
		// A line that does not parse is skipped. The CLI may still be writing the last one.
		if json.Unmarshal(raw, &line) == nil {
			var content json.RawMessage
			prompt := false
			switch codexMessage := line.Type == "response_item" && line.Payload.Type == "message"; {
			case line.Type == "session_meta":
				t.id, t.folder = line.Payload.ID, line.Payload.Cwd
				t.startedAt, _ = time.Parse(time.RFC3339Nano, line.Payload.Timestamp)
			// Claude ends a turn with a turn_duration record, Codex with
			// task_complete or with turn_aborted.
			case line.Type == "system" && line.Subtype == "turn_duration",
				line.Type == "event_msg" && (line.Payload.Type == "task_complete" || line.Payload.Type == "turn_aborted"):
				t.ended = true
			case line.Type == "event_msg" && line.Payload.Type == "task_started":
				t.ended = false
			case line.Type == "assistant" && !line.IsSidechain:
				content, t.ended = line.Message.Content, false
			case codexMessage && line.Payload.Role == "assistant" && line.Payload.Phase != "commentary":
				content = line.Payload.Content
			// A Claude line with an origin starts a turn. A typed message has
			// the origin "human". Tool results, notes, commands and their
			// output have no origin.
			case line.Type == "user" && !line.IsSidechain && line.Origin.Kind != "":
				t.ended = false
				if line.Origin.Kind == "human" {
					content, prompt = line.Message.Content, true
				}
			case codexMessage && line.Payload.Role == "user":
				content, prompt = line.Payload.Content, true
			}
			text := contentText(content)
			// Codex adds notes as user messages too. They start with a block
			// like <environment_context> or with the AGENTS.md heading.
			codexNote := line.Type == "response_item" && (strings.HasPrefix(text, "<") || strings.HasPrefix(text, "# AGENTS.md instructions"))
			switch {
			case text == "":
			case prompt && !codexNote:
				at, _ := time.Parse(time.RFC3339Nano, line.Timestamp)
				t.prompts = append(t.prompts, Prompt{Text: text, At: at})
			case !prompt:
				t.answer = text
			}
		}
		if readErr != nil {
			return t, nil
		}
	}
}

// contentText returns the text of a message in a transcript. The content is
// a string or a list of parts, and only the text parts count.
func contentText(content json.RawMessage) string {
	var s string
	if json.Unmarshal(content, &s) == nil {
		return s
	}
	var items []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	_ = json.Unmarshal(content, &items)
	var texts []string
	for _, item := range items {
		if item.Type == "text" || item.Type == "output_text" || item.Type == "input_text" {
			texts = append(texts, item.Text)
		}
	}
	return strings.Join(texts, "\n")
}
