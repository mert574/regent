package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/mert574/regent/internal/config"
	"github.com/mert574/regent/internal/registry"
	"github.com/mert574/regent/internal/session"
)

// jobTime is how the job commands print a next run, in local time.
const jobTime = "2006-01-02 15:04"

// jobAdd saves a new job and prints its next run. It checks the cron spec,
// the provider, the host and the prompt file first. A job with no host gets
// its host when it runs, so at least one host has to allow its provider.
func (a *app) jobAdd(ctx context.Context, job registry.Job) error {
	schedule, err := cron.ParseStandard(job.Cron)
	if err != nil {
		return fmt.Errorf("cron spec %q: %w", job.Cron, err)
	}
	if job.Host != "" {
		_, _, err = a.hostFor(job.Host, job.Provider)
	} else if len(a.hostsFor(job.Provider)) == 0 {
		err = fmt.Errorf("no host allows the provider %q", job.Provider)
	}
	if err != nil {
		return err
	}
	if _, err := a.prompt(job.Prompt); err != nil {
		return err
	}
	// A spec like "0 0 30 2 *" parses and has no next run.
	if job.NextRun = schedule.Next(time.Now()); job.NextRun.IsZero() {
		return fmt.Errorf("cron spec %q names no time", job.Cron)
	}
	if err := a.store.AddJob(ctx, job); err != nil {
		return err
	}
	fmt.Fprintf(a.out, "%s next run %s\n", job.Name, job.NextRun.Local().Format(jobTime))
	return nil
}

// hostsFor returns the names of the hosts that allow the provider, sorted.
func (a *app) hostsFor(provider string) []string {
	var names []string
	for _, name := range slices.Sorted(maps.Keys(a.cfg.Hosts)) {
		if a.cfg.Hosts[name].Allows(provider) {
			names = append(names, name)
		}
	}
	return names
}

// jobLs prints the table of jobs. WAITING is how long a job waits for a host.
// LAST is how long ago the last run ended. RESULT is the id of the session
// that run started or the error of its start.
func (a *app) jobLs(ctx context.Context) error {
	jobs, err := a.store.Jobs(ctx, false)
	if err != nil {
		return err
	}
	now := time.Now()
	tw := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tCRON\tHOST\tPROVIDER\tFOLDER\tPROMPT\tNEXT\tWAITING\tLAST\tRESULT")
	for _, job := range jobs {
		host, waiting, last, result := job.Host, "-", "-", "-"
		if host == "" {
			host = "-"
		}
		if !job.WaitingSince.IsZero() {
			waiting = age(now.Sub(job.WaitingSince))
		}
		if !job.LastRun.IsZero() {
			// An error can have more than one line.
			last, result = age(now.Sub(job.LastRun)), strings.Join(strings.Fields(job.LastResult), " ")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", job.Name, job.Cron, host, job.Provider,
			job.Folder, job.Prompt, job.NextRun.Local().Format(jobTime), waiting, last, result)
	}
	return tw.Flush()
}

