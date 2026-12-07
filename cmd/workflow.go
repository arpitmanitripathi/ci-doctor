package cmd

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/arpitmanitripathi/ci-doctor/analyze"
	"github.com/arpitmanitripathi/ci-doctor/github"
)

// workflowFile is a workflow file name as --workflow takes it: "ci.yml".
var workflowFile = regexp.MustCompile(`^[\w.-]+\.ya?ml$`)

// rankWorkflows guesses which workflow is the project's main CI, from recent
// successful push runs on the branch. It returns workflow file names, the one
// that spent the most time first.
//
// Why time and not the number of runs: on real repositories the most frequent
// workflows are bots (issue triage, labelers) that run for seconds. The one
// people wait for is the one that uses the most time. Only push runs count:
// issue and schedule events are not CI.
//
// A workflow's time is its number of runs × its median run time. The run's
// updated_at is a rough end time (GitHub sometimes touches runs much later),
// and the median ignores those few outliers. Exact durations would need one
// request per run; this guess needs none beyond the list.
func rankWorkflows(runs []github.WorkflowRun) []string {
	durations := make(map[string][]time.Duration)
	for _, r := range runs {
		// "dynamic/..." paths are GitHub's own workflows (CodeQL, Dependabot).
		name, ok := strings.CutPrefix(r.Path, ".github/workflows/")
		if !ok || !workflowFile.MatchString(name) {
			continue
		}
		if d := r.UpdatedAt.Sub(r.RunStartedAt); !r.RunStartedAt.IsZero() && d > 0 {
			durations[name] = append(durations[name], d)
		}
	}

	type scored struct {
		name  string
		total time.Duration
	}
	var ranked []scored
	for name, ds := range durations {
		ranked = append(ranked, scored{name, analyze.Median(ds) * time.Duration(len(ds))})
	}
	// Map order is random in Go; sort by time, then by name so ties are stable.
	slices.SortFunc(ranked, func(a, b scored) int {
		return cmp.Or(cmp.Compare(b.total, a.total), strings.Compare(a.name, b.name))
	})

	names := make([]string, len(ranked))
	for i, s := range ranked {
		names[i] = s.name
	}
	return names
}
