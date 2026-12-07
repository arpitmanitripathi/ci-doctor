// Package analyze finds when CI got slower and where the time went.
package analyze

import (
	"regexp"
	"slices"
	"strings"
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

	matchers := make(jobMatchers)
	for i := baselineWindow; i+confirmRuns < len(sorted); i++ {
		// Compare like with like: the baseline is the last runs that did at
		// least the work run i did. Without enough of them, there is no verdict.
		var base []time.Duration
		last := -1 // the most recent comparable run: the "last fast run"
		for k := i - 1; k >= 0 && len(base) < baselineWindow; k-- {
			if matchers.covers(sorted[k], sorted[i]) {
				base = append(base, durations[k])
				last = max(last, k)
			}
		}
		if len(base) < baselineWindow {
			continue
		}
		baseline := Median(base)
		if !isSlow(durations[i], baseline) {
			continue
		}
		if !allSlow(durations[i+1:i+1+confirmRuns], baseline) {
			continue // a one-off spike, not a regression
		}

		reg = Regression{
			Fast:     sorted[last],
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
//   - not partial: a run that skipped a job most runs ran, typically because a
//     path filter decided only docs changed. It did less work, so it is not
//     comparable. Found on real repositories: a few docs-only runs in a row
//     became the baseline, and the next normal run looked like a regression.
//     Runs where jobs were added or removed are kept (nothing was skipped):
//     that is a real change, and can be the cause of a slowdown.
func measured(runs []github.WorkflowRun) (kept []github.WorkflowRun, partial int) {
	for _, r := range runs {
		if r.RunAttempt <= 1 && r.Duration() > 0 {
			kept = append(kept, r)
		}
	}
	usual := usualJobs(kept)
	before := len(kept)
	kept = slices.DeleteFunc(kept, func(r github.WorkflowRun) bool {
		return slices.ContainsFunc(r.Jobs, func(j github.Job) bool {
			return j.Conclusion == "skipped" && usual(j.Name)
		})
	})
	return kept, before - len(kept)
}

// usualJobs returns a function that reports whether a job with this name ran
// in more than half of runs.
func usualJobs(runs []github.WorkflowRun) func(name string) bool {
	matchers := make(jobMatchers)
	cache := make(map[string]bool)
	return func(name string) bool { // a closure: it keeps runs, matchers and cache
		if v, ok := cache[name]; ok {
			return v
		}
		ranIn := 0
		for _, r := range runs {
			if matchers.ran(r, name) {
				ranIn++
			}
		}
		cache[name] = ranIn*2 > len(runs)
		return cache[name]
	}
}

// jobMatchers caches one matcher per skipped job name.
//
// A skipped matrix job appears once, with its name not expanded:
// "test (${{ matrix.os }})". Each ${{ }} then matches any text, so it matches
// "test (ubuntu-latest)" in runs where the matrix ran.
type jobMatchers map[string]func(string) bool

func (m jobMatchers) get(name string) func(string) bool {
	if f, ok := m[name]; ok {
		return f
	}
	f := func(n string) bool { return n == name }
	if parts := expression.Split(name, -1); len(parts) > 1 {
		for i, p := range parts {
			parts[i] = regexp.QuoteMeta(p)
		}
		f = regexp.MustCompile("^" + strings.Join(parts, ".+") + "$").MatchString
	}
	m[name] = f
	return f
}

// ran reports whether a job matching name ran in r.
func (m jobMatchers) ran(r github.WorkflowRun, name string) bool {
	match := m.get(name)
	return slices.ContainsFunc(r.Jobs, func(j github.Job) bool { return j.Ran() && match(j.Name) })
}

// covers reports whether run b did at least the work of run s: b skipped no
// job that ran in s. Jobs missing from b (added later) do not count: they
// were not skipped, the workflow changed.
func (m jobMatchers) covers(b, s github.WorkflowRun) bool {
	return !slices.ContainsFunc(b.Jobs, func(j github.Job) bool {
		return j.Conclusion == "skipped" && m.ran(s, j.Name)
	})
}

// expression matches a GitHub Actions expression such as ${{ matrix.os }}.
var expression = regexp.MustCompile(`\$\{\{.*?\}\}`)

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
