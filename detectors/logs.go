package detectors

import (
	"strconv"
	"strings"

	"github.com/arpitmanitripathi/ci-doctor/github"
)

// JobLogs is one job that got slower, with its log in the fast and the slow
// run, split by step (see github.SplitLog).
type JobLogs struct {
	Fast, Slow       github.Job
	FastLog, SlowLog map[int][]string // step number → lines
}

// stepPair is the same step in the fast and the slow run.
type stepPair struct {
	Fast, Slow github.Step
}

// pairSteps matches the steps of the fast and slow job by name. Steps can share
// a name (two "Run actions/cache@v4"), so the n-th step with a name is matched
// with the n-th step with that name. Steps found in only one run are left out.
func pairSteps(fast, slow github.Job) []stepPair {
	byKey := make(map[string]github.Step)
	for key, s := range keyed(fast.Steps) {
		byKey[key] = s
	}
	var out []stepPair
	for key, s := range keyed(slow.Steps) {
		if f, ok := byKey[key]; ok {
			out = append(out, stepPair{Fast: f, Slow: s})
		}
	}
	return out
}

// keyed yields each step with a unique key: "Run tests#1", "Run tests#2".
// It is an iterator (Go 1.23+): "for key, s := range keyed(steps)" calls the
// loop body once per step, in order.
func keyed(steps []github.Step) func(yield func(string, github.Step) bool) {
	return func(yield func(string, github.Step) bool) {
		seen := make(map[string]int)
		for _, s := range steps {
			seen[s.Name]++
			if !yield(s.Name+"#"+strconv.Itoa(seen[s.Name]), s) {
				return
			}
		}
	}
}

// maxQuote caps how much of a log line a finding quotes. CI logs can contain
// secrets that were not masked, so findings quote only short, specific lines.
const maxQuote = 160

func quote(line string) string {
	line = strings.TrimSpace(line)
	if len(line) > maxQuote {
		return line[:maxQuote] + "…"
	}
	return line
}
