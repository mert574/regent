package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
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
// its host when it runs.
func (a *app) jobAdd(ctx context.Context, job registry.Job) error {
	schedule, err := cron.ParseStandard(job.Cron)
	if err != nil {
		return fmt.Errorf("cron spec %q: %w", job.Cron, err)
	}
	if job.Host == "" {
		_, err = session.ParseProvider(job.Provider)
	} else {
		_, _, err = a.hostFor(job.Host, job.Provider)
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
	fmt.Fprintf(a.out, "%s next run %s\n", job.Name, job.NextRun.Format(jobTime))
	return nil
}

// jobLs prints the table of jobs. WAITING is how long a job waits for a host.
// LAST is how long ago the last run ended, and RESULT is the id of the
// session it started or the error of the start.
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
// starts the waiting jobs. When the job found no host it prints why, and the
// job stays waiting.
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
// fails ends that run, and the job does not wait again. The returned error
// has the failed starts of all jobs.
func (a *app) startWaitingJobs(ctx context.Context) (map[string]string, error) {
	jobs, err := a.store.Jobs(ctx, true)
	if err != nil || len(jobs) == 0 {
		return nil, err
	}
	live, err := a.store.List(ctx, false)
	if err != nil {
		return nil, err
	}
	count := map[string]int{}
	for _, s := range live {
		count[s.Host]++
	}

	answers := map[string]bool{}
	answer := func(host config.Host) bool {
		up, asked := answers[host.Name]
		if !asked {
			pingCtx, cancel := context.WithTimeout(ctx, statusTimeout)
			defer cancel()
			up = a.ctl.Ping(pingCtx, host.Server) == nil
			answers[host.Name] = up
		}
		return up
	}

	starter := *a
	starter.from, starter.out = senderFor(registry.Session{}), io.Discard

	waits := map[string]string{}
	var errs []error
	for _, job := range jobs {
		// After a signal no other job starts.
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		names := []string{job.Host}
		if job.Host == "" {
			names = nil
			for _, name := range slices.Sorted(maps.Keys(a.cfg.Hosts)) {
				if a.cfg.Hosts[name].Allows(job.Provider) {
					names = append(names, name)
				}
			}
		}
		target := ""
		var why []string
		for _, name := range names {
			host, known := a.cfg.Hosts[name]
			switch {
			case !known:
				// The host left the config. start says so and that ends the run.
				target = name
			case count[name] >= host.MaxSessions:
				why = append(why, fmt.Sprintf("host %q is full", name))
			case !answer(host):
				why = append(why, fmt.Sprintf("host %q does not answer", name))
			case target == "" || count[name] < count[target]:
				target = name
			}
		}
		if target == "" {
			if len(names) == 0 {
				why = []string{"no host allows " + job.Provider}
			}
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
		result := ""
		if err == nil {
			result, err = starter.start(ctx, startOptions{
				host:     target,
				provider: job.Provider,
				folder:   job.Folder,
				kind:     string(registry.KindLead),
				brief:    brief,
			})
		}
		if err != nil {
			result = err.Error()
			errs = append(errs, fmt.Errorf("job %s: %w", job.Name, err))
		} else {
			count[target]++
			fmt.Fprintf(a.out, "%s started %s\n", job.Name, result)
		}
		// A signal that cancels ctx must not stop this save.
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
		err = a.store.SetJobResult(saveCtx, job.Name, result)
		cancel()
		if err != nil {
			errs = append(errs, fmt.Errorf("job %s: %w", job.Name, err))
		}
	}
	return waits, errors.Join(errs...)
}
