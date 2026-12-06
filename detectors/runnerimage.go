package detectors

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/arpitmanitripathi/ci-doctor/github"
)

// runnerImage is the GitHub-hosted runner image a job ran on, as printed in the
// "Set up job" step:
//
//	##[group]Runner Image
//	Image: ubuntu-26.04
//	Version: 20261129.15.1
//	Image Release: https://github.com/actions/runner-images/releases/tag/...
//	##[endgroup]
type runnerImage struct {
	Name    string // OS image, e.g. "ubuntu-26.04"; changes rarely
	Version string // weekly build, e.g. "20261129.15.1"
	Release string // release notes URL; empty if missing or not GitHub's
}

// releasePrefix is where GitHub publishes runner image release notes. Other
// URLs are not quoted: a workflow can print anything to its log.
const releasePrefix = "https://github.com/actions/runner-images/"

// findRunnerImage returns the runner image from a job's log. ok is false for
// self-hosted runners, which do not print this block.
func findRunnerImage(log map[int][]string, steps []github.Step) (img runnerImage, ok bool) {
	// Step order, so "Set up job" (where the block is) is checked first.
	// Clone first: sorting must not reorder the caller's steps.
	steps = slices.Clone(steps)
	slices.SortFunc(steps, func(a, b github.Step) int { return a.Number - b.Number })
	for _, s := range steps {
		if img, ok := parseRunnerImage(log[s.Number]); ok {
			return img, true
		}
	}
	return runnerImage{}, false
}

// parseRunnerImage reads the "Runner Image" block. The log also has a "Runner
// Image Provisioner" block with its own "Version:" line, so only lines inside
// the exact "##[group]Runner Image" block count.
func parseRunnerImage(lines []string) (img runnerImage, ok bool) {
	inBlock := false
	for _, line := range lines {
		switch {
		case line == "##[group]Runner Image":
			inBlock = true
		case inBlock && strings.HasPrefix(line, "##[endgroup]"):
			if img.Name == "" || img.Version == "" {
				return runnerImage{}, false // incomplete: return nothing half-parsed
			}
			return img, true
		case inBlock:
			// strings.Cut splits at the first ": ", like Python's str.partition.
			key, value, found := strings.Cut(line, ": ")
			if !found {
				continue
			}
			switch key {
			case "Image":
				img.Name = value
			case "Version":
				img.Version = value
			case "Image Release":
				if strings.HasPrefix(value, releasePrefix) {
					img.Release = value
				}
			}
		}
	}
	return runnerImage{}, false
}

// RunnerImage reports when the fast and slow run used different runner images.
//
// GitHub updates hosted images about once a week, so the change itself is
// common; at the exact point where CI got slower, it is worth checking. The
// finding states the fact and links the release notes; it does not claim the
// update caused the slowdown.
type RunnerImage struct{}

func (RunnerImage) Name() string { return "runner-image" }

func (r RunnerImage) Detect(ctx context.Context, in Input) ([]Finding, error) {
	var findings []Finding
	seen := make(map[[2]runnerImage]bool) // jobs on the same OS report the same change once

	for _, jl := range in.Logs {
		before, ok1 := findRunnerImage(jl.FastLog, jl.Fast.Steps)
		after, ok2 := findRunnerImage(jl.SlowLog, jl.Slow.Steps)
		if !ok1 || !ok2 || before.Name == after.Name && before.Version == after.Version {
			continue
		}
		key := [2]runnerImage{before, after} // arrays of comparable values can be map keys
		if seen[key] {
			continue
		}
		seen[key] = true

		f := Finding{Detector: r.Name()}
		if before.Name != after.Name {
			f.Summary = fmt.Sprintf("Runner OS changed: %s → %s (job %q)", before.Name, after.Name, jl.Slow.Name)
			f.Fix = "A \"-latest\" label moved to a new OS version, or runs-on changed. A new OS brings " +
				"different versions of preinstalled tools. To control when this happens, pin the OS " +
				"(e.g. runs-on: ubuntu-24.04 instead of ubuntu-latest)."
		} else {
			f.Summary = fmt.Sprintf("Runner image updated: %s %s → %s (job %q)",
				after.Name, before.Version, after.Version, jl.Slow.Name)
			f.Fix = "GitHub updates runner images about weekly, so this may be a coincidence. Check the " +
				"release notes for tools the slow steps use (compilers, Docker, browsers). If an update " +
				"is the cause, pin that tool's version in the workflow (e.g. with a setup-* action)."
		}
		f.Evidence = append(f.Evidence,
			fmt.Sprintf("fast: %s %s", before.Name, before.Version),
			fmt.Sprintf("slow: %s %s", after.Name, after.Version))
		if after.Release != "" {
			f.Evidence = append(f.Evidence, "release notes: "+quote(after.Release))
		}
		findings = append(findings, f)
	}
	return findings, nil
}
