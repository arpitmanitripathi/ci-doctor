package analyze

import (
	"cmp"
	"slices"
	"strconv"
	"time"

	"github.com/arpitmanitripathi/ci-doctor/github"
)

// Timing compares one job or step between the last fast run and the first slow run.
type Timing struct {
	Name string
	Fast time.Duration // 0 if it did not run in the fast run
	Slow time.Duration // 0 if it did not run in the slow run
	New  bool          // ran only in the slow run
	Gone bool          // ran only in the fast run
}

// Delta is how much time this job or step added (negative if it got faster).
func (t Timing) Delta() time.Duration {
	return t.Slow - t.Fast
}

// JobDiff is a job's timing plus the timings of its steps.
type JobDiff struct {
	Timing          // embedded: JobDiff gets Name, Fast, Slow, New, Gone and Delta()
	Steps  []Timing // sorted by Delta, largest first

	FastJob github.Job // the job in the fast run (zero value if New)
	SlowJob github.Job // the job in the slow run (zero value if Gone)
}

// DiffRuns compares every job and step of two runs, to show where the time went.
// Jobs and steps are matched by name. Skipped ones count as not run, so a job
// that was skipped before and runs now shows up as New.
// Both the jobs and the steps inside each job are sorted by Delta, largest first.
func DiffRuns(fast, slow github.WorkflowRun) []JobDiff {
	fastJobs := ranJobs(fast.Jobs)
	slowJobs := ranJobs(slow.Jobs)

	var out []JobDiff
	for _, p := range match(jobNames(fastJobs), jobNames(slowJobs)) {
		var d JobDiff
		var fastSteps, slowSteps []github.Step
		if p.fast >= 0 {
			j := fastJobs[p.fast]
			d.Name, d.Fast, fastSteps = j.Name, j.Duration(), j.Steps
			d.FastJob = j
		}
		if p.slow >= 0 {
			j := slowJobs[p.slow]
			d.Name, d.Slow, slowSteps = j.Name, j.Duration(), j.Steps
			d.SlowJob = j
		}
		d.New, d.Gone = p.fast < 0, p.slow < 0
		d.Steps = diffSteps(fastSteps, slowSteps)
		out = append(out, d)
	}

	slices.SortStableFunc(out, func(a, b JobDiff) int { return byDelta(a.Timing, b.Timing) })
	return out
}

func diffSteps(fast, slow []github.Step) []Timing {
	fast, slow = ranSteps(fast), ranSteps(slow)

	var out []Timing
	for _, p := range match(stepNames(fast), stepNames(slow)) {
		var t Timing
		if p.fast >= 0 {
			t.Name, t.Fast = fast[p.fast].Name, fast[p.fast].Duration()
		}
		if p.slow >= 0 {
			t.Name, t.Slow = slow[p.slow].Name, slow[p.slow].Duration()
		}
		t.New, t.Gone = p.fast < 0, p.slow < 0
		out = append(out, t)
	}
	slices.SortStableFunc(out, byDelta)
	return out
}

// byDelta orders the biggest added time first. It is a comparison function for
// slices.SortStableFunc: negative means a goes first.
func byDelta(a, b Timing) int {
	return cmp.Compare(b.Delta(), a.Delta())
}

// pair holds the positions of the same item in the fast and slow lists.
// -1 means the item is missing from that list.
type pair struct{ fast, slow int }

// match pairs up items with the same name, keeping the slow run's order, then
// appends items that exist only in the fast run.
//
// Names can repeat inside a job (two steps both called "Run npm ci"), so the
// n-th "Run npm ci" in one run is matched with the n-th in the other.
func match(fast, slow []string) []pair {
	fastKeys, slowKeys := occurrenceKeys(fast), occurrenceKeys(slow)

	fastIndex := make(map[string]int, len(fast)) // key → position in fast
	for i, k := range fastKeys {
		fastIndex[k] = i
	}

	var out []pair
	used := make(map[string]bool, len(slow))
	for i, k := range slowKeys {
		f, ok := fastIndex[k] // comma-ok: was this key in the fast run at all?
		if !ok {
			f = -1
		}
		out = append(out, pair{fast: f, slow: i})
		used[k] = true
	}
	// Loop over the slice, not the map: map order is random, slice order is not.
	for i, k := range fastKeys {
		if !used[k] {
			out = append(out, pair{fast: i, slow: -1})
		}
	}
	return out
}

// occurrenceKeys makes repeated names unique: ["a", "b", "a"] → ["a#1", "b#1", "a#2"].
func occurrenceKeys(names []string) []string {
	seen := make(map[string]int, len(names))
	keys := make([]string, len(names))
	for i, n := range names {
		seen[n]++
		keys[i] = n + "#" + strconv.Itoa(seen[n])
	}
	return keys
}

func ranJobs(jobs []github.Job) []github.Job {
	var out []github.Job
	for _, j := range jobs {
		if j.Ran() {
			out = append(out, j)
		}
	}
	return out
}

func ranSteps(steps []github.Step) []github.Step {
	var out []github.Step
	for _, s := range steps {
		if s.Conclusion != "skipped" && !s.StartedAt.IsZero() && !s.CompletedAt.IsZero() {
			out = append(out, s)
		}
	}
	return out
}

func jobNames(jobs []github.Job) []string {
	names := make([]string, len(jobs))
	for i, j := range jobs {
		names[i] = j.Name
	}
	return names
}

func stepNames(steps []github.Step) []string {
	names := make([]string, len(steps))
	for i, s := range steps {
		names[i] = s.Name
	}
	return names
}
