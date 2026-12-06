package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/arpitmanitripathi/ci-doctor/analyze"
	"github.com/arpitmanitripathi/ci-doctor/detectors"
	"github.com/arpitmanitripathi/ci-doctor/github"
	"github.com/spf13/cobra"
)

var version = "dev"

// Flag values, filled in by cobra before RunE runs.
var (
	repoFlag     string
	workflowFlag string
	branchFlag   string
	runsFlag     int
)

// repoPattern matches "owner/name" using the characters GitHub allows.
// Validating it also stops input like "../../x" from changing the API path.
var repoPattern = regexp.MustCompile(`^[A-Za-z0-9-]+/[A-Za-z0-9._-]+$`)

// validRepo reports whether s is a safe "owner/name".
// The pattern allows dots in names (e.g. "my.app"), so "." and ".." are
// rejected separately: they are path segments, not repository names.
func validRepo(s string) bool {
	if !repoPattern.MatchString(s) {
		return false
	}
	_, name, _ := strings.Cut(s, "/")
	return name != "." && name != ".."
}

var rootCmd = &cobra.Command{
	Use:     "ci-doctor",
	Short:   "Diagnose slow GitHub Actions CI",
	Long:    "ci-doctor finds when your CI got slower, where the time went, and why.",
	Version: version,
	RunE:    run,
}

func init() {
	rootCmd.Flags().StringVar(&repoFlag, "repo", "", "repository as owner/name (default: from the git remote \"origin\")")
	rootCmd.Flags().StringVar(&workflowFlag, "workflow", "", "workflow file name, e.g. ci.yml")
	rootCmd.Flags().StringVar(&branchFlag, "branch", "", "branch to analyze (default: the repository's default branch)")
	rootCmd.Flags().IntVar(&runsFlag, "runs", 30, "number of recent successful runs to analyze")
}

func run(cmd *cobra.Command, args []string) error {
	// Flags parsed fine; from here on, errors are about the run, not the usage.
	cmd.SilenceUsage = true

	if workflowFlag == "" {
		return errors.New("--workflow is required, e.g. --workflow ci.yml (auto-detection comes later)")
	}
	if runsFlag < 1 {
		return errors.New("--runs must be at least 1")
	}

	ctx := cmd.Context()

	repo := repoFlag
	if repo == "" {
		var err error
		if repo, err = detectRepo(ctx); err != nil {
			return err
		}
	} else if !validRepo(repo) {
		return fmt.Errorf("--repo must look like owner/name, got %q", repo)
	}

	token, err := resolveToken(ctx)
	if err != nil {
		return err
	}
	client := github.NewClient(token)

	branch := branchFlag
	if branch == "" {
		branch, err = client.DefaultBranch(ctx, repo)
		if err != nil {
			return err
		}
	}

	runs, err := client.ListRuns(ctx, repo, workflowFlag, github.ListRunsOptions{
		Branch: branch,
		Status: "success",
		Limit:  runsFlag,
	})
	if err != nil {
		return err
	}

	// Run durations come from job timings (see WorkflowRun.Duration).
	// Progress goes to stderr so it never mixes with the report on stdout.
	fmt.Fprintf(os.Stderr, "Fetching job timings for %d runs...\n", len(runs))
	if err := fetchJobs(ctx, client, repo, runs); err != nil {
		return err
	}

	fmt.Printf("%s · %s · branch %s · %d successful runs\n\n", repo, workflowFlag, branch, len(runs))
	if len(runs) == 0 {
		fmt.Println("No successful runs found on this branch.")
		return nil
	}

	s := analyze.Summarize(runs)
	fmt.Printf("Durations: median %s (fastest %s, slowest %s)\n\n", round(s.Median), round(s.Min), round(s.Max))

	reg, found := analyze.FindRegression(runs)
	if !found {
		fmt.Println("No regression found: run times have not jumped and stayed high.")
		return nil
	}

	fmt.Println("REGRESSION")
	fmt.Printf("  CI got slower at run #%d (%s): %s → %s (+%s)\n",
		reg.Slow.RunNumber, reg.Slow.RunStartedAt.Format("2006-01-02"),
		round(reg.Baseline), round(reg.After), round(reg.Increase()))
	fmt.Printf("  Last fast run:  #%-6d %s\n", reg.Fast.RunNumber, reg.Fast.HTMLURL)
	fmt.Printf("  First slow run: #%-6d %s\n", reg.Slow.RunNumber, reg.Slow.HTMLURL)

	diff := analyze.DiffRuns(reg.Fast, reg.Slow)
	printDiff(diff, reg.Fast.RunNumber, reg.Slow.RunNumber)

	logs, err := fetchLogs(ctx, client, repo, diff)
	if err != nil {
		return err
	}

	findings, err := runDetectors(ctx, detectors.Input{Repo: repo, Fast: reg.Fast, Slow: reg.Slow, Runs: runs, Logs: logs})
	if err != nil {
		return err
	}
	printFindings(findings, reg)
	return nil
}

// runDetectors runs every detector. A detector that fails is reported and
// skipped, so one failed download does not hide what the others found.
func runDetectors(ctx context.Context, in detectors.Input) ([]detectors.Finding, error) {
	var all []detectors.Finding
	for _, d := range detectors.All() {
		found, err := d.Detect(ctx, in)
		if err != nil {
			if fatal(ctx, err) {
				return nil, err
			}
			fmt.Fprintf(os.Stderr, "warning: %s check failed: %v\n", d.Name(), err)
			continue
		}
		all = append(all, found...) // "..." passes each element, like Python's *list
	}
	return all, nil
}

