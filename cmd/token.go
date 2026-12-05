package cmd

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
)

// resolveToken finds a GitHub token without the user having to configure anything.
// Order: GITHUB_TOKEN, then GH_TOKEN, then the GitHub CLI (`gh auth token`).
// The token is never printed or stored.
func resolveToken(ctx context.Context) (string, error) {
	for _, name := range []string{"GITHUB_TOKEN", "GH_TOKEN"} {
		if t := strings.TrimSpace(os.Getenv(name)); t != "" {
			return t, nil
		}
	}

	// Runs the gh program directly (no shell), so nothing can be injected.
	out, err := exec.CommandContext(ctx, "gh", "auth", "token").Output()
	if err == nil {
		if t := strings.TrimSpace(string(out)); t != "" {
			return t, nil
		}
	}

	return "", errors.New("no GitHub token found: set GITHUB_TOKEN, or install the GitHub CLI and run `gh auth login`")
}
