package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"regexp"
	"strings"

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
	rootCmd.Flags().BoolVar(&noRegistryFlag, "no-registry", false, "do not contact container registries to look up current image digests")
}

func run(cmd *cobra.Command, args []string) error {
	// Flags parsed fine; from here on, errors are about the run, not the usage.
	cmd.SilenceUsage = true

	if workflowFlag == "" {
		return errors.New("--workflow is required, e.g. --workflow ci.yml (auto-detection comes later)")
	}
	if runsFlag < 1 || runsFlag > maxRuns {
		// Each run costs at least one API request, and the limit is 5,000 an hour.
		return fmt.Errorf("--runs must be between 1 and %d", maxRuns)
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
		return err
	}
	printFindings(findings, reg, len(logs) > 0)
	return nil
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
