package cmd

import (
	"fmt"
	"os"
	"text/tabwriter"
	"time"

	"github.com/arpitmanitripathi/ci-doctor/analyze"
	"github.com/arpitmanitripathi/ci-doctor/detectors"
)

// Everything that prints the report lives here. The report goes to stdout;
// progress and warnings go to stderr, so `ci-doctor > report.txt` works.

// printFindings shows what the detectors found. logsChecked is false when no
// job logs could be read, so the log-based checks did not run.
func printFindings(findings []detectors.Finding, reg analyze.Regression, logsChecked bool) {
	fmt.Println("\nWHAT changed")
	if len(findings) == 0 {
		// Never guess. Say so, and point to the two runs to compare by hand.
		if logsChecked {
			fmt.Println("  No known cause found. Compare the two runs:")
		} else {
			fmt.Println("  No known cause found, but the checks that read logs could not run")
			fmt.Println("  (see the note above). Compare the two runs:")
		}
		fmt.Printf("    fast: %s\n    slow: %s\n", reg.Fast.HTMLURL, reg.Slow.HTMLURL)
		return
	}
	for _, f := range findings {
		fmt.Printf("  [%s] %s\n", f.Detector, f.Summary)
		for _, e := range f.Evidence {
			fmt.Printf("    - %s\n", e)
		}
		fmt.Printf("    Fix: %s\n", f.Fix)
	}
}

// How much of the step diff to show. Big workflows have 100+ jobs; the top few
// changes are what matter.
const (
	maxJobs  = 5
	maxSteps = 3
)

// printDiff shows the jobs and steps that added the most time.
func printDiff(diff []analyze.JobDiff, fastNum, slowNum int) {
	fmt.Printf("\nWHERE the time went (run #%d → #%d)\n", fastNum, slowNum)
	fmt.Println("  Jobs can run in parallel, so these times do not add up to the run's increase.")

	// tabwriter lines up columns: cells are separated by \t, and it pads each
	// column to its widest cell when Flush is called.
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	shown := 0
	for _, j := range diff {
		if j.Delta() <= 0 || shown == maxJobs {
			break // sorted largest first, so everything after this added no time
		}
		shown++
		fmt.Fprintf(w, "  %s\t%s\n", label(j.Timing), change(j.Timing))
		for i, s := range j.Steps {
			if i == maxSteps || s.Delta() < time.Second {
				break
			}
			fmt.Fprintf(w, "    %s\t%s\n", label(s), change(s))
		}
	}
	w.Flush()

	if shown == 0 {
		fmt.Println("  No job got slower. The time may have gone to waiting for runners.")
	}
}

func label(t analyze.Timing) string {
	switch {
	case t.New:
		return t.Name + " (new)"
	case t.Gone:
		return t.Name + " (removed)"
	}
	return t.Name
}

// change formats "fast → slow  +delta" as three tab-separated columns.
func change(t analyze.Timing) string {
	return fmt.Sprintf("%s\t→ %s\t%s", orDash(t.Fast, t.New), orDash(t.Slow, t.Gone), signed(t.Delta()))
}

// signed shows a duration with an explicit sign: +16m0s or -1m0s.
func signed(d time.Duration) string {
	if d < 0 {
		return round(d).String() // String already adds the minus
	}
	return "+" + round(d).String()
}

// orDash shows "–" for a job or step that did not run in that run.
func orDash(d time.Duration, missing bool) string {
	if missing {
		return "–"
	}
	return round(d).String()
}

// round drops sub-second noise for display.
func round(d time.Duration) time.Duration {
	return d.Round(time.Second)
}
