package registry

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var ctx = context.Background()

func openTemp(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "new", "folder", "regent.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// tick makes every call of now one second later than the one before.
func tick(st *Store) {
	at := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	st.now = func() time.Time {
		at = at.Add(time.Second)
		return at
	}
}

func sample(id string) Session {
	return Session{
		ID:         id,
		Host:       "work",
		Folder:     "/src/app",
		Provider:   "claude",
		RexSession: "session:1",
		RexBlock:   "block:1",
		State:      "working",
		Kind:       KindWorker,
		Driver:     DriverHub,
	}
}

func mustCreate(t *testing.T, st *Store, sess Session) {
	t.Helper()
	if err := st.Create(ctx, sess); err != nil {
		t.Fatal(err)
	}
}

func ids(list []Session) []string {
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = s.ID
	}
	return out
}

func TestCreateAndGet(t *testing.T) {
	st := openTemp(t)
	tick(st)
	mustCreate(t, st, sample("aaaaaa"))

	want := sample("abc123")
	want.CLISessionID = "0b8e5c0e-1111-4222-8333-444455556666"
	want.State = "blocked"
	want.BlockedKind = "permission"
	want.ParentID = "aaaaaa"
	want.Driver = DriverUser
	want.Model = "opus"
	want.Name = "fix-login"
	want.RexWindow = "window:2"
	// Create must ignore the times it is given.
	want.CreatedAt = time.Unix(1, 0)
	mustCreate(t, st, want)

	got, err := st.Get(ctx, "abc123")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 25, 10, 0, 2, 0, time.UTC)
	if !got.CreatedAt.Equal(at) || !got.UpdatedAt.Equal(at) {
		t.Errorf("times = %v and %v, want %v", got.CreatedAt, got.UpdatedAt, at)
	}
	want.CreatedAt, want.UpdatedAt = got.CreatedAt, got.UpdatedAt
	if got != want {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}

	if err := st.Create(ctx, sample("abc123")); err == nil {
		t.Error("the same id twice gave no error")
	}
}

func TestByToken(t *testing.T) {
	st := openTemp(t)
	mustCreate(t, st, sample("aaaaaa"))
	withToken := sample("bbbbbb")
	withToken.Token = NewToken()
	mustCreate(t, st, withToken)

	if got, err := st.ByToken(ctx, withToken.Token); err != nil || got.ID != "bbbbbb" {
		t.Errorf("ByToken = %q, %v, want bbbbbb", got.ID, err)
	}
	// The session aaaaaa has an empty token, and an empty token must not find it.
	for _, token := range []string{"", "0123456789abcdef0123456789abcdef"} {
		if _, err := st.ByToken(ctx, token); !errors.Is(err, ErrNotFound) {
			t.Errorf("ByToken(%q) err = %v, want ErrNotFound", token, err)
		}
	}
}

func TestSetCLISessionID(t *testing.T) {
	st := openTemp(t)
	tick(st)
	mustCreate(t, st, sample("abc123"))
	before, _ := st.Get(ctx, "abc123")

	if err := st.SetCLISessionID(ctx, "abc123", "0b8e5c0e-1111-4222-8333-444455556666"); err != nil {
		t.Fatal(err)
	}
	got, err := st.Get(ctx, "abc123")
	if err != nil {
		t.Fatal(err)
	}
	if got.CLISessionID != "0b8e5c0e-1111-4222-8333-444455556666" || !got.UpdatedAt.Equal(before.UpdatedAt) {
		t.Errorf("CLISessionID = %q, UpdatedAt %v to %v", got.CLISessionID, before.UpdatedAt, got.UpdatedAt)
	}
}

