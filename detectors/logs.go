package detectors

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/arpitmanitripathi/ci-doctor/analyze"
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

// pairSteps matches the steps of the fast and slow job by name, the same way
// the step diff does (see analyze.Match). Steps found in only one run are left out.
func pairSteps(fast, slow github.Job) []stepPair {
	var out []stepPair
	for _, p := range analyze.Match(stepNames(fast.Steps), stepNames(slow.Steps)) {
		if p.Fast >= 0 && p.Slow >= 0 {
			out = append(out, stepPair{Fast: fast.Steps[p.Fast], Slow: slow.Steps[p.Slow]})
		}
	}
	return out
}

func stepNames(steps []github.Step) []string {
	names := make([]string, len(steps))
	for i, s := range steps {
		names[i] = s.Name
	}
	return names
}

// maxQuote caps how much of a log line a finding quotes. CI logs can contain
// secrets that were not masked, so findings quote only short, specific lines.
const maxQuote = 160

func quote(line string) string {
	line = strings.TrimSpace(printable(line))
	if len(line) <= maxQuote {
		return line
	}
	// Cut at maxQuote bytes, then step back to the start of a character:
	// cutting inside a multi-byte character (é, 日, 🙂) would print garbage.
	cut := maxQuote
	for cut > 0 && !utf8.RuneStart(line[cut]) {
		cut--
	}
	return line[:cut] + "…"
}

// printable removes control characters. Text from logs and Dockerfiles is
// printed to the user's terminal, and escape sequences hidden in it could
// change what the terminal shows.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\t' {
			return -1 // strings.Map drops the character
		}
		return r
	}, s)
}
