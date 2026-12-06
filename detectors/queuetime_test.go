package detectors

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/arpitmanitripathi/ci-doctor/github"
)

var t0 = time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)

// queuedJob builds a job that waited waitSecs for a runner, then ran for 5 minutes.
func queuedJob(name string, waitSecs int) github.Job {
	started := t0.Add(time.Duration(waitSecs) * time.Second)
	return github.Job{
		Name:        name,
		Conclusion:  "success",
		CreatedAt:   t0,
		StartedAt:   started,
		CompletedAt: started.Add(5 * time.Minute),
	}
}

func run(jobs ...github.Job) github.WorkflowRun {
	return github.WorkflowRun{Jobs: jobs}
}

// Compile-time check: QueueTime must satisfy Detector. If a method is missing
// or has the wrong signature, this line fails to compile.
var _ Detector = QueueTime{}

func TestQueueTime(t *testing.T) {
	tests := []struct {
		name      string
		fast      github.WorkflowRun
		slow      github.WorkflowRun
		wantFound bool
	}{
		{
			name:      "runners got busy: 10s → 8m",
			fast:      run(queuedJob("build", 10), queuedJob("test", 5)),
			slow:      run(queuedJob("build", 480), queuedJob("test", 300)),
			wantFound: true,
		},
		{
			name:      "same wait",
			fast:      run(queuedJob("build", 10)),
			slow:      run(queuedJob("build", 12)),
			wantFound: false,
		},
		{
			name:      "big ratio, tiny change (5s → 40s)",
			fast:      run(queuedJob("build", 5)),
			slow:      run(queuedJob("build", 40)),
			wantFound: false,
		},
		{
			name:      "big change, small ratio (10m → 12m)",
			fast:      run(queuedJob("build", 600)),
			slow:      run(queuedJob("build", 720)),
			wantFound: false,
		},
		{
			name:      "no wait before (0s → 2m)",
			fast:      run(queuedJob("build", 0)),
			slow:      run(queuedJob("build", 120)),
			wantFound: true,
		},
		{
			name:      "no jobs",
			fast:      run(),
			slow:      run(),
			wantFound: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := QueueTime{}.Detect(context.Background(), Input{Fast: tt.fast, Slow: tt.slow})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if found := len(got) > 0; found != tt.wantFound {
				t.Fatalf("found = %v, want %v (%+v)", found, tt.wantFound, got)
			}
		})
	}
}

func TestQueueTimeFindingContent(t *testing.T) {
	fast := run(queuedJob("build", 10), queuedJob("test", 5), queuedJob("lint", 5), queuedJob("docs", 5))
	slow := run(queuedJob("build", 60), queuedJob("test", 480), queuedJob("lint", 300), queuedJob("docs", 120))

	got, _ := QueueTime{}.Detect(context.Background(), Input{Fast: fast, Slow: slow})
	if len(got) != 1 {
		t.Fatalf("got %d findings, want 1", len(got))
	}
	f := got[0]

	if f.Detector != "queue-time" {
		t.Errorf("Detector = %q, want queue-time", f.Detector)
	}
	if !strings.Contains(f.Summary, "10s → 8m0s") {
		t.Errorf("Summary = %q, want the longest wait 10s → 8m0s", f.Summary)
	}
	want := []string{"test waited 8m0s", "lint waited 5m0s", "docs waited 2m0s"}
	if strings.Join(f.Evidence, "|") != strings.Join(want, "|") {
		t.Errorf("Evidence = %q, want %q (top 3, longest first)", f.Evidence, want)
	}
	if f.Fix == "" {
		t.Error("a finding must say what to do")
	}
	// Sorting for evidence must not reorder the caller's jobs.
	if slow.Jobs[0].Name != "build" {
		t.Errorf("Detect reordered the input jobs")
	}
}

func TestQueueTimeIgnoresSkippedJobsAndClockSkew(t *testing.T) {
	skipped := github.Job{Name: "deploy", Conclusion: "skipped", CreatedAt: t0, StartedAt: t0.Add(time.Hour), CompletedAt: t0.Add(time.Hour)}
	skew := queuedJob("build", 0)
	skew.CreatedAt = t0.Add(2 * time.Second) // created "after" it started

	got, _ := QueueTime{}.Detect(context.Background(), Input{
		Fast: run(queuedJob("build", 5)),
		Slow: run(skew, skipped),
	})
	if len(got) != 0 {
		t.Errorf("skipped job or clock skew caused a finding: %+v", got)
	}
	if w := wait(skew); w != 0 {
		t.Errorf("wait with clock skew = %v, want 0", w)
	}
}

func TestAllDetectorsHaveUniqueNames(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range All() {
		if d.Name() == "" || seen[d.Name()] {
			t.Errorf("detector name %q is empty or repeated", d.Name())
		}
		seen[d.Name()] = true
	}
}