func TestWatcherFields(t *testing.T) {
	st := openTemp(t)
	tick(st)
	mustCreate(t, st, sample("abc123"))
	before, _ := st.Get(ctx, "abc123")

	typed := time.Date(2026, 12, 26, 9, 47, 4, 741_000_000, time.UTC)
	for _, err := range []error{
		st.SetDriver(ctx, "abc123", DriverUser),
		st.SetHandled(ctx, "abc123", "answer:1f2e"),
		st.SetLastInput(ctx, "abc123", typed),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.Get(ctx, "abc123")
	if err != nil {
		t.Fatal(err)
	}
	if got.Driver != DriverUser || got.Handled != "answer:1f2e" || !got.LastInput.Equal(typed) || !got.UpdatedAt.Equal(before.UpdatedAt) {
		t.Errorf("got %+v", got)
	}
}

// A file of the first version has none of the added columns.
func TestOpenAFileOfTheFirstVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "regent.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		CREATE TABLE sessions (
			id TEXT PRIMARY KEY, host TEXT NOT NULL, folder TEXT NOT NULL, provider TEXT NOT NULL,
			rex_session TEXT NOT NULL, rex_block TEXT NOT NULL, cli_session_id TEXT NOT NULL,
			state TEXT NOT NULL, blocked_kind TEXT NOT NULL, kind TEXT NOT NULL,
			parent_id TEXT REFERENCES sessions(id), driver TEXT NOT NULL,
			created_at TEXT NOT NULL, updated_at TEXT NOT NULL
		);
		INSERT INTO sessions VALUES ('abc123', 'work', '/src/app', 'claude', 'session:1', 'block:1', '',
			'working', '', 'worker', NULL, 'hub', '2026-12-25T10:00:01.000Z', '2026-12-25T10:00:01.000Z')`)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()

	for range 2 {
		st, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := st.Get(ctx, "abc123"); err != nil || got.State != "working" || got.Token != "" || got.Model != "" ||
			got.Name != "" || got.RexWindow != "" {
			t.Errorf("old row = %+v, %v", got, err)
		}
		st.Close()
	}

	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	child := sample("def456")
	child.ParentID = "abc123"
	child.Token = NewToken()
	child.Model = "haiku"
	child.Name = "fix-login"
	child.RexWindow = "window:2"
	mustCreate(t, st, child)
	if got, err := st.ByToken(ctx, child.Token); err != nil || got.ID != "def456" || got.Model != "haiku" ||
		got.Name != "fix-login" || got.RexWindow != "window:2" {
		t.Errorf("ByToken = %q %q, %v, want def456 haiku", got.ID, got.Model, err)
	}
}

func TestCreateChecksTheParent(t *testing.T) {
	st := openTemp(t)

	child := sample("abc123")
	child.ParentID = "ffffff"
	if err := st.Create(ctx, child); err == nil {
		t.Fatal("an unknown parent gave no error")
	}
	if _, err := st.Get(ctx, "abc123"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the child was saved, err = %v", err)
	}

	mustCreate(t, st, sample("ffffff"))
	mustCreate(t, st, child)
}

func TestGetByPrefix(t *testing.T) {
	st := openTemp(t)
	mustCreate(t, st, sample("abc123"))
	mustCreate(t, st, sample("abc456"))
	mustCreate(t, st, sample("def789"))

	for _, prefix := range []string{"d", "def789", "abc4"} {
		got, err := st.Get(ctx, prefix)
		if err != nil || !strings.HasPrefix(got.ID, prefix) {
			t.Errorf("Get(%q) = %q, %v", prefix, got.ID, err)
		}
	}
	for _, prefix := range []string{"abc", "a"} {
		if _, err := st.Get(ctx, prefix); !errors.Is(err, ErrAmbiguous) {
			t.Errorf("Get(%q) err = %v, want ErrAmbiguous", prefix, err)
		}
	}
	for _, prefix := range []string{"", "9", "bc1", "abc1234", "%", "_bc123"} {
		if _, err := st.Get(ctx, prefix); !errors.Is(err, ErrNotFound) {
			t.Errorf("Get(%q) err = %v, want ErrNotFound", prefix, err)
		}
	}
}

func TestList(t *testing.T) {
	st := openTemp(t)
	tick(st)

	// The ids are not in time order, so the test fails when List sorts by id.
	for _, id := range []string{"cccccc", "aaaaaa", "dddddd", "bbbbbb"} {
		mustCreate(t, st, sample(id))
	}
	if err := st.SetState(ctx, "aaaaaa", "stopped", ""); err != nil {
		t.Fatal(err)
	}
	if err := st.SetState(ctx, "dddddd", "gone", ""); err != nil {
		t.Fatal(err)
	}

	live, err := st.List(ctx, false)
	if want := []string{"cccccc", "bbbbbb"}; err != nil || !slices.Equal(ids(live), want) {
		t.Errorf("List(false) = %v, %v, want %v", ids(live), err, want)
	}
	all, err := st.List(ctx, true)
	if want := []string{"cccccc", "aaaaaa", "dddddd", "bbbbbb"}; err != nil || !slices.Equal(ids(all), want) {
		t.Errorf("List(true) = %v, %v, want %v", ids(all), err, want)
	}
}

func TestSetState(t *testing.T) {
	st := openTemp(t)
	tick(st)
	mustCreate(t, st, sample("abc123"))
	created, _ := st.Get(ctx, "abc123")

	set := func(state, kind string) Session {
		t.Helper()
		if err := st.SetState(ctx, "abc123", state, kind); err != nil {
			t.Fatal(err)
		}
		got, err := st.Get(ctx, "abc123")
		if err != nil {
			t.Fatal(err)
		}
		if got.State != state || got.BlockedKind != kind {
			t.Fatalf("state = %q %q, want %q %q", got.State, got.BlockedKind, state, kind)
		}
		if !got.CreatedAt.Equal(created.CreatedAt) {
			t.Fatalf("CreatedAt moved to %v", got.CreatedAt)
		}
		return got
	}

	same := set("working", "")
	if !same.UpdatedAt.Equal(created.UpdatedAt) {
		t.Errorf("UpdatedAt moved with no change: %v to %v", created.UpdatedAt, same.UpdatedAt)
	}

	blocked := set("blocked", "permission")
	if !blocked.UpdatedAt.After(created.UpdatedAt) {
		t.Errorf("UpdatedAt did not move on a new state")
	}

	again := set("blocked", "permission")
	if !again.UpdatedAt.Equal(blocked.UpdatedAt) {
		t.Errorf("UpdatedAt moved with no change: %v to %v", blocked.UpdatedAt, again.UpdatedAt)
	}

	question := set("blocked", "question")
	if !question.UpdatedAt.After(blocked.UpdatedAt) {
		t.Errorf("UpdatedAt did not move on a new blocked kind")
	}
}

func TestOpenTheSameFileTwice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "regent.db")

	first, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	mustCreate(t, first, sample("abc123"))

	second, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()

	if _, err := second.Get(ctx, "abc123"); err != nil {
		t.Errorf("the second store does not see the first one's row: %v", err)
	}
	mustCreate(t, second, sample("def456"))
	if err := first.SetState(ctx, "def456", "done", ""); err != nil {
		t.Errorf("the first store can not change the second one's row: %v", err)
	}

	var mode string
	if err := second.db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Errorf("journal_mode = %q, %v, want wal", mode, err)
	}
	var timeout int
	if err := second.db.QueryRow(`PRAGMA busy_timeout`).Scan(&timeout); err != nil || timeout != 5000 {
		t.Errorf("busy_timeout = %d, %v, want 5000", timeout, err)
	}

	first.Close()
	second.Close()
	third, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer third.Close()
	list, err := third.List(ctx, true)
	if err != nil || len(list) != 2 {
		t.Errorf("after a new open: %v, %v", ids(list), err)
	}
}
