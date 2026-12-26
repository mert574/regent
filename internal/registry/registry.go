// Package registry stores one record per session and one record per scheduled
// job in a SQLite file. It also stores which session a message that went out
// through a channel is about.
//
// The file is opened in WAL mode with a busy timeout, so other programs can
// read it while regent writes to it. Times are saved as UTC text with
// millisecond precision.
package registry

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

// Kind is the role of a session.
type Kind string

const (
	// KindMain is the chat that talks to the user and starts leads.
	KindMain Kind = "main"
	// KindLead owns one task and starts workers for it.
	KindLead Kind = "lead"
	// KindWorker does the work and reports to its lead.
	KindWorker Kind = "worker"
	// KindJob runs the prompt of a job. It gets no role text, and its
	// answer goes to the user only when it asks a question.
	KindJob Kind = "job"
)

// StartsOnlyWorkers reports whether a session of kind k is held to the
// limits of a child. Such a session starts only workers, never on a Fable
// model, and runs no command that is meant for main.
func (k Kind) StartsOnlyWorkers() bool {
	return k == KindLead || k == KindWorker || k == KindJob
}

// Driver says who types into a session.
type Driver string

const (
	// DriverHub means regent drives the session.
	DriverHub Driver = "hub"
	// DriverUser means the user took the session over by hand.
	DriverUser Driver = "user"
)

// ParseKind returns the Kind with the name s. It returns an error when s is
// not "main", "lead", "worker" or "job".
func ParseKind(s string) (Kind, error) {
	switch k := Kind(s); k {
	case KindMain, KindLead, KindWorker, KindJob:
		return k, nil
	}
	return "", fmt.Errorf("unknown kind %q, want main, lead, worker or job", s)
}

// Session is the record of one session.
type Session struct {
	// ID is the regent id of the session, 6 lowercase hex characters.
	ID string
	// Host is the name of the host in the config file.
	Host string
	// Folder is the working folder of the session on the host.
	Folder string
	// Provider is the CLI that runs in the session, "claude" or "codex".
	Provider string
	// Model is the model the session was started with. It is empty for the
	// default model of the CLI.
	Model string
	// Name is the short readable name of the session, like "fix-login". Its
	// Rex session or tab is labelled with it. It is empty in a record made
	// before names existed.
	Name string
	// RexSession is the id of the Rex session the CLI runs in.
	RexSession string
	// RexWindow is the id of the Rex tab the CLI runs in when that tab is in
	// the Rex session of another record, like a worker in the session of its
	// lead. It is empty when the record owns RexSession. Stopping an owner
	// kills RexSession. Stopping a tab closes only RexWindow.
	RexWindow string
	// RexBlock is the id of the terminal block the CLI runs in.
	RexBlock string
	// CLISessionID is the session id of the CLI itself. For Codex it is empty
	// until SetCLISessionID saves it.
	CLISessionID string
	// State is "starting", "idle", "working", "done", "blocked", "error",
	// "gone" or "stopped".
	State string
	// BlockedKind says what a blocked session waits for. It is "permission",
	// "question" or "auth", and empty when the session is not blocked.
	BlockedKind string
	// Kind is the role of the session.
	Kind Kind
	// ParentID is the id of the session that started this one. It is empty
	// when no session did.
	ParentID string
	// Driver says who types into the session.
	Driver Driver
	// Token is the secret of the session. The session gets it in its
	// environment, and a regent call that carries it comes from that session.
	// It is empty in a record made before tokens existed.
	Token string
	// Handled names the last thing the watcher passed on from the session,
	// like an answer. It is empty until then.
	Handled string
	// LastInput is the time of the last message the user typed into the
	// session, by the clock of its host. It is zero until then.
	LastInput time.Time
	// CreatedAt is the time Create saved the record.
	CreatedAt time.Time
	// UpdatedAt is the time State or BlockedKind last changed.
	UpdatedAt time.Time
}

var (
	// ErrNotFound means no session has the id or the prefix.
	ErrNotFound = errors.New("session not found")
	// ErrAmbiguous means more than one session starts with the prefix.
	ErrAmbiguous = errors.New("more than one session matches")
)

