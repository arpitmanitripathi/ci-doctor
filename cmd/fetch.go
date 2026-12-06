package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/arpitmanitripathi/ci-doctor/analyze"
	"github.com/arpitmanitripathi/ci-doctor/detectors"
	"github.com/arpitmanitripathi/ci-doctor/github"
)

// maxLogJobs is how many of the most slowed-down jobs get their logs checked.
// Each one means two downloads (fast and slow run) of up to 25 MB.
const maxLogJobs = 3

// fetchLogs downloads the logs of the jobs that slowed down most, in both runs.
// Jobs whose logs cannot be downloaded are left out with a warning.
func fetchLogs(ctx context.Context, client *github.Client, repo string, diff []analyze.JobDiff) ([]detectors.JobLogs, error) {
	picked := pickLogJobs(diff)
	if len(picked) == 0 {
		return nil, nil
	}

	fmt.Fprintf(os.Stderr, "Downloading logs of %d jobs...\n", len(picked))
	// Index 2i is job i in the fast run, 2i+1 the same job in the slow run.
	texts := make([]string, 2*len(picked))
	errs := make([]error, 2*len(picked))
	parallel(ctx, len(texts), maxParallel, func(i int) {
		job := picked[i/2].FastJob
		if i%2 == 1 {
			job = picked[i/2].SlowJob
		}
		texts[i], errs[i] = client.JobLog(ctx, repo, job.ID)
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var logs []detectors.JobLogs
	expired := false
	for i, d := range picked {
		fastErr, slowErr := errs[2*i], errs[2*i+1]
		if err := cmp.Or(fastErr, slowErr); err != nil { // the first non-nil error
			if stopsEverything(err) {
				return nil, err
			}
			if errors.Is(err, github.ErrNotFound) {
				expired = true
			} else {
				fmt.Fprintf(os.Stderr, "warning: skipping logs of job %q: %v\n", d.Name, err)
			}
			continue
		}
		logs = append(logs, detectors.JobLogs{
			Fast:    d.FastJob,
			Slow:    d.SlowJob,
			FastLog: github.SplitLog(texts[2*i], d.FastJob.Steps),
			SlowLog: github.SplitLog(texts[2*i+1], d.SlowJob.Steps),
		})
	}
	if expired {
		fmt.Fprintln(os.Stderr, "note: some logs are no longer available (GitHub deletes them after the "+
			"repository's retention period, 90 days by default), so checks that read logs were skipped for those jobs.")
	}
	return logs, nil
}

// pickLogJobs returns the jobs whose logs are worth reading: the ones that
// added the most time and exist in both runs (a log comparison needs both).
func pickLogJobs(diff []analyze.JobDiff) []analyze.JobDiff {
	var picked []analyze.JobDiff
	for _, d := range diff { // sorted by time added, largest first
		if len(picked) == maxLogJobs || d.Delta() <= 0 {
			break
		}
		if !d.New && !d.Gone {
			picked = append(picked, d)
		}
	}
	return picked
}

// fetchJobs fills in runs[i].Jobs for every run, several runs at a time.
// A run whose jobs cannot be fetched is skipped with a warning: without jobs its
// duration is 0, and analysis leaves it out.
func fetchJobs(ctx context.Context, client *github.Client, repo string, runs []github.WorkflowRun) error {
	// A derived context: cancelling it stops our requests, not the caller's.
	jobsCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	errs := make([]error, len(runs))
	parallel(jobsCtx, len(runs), maxParallel, func(i int) {
		jobs, err := client.ListJobs(jobsCtx, repo, runs[i].ID)
		if err != nil {
			errs[i] = err
			if stopsEverything(err) {
				cancel() // a bad token fails every request: stop the rest early
			}
			return
		}
		runs[i].Jobs = jobs // only this goroutine writes index i
	})

	if err := ctx.Err(); err != nil {
		return err // Ctrl+C
	}
	// Report the real cause, not the "context canceled" errors it caused in other requests.
	for _, err := range errs {
		if stopsEverything(err) {
			return err
		}
	}
	for i, err := range errs {
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: skipping run #%d: %v\n", runs[i].RunNumber, err)
		}
	}
	return nil
}

// fatal reports whether err means continuing is pointless: the user pressed
// Ctrl+C, or the error will hit every request.
func fatal(ctx context.Context, err error) bool {
	return ctx.Err() != nil || stopsEverything(err)
}

// stopsEverything reports whether err will hit every request: the token is bad
// or the rate limit is used up.
func stopsEverything(err error) bool {
	return errors.Is(err, github.ErrUnauthorized) || errors.Is(err, github.ErrRateLimited)
}

// runDetectors runs every detector. A detector that fails is reported and
// skipped, so one failed download does not hide what the others found.
func runDetectors(ctx context.Context, in detectors.Input) ([]detectors.Finding, error) {
	var all []detectors.Finding
	for _, d := range detectors.All() {
		found, err := d.Detect(ctx, in)
		if err != nil {
			if fatal(ctx, err) {
				return nil, err
			}
			fmt.Fprintf(os.Stderr, "warning: %s check failed: %v\n", d.Name(), err)
			continue
		}
		all = append(all, found...) // "..." passes each element, like Python's *list
	}
	return all, nil
}
