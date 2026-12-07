package cmd

import (
	"slices"
	"testing"
	"time"

	"github.com/arpitmanitripathi/ci-doctor/github"
)

// pushRun is a run of the workflow at path that took d (by updated_at).
func pushRun(path string, d time.Duration) github.WorkflowRun {
	start := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	return github.WorkflowRun{Path: path, RunStartedAt: start, UpdatedAt: start.Add(d)}
}

func repeat(n int, r github.WorkflowRun) []github.WorkflowRun {
	return slices.Repeat([]github.WorkflowRun{r}, n)
}

func TestRankWorkflows(t *testing.T) {
	m := time.Minute
	var runs []github.WorkflowRun
	// A bot that runs often but briefly, like the triage workflows on real repositories.
	runs = append(runs, repeat(40, pushRun(".github/workflows/triage.yml", 10*time.Second))...)
	// The real CI: fewer runs, much longer.
	runs = append(runs, repeat(9, pushRun(".github/workflows/ci.yml", 20*m))...)
	// One CI run GitHub touched a month later: the median ignores it.
	runs = append(runs, pushRun(".github/workflows/ci.yml", 30*24*time.Hour))
	runs = append(runs, repeat(5, pushRun(".github/workflows/lint.yml", 3*m))...)
	// GitHub's own workflows, odd paths and missing times are left out.
	runs = append(runs,
		pushRun("dynamic/github-code-quality/codeql", 9*time.Hour),
		pushRun(".github/workflows/nested/x.yml", 9*time.Hour),
		pushRun(".github/workflows/notes.txt", 9*time.Hour),
		github.WorkflowRun{Path: ".github/workflows/nostart.yml", UpdatedAt: time.Now()},
	)

	got := rankWorkflows(runs)
	want := []string{"ci.yml", "lint.yml", "triage.yml"}
	if !slices.Equal(got, want) {
		t.Errorf("rankWorkflows = %v, want %v", got, want)
	}
}

func TestRankWorkflowsTiesAreStable(t *testing.T) {
	runs := []github.WorkflowRun{
		pushRun(".github/workflows/b.yaml", time.Minute),
		pushRun(".github/workflows/a.yml", time.Minute),
	}
	for range 20 { // map order changes between iterations; the result must not
		if got := rankWorkflows(runs); !slices.Equal(got, []string{"a.yml", "b.yaml"}) {
			t.Fatalf("rankWorkflows = %v", got)
		}
	}
	if got := rankWorkflows(nil); len(got) != 0 {
		t.Errorf("no runs: got %v", got)
	}
}
