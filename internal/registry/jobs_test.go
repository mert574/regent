package registry

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func sampleJob(name string) Job {
	return Job{
		Name:     name,
		Cron:     "0 3 * * *",
		Host:     "work",
		Provider: "claude",
		Folder:   "/src/app",
		Prompt:   "review",
		NextRun:  time.Date(2026, 12, 26, 3, 0, 0, 0, time.UTC),
	}
}

func mustAddJob(t *testing.T, st *Store, job Job) {
	t.Helper()
	if err := st.AddJob(ctx, job); err != nil {
		t.Fatal(err)
	}
}

func jobNames(list []Job) []string {
	out := make([]string, len(list))
	for i, job := range list {
		out[i] = job.Name
	}
	return out
}

// getJob returns the job with the given name.
func getJob(t *testing.T, st *Store, name string) Job {
	t.Helper()
	jobs, err := st.Jobs(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range jobs {
		if job.Name == name {
			return job
		}
	}
	t.Fatalf("no job %s", name)
	return Job{}
}

func TestAddAndRemoveJob(t *testing.T) {
	st := openTemp(t)

	want := sampleJob("nightly")
	// AddJob must ignore the waiting time and the last run it is given.
	withState := want
	withState.WaitingSince, withState.LastRun = time.Unix(1, 0), time.Unix(2, 0)
	withState.LastResult, withState.LastSession = "abc123", "abc123"
	mustAddJob(t, st, withState)
	picks := sampleJob("alpha")
	picks.Host = ""
	mustAddJob(t, st, picks)

	jobs, err := st.Jobs(ctx, false)
	if err != nil || !slices.Equal(jobs, []Job{picks, want}) {
		t.Errorf("Jobs = %+v, %v\nwant %+v", jobs, err, []Job{picks, want})
	}

	if err := st.AddJob(ctx, sampleJob("nightly")); !errors.Is(err, ErrJobExists) {
		t.Errorf("the same name twice: err = %v, want ErrJobExists", err)
	}

	if err := st.RemoveJob(ctx, "nightly"); err != nil {
		t.Fatal(err)
	}
	if err := st.RemoveJob(ctx, "nightly"); !errors.Is(err, ErrJobNotFound) {
		t.Errorf("remove twice: err = %v, want ErrJobNotFound", err)
	}
	if jobs, _ := st.Jobs(ctx, false); !slices.Equal(jobNames(jobs), []string{"alpha"}) {
		t.Errorf("after the remove: %v, want alpha", jobNames(jobs))
	}
}

func TestSetJobWaitingAndClaim(t *testing.T) {
	st := openTemp(t)
	for _, name := range []string{"a", "b", "c"} {
		mustAddJob(t, st, sampleJob(name))
	}
	at := time.Date(2026, 12, 26, 3, 0, 0, 0, time.UTC)

	// c waits longer than a. b does not wait.
	for name, since := range map[string]time.Time{"a": at.Add(time.Minute), "c": at} {
		if err := st.SetJobWaiting(ctx, name, since); err != nil {
			t.Fatal(err)
		}
	}
	// A job that waits keeps its older time.
	if err := st.SetJobWaiting(ctx, "c", at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := st.SetJobWaiting(ctx, "nope", at); !errors.Is(err, ErrJobNotFound) {
		t.Errorf("unknown job: err = %v, want ErrJobNotFound", err)
	}

	waiting, err := st.Jobs(ctx, true)
	if err != nil || !slices.Equal(jobNames(waiting), []string{"c", "a"}) {
		t.Fatalf("waiting = %v, %v, want c then a", jobNames(waiting), err)
	}
	if !waiting[0].WaitingSince.Equal(at) {
		t.Errorf("c waits since %v, want %v", waiting[0].WaitingSince, at)
	}

	for _, tt := range []struct {
		name string
		want bool
	}{{"c", true}, {"c", false}, {"b", false}, {"nope", false}} {
		if got, err := st.ClaimJob(ctx, tt.name); err != nil || got != tt.want {
			t.Errorf("ClaimJob(%s) = %v, %v, want %v", tt.name, got, err, tt.want)
		}
	}
	if got := getJob(t, st, "c"); !got.WaitingSince.IsZero() {
		t.Errorf("c still waits since %v", got.WaitingSince)
	}
	if waiting, _ := st.Jobs(ctx, true); !slices.Equal(jobNames(waiting), []string{"a"}) {
		t.Errorf("waiting after the claim = %v, want a", jobNames(waiting))
	}
}

// A run that fails must not lose the session of the run before it.
func TestSetJobResultKeepsTheLastSession(t *testing.T) {
	st := openTemp(t)
	tick(st)
	mustAddJob(t, st, sampleJob("nightly"))

	steps := []struct {
		result, session, wantSession string
	}{
		{"rex: no such folder", "", ""},
		{"abc123", "abc123", "abc123"},
		{"rex: no such folder", "", "abc123"},
		{"def456", "def456", "def456"},
	}
	for i, step := range steps {
		if err := st.SetJobResult(ctx, "nightly", step.result, step.session); err != nil {
			t.Fatal(err)
		}
		want := sampleJob("nightly")
		want.LastRun = time.Date(2026, 12, 25, 10, 0, i+1, 0, time.UTC)
		want.LastResult, want.LastSession = step.result, step.wantSession
		if got := getJob(t, st, "nightly"); got != want {
			t.Errorf("step %d: got  %+v\nwant %+v", i, got, want)
		}
	}
}

func TestSetJobDue(t *testing.T) {
	st := openTemp(t)
	mustAddJob(t, st, sampleJob("nightly"))
	due := sampleJob("nightly").NextRun
	next, later := due.Add(24*time.Hour), due.Add(48*time.Hour)
	now := due.Add(20 * time.Second)

	if err := st.SetJobDue(ctx, "nightly", due, next, now); err != nil {
		t.Fatal(err)
	}
	if got := getJob(t, st, "nightly"); !got.NextRun.Equal(next) || !got.WaitingSince.Equal(now) {
		t.Errorf("next run %v, waiting since %v, want %v and %v", got.NextRun, got.WaitingSince, next, now)
	}

	// A second caller that read the old next run changes nothing, also after
	// the first one claimed the job.
	if ok, err := st.ClaimJob(ctx, "nightly"); err != nil || !ok {
		t.Fatalf("ClaimJob = %v, %v", ok, err)
	}
	if err := st.SetJobDue(ctx, "nightly", due, later, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := getJob(t, st, "nightly"); !got.NextRun.Equal(next) || !got.WaitingSince.IsZero() {
		t.Errorf("after the late caller: next run %v, waiting since %v, want %v and no wait", got.NextRun, got.WaitingSince, next)
	}

	// The next run comes while the job still waits for the one before.
	if err := st.SetJobWaiting(ctx, "nightly", now); err != nil {
		t.Fatal(err)
	}
	if err := st.SetJobDue(ctx, "nightly", next, later, next.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := getJob(t, st, "nightly"); !got.NextRun.Equal(later) || !got.WaitingSince.Equal(now) {
		t.Errorf("second run: next run %v, waiting since %v, want %v and the older %v", got.NextRun, got.WaitingSince, later, now)
	}
}
