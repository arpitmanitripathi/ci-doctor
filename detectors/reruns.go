package detectors

import (
	"context"
	"fmt"
)

// Thresholds for reporting more re-runs.
const (
	rerunMinCount    = 2   // at least this many re-run runs since the slowdown...
	rerunMinRate     = 0.2 // ...at least this share of those runs...
	rerunMinRatio    = 2.0 // ...and at least this many times the share before it
	rerunMaxEvidence = 5   // runs listed as evidence
)

// Reruns reports runs that needed "Re-run jobs" more often since the slowdown.
//
// A re-run usually means a flaky test or flaky infrastructure (network, rate
// limits, a runner that died). Re-runs are left out of the duration numbers,
// so they do not cause the regression, but they cost developers a second wait
// for CI. Some projects are flaky all the time, so this compares the share of
// re-runs before and after the slowdown instead of reporting any re-run.
type Reruns struct{}

func (Reruns) Name() string { return "reruns" }

func (r Reruns) Detect(ctx context.Context, in Input) ([]Finding, error) {
	var beforeTotal, beforeReruns, afterTotal int
	var rerun []string // evidence lines, newest first

	for _, run := range in.Runs {
		if run.RunStartedAt.Before(in.Slow.RunStartedAt) {
			beforeTotal++
			if run.RunAttempt > 1 {
				beforeReruns++
			}
			continue
		}
		afterTotal++
		if run.RunAttempt > 1 {
			// The first attempt is the one that failed; link straight to it.
			rerun = append(rerun, fmt.Sprintf("#%d needed %d attempts: %s/attempts/1",
				run.RunNumber, run.RunAttempt, run.HTMLURL))
		}
	}

	afterRate := rate(len(rerun), afterTotal)
	beforeRate := rate(beforeReruns, beforeTotal)
	if len(rerun) < rerunMinCount || afterRate < rerunMinRate || afterRate < rerunMinRatio*beforeRate {
		return nil, nil
	}

	f := Finding{
		Detector: r.Name(),
		Summary: fmt.Sprintf("More runs needed a re-run since the slowdown: %d of %d (before: %d of %d)",
			len(rerun), afterTotal, beforeReruns, beforeTotal),
		Evidence: rerun[:min(rerunMaxEvidence, len(rerun))],
		Fix: "Re-runs usually mean flaky tests or flaky infrastructure. Open the failed first " +
			"attempt of the runs above to see which job failed, then fix or quarantine that test.",
	}
	return []Finding{f}, nil
}

// rate returns n/total as a fraction, or 0 if total is 0 (no division by zero).
func rate(n, total int) float64 {
	if total == 0 {
		return 0
	}
	return float64(n) / float64(total)
}