func printFindings(findings []detectors.Finding, reg analyze.Regression) {
	fmt.Println("\nWHAT changed")
	if len(findings) == 0 {
		// Never guess. Say so, and point to the two runs to compare by hand.
		fmt.Println("  No known cause found. Compare the two runs:")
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
	return fmt.Sprintf("%s\t→ %s\t%s", ran(t.Fast, t.New), ran(t.Slow, t.Gone), signed(t.Delta()))
}

// signed shows a duration with an explicit sign: +16m0s or -1m0s.
func signed(d time.Duration) string {
	if d < 0 {
		return round(d).String() // String already adds the minus
	}
	return "+" + round(d).String()
}

// ran shows "–" for a job or step that did not run in that run.
func ran(d time.Duration, missing bool) string {
	if missing {
		return "–"
	}
	return round(d).String()
}

// maxLogJobs is how many of the most slowed-down jobs get their logs checked.
// Each one means two downloads (fast and slow run) of up to 25 MB.
const maxLogJobs = 3

// fetchLogs downloads the logs of the jobs that slowed down most, in both runs.
// Jobs whose logs cannot be downloaded are left out with a warning.
func fetchLogs(ctx context.Context, client *github.Client, repo string, diff []analyze.JobDiff) ([]detectors.JobLogs, error) {
	var picked []analyze.JobDiff
	for _, d := range diff { // sorted by time added, largest first
		if len(picked) == maxLogJobs || d.Delta() <= 0 {
			break
		}
		if !d.New && !d.Gone { // a log to compare needs the job in both runs
			picked = append(picked, d)
		}
	}
	if len(picked) == 0 {
		return nil, nil
	}

	fmt.Fprintf(os.Stderr, "Downloading logs of %d jobs...\n", len(picked))
	// Index 2i is job i in the fast run, 2i+1 the same job in the slow run.
	texts := make([]string, 2*len(picked))
	errs := make([]error, 2*len(picked))
	parallel(ctx, len(texts), maxParallel, func(i int) {
		job := picked[i/2].FastJob
		if i%2 == 1 {
			job = picked[i/2].SlowJob
		}
		texts[i], errs[i] = client.JobLog(ctx, repo, job.ID)
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var logs []detectors.JobLogs
	expired := false
	for i, d := range picked {
		fastErr, slowErr := errs[2*i], errs[2*i+1]
		if err := cmp.Or(fastErr, slowErr); err != nil { // the first non-nil error
			if stopsEverything(err) {
				return nil, err
			}
			if errors.Is(err, github.ErrNotFound) {
				expired = true
			} else {
				fmt.Fprintf(os.Stderr, "warning: skipping logs of job %q: %v\n", d.Name, err)
			}
			continue
		}
		logs = append(logs, detectors.JobLogs{
			Fast:    d.FastJob,
			Slow:    d.SlowJob,
			FastLog: github.SplitLog(texts[2*i], d.FastJob.Steps),
			SlowLog: github.SplitLog(texts[2*i+1], d.SlowJob.Steps),
		})
	}
	if expired {
		fmt.Fprintln(os.Stderr, "note: some logs are no longer available (GitHub deletes them after the "+
			"repository's retention period, 90 days by default), so checks that read logs were skipped for those jobs.")
	}
	return logs, nil
}

// fetchJobs fills in runs[i].Jobs for every run, several runs at a time.
// A run whose jobs cannot be fetched is skipped with a warning: without jobs its
// duration is 0, and analysis leaves it out.
func fetchJobs(ctx context.Context, client *github.Client, repo string, runs []github.WorkflowRun) error {
	// A derived context: cancelling it stops our requests, not the caller's.
	jobsCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	errs := make([]error, len(runs))
	parallel(jobsCtx, len(runs), maxParallel, func(i int) {
		jobs, err := client.ListJobs(jobsCtx, repo, runs[i].ID)
		if err != nil {
			errs[i] = err
			if stopsEverything(err) {
				cancel() // a bad token fails every request: stop the rest early
			}
			return
		}
		runs[i].Jobs = jobs // only this goroutine writes index i
	})

	if err := ctx.Err(); err != nil {
		return err // Ctrl+C
	}
	// Report the real cause, not the "context canceled" errors it caused in other requests.
	for _, err := range errs {
		if stopsEverything(err) {
			return err
		}
	}
	for i, err := range errs {
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: skipping run #%d: %v\n", runs[i].RunNumber, err)
		}
	}
	return nil
}

// fatal reports whether err means continuing is pointless: the user pressed
// Ctrl+C, or the error will hit every request.
func fatal(ctx context.Context, err error) bool {
	return ctx.Err() != nil || stopsEverything(err)
}

// stopsEverything reports whether err will hit every request: the token is bad
// or the rate limit is used up.
func stopsEverything(err error) bool {
	return errors.Is(err, github.ErrUnauthorized) || errors.Is(err, github.ErrRateLimited)
}

// round drops sub-second noise for display.
func round(d time.Duration) time.Duration {
	return d.Round(time.Second)
}

// Execute runs the CLI. Ctrl+C cancels the context, which aborts any request in flight.
func Execute() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := rootCmd.ExecuteContext(ctx)
	stop()
	if err != nil {
		os.Exit(1)
	}
}
