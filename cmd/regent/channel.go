package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/mert574/regent/internal/channel"
	"github.com/mert574/regent/internal/channel/telegram"
	"github.com/mert574/regent/internal/registry"
)

const (
	// channelName names the channel in the message links of the registry.
	channelName = "telegram"
	// retryWait is how long the bridge waits after a failed Receive.
	retryWait = 5 * time.Second
	// commandTimeout is how long the command in one message may run.
	commandTimeout = 2 * time.Minute
)

// bridgeHelp is the Markdown answer of the bridge to a message that is no
// command.
const bridgeHelp = "Commands:\n\n" +
	"- `ls [-a]`\n" +
	"- `read ID`\n" +
	"- `send ID TEXT`\n" +
	"- `stop ID...`\n\n" +
	"A reply to a message about a session is typed into that session.\n"

// sessionsAction is the button that lists the sessions.
var sessionsAction = channel.Action{Label: "Sessions", Text: "ls"}

// bridgeMenu is the menu the bridge sets when it starts. A tap on "help" runs
// no command, so the bridge answers it with bridgeHelp.
var bridgeMenu = []channel.Action{
	{Label: "List the sessions", Text: "ls"},
	{Label: "Show the commands", Text: "help"},
}

// markdownEscaper turns plain text into Markdown that shows the same text. It
// puts a "\" in front of every line break, because Markdown joins the lines
// of a paragraph.
var markdownEscaper = strings.NewReplacer(
	`\`, `\\`, "*", `\*`, "_", `\_`, "`", "\\`", "|", `\|`,
	"&", "&amp;", "<", "&lt;", "\n", "\\\n")

// openTelegram returns the Telegram channel. Its settings are in the file
// telegram.toml in the folder of the regent config file.
func openTelegram(configFile string) (channel.Channel, error) {
	cfg, err := telegram.LoadConfig(filepath.Join(filepath.Dir(configFile), "telegram.toml"))
	if err != nil {
		return nil, err
	}
	return telegram.New(cfg), nil
}

// notify sends text to the user and prints "notified". With a session id,
// which can be a prefix, the text starts with the name and the full id of the
// session, and a reply to it goes into that session. With no session id the
// text is about the session that calls. A call by the operator with no session id is about no session.
//
// The text is Markdown. Every option becomes a button under it. A tap on the
// button types the option into the session, so options need a session. The
// button runs "send ID OPTION". The channel allows 56 bytes for that, which
// leaves 44 bytes for the option.
func (a *app) notify(ctx context.Context, ch channel.Channel, sessionID, text string, options []string) error {
	if sessionID == "" {
		sessionID = a.from.id
	} else {
		s, err := a.store.Get(ctx, sessionID)
		if err != nil {
			return err
		}
		sessionID = s.ID
	}
	if sessionID == "" && len(options) > 0 {
		return errors.New("an option needs a session, pass --session")
	}
	var actions []channel.Action
	for _, option := range options {
		actions = append(actions, channel.Action{Label: option, Text: "send " + sessionID + " " + option})
	}
	if err := a.tell(ctx, ch, sessionID, text, actions...); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "notified")
	return nil
}

// tell sends the Markdown text to the user with the actions under it. With a
// session id the text starts with the name and the full id of the session,
// like "[fix-login 3f9a2c]", and a reply to it goes into that session. A
// session with no name gets only "[3f9a2c]". This label is only for the
// reader. A reply finds its session through the link that tell saves for
// each part of the text that went out.
//
// A text of one line follows the label on the same line. A longer text starts
// in its own paragraph, so a table or a heading in its first line still
// shows as one.
func (a *app) tell(ctx context.Context, ch channel.Channel, sessionID, text string, actions ...channel.Action) error {
	if sessionID == "" {
		_, err := ch.Send(ctx, text, actions...)
		return err
	}
	s, err := a.store.Get(ctx, sessionID)
	if err != nil {
		return err
	}
	label := s.ID
	if s.Name != "" {
		label = markdownEscaper.Replace(s.Name) + " " + s.ID
	}
	gap := " "
	if strings.Contains(text, "\n") {
		gap = "\n\n"
	}
	// A failed Send still returns the ids of the parts that went out.
	ids, err := ch.Send(ctx, "["+label+"]"+gap+text, actions...)
	for _, id := range ids {
		err = errors.Join(err, a.store.LinkMessage(ctx, channelName, id, s.ID))
	}
	return err
}

// bridge sets the menu and then answers the messages of the user until ctx is
// cancelled. Then it returns nil. A failed Receive is printed to stderr and
// tried again after a wait. A failed SetMenu is printed too. The bridge then
// goes on without the menu. The bridge prints no message text.
func (a *app) bridge(ctx context.Context, ch channel.Channel, stderr io.Writer) error {
	if err := ch.SetMenu(ctx, bridgeMenu...); err != nil && ctx.Err() == nil {
		fmt.Fprintln(stderr, "regent: bridge:", err)
	}
	for {
		msgs, err := ch.Receive(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			fmt.Fprintln(stderr, "regent: bridge:", err)
			select {
			case <-ctx.Done():
			case <-time.After(retryWait):
			}
			continue
		}
		for _, m := range msgs {
			if err := a.handle(ctx, ch, m); err != nil && ctx.Err() == nil {
				fmt.Fprintln(stderr, "regent: bridge:", err)
			}
		}
	}
}

// handle runs the command in one message and sends the user what the command
// printed, with the buttons for the next step under it. An error of the
// command follows in its own paragraph.
//
// The command runs on a copy of the app, so the bridge uses the same code as
// the command line. The copy prints into a buffer and sends as fromUser,
// which puts "[user]" in front of every text it types into a session.
func (a *app) handle(ctx context.Context, ch channel.Channel, m channel.Message) error {
	var out bytes.Buffer
	asUser := *a
	asUser.out = &out
	asUser.from = fromUser
	// The timeout is for the command only, so the answer still goes out.
	cmdCtx, cancel := context.WithTimeout(ctx, commandTimeout)
	resp, err := asUser.command(cmdCtx, m)
	cancel()

	text := strings.TrimRight(out.String(), "\n")
	if !resp.markdown {
		text = markdownEscaper.Replace(text)
	}
	if err != nil {
		text = strings.TrimLeft(text+"\n\n"+markdownEscaper.Replace(err.Error()), "\n")
	}
	return a.tell(ctx, ch, resp.sessionID, text, resp.actions...)
}

// response tells handle how to send the output of a command.
type response struct {
	// sessionID is the session the output is about. It is empty for ls, stop
	// and the help text.
	sessionID string
	// markdown is true when the command printed Markdown. Plain output is
	// escaped, so it shows as it was printed.
	markdown bool
	// actions are the buttons under the output.
	actions []channel.Action
}

// sessionResponse returns the response to a command on one session. Its
// buttons read the session, stop it and list the sessions.
func sessionResponse(sessionID string) response {
	return response{sessionID: sessionID, actions: []channel.Action{
		{Label: "Read", Text: "read " + sessionID},
		{Label: "Stop", Text: "stop " + sessionID},
		sessionsAction,
	}}
}

// command runs the command in a message and prints its output to a.out. The
// response says how to send that output.
//
// A reply with text to a message that is linked to a session is typed into
// that session. Any other message is a command line that starts with ls,
// read, send or stop. The first word can have a "/" in front and capital
// letters. A message that is none of these prints the help text. A tap on a
// button sends the command line of that button.
func (a *app) command(ctx context.Context, m channel.Message) (response, error) {
	general := response{actions: []channel.Action{sessionsAction}}
	if m.ReplyTo != "" && m.Text != "" {
		id, err := a.store.MessageSession(ctx, channelName, m.ReplyTo)
		if err == nil {
			return sessionResponse(id), a.send(ctx, id, m.Text)
		}
		if !errors.Is(err, registry.ErrNotLinked) {
			return general, err
		}
	}

	name, rest := cutWord(m.Text)
	name = strings.ToLower(strings.TrimPrefix(name, "/"))
	id, text := cutWord(rest)
	switch {
	case name == "ls":
		actions, err := a.lsMarkdown(ctx, slices.Contains(strings.Fields(rest), "-a"))
		return response{markdown: true, actions: actions}, err
	case name == "stop" && id != "":
		return general, a.stop(ctx, strings.Fields(rest))
	case name == "read" && id != "", name == "send" && text != "":
		s, err := a.store.Get(ctx, id)
		if err != nil {
			return general, err
		}
		resp := sessionResponse(s.ID)
		if name == "read" {
			// The answer of a session is Markdown.
			resp.markdown = true
			return resp, a.read(ctx, s.ID)
		}
		return resp, a.send(ctx, s.ID, text)
	}
	fmt.Fprint(a.out, bridgeHelp)
	general.markdown = true
	return general, nil
}

// lsMarkdown is ls for the bridge. It prints the sessions as a Markdown table
// that fits on a phone, with the last part of the folder path. A session with
// no name shows "-" in the Name column. It returns a button that reads each
// live session and a Refresh button that runs the same ls again. A button
// shows the name, the id and the state of its session, so two sessions with
// one name still look different.
func (a *app) lsMarkdown(ctx context.Context, all bool) ([]channel.Action, error) {
	refresh := channel.Action{Label: "Refresh", Text: "ls"}
	if all {
		refresh.Text = "ls -a"
	}
	sessions, err := a.store.List(ctx, all)
	if err != nil {
		return []channel.Action{refresh}, err
	}
	fresh, err := a.refreshStates(ctx, sessions)
	if err != nil {
		return []channel.Action{refresh}, err
	}
	if len(sessions) == 0 {
		fmt.Fprintln(a.out, "No sessions.")
		return []channel.Action{refresh}, nil
	}

	var actions []channel.Action
	now := time.Now()
	fmt.Fprintln(a.out, "| ID | Name | Kind | State | Host | Folder | Age |")
	fmt.Fprintln(a.out, "|---|---|---|---|---|---|---|")
	for i, s := range sessions {
		state := stateText(s.State, s.BlockedKind)
		if fresh[i] == nil && isLive(s.State) {
			state += "?"
		}
		// The folder is on the host, so its path has slashes.
		folder := markdownEscaper.Replace(path.Base(s.Folder))
		fmt.Fprintf(a.out, "| `%s` | %s | %s | %s | %s | %s | %s |\n", s.ID,
			cmp.Or(markdownEscaper.Replace(s.Name), "-"), s.Kind, state, s.Host, folder, age(now.Sub(s.UpdatedAt)))
		if isLive(s.State) {
			label := strings.TrimSpace(s.Name + " " + s.ID)
			actions = append(actions, channel.Action{Label: label + " " + state, Text: "read " + s.ID})
		}
	}
	return append(actions, refresh), nil
}

// cutWord returns the first word of text and what follows it, both with no
// space around them. The rest keeps the line breaks inside it.
func cutWord(text string) (first, rest string) {
	text = strings.TrimSpace(text)
	if i := strings.IndexFunc(text, unicode.IsSpace); i >= 0 {
		return text[:i], strings.TrimSpace(text[i:])
	}
	return text, ""
}
