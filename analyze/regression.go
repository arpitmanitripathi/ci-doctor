// Package analyze finds when CI got slower and where the time went.
package analyze

import (
	"slices"
	"time"

	"github.com/arpitmanitripathi/ci-doctor/github"
)

// Rules for calling a run a regression. See docs/DESIGN.md.
const (
	baselineWindow = 5               // runs before a candidate that form its baseline
	minRatio       = 1.3             // must be this many times slower than the baseline...
	minIncrease    = 2 * time.Minute // ...and at least this much slower in absolute time
	confirmRuns    = 2               // runs after it that must also be slow
)

// Regression describes the point where CI got slower.
type Regression struct {
	Fast     github.WorkflowRun // last run before the jump
	Slow     github.WorkflowRun // first slow run
	Baseline time.Duration      // median duration of the runs before the jump
	After    time.Duration      // median duration of the slow run and its confirming runs
}

// Increase is how much slower CI got.
func (r Regression) Increase() time.Duration {
	return r.After - r.Baseline
}

// FindRegression returns the most recent point where run durations jumped and
// are still high. runs may be in any order. ok is false if there is no confirmed,
// ongoing regression.
func FindRegression(runs []github.WorkflowRun) (reg Regression, ok bool) {
	// Work oldest → newest. measured returns a new slice, so sorting it
	// does not reorder the caller's slice.
	sorted, _ := measured(runs)
	slices.SortFunc(sorted, func(a, b github.WorkflowRun) int {
		return a.RunStartedAt.Compare(b.RunStartedAt)
	})

	durations := make([]time.Duration, len(sorted))
	for i, r := range sorted {
		durations[i] = r.Duration()
	}

	for i := baselineWindow; i+confirmRuns < len(sorted); i++ {
		baseline := Median(durations[i-baselineWindow : i])
		if !isSlow(durations[i], baseline) {
			continue
		}
		if !allSlow(durations[i+1:i+1+confirmRuns], baseline) {
			continue // a one-off spike, not a regression
		}

		reg = Regression{
			Fast:     sorted[i-1],
			Slow:     sorted[i],
			Baseline: baseline,
			After:    Median(durations[i : i+1+confirmRuns]),
		}
		ok = true

		// Skip the rest of this slow stretch. Runs inside it would also look like
		// jumps, because their baselines still contain mostly fast runs. Only a new
		// jump after CI recovers should replace this one.
		for i+1 < len(sorted) && isSlow(durations[i+1], baseline) {
			i++
		}
	}
	if !ok {
		return Regression{}, false
	}

	// Only report a slowdown that is still happening. On noisy CI, a few slow runs
	// in a row can happen by chance; they do not stay slow. And a slowdown that
	// has already recovered is not what the user needs to fix.
	newest := durations[len(durations)-(confirmRuns+1):]
	if !isSlow(Median(newest), reg.Baseline) {
		return Regression{}, false
	}
	return reg, true
}

// isSlow reports whether d is a meaningful slowdown compared to baseline.
func isSlow(d, baseline time.Duration) bool {
	return float64(d) > minRatio*float64(baseline) && d-baseline >= minIncrease
}

func allSlow(ds []time.Duration, baseline time.Duration) bool {
	for _, d := range ds {
		if !isSlow(d, baseline) {
			return false
		}
	}
	return true
}

// Summary describes the spread of run durations.
type Summary struct {
	Median, Min, Max time.Duration
	// Partial is how many runs were left out because they skipped jobs most
	// runs ran (see measured).
	Partial int
}

// measured returns the runs whose duration means something, and how many runs
// were left out as partial:
//   - at least one job ran (runs where every job was skipped would drag the median down);
//   - first attempt only. "Re-run failed jobs" keeps the passed jobs of attempt 1,
//     so a re-run spans both attempts, sometimes many hours apart;
//   - not partial: a run that ran fewer jobs than usual because some were
//     skipped, typically by a path filter ("only docs changed, skip the tests").
//     It did less work, so it is not comparable. Found on a real repository:
//     five docs-only runs in a row made the next normal run look like a
//     regression. Runs with fewer jobs and nothing skipped are kept: jobs were
//     removed from the workflow, which is a real change. So are runs with more
//     jobs: added jobs can be the cause of a slowdown.
func measured(runs []github.WorkflowRun) (kept []github.WorkflowRun, partial int) {
	for _, r := range runs {
		if r.RunAttempt <= 1 && r.Duration() > 0 {
			kept = append(kept, r)
		}
	}
	usual := usualJobCount(kept)
	before := len(kept)
	kept = slices.DeleteFunc(kept, func(r github.WorkflowRun) bool {
		ran, skipped := jobCounts(r)
		return ran < usual && skipped > 0
	})
	return kept, before - len(kept)
}

// usualJobCount is the most common number of jobs that ran, the larger one on a tie.
func usualJobCount(runs []github.WorkflowRun) int {
	freq := make(map[int]int)
	usual := 0
	for _, r := range runs {
		ran, _ := jobCounts(r)
		freq[ran]++
		if freq[ran] > freq[usual] || freq[ran] == freq[usual] && ran > usual {
			usual = ran
		}
	}
	return usual
}

// jobCounts returns how many jobs of r ran and how many were skipped.
func jobCounts(r github.WorkflowRun) (ran, skipped int) {
	for _, j := range r.Jobs {
		switch {
		case j.Ran():
			ran++
		case j.Conclusion == "skipped":
			skipped++
		}
	}
	return ran, skipped
}

// Summarize returns the median, fastest and slowest durations of runs.
func Summarize(runs []github.WorkflowRun) Summary {
	runs, partial := measured(runs)
	if len(runs) == 0 {
		return Summary{Partial: partial}
	}
	ds := make([]time.Duration, len(runs))
	for i, r := range runs {
		ds[i] = r.Duration()
	}
	return Summary{Median: Median(ds), Min: slices.Min(ds), Max: slices.Max(ds), Partial: partial}
}

// Median returns the middle value of ds (the mean of the two middle values if
// the count is even). It does not modify ds.
func Median(ds []time.Duration) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	s := slices.Clone(ds)
	slices.Sort(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}
