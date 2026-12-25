package registry

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ErrNotLinked means the message is not linked to a session.
var ErrNotLinked = errors.New("message is not linked to a session")

// messagesSchema links a message regent sent through a channel to the
// session it is about, so a reply to it finds that session.
const messagesSchema = `
CREATE TABLE IF NOT EXISTS channel_messages (
	channel    TEXT NOT NULL,
	message_id TEXT NOT NULL,
	session_id TEXT NOT NULL REFERENCES sessions(id),
	created_at TEXT NOT NULL,
	PRIMARY KEY (channel, message_id)
)`

// LinkMessage saves that a message regent sent through a channel is about a
// session. channel is the name of the channel, messageID is the id the
// channel gave the message and sessionID is the full id of the session.
//
// A link the message already has is replaced. LinkMessage returns an error
// when no session has that id.
func (s *Store) LinkMessage(ctx context.Context, channel, messageID, sessionID string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO channel_messages (channel, message_id, session_id, created_at) VALUES (?, ?, ?, ?)`,
		channel, messageID, sessionID, s.now().UTC().Format(timeLayout))
	if err != nil {
		return fmt.Errorf("link message %s to session %s: %w", messageID, sessionID, err)
	}
	return nil
}

// MessageSession returns the id of the session that LinkMessage saved for a
// message in a channel. The error is ErrNotLinked when the message has no
// link.
func (s *Store) MessageSession(ctx context.Context, channel, messageID string) (string, error) {
	var sessionID string
	err := s.db.QueryRowContext(ctx,
		`SELECT session_id FROM channel_messages WHERE channel = ? AND message_id = ?`,
		channel, messageID).Scan(&sessionID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotLinked
	}
	return sessionID, err
}
