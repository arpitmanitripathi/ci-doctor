package detectors

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/arpitmanitripathi/ci-doctor/github"
)

// Thresholds for reporting longer runner waits.
const (
	queueMinIncrease = time.Minute // the longest wait grew by at least this...
	queueMinRatio    = 2.0         // ...and is at least this many times the old one
	queueMaxEvidence = 3           // jobs listed as evidence
)

// QueueTime reports jobs that waited longer for a runner.
//
// A job is queued at created_at and picked up by a runner at started_at.
// The gap is time the job spent waiting, not working. It grows when runners
// are busy: concurrency limits of the plan, too few self-hosted runners, or a
// larger runner label that has little capacity.
//
// The longest wait in a run is compared, because jobs wait in parallel: ten
// jobs each waiting one minute at the same time cost one minute, not ten.
type QueueTime struct{} // no fields: the detector has no state

func (QueueTime) Name() string { return "queue-time" }

func (q QueueTime) Detect(ctx context.Context, in Input) ([]Finding, error) {
	before := longestWait(in.Fast.Jobs)
	after := longestWait(in.Slow.Jobs)

	if after-before < queueMinIncrease || float64(after) < queueMinRatio*float64(before) {
		return nil, nil // silent: waiting did not grow enough to explain anything
	}

	f := Finding{
		Detector: q.Name(),
		Summary: fmt.Sprintf("Jobs waited longer for a runner: longest wait %s → %s",
			before.Round(time.Second), after.Round(time.Second)),
		Fix: "Runners were busy. Check the concurrency limit of your GitHub plan, " +
			"the number of self-hosted runners, or whether a larger runner label has free capacity. " +
			"If nothing changed on your side, check githubstatus.com for incidents at that time.",
	}

	// Evidence: the jobs that waited longest in the slow run.
	slow := ranJobs(in.Slow.Jobs)
	slices.SortStableFunc(slow, func(a, b github.Job) int { return cmp.Compare(wait(b), wait(a)) })
	for _, j := range slow[:min(queueMaxEvidence, len(slow))] {
		f.Evidence = append(f.Evidence, fmt.Sprintf("%s waited %s", j.Name, wait(j).Round(time.Second)))
	}
	return []Finding{f}, nil
}

// wait is how long a job waited for a runner. Clock differences between GitHub
// services can make it slightly negative; that counts as no wait.
func wait(j github.Job) time.Duration {
	return max(j.StartedAt.Sub(j.CreatedAt), 0)
}

func longestWait(jobs []github.Job) time.Duration {
	var longest time.Duration
	for _, j := range ranJobs(jobs) {
		longest = max(longest, wait(j))
	}
	return longest
}

// ranJobs drops skipped jobs (they never waited for a runner) and jobs
// without a queued time.
// It returns a new slice, so sorting it does not reorder the run's jobs.
func ranJobs(jobs []github.Job) []github.Job {
	var out []github.Job
	for _, j := range jobs {
		if j.Ran() && !j.CreatedAt.IsZero() {
			out = append(out, j)
		}
	}
	return out
}
