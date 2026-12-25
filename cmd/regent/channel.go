package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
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

// bridgeHelp is the answer of the bridge to a message that is no command.
const bridgeHelp = `Commands:
ls [-a]
read ID
send ID TEXT
stop ID...
A reply to a message about a session is typed into that session.
`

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
// which can be a prefix, the text starts with the full id and a reply to it
// goes into that session. With no session id the text is about the session
// that calls. A call by the operator with no session id is about no session.
func (a *app) notify(ctx context.Context, ch channel.Channel, sessionID, text string) error {
	if sessionID == "" {
		sessionID = a.from.id
	} else {
		s, err := a.store.Get(ctx, sessionID)
		if err != nil {
			return err
		}
		sessionID = s.ID
	}
	if err := a.tell(ctx, ch, sessionID, text); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "notified")
	return nil
}

// tell sends text to the user. With a session id the text starts with
// "[ID] " and a reply to it goes into that session. The id must be the full
// id of the session.
func (a *app) tell(ctx context.Context, ch channel.Channel, sessionID, text string) error {
	if sessionID == "" {
		_, err := ch.Send(ctx, text)
		return err
	}
	// A failed Send still returns the ids of the parts that went out.
	ids, err := ch.Send(ctx, "["+sessionID+"] "+text)
	for _, id := range ids {
		err = errors.Join(err, a.store.LinkMessage(ctx, channelName, id, sessionID))
	}
	return err
}

// bridge answers the messages of the user until ctx is cancelled. Then it
// returns nil. A failed Receive is printed to stderr and tried again after a
// wait. The bridge prints no message text.
func (a *app) bridge(ctx context.Context, ch channel.Channel, stderr io.Writer) error {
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
// printed. An error of the command is added as its text.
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
	sessionID, err := asUser.command(cmdCtx, m)
	cancel()
	if err != nil {
		fmt.Fprintln(&out, err)
	}
	return a.tell(ctx, ch, sessionID, strings.TrimRight(out.String(), "\n"))
}

// command runs the command in a message and prints its output to a.out. It
// returns the id of the session the answer is about. That id is empty for
// ls, stop and the help text.
//
// A reply with text to a message that is linked to a session is typed into
// that session. Any other message is a command line that starts with ls,
// read, send or stop. The first word can have a "/" in front and capital
// letters. A message that is none of these prints the help text.
func (a *app) command(ctx context.Context, m channel.Message) (string, error) {
	if m.ReplyTo != "" && m.Text != "" {
		id, err := a.store.MessageSession(ctx, channelName, m.ReplyTo)
		if err == nil {
			return id, a.send(ctx, id, m.Text)
		}
		if !errors.Is(err, registry.ErrNotLinked) {
			return "", err
		}
	}

	name, rest := cutWord(m.Text)
	name = strings.ToLower(strings.TrimPrefix(name, "/"))
	id, text := cutWord(rest)
	switch {
	case name == "ls":
		return "", a.ls(ctx, slices.Contains(strings.Fields(rest), "-a"))
	case name == "stop" && id != "":
		return "", a.stop(ctx, strings.Fields(rest))
	case name == "read" && id != "", name == "send" && text != "":
		s, err := a.store.Get(ctx, id)
		if err != nil {
			return "", err
		}
		if name == "read" {
			return s.ID, a.read(ctx, s.ID)
		}
		return s.ID, a.send(ctx, s.ID, text)
	}
	fmt.Fprint(a.out, bridgeHelp)
	return "", nil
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
