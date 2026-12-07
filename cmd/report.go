package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"text/tabwriter"
	"time"

	"github.com/arpitmanitripathi/ci-doctor/analyze"
	"github.com/arpitmanitripathi/ci-doctor/detectors"
)

// The analysis first builds a report; writeText and writeJSON then show the
// same report two ways. Computing and printing are kept apart, so both outputs
// always agree and can be tested without the network.
//
// The report goes to stdout; progress and warnings go to stderr, so
// `ci-doctor > report.txt` and `ci-doctor --json | jq` work.

// status says how far the analysis got. Scripts can switch on it.
type status string

const (
	statusNoRuns       status = "no_runs"       // no successful runs to look at
	statusNoRegression status = "no_regression" // run times did not jump and stay high
	statusRegression   status = "regression"    // see report.Regression
)

type report struct {
	Repo     string  `json:"repo"`
	Workflow string  `json:"workflow"`
	Branch   string  `json:"branch"`
	Runs     int     `json:"runs"`
	Status   status  `json:"status"`
	Median   seconds `json:"median_seconds"`
	Fastest  seconds `json:"fastest_seconds"`
	Slowest  seconds `json:"slowest_seconds"`
	// PartialRuns were left out: they skipped jobs most runs ran (e.g. a path
	// filter skipped the tests), so their times are not comparable.
	PartialRuns int               `json:"partial_runs"`
	Regression  *regressionReport `json:"regression,omitempty"` // nil unless Status is statusRegression
}

type regressionReport struct {
	Date      string     `json:"date"` // day of the first slow run, YYYY-MM-DD
	Before    seconds    `json:"before_seconds"`
	After     seconds    `json:"after_seconds"`
	LastFast  runRef     `json:"last_fast_run"`
	FirstSlow runRef     `json:"first_slow_run"`
	Jobs      []slowdown `json:"slower_jobs"`

	// Findings is empty, not missing, when no known cause was found.
	Findings []detectors.Finding `json:"findings"`
	// LogsChecked is false when no job logs could be read (e.g. they expired),
	// so the checks that read logs did not run.
	LogsChecked bool `json:"logs_checked"`
}

type runRef struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	Commit string `json:"commit"`
}

// slowdown is how much longer a job or step took in the first slow run.
type slowdown struct {
	Name    string     `json:"name"`
	Fast    seconds    `json:"fast_seconds"` // 0 if New
	Slow    seconds    `json:"slow_seconds"` // 0 if Removed
	Added   seconds    `json:"added_seconds"`
	New     bool       `json:"new,omitempty"`     // ran only in the slow run
	Removed bool       `json:"removed,omitempty"` // ran only in the fast run
	Steps   []slowdown `json:"steps,omitempty"`
}

// seconds is a duration that JSON shows as whole seconds (754) and text shows
// as Go writes durations (12m34s). time.Duration alone would become
// nanoseconds in JSON, which nobody wants to read.
type seconds time.Duration

// MarshalJSON makes seconds implement json.Marshaler: encoding/json calls it
// instead of encoding the underlying int64.
func (s seconds) MarshalJSON() ([]byte, error) {
	return strconv.AppendInt(nil, int64(round(time.Duration(s))/time.Second), 10), nil
}

// String makes seconds implement fmt.Stringer, so %s prints "12m34s".
func (s seconds) String() string {
	return round(time.Duration(s)).String()
}

// How much of the step diff to report. Big workflows have 100+ jobs; the top
// few changes are what matter.
const (
	maxJobs  = 5
	maxSteps = 3
)

// slowdowns picks the jobs and steps that added the most time.
func slowdowns(diff []analyze.JobDiff) []slowdown {
	out := []slowdown{} // [] rather than null in JSON
	for _, j := range diff {
		if j.Delta() <= 0 || len(out) == maxJobs {
			break // sorted largest first, so everything after this added no time
		}
		job := newSlowdown(j.Timing)
		for i, s := range j.Steps {
			if i == maxSteps || s.Delta() < time.Second {
				break
			}
			job.Steps = append(job.Steps, newSlowdown(s))
		}
		out = append(out, job)
	}
	return out
}

func newSlowdown(t analyze.Timing) slowdown {
	return slowdown{
		Name: t.Name, Fast: seconds(t.Fast), Slow: seconds(t.Slow), Added: seconds(t.Delta()),
		New: t.New, Removed: t.Gone,
	}
}

// writeJSON writes r as indented JSON.
func writeJSON(w io.Writer, r report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false) // keep "<" and "&" in log quotes readable; this is not HTML
	return enc.Encode(r)
}

