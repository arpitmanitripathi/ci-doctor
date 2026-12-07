package cmd

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"time"

	"github.com/arpitmanitripathi/ci-doctor/analyze"
	"github.com/arpitmanitripathi/ci-doctor/detectors"
	"github.com/arpitmanitripathi/ci-doctor/github"
	"github.com/arpitmanitripathi/ci-doctor/registry"
	"github.com/spf13/cobra"
)

var version = "dev"

// maxRuns caps --runs. Every run needs its own request for job timings, so a
// huge number would use up the hourly API limit (5,000 requests).
const maxRuns = 200

// Flag values, filled in by cobra before RunE runs.
var (
	repoFlag       string
	workflowFlag   string
	branchFlag     string
	runsFlag       int
	noRegistryFlag bool
	jsonFlag       bool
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
	rootCmd.Flags().StringVar(&workflowFlag, "workflow", "", "workflow file name, e.g. ci.yml (default: the workflow that took the most time on recent pushes)")
	rootCmd.Flags().StringVar(&branchFlag, "branch", "", "branch to analyze (default: the repository's default branch)")
	rootCmd.Flags().IntVar(&runsFlag, "runs", 30, "number of recent successful runs to analyze")
	rootCmd.Flags().BoolVar(&jsonFlag, "json", false, "print the report as JSON")
	rootCmd.Flags().BoolVar(&noRegistryFlag, "no-registry", false, "do not contact container registries to look up current image digests")
}

func run(cmd *cobra.Command, args []string) error {
	// Flags parsed fine; from here on, errors are about the run, not the usage.
	cmd.SilenceUsage = true

	if runsFlag < 1 || runsFlag > maxRuns {
		// Each run costs at least one API request, and the limit is 5,000 an hour.
		return fmt.Errorf("--runs must be between 1 and %d", maxRuns)
	}
	if workflowFlag != "" && !workflowFile.MatchString(workflowFlag) {
		return fmt.Errorf("--workflow must be a workflow file name such as ci.yml, got %q", workflowFlag)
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

	workflow := workflowFlag
	if workflow == "" {
		if workflow, err = pickWorkflow(ctx, client, repo, branch); err != nil {
			return err
		}
	}

	r, err := analyzeRuns(ctx, client, repo, workflow, branch)
	if err != nil {
		return err
	}
	if jsonFlag {
		return writeJSON(cmd.OutOrStdout(), r)
	}
	writeText(cmd.OutOrStdout(), r)
	return nil
}

// pickWorkflow chooses the workflow when --workflow is not given, and says on
// stderr which one it chose and how to pick another.
func pickWorkflow(ctx context.Context, client *github.Client, repo, branch string) (string, error) {
	recent, err := client.RecentPushRuns(ctx, repo, branch)
	if err != nil {
		return "", err
	}
	ranked := rankWorkflows(recent)
	if len(ranked) == 0 {
		return "", fmt.Errorf("no successful push runs on branch %s to pick a workflow from; "+
			"pass one with --workflow, e.g. --workflow ci.yml", branch)
	}
	fmt.Fprintf(os.Stderr, "Using workflow %s: of the workflows run on pushes to %s, it took the most time recently.\n",
		ranked[0], branch)
	if others := ranked[1:min(len(ranked), 4)]; len(others) > 0 {
		fmt.Fprintf(os.Stderr, "To analyze another, pass --workflow (others: %s).\n", strings.Join(others, ", "))
	}
	return ranked[0], nil
}

// analyzeRuns does the analysis and returns the report. It prints only
// progress and warnings (to stderr); showing the report is up to the caller.
func analyzeRuns(ctx context.Context, client *github.Client, repo, workflow, branch string) (report, error) {
	r := report{Repo: repo, Workflow: workflow, Branch: branch}

	runs, err := client.ListRuns(ctx, repo, workflow, github.ListRunsOptions{
		Branch: branch,
		Status: "success",
		Limit:  runsFlag,
	})
	if err != nil {
		return r, err
	}
	r.Runs = len(runs)
	if len(runs) == 0 {
		r.Status = statusNoRuns
		return r, nil
	}

	// Run durations come from job timings (see WorkflowRun.Duration).
	fmt.Fprintf(os.Stderr, "Fetching job timings for %d runs...\n", len(runs))
	if err := fetchJobs(ctx, client, repo, runs); err != nil {
		return r, err
	}

	s := analyze.Summarize(runs)
	r.Median, r.Fastest, r.Slowest = seconds(s.Median), seconds(s.Min), seconds(s.Max)
	r.PartialRuns = s.Partial

	reg, found := analyze.FindRegression(runs)
	if !found {
		r.Status = statusNoRegression
		return r, nil
	}
	r.Status = statusRegression

	diff := analyze.DiffRuns(reg.Fast, reg.Slow)
	logs, err := fetchLogs(ctx, client, repo, diff)
	if err != nil {
		return r, err
	}

	in := detectors.Input{
		Repo: repo, Fast: reg.Fast, Slow: reg.Slow, Runs: runs, Logs: logs, Files: client,
	}
	// Assign only when enabled: an interface holding a nil pointer is not nil,
	// so "in.Registry = (*registry.Client)(nil)" would make "in.Registry == nil" false.
	if !noRegistryFlag {
		in.Registry = registry.NewClient()
	}
	findings, err := runDetectors(ctx, in)
	if err != nil {
		return r, err
	}

	if findings == nil {
		findings = []detectors.Finding{} // [] rather than null in JSON
	}
	r.Regression = &regressionReport{
		Date:        reg.Slow.RunStartedAt.Format(time.DateOnly),
		Before:      seconds(reg.Baseline),
		After:       seconds(reg.After),
		LastFast:    runRef{reg.Fast.RunNumber, reg.Fast.HTMLURL, reg.Fast.HeadSHA},
		FirstSlow:   runRef{reg.Slow.RunNumber, reg.Slow.HTMLURL, reg.Slow.HeadSHA},
		Jobs:        slowdowns(diff),
		Findings:    findings,
		LogsChecked: len(logs) > 0,
	}
	return r, nil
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