// jobRm removes every job in names. It goes on after a failure and returns
// all the errors together.
func (a *app) jobRm(ctx context.Context, names []string) error {
	var errs []error
	for _, name := range names {
		err := a.store.RemoveJob(ctx, name)
		if err == nil {
			fmt.Fprintln(a.out, name, "removed")
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// jobRun runs a job now, as if its time came. It makes the job wait and
// starts the waiting jobs. That call also starts every other job that waits,
// so jobRun prints their lines and returns their errors too. When the named
// job found no host, jobRun prints the reason. The job then stays waiting.
func (a *app) jobRun(ctx context.Context, name string) error {
	if err := a.store.SetJobWaiting(ctx, name, time.Now()); err != nil {
		return err
	}
	waits, err := a.startWaitingJobs(ctx)
	if why, ok := waits[name]; ok {
		fmt.Fprintf(a.out, "%s waits: %s\n", name, why)
	}
	return err
}

// jobTick is the command a timer runs every minute. Every job whose next run
// came starts to wait and gets its next run after now. Then jobTick starts
// the waiting jobs. It prints nothing when no job started.
func (a *app) jobTick(ctx context.Context) error {
	jobs, err := a.store.Jobs(ctx, false)
	if err != nil {
		return err
	}
	now := time.Now()
	for _, job := range jobs {
		if job.NextRun.After(now) {
			continue
		}
		schedule, err := cron.ParseStandard(job.Cron)
		if err != nil {
			return fmt.Errorf("job %s: cron spec %q: %w", job.Name, job.Cron, err)
		}
		if err := a.store.SetJobDue(ctx, job.Name, job.NextRun, schedule.Next(now), now); err != nil {
			return err
		}
	}
	_, err = a.startWaitingJobs(ctx)
	return err
}

// startWaitingJobs starts a session for every waiting job that has a host to
// run on, the job that waits longest first. It prints one line for every
// session it started. It knows nothing about cron specs and run times.
//
// It first asks Rex for the state of every live session, like ls does. A
// session that ended since then does not count for its host.
//
// Then it stops the session of the last run of each waiting job, like stop
// does, when that session is done or idle. A job session stays live after
// its work, so without this the runs of one job would fill a host. A last
// session in any other state stays. A stop that fails is not an error of the
// call.
//
// A job with a host runs on that host. Any other job can run on every host
// that allows its provider. A host that has all the live sessions it may have
// and a host whose Rex server does not answer are left out. A host is asked
// at most once per call, the first time a job needs it. Of the hosts that
// are left, the job takes the one with the fewest live sessions, then the
// first by name.
//
// A job with no host left keeps waiting. The returned map has the reason for
// each of those jobs, by job name.
//
// Before the start the job is claimed in the registry. A job that another
// regent process claimed first is left to that process, so two calls at the
// same time start one session. The session starts through start, as a lead
// that comes from main and has no parent, whoever runs the command. The id of
// the session or the error of the start is saved in the job. A start that
// fails ends that run. The job waits again with its old waiting time in two
// cases only. One is a host that filled up after the count. The other is a
// signal that stopped the start.
//
// The returned error has the failed starts of all jobs. When the rex binary
// is missing, no host can answer. The call then stops and returns that error.
func (a *app) startWaitingJobs(ctx context.Context) (map[string]string, error) {
	jobs, err := a.store.Jobs(ctx, true)
	if err != nil || len(jobs) == 0 {
		return nil, err
	}
	live, err := a.store.List(ctx, false)
	if err != nil {
		return nil, err
	}
	if _, err := a.refresh(ctx, live); err != nil {
		return nil, err
	}
	// A job session stays live after its work is done. The next run stops
	// it, so the runs of one job do not fill a host.
	for _, job := range jobs {
		i := slices.IndexFunc(live, func(s registry.Session) bool { return s.ID == job.LastSession })
		if i < 0 || live[i].State != session.StateDone && live[i].State != session.StateIdle {
			continue
		}
		// A stop fails when the host does not answer. The job then waits
		// for that host below.
		if a.stopOne(ctx, job.LastSession) == nil {
			live[i].State = stateStopped
		}
	}
	count := map[string]int{}
	for _, s := range live {
		if isLive(s.State) {
			count[s.Host]++
		}
	}

	// pings has the result of the ping for every host that was asked.
	pings := map[string]error{}
	ping := func(host config.Host) error {
		err, asked := pings[host.Name]
		if !asked {
			pingCtx, cancel := context.WithTimeout(ctx, statusTimeout)
			defer cancel()
			err = a.ctl.Ping(pingCtx, host.Server)
			// rex was killed at the timeout. Its error says only that.
			if err != nil && errors.Is(pingCtx.Err(), context.DeadlineExceeded) {
				err = fmt.Errorf("no answer after %s", statusTimeout)
			}
			pings[host.Name] = err
		}
		return err
	}

	starter := *a
	starter.from, starter.out = senderFor(registry.Session{}), io.Discard

	waits := map[string]string{}
	var errs []error
	for _, job := range jobs {
		names := []string{job.Host}
		if job.Host == "" {
			names = a.hostsFor(job.Provider)
		}
		target := ""
		var why []string
		if len(names) == 0 {
			why = []string{"no host allows " + job.Provider}
		}
		for _, name := range names {
			host, known := a.cfg.Hosts[name]
			if !known {
				// The host left the config. start says so and that ends the run.
				target = name
				continue
			}
			if count[name] >= host.MaxSessions {
				why = append(why, fmt.Sprintf("host %q is full", name))
				continue
			}
			err := ping(host)
			if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
				return waits, errors.Join(append(errs, err)...)
			}
			if err != nil {
				why = append(why, fmt.Sprintf("host %q does not answer: %v", name, err))
				continue
			}
			if target == "" || count[name] < count[target] {
				target = name
			}
		}
		if target == "" {
			waits[job.Name] = strings.Join(why, ", ")
			continue
		}

		claimed, err := a.store.ClaimJob(ctx, job.Name)
		if err != nil {
			errs = append(errs, fmt.Errorf("job %s: %w", job.Name, err))
			continue
		}
		if !claimed {
			continue
		}
		brief, err := a.prompt(job.Prompt)
		id := ""
		if err == nil {
			id, err = starter.start(ctx, startOptions{
				host:     target,
				provider: job.Provider,
				folder:   job.Folder,
				kind:     string(registry.KindLead),
				brief:    brief,
			})
		}

		// A signal that cancels ctx must not stop the save.
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
		switch {
		case err == nil:
			count[target]++
			fmt.Fprintf(a.out, "%s started %s\n", job.Name, id)
			err = a.store.SetJobResult(saveCtx, job.Name, id, id)
		case errors.Is(err, errHostFull):
			// Another regent process took the last place after the count.
			waits[job.Name] = fmt.Sprintf("host %q is full", target)
			err = a.store.SetJobWaiting(saveCtx, job.Name, job.WaitingSince)
		case ctx.Err() != nil:
			// A signal stopped the start, so this run did not happen.
			errs = append(errs, fmt.Errorf("job %s: %w", job.Name, err))
			err = a.store.SetJobWaiting(saveCtx, job.Name, job.WaitingSince)
		default:
			errs = append(errs, fmt.Errorf("job %s: %w", job.Name, err))
			err = a.store.SetJobResult(saveCtx, job.Name, err.Error(), "")
		}
		cancel()
		if err != nil {
			errs = append(errs, fmt.Errorf("job %s: %w", job.Name, err))
		}
	}
	return waits, errors.Join(errs...)
}