// writeText writes r for people. Write errors on a terminal are not worth
// handling, so fmt's error results are ignored.
func writeText(w io.Writer, r report) {
	fmt.Fprintf(w, "%s · %s · branch %s · %d successful runs\n\n", r.Repo, r.Workflow, r.Branch, r.Runs)
	if r.Status == statusNoRuns {
		fmt.Fprintln(w, "No successful runs found on this branch.")
		return
	}
	fmt.Fprintf(w, "Durations: median %s (fastest %s, slowest %s)\n", r.Median, r.Fastest, r.Slowest)
	if r.PartialRuns > 0 {
		fmt.Fprintf(w, "  %d runs left out: they skipped jobs most runs ran (e.g. a path filter), so their times are not comparable.\n",
			r.PartialRuns)
		if r.PartialRuns*3 > r.Runs {
			// E.g. a monorepo where each push runs only the jobs of the packages it changed.
			fmt.Fprintln(w, "  That is many: runs of this workflow often do different work, so compare durations with care.")
		}
	}
	fmt.Fprintln(w)
	if r.Status == statusNoRegression {
		fmt.Fprintln(w, "No regression found: run times have not jumped and stayed high.")
		return
	}

	reg := r.Regression
	fmt.Fprintln(w, "REGRESSION")
	fmt.Fprintf(w, "  CI got slower at run #%d (%s): %s → %s (+%s)\n",
		reg.FirstSlow.Number, reg.Date, reg.Before, reg.After, reg.After-reg.Before)
	fmt.Fprintf(w, "  Last fast run:  #%-6d %s\n", reg.LastFast.Number, reg.LastFast.URL)
	fmt.Fprintf(w, "  First slow run: #%-6d %s\n", reg.FirstSlow.Number, reg.FirstSlow.URL)

	writeSlowdowns(w, reg)
	writeFindings(w, reg)
}

// writeSlowdowns shows the jobs and steps that added the most time.
func writeSlowdowns(w io.Writer, reg *regressionReport) {
	fmt.Fprintf(w, "\nWHERE the time went (run #%d → #%d)\n", reg.LastFast.Number, reg.FirstSlow.Number)
	if len(reg.Jobs) == 0 {
		fmt.Fprintln(w, "  No job got slower. The time may have gone to waiting for runners.")
		return
	}
	fmt.Fprintln(w, "  Jobs can run in parallel, so these times do not add up to the run's increase.")

	// tabwriter lines up columns: cells are separated by \t, and it pads each
	// column to its widest cell when Flush is called.
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, j := range reg.Jobs {
		fmt.Fprintf(tw, "  %s\t%s\n", label(j), columns(j))
		for _, s := range j.Steps {
			fmt.Fprintf(tw, "    %s\t%s\n", label(s), columns(s))
		}
	}
	tw.Flush()
}

// writeFindings shows what the detectors found, or says plainly that nothing
// was found. Never guess: point to the two runs to compare by hand instead.
func writeFindings(w io.Writer, reg *regressionReport) {
	fmt.Fprintln(w, "\nWHAT changed")
	if len(reg.Findings) == 0 {
		if reg.LogsChecked {
			fmt.Fprintln(w, "  No known cause found. Compare the two runs:")
		} else {
			fmt.Fprintln(w, "  No known cause found, but the checks that read logs could not run")
			fmt.Fprintln(w, "  (see the note above). Compare the two runs:")
		}
		fmt.Fprintf(w, "    fast: %s\n    slow: %s\n", reg.LastFast.URL, reg.FirstSlow.URL)
		return
	}
	for _, f := range reg.Findings {
		fmt.Fprintf(w, "  [%s] %s\n", f.Detector, f.Summary)
		for _, e := range f.Evidence {
			fmt.Fprintf(w, "    - %s\n", e)
		}
		fmt.Fprintf(w, "    Fix: %s\n", f.Fix)
	}
}

func label(s slowdown) string {
	switch {
	case s.New:
		return s.Name + " (new)"
	case s.Removed:
		return s.Name + " (removed)"
	}
	return s.Name
}

// columns formats "fast → slow  +added" as three tab-separated columns.
func columns(s slowdown) string {
	return fmt.Sprintf("%s\t→ %s\t%s", orDash(s.Fast, s.New), orDash(s.Slow, s.Removed), signed(s.Added))
}

// signed shows a duration with an explicit sign: +16m0s or -1m0s.
func signed(s seconds) string {
	if s < 0 {
		return s.String() // String already adds the minus
	}
	return "+" + s.String()
}

// orDash shows "–" for a job or step that did not run in that run.
func orDash(s seconds, missing bool) string {
	if missing {
		return "–"
	}
	return s.String()
}

// round drops sub-second noise for display.
func round(d time.Duration) time.Duration {
	return d.Round(time.Second)
}
