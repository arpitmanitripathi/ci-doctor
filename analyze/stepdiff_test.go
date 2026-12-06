package analyze

import (
	"slices"
	"testing"
	"time"

	"github.com/arpitmanitripathi/ci-doctor/github"
)

var t0 = time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)

// step builds a step that ran for the given number of seconds.
func step(name string, secs int) github.Step {
	return github.Step{
		Name:        name,
		Conclusion:  "success",
		StartedAt:   t0,
		CompletedAt: t0.Add(time.Duration(secs) * time.Second),
	}
}

// job builds a job whose duration is the sum of its steps.
func job(name string, steps ...github.Step) github.Job {
	var total time.Duration
	for _, s := range steps {
		total += s.Duration()
	}
	return github.Job{
		Name:        name,
		Conclusion:  "success",
		StartedAt:   t0,
		CompletedAt: t0.Add(total),
		Steps:       steps,
	}
}

func skippedJob(name string) github.Job {
	return github.Job{Name: name, Conclusion: "skipped", StartedAt: t0, CompletedAt: t0}
}

func runWith(jobs ...github.Job) github.WorkflowRun {
	return github.WorkflowRun{Jobs: jobs}
}

func names(ts []Timing) []string {
	var out []string
	for _, t := range ts {
		out = append(out, t.Name)
	}
	return out
}

// The origin story, in miniature: one Docker build step lost its cache.
func TestDiffRunsFindsTheSlowStep(t *testing.T) {
	fast := runWith(
		job("build", step("Checkout", 5), step("Build image", 300), step("Push image", 20)),
		job("test", step("Checkout", 5), step("Run tests", 240)),
	)
	slow := runWith(
		job("build", step("Checkout", 6), step("Build image", 1260), step("Push image", 22)),
		job("test", step("Checkout", 5), step("Run tests", 250)),
	)

	diff := DiffRuns(fast, slow)

	if len(diff) != 2 {
		t.Fatalf("got %d jobs, want 2", len(diff))
	}
	top := diff[0]
	if top.Name != "build" || top.Delta() != 963*time.Second {
		t.Errorf("top job = %s %v, want build 16m3s", top.Name, top.Delta())
	}
	if got, want := names(top.Steps), []string{"Build image", "Push image", "Checkout"}; !slices.Equal(got, want) {
		t.Errorf("step order = %v, want %v (largest delta first)", got, want)
	}
	if s := top.Steps[0]; s.Fast != 5*time.Minute || s.Slow != 21*time.Minute {
		t.Errorf("Build image = %v → %v, want 5m → 21m", s.Fast, s.Slow)
	}
	if top.FastJob.Name != "build" || top.SlowJob.Name != "build" || len(top.SlowJob.Steps) != 3 {
		t.Errorf("JobDiff must carry both jobs: fast %q, slow %q", top.FastJob.Name, top.SlowJob.Name)
	}
}

func TestDiffRunsNewAndGoneJobs(t *testing.T) {
	fast := runWith(
		job("test", step("Run tests", 60)),
		job("lint", step("Run lint", 30)),
	)
	slow := runWith(
		job("test", step("Run tests", 60)),
		job("e2e", step("Run e2e", 600)), // a whole new job: the real cause
	)

	diff := DiffRuns(fast, slow)

	byName := map[string]JobDiff{}
	for _, d := range diff {
		byName[d.Name] = d
	}
	if e2e := byName["e2e"]; !e2e.New || e2e.Gone || e2e.Fast != 0 || e2e.Slow != 10*time.Minute {
		t.Errorf("e2e = %+v, want New, 0 → 10m", e2e.Timing)
	}
	if lint := byName["lint"]; !lint.Gone || lint.New || lint.Slow != 0 {
		t.Errorf("lint = %+v, want Gone, 30s → 0", lint.Timing)
	}
	if test := byName["test"]; test.New || test.Gone || test.Delta() != 0 {
		t.Errorf("test = %+v, want matched and unchanged", test.Timing)
	}
	if diff[0].Name != "e2e" || diff[len(diff)-1].Name != "lint" {
		t.Errorf("order = %v, want e2e first and lint (got faster) last", diff)
	}
}

func TestDiffRunsSkippedJobCountsAsNotRun(t *testing.T) {
	fast := runWith(job("build", step("Build", 60)), skippedJob("deploy"))
	slow := runWith(job("build", step("Build", 60)), job("deploy", step("Deploy", 300)))

	diff := DiffRuns(fast, slow)

	if diff[0].Name != "deploy" || !diff[0].New {
		t.Errorf("deploy = %+v, want New (it was skipped in the fast run)", diff[0].Timing)
	}
}

func TestDiffRunsRepeatedStepNames(t *testing.T) {
	// Two steps share a name. The second one got slow; the first did not.
	fast := runWith(job("build", step("Run npm ci", 30), step("Build", 60), step("Run npm ci", 30)))
	slow := runWith(job("build", step("Run npm ci", 30), step("Build", 60), step("Run npm ci", 400)))

	steps := DiffRuns(fast, slow)[0].Steps

	if len(steps) != 3 {
		t.Fatalf("got %d steps, want 3 (repeated names must not merge)", len(steps))
	}
	if s := steps[0]; s.Name != "Run npm ci" || s.Fast != 30*time.Second || s.Slow != 400*time.Second {
		t.Errorf("top step = %+v, want the second Run npm ci, 30s → 6m40s", s)
	}
	for _, s := range steps {
		if s.New || s.Gone {
			t.Errorf("step %q marked New/Gone, but every step exists in both runs", s.Name)
		}
	}
}

func TestDiffRunsTiesKeepTheSlowRunOrder(t *testing.T) {
	fast := runWith(job("a", step("x", 10)), job("b", step("x", 10)), job("c", step("x", 10)))
	slow := runWith(job("a", step("x", 10)), job("b", step("x", 10)), job("c", step("x", 10)))

	// Run it many times: if the order came from a map, it would change between runs.
	for range 20 {
		var got []string
		for _, d := range DiffRuns(fast, slow) {
			got = append(got, d.Name)
		}
		if want := []string{"a", "b", "c"}; !slices.Equal(got, want) {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}

func TestDiffRunsWithoutJobs(t *testing.T) {
	if diff := DiffRuns(github.WorkflowRun{}, github.WorkflowRun{}); len(diff) != 0 {
		t.Errorf("got %v, want no jobs", diff)
	}
}

func TestOccurrenceKeys(t *testing.T) {
	got := occurrenceKeys([]string{"a", "b", "a", "a"})
	want := []string{"a#1", "b#1", "a#2", "a#3"}
	if !slices.Equal(got, want) {
		t.Errorf("occurrenceKeys = %v, want %v", got, want)
	}
}
