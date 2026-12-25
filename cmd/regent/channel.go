package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/mert574/regent/internal/channel"
	"github.com/mert574/regent/internal/channel/telegram"
)

// channelName names the channel in the message links of the registry.
const channelName = "telegram"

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
