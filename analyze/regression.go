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
	sorted := measured(runs)
	slices.SortFunc(sorted, func(a, b github.WorkflowRun) int {
		return a.RunStartedAt.Compare(b.RunStartedAt)
	})

	durations := make([]time.Duration, len(sorted))
	for i, r := range sorted {
		durations[i] = r.Duration()
	}

	for i := baselineWindow; i+confirmRuns < len(sorted); i++ {
		baseline := median(durations[i-baselineWindow : i])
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
			After:    median(durations[i : i+1+confirmRuns]),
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
	if !isSlow(median(newest), reg.Baseline) {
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
}

// measured returns the runs whose duration means something:
//   - at least one job ran (runs where every job was skipped would drag the median down);
//   - first attempt only. "Re-run failed jobs" keeps the passed jobs of attempt 1,
//     so a re-run spans both attempts, sometimes many hours apart.
func measured(runs []github.WorkflowRun) []github.WorkflowRun {
	var out []github.WorkflowRun
	for _, r := range runs {
		if r.RunAttempt <= 1 && r.Duration() > 0 {
			out = append(out, r)
		}
	}
	return out
}

// Summarize returns the median, fastest and slowest durations of runs.
func Summarize(runs []github.WorkflowRun) Summary {
	runs = measured(runs)
	if len(runs) == 0 {
		return Summary{}
	}
	ds := make([]time.Duration, len(runs))
	for i, r := range runs {
		ds[i] = r.Duration()
	}
	return Summary{Median: median(ds), Min: slices.Min(ds), Max: slices.Max(ds)}
}

// median returns the middle value of ds (the mean of the two middle values if
// the count is even). It does not modify ds.
func median(ds []time.Duration) time.Duration {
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
