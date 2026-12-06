package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"time"

	"github.com/arpitmanitripathi/ci-doctor/analyze"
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
	rootCmd.Flags().StringVar(&repoFlag, "repo", "", "repository as owner/name")
	rootCmd.Flags().StringVar(&workflowFlag, "workflow", "", "workflow file name, e.g. ci.yml")
	rootCmd.Flags().StringVar(&branchFlag, "branch", "", "branch to analyze (default: the repository's default branch)")
	rootCmd.Flags().IntVar(&runsFlag, "runs", 30, "number of recent successful runs to analyze")
}

func run(cmd *cobra.Command, args []string) error {
	// Flags parsed fine; from here on, errors are about the run, not the usage.
	cmd.SilenceUsage = true

	if repoFlag == "" || workflowFlag == "" {
		return errors.New("--repo and --workflow are required (auto-detection comes later)")
	}
	if !validRepo(repoFlag) {
		return fmt.Errorf("--repo must look like owner/name, got %q", repoFlag)
	}
	if runsFlag < 1 {
		return errors.New("--runs must be at least 1")
	}

	ctx := cmd.Context()

	token, err := resolveToken(ctx)
	if err != nil {
		return err
	}
	client := github.NewClient(token)

	branch := branchFlag
	if branch == "" {
		branch, err = client.DefaultBranch(ctx, repoFlag)
		if err != nil {
			return err
		}
	}

	runs, err := client.ListRuns(ctx, repoFlag, workflowFlag, github.ListRunsOptions{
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
	for i := range runs {
		jobs, err := client.ListJobs(ctx, repoFlag, runs[i].ID)
		if err != nil {
			if fatal(ctx, err) {
				return err
			}
			// One broken run should not stop the whole analysis. Without jobs,
			// its duration is 0 and analysis leaves it out.
			fmt.Fprintf(os.Stderr, "warning: skipping run #%d: %v\n", runs[i].RunNumber, err)
			continue
		}
		runs[i].Jobs = jobs // index, not a range copy: we must modify the real element
	}

	fmt.Printf("%s · %s · branch %s · %d successful runs\n\n", repoFlag, workflowFlag, branch, len(runs))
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
	return nil
}

// fatal reports whether err affects every request, so continuing is pointless:
// the user pressed Ctrl+C, the token is bad, or the rate limit is used up.
func fatal(ctx context.Context, err error) bool {
	return ctx.Err() != nil ||
		errors.Is(err, github.ErrUnauthorized) ||
		errors.Is(err, github.ErrRateLimited)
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