const schema = `
CREATE TABLE IF NOT EXISTS sessions (
	id             TEXT PRIMARY KEY,
	host           TEXT NOT NULL,
	folder         TEXT NOT NULL,
	provider       TEXT NOT NULL,
	rex_session    TEXT NOT NULL,
	rex_block      TEXT NOT NULL,
	cli_session_id TEXT NOT NULL,
	state          TEXT NOT NULL,
	blocked_kind   TEXT NOT NULL,
	kind           TEXT NOT NULL,
	parent_id      TEXT REFERENCES sessions(id),
	driver         TEXT NOT NULL,
	created_at     TEXT NOT NULL,
	updated_at     TEXT NOT NULL,
	token          TEXT NOT NULL DEFAULT '',
	model          TEXT NOT NULL DEFAULT '',
	handled        TEXT NOT NULL DEFAULT '',
	last_input     TEXT NOT NULL DEFAULT '',
	name           TEXT NOT NULL DEFAULT '',
	rex_window     TEXT NOT NULL DEFAULT ''
)`

// addedColumns are the columns of the sessions table that came after its
// first version. Open adds each one that a file does not have yet.
var addedColumns = []struct{ name, definition string }{
	{"token", "TEXT NOT NULL DEFAULT ''"},
	{"model", "TEXT NOT NULL DEFAULT ''"},
	{"handled", "TEXT NOT NULL DEFAULT ''"},
	{"last_input", "TEXT NOT NULL DEFAULT ''"},
	{"name", "TEXT NOT NULL DEFAULT ''"},
	{"rex_window", "TEXT NOT NULL DEFAULT ''"},
}

const columns = `id, host, folder, provider, rex_session, rex_block, cli_session_id,
	state, blocked_kind, kind, parent_id, driver, created_at, updated_at, token, model, handled, last_input,
	name, rex_window`

// timeLayout is UTC with a fixed width, so the saved text sorts by time.
const timeLayout = "2006-01-02T15:04:05.000Z"

// NewID returns a new random session id, 6 lowercase hex characters.
func NewID() string {
	b := make([]byte, 3)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// NewToken returns a new random session token, 32 lowercase hex characters.
func NewToken() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// Store is an open registry file. Its methods are safe to call from several
// goroutines.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// Open opens the registry file at path. It creates the folder, the file and
// the tables when they are missing, so it also works on a file that exists. A
// file made by an older regent gets the tables and columns it does not have
// yet.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	// busy_timeout goes first, so the switch to WAL waits for a lock too.
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	_, err = db.Exec(schema)
	for _, c := range addedColumns {
		var has bool
		if err == nil {
			err = db.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('sessions') WHERE name = ?)`, c.name).Scan(&has)
		}
		if err == nil && !has {
			_, err = db.Exec(`ALTER TABLE sessions ADD COLUMN ` + c.name + ` ` + c.definition)
		}
	}
	if err == nil {
		_, err = db.Exec(jobsSchema)
	}
	if err == nil {
		_, err = db.Exec(messagesSchema)
	}
	if err == nil {
		_, err = db.Exec(waitingSchema)
	}
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("open registry %s: %w", path, err)
	}
	return &Store{db: db, now: time.Now}, nil
}

// Close closes the file.
func (s *Store) Close() error {
	return s.db.Close()
}

// Create saves sess as a new record. It sets CreatedAt and UpdatedAt to the
// current time and ignores the values in sess. It returns an error when the
// id is taken and when ParentID is set and no session has that id.
func (s *Store) Create(ctx context.Context, sess Session) error {
	now := s.now().UTC().Format(timeLayout)
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO sessions (`+columns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''), ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sess.ID, sess.Host, sess.Folder, sess.Provider, sess.RexSession, sess.RexBlock, sess.CLISessionID,
		sess.State, sess.BlockedKind, string(sess.Kind), sess.ParentID, string(sess.Driver), now, now, sess.Token, sess.Model,
		sess.Handled, formatTime(sess.LastInput), sess.Name, sess.RexWindow)
	if err != nil {
		return fmt.Errorf("create session %s: %w", sess.ID, err)
	}
	return nil
}

