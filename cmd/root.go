package cmd

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/arpitmanitripathi/ci-doctor/github"
	"github.com/spf13/cobra"
)

var version = "dev"

// Flag values, filled in by cobra before RunE runs.
var (
	repoFlag     string
	workflowFlag string
	runsFlag     int
)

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
	rootCmd.Flags().IntVar(&runsFlag, "runs", 30, "number of recent runs to analyze (max 100)")
}

func run(cmd *cobra.Command, args []string) error {
	// Flags parsed fine; from here on, errors are about the run, not the usage.
	cmd.SilenceUsage = true

	if repoFlag == "" || workflowFlag == "" {
		return errors.New("--repo and --workflow are required (auto-detection comes later)")
	}

	token := os.Getenv("GITHUB_TOKEN")
	if token == "" {
		return errors.New("GITHUB_TOKEN is not set (tip: export GITHUB_TOKEN=$(gh auth token))")
	}

	client := github.NewClient(token)
	runs, err := client.ListRuns(cmd.Context(), repoFlag, workflowFlag, runsFlag)
	if err != nil {
		return err
	}

	fmt.Printf("%s · %s · %d runs\n\n", repoFlag, workflowFlag, len(runs))
	for _, r := range runs {
		fmt.Printf("#%-6d %-10s %-13s %8s  %s\n",
			r.RunNumber, r.Conclusion, r.Event, r.Duration().Round(time.Second), r.HeadBranch)
	}
	return nil
}

func Execute() {
	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}
