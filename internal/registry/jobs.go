package registry

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Job is the record of one scheduled job. A job starts a session at the times
// its cron spec names.
type Job struct {
	// Name is the name of the job. No two jobs have the same name.
	Name string
	// Cron is the cron spec that says when the job runs.
	Cron string
	// Host is the name of the host the session starts on. It is empty when
	// regent picks the host at run time.
	Host string
	// Provider is the CLI that runs in the session, "claude" or "codex".
	Provider string
	// Folder is the working folder of the session on the host.
	Folder string
	// Prompt is the name of the prompt the session gets as its brief.
	Prompt string
	// NextRun is the next time the cron spec names.
	NextRun time.Time
	// WaitingSince is the time a run of the job came due and has not started
	// yet. It is zero when the job does not wait.
	WaitingSince time.Time
	// LastRun is the time the last run ended. It is zero when the job never
	// ran.
	LastRun time.Time
	// LastResult is the id of the session the last run started. When the
	// start failed it is the text of the error.
	LastResult string
	// LastSession is the id of the session that the last run with a working
	// start made. A run that fails later does not change it. It is empty
	// when no run of the job started a session yet.
	LastSession string
}

var (
	// ErrJobNotFound means no job has the name.
	ErrJobNotFound = errors.New("job not found")
	// ErrJobExists means a job with the name exists already.
	ErrJobExists = errors.New("job exists already")
)

const jobsSchema = `
CREATE TABLE IF NOT EXISTS jobs (
	name          TEXT PRIMARY KEY,
	cron          TEXT NOT NULL,
	host          TEXT NOT NULL,
	provider      TEXT NOT NULL,
	folder        TEXT NOT NULL,
	prompt        TEXT NOT NULL,
	next_run      TEXT NOT NULL,
	waiting_since TEXT NOT NULL DEFAULT '',
	last_run      TEXT NOT NULL DEFAULT '',
	last_result   TEXT NOT NULL DEFAULT '',
	last_session  TEXT NOT NULL DEFAULT ''
)`

// AddJob saves job as a new job that does not wait and never ran. It uses
// the name, the cron spec, the host, the provider, the folder, the prompt and
// NextRun of job. It ignores the waiting time and the fields of the last run. The error wraps ErrJobExists when the
// name is taken.
func (s *Store) AddJob(ctx context.Context, job Job) error {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO jobs (name, cron, host, provider, folder, prompt, next_run) VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (name) DO NOTHING`,
		job.Name, job.Cron, job.Host, job.Provider, job.Folder, job.Prompt, job.NextRun.UTC().Format(timeLayout))
	if err != nil {
		return fmt.Errorf("add job %s: %w", job.Name, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: %s", ErrJobExists, job.Name)
	}
	return nil
}

// Jobs returns the jobs. When waiting is false it returns all of them, sorted
// by name. When waiting is true it returns only the jobs that wait, the one
// that waits longest first.
func (s *Store) Jobs(ctx context.Context, waiting bool) ([]Job, error) {
	tail := `ORDER BY name`
	if waiting {
		tail = `WHERE waiting_since != '' ORDER BY waiting_since, name`
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT name, cron, host, provider, folder, prompt, next_run, waiting_since, last_run, last_result, last_session
		 FROM jobs `+tail)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Job
	for rows.Next() {
		var job Job
		var next, waitingSince, lastRun string
		err := rows.Scan(&job.Name, &job.Cron, &job.Host, &job.Provider, &job.Folder, &job.Prompt,
			&next, &waitingSince, &lastRun, &job.LastResult, &job.LastSession)
		if err != nil {
			return nil, err
		}
		// An empty text is a time that is not set.
		times := []struct {
			text string
			t    *time.Time
		}{{next, &job.NextRun}, {waitingSince, &job.WaitingSince}, {lastRun, &job.LastRun}}
		for _, f := range times {
			if f.text == "" {
				continue
			}
			if *f.t, err = time.Parse(timeLayout, f.text); err != nil {
				return nil, err
			}
		}
		out = append(out, job)
	}
	return out, rows.Err()
}

// RemoveJob removes the job with the given name, waiting or not. The error
// wraps ErrJobNotFound when no job has the name.
func (s *Store) RemoveJob(ctx context.Context, name string) error {
	return s.changeJob(ctx, name, `DELETE FROM jobs WHERE name = ?`, name)
}

// SetJobWaiting makes the job wait since the time since. A job that waits
// already keeps its older time. The error wraps ErrJobNotFound when no job
// has the name.
func (s *Store) SetJobWaiting(ctx context.Context, name string, since time.Time) error {
	return s.changeJob(ctx, name,
		`UPDATE jobs SET waiting_since = CASE waiting_since WHEN '' THEN ? ELSE waiting_since END WHERE name = ?`,
		since.UTC().Format(timeLayout), name)
}

// SetJobDue makes the job wait because its next run came. It saves next as
// the new next run and since as the waiting time. A job that waits already
// keeps its older waiting time.
//
// Pass the next run that was read from the job as due. SetJobDue changes the
// job only while that is still the saved next run. So when two callers see
// the same run come due, the job waits for it once. A job that is gone or
// was changed by the other caller is not an error.
func (s *Store) SetJobDue(ctx context.Context, name string, due, next, since time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE jobs SET next_run = ?, waiting_since = CASE waiting_since WHEN '' THEN ? ELSE waiting_since END
		 WHERE name = ? AND next_run = ?`,
		next.UTC().Format(timeLayout), since.UTC().Format(timeLayout), name, due.UTC().Format(timeLayout))
	return err
}

// ClaimJob ends the wait of the job and reports whether this call did it. Of
// several callers that claim a waiting job at the same time, one gets true.
// The caller that gets true starts the session. A job that does not wait or
// does not exist gives false.
func (s *Store) ClaimJob(ctx context.Context, name string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE jobs SET waiting_since = '' WHERE name = ? AND waiting_since != ''`, name)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// SetJobResult saves how a run of the job ended. It sets LastRun to the
// current time and LastResult to result.
//
// For a run that started a session, pass the id of that session as result
// and as session. It becomes LastSession. For a run whose start failed, pass
// the text of the error as result and an empty session. LastSession then
// keeps the id of the earlier run.
//
// A name that no job has is not an error.
func (s *Store) SetJobResult(ctx context.Context, name, result, session string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE jobs SET last_run = ?, last_result = ?, last_session = CASE ? WHEN '' THEN last_session ELSE ? END
		 WHERE name = ?`,
		s.now().UTC().Format(timeLayout), result, session, session, name)
	return err
}

// changeJob runs a statement that changes the job with the given name. The
// error wraps ErrJobNotFound when the statement found no job.
func (s *Store) changeJob(ctx context.Context, name, query string, args ...any) error {
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: %s", ErrJobNotFound, name)
	}
	return nil
}