// Get returns the session whose id is idOrPrefix or starts with it. The
// error wraps ErrNotFound when no session matches and ErrAmbiguous when more
// than one does.
func (s *Store) Get(ctx context.Context, idOrPrefix string) (Session, error) {
	if idOrPrefix == "" {
		return Session{}, ErrNotFound
	}
	found, err := s.query(ctx, `WHERE instr(id, ?) = 1 LIMIT 2`, idOrPrefix)
	if err != nil {
		return Session{}, err
	}
	switch len(found) {
	case 0:
		return Session{}, fmt.Errorf("%w: %s", ErrNotFound, idOrPrefix)
	case 1:
		return found[0], nil
	}
	return Session{}, fmt.Errorf("%w: %s", ErrAmbiguous, idOrPrefix)
}

// ByToken returns the session that has token. It returns ErrNotFound when no
// session has it. An empty token matches no session.
func (s *Store) ByToken(ctx context.Context, token string) (Session, error) {
	if token == "" {
		return Session{}, ErrNotFound
	}
	found, err := s.query(ctx, `WHERE token = ?`, token)
	if err != nil {
		return Session{}, err
	}
	if len(found) == 0 {
		return Session{}, ErrNotFound
	}
	return found[0], nil
}

// List returns the sessions, oldest first. When all is false it leaves out
// the sessions that are stopped or gone.
func (s *Store) List(ctx context.Context, all bool) ([]Session, error) {
	where := `WHERE state NOT IN ('stopped', 'gone') `
	if all {
		where = ""
	}
	return s.query(ctx, where+`ORDER BY created_at, rowid`)
}

// SetState saves the state and the blocked kind of the session with the
// given id. UpdatedAt moves only when one of the two changed. An id that no
// session has is not an error.
func (s *Store) SetState(ctx context.Context, id, state, blockedKind string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET state = ?, blocked_kind = ?, updated_at = ?
		 WHERE id = ? AND (state != ? OR blocked_kind != ?)`,
		state, blockedKind, s.now().UTC().Format(timeLayout), id, state, blockedKind)
	return err
}

// SetCLISessionID saves the session id of the CLI for the session with the
// given id. UpdatedAt does not move.
func (s *Store) SetCLISessionID(ctx context.Context, id, cliSessionID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET cli_session_id = ? WHERE id = ?`, cliSessionID, id)
	return err
}

// SetDriver saves who drives the session with the given id. UpdatedAt does
// not move.
func (s *Store) SetDriver(ctx context.Context, id string, driver Driver) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET driver = ? WHERE id = ?`, string(driver), id)
	return err
}

// SetHandled saves the marker of the last thing the watcher passed on from
// the session with the given id. UpdatedAt does not move.
func (s *Store) SetHandled(ctx context.Context, id, marker string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET handled = ? WHERE id = ?`, marker, id)
	return err
}

// SetLastInput saves the time of the last message the user typed into the
// session with the given id. UpdatedAt does not move.
func (s *Store) SetLastInput(ctx context.Context, id string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET last_input = ? WHERE id = ?`, formatTime(at), id)
	return err
}

// formatTime returns t as it is saved. The zero time is saved as "".
func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(timeLayout)
}

// query runs a SELECT over all columns. tail is the SQL after the table name.
func (s *Store) query(ctx context.Context, tail string, args ...any) ([]Session, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+columns+` FROM sessions `+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Session
	for rows.Next() {
		var sess Session
		var parent sql.NullString
		var created, updated, lastInput string
		err := rows.Scan(&sess.ID, &sess.Host, &sess.Folder, &sess.Provider, &sess.RexSession, &sess.RexBlock,
			&sess.CLISessionID, &sess.State, &sess.BlockedKind, &sess.Kind, &parent, &sess.Driver, &created, &updated, &sess.Token, &sess.Model,
			&sess.Handled, &lastInput, &sess.Name, &sess.RexWindow)
		if err != nil {
			return nil, err
		}
		sess.ParentID = parent.String
		if lastInput != "" {
			if sess.LastInput, err = time.Parse(timeLayout, lastInput); err != nil {
				return nil, err
			}
		}
		if sess.CreatedAt, err = time.Parse(timeLayout, created); err != nil {
			return nil, err
		}
		if sess.UpdatedAt, err = time.Parse(timeLayout, updated); err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}
