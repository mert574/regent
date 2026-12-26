package registry

import (
	"context"
	"fmt"
)

// waitingSchema keeps the texts that wait to go from a session to its
// parent, so a watcher that starts again still sends them.
const waitingSchema = `
CREATE TABLE IF NOT EXISTS waiting_texts (
	id         INTEGER PRIMARY KEY,
	session_id TEXT NOT NULL REFERENCES sessions(id),
	text       TEXT NOT NULL,
	marker     TEXT NOT NULL
)`

// WaitingText is a text that waits to go from a session to its parent.
type WaitingText struct {
	// ID is the number AddWaiting gave the text. A newer text has a higher
	// number.
	ID int64
	// SessionID is the full id of the session the text comes from.
	SessionID string
	Text      string
	// Marker goes into the Handled field of the session once the text went
	// out.
	Marker string
}

// AddWaiting saves a text that waits to go from the session with the given
// id to its parent and returns its ID. It returns an error when no session
// has that id.
func (s *Store) AddWaiting(ctx context.Context, sessionID, text, marker string) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO waiting_texts (session_id, text, marker) VALUES (?, ?, ?)`, sessionID, text, marker)
	if err != nil {
		return 0, fmt.Errorf("save the text of %s that waits: %w", sessionID, err)
	}
	return res.LastInsertId()
}

// Waiting returns every text that waits, the oldest first.
func (s *Store) Waiting(ctx context.Context) ([]WaitingText, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, session_id, text, marker FROM waiting_texts ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WaitingText
	for rows.Next() {
		var t WaitingText
		if err := rows.Scan(&t.ID, &t.SessionID, &t.Text, &t.Marker); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// SentWaiting removes the waiting text with the given ID and saves its
// marker in the Handled field of its session, both at once. A text that is
// not saved any more changes nothing.
func (s *Store) SentWaiting(ctx context.Context, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx,
		`UPDATE sessions SET handled = (SELECT marker FROM waiting_texts WHERE id = ?)
		WHERE id = (SELECT session_id FROM waiting_texts WHERE id = ?)`, id, id)
	if err == nil {
		_, err = tx.ExecContext(ctx, `DELETE FROM waiting_texts WHERE id = ?`, id)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// DropWaiting removes every text that waits to go from the session with the
// given id.
func (s *Store) DropWaiting(ctx context.Context, sessionID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM waiting_texts WHERE session_id = ?`, sessionID)
	return err
}
