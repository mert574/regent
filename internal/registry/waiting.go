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

// WaitingText is a text that waits to go from a session to its parent,
// because the parent is busy or the send failed.
type WaitingText struct {
	// ID is the number AddWaitingText gave the text. Of two saved texts, the
	// newer one has the higher number.
	ID int64
	// SessionID is the full id of the session the text comes from.
	SessionID string
	// Text is what the parent gets.
	Text string
	// Marker goes into the Handled field of the session once the text went
	// out.
	Marker string
}

// AddWaitingText saves a text that waits to go from the session with the
// given id to its parent and returns the ID of the text. It returns an error
// when no session has that id.
func (s *Store) AddWaitingText(ctx context.Context, sessionID, text, marker string) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO waiting_texts (session_id, text, marker) VALUES (?, ?, ?)`, sessionID, text, marker)
	if err != nil {
		return 0, fmt.Errorf("save the waiting text of %s: %w", sessionID, err)
	}
	return res.LastInsertId()
}

// WaitingTexts returns every text that waits, the oldest first.
func (s *Store) WaitingTexts(ctx context.Context) ([]WaitingText, error) {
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

// WaitingTextSent records that the waiting text with the given ID went out.
// It removes the text and saves its marker in the Handled field of its
// session in one transaction, so the text can not go out twice. An ID that
// is not saved changes nothing.
func (s *Store) WaitingTextSent(ctx context.Context, id int64) error {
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

// DropWaitingTexts removes every text that waits to go from the session with
// the given id.
func (s *Store) DropWaitingTexts(ctx context.Context, sessionID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM waiting_texts WHERE session_id = ?`, sessionID)
	return err
}
