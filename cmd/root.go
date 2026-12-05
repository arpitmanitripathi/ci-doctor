package cmd

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

var version = "dev"

var rootCmd = &cobra.Command{
	Use:     "ci-doctor",
	Short:   "Diagnose slow GitHub Actions CI",
	Long:    "ci-doctor finds when your CI got slower, where the time went, and why.",
	Version: version,
	RunE: func(cmd *cobra.Command, args []string) error {
		fmt.Println("ci-doctor: analysis coming soon")
		return nil
	},
}

func Execute() {
	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}
