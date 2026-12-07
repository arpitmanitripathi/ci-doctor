package analyze

import (
	"slices"
	"testing"
	"time"

	"github.com/arpitmanitripathi/ci-doctor/github"
)

// makeRuns builds runs oldest → newest with the given durations in minutes.
// Run numbers start at 1, and each run starts one hour after the previous one.
// Each run has one job lasting the given time. A duration of 0 means the only job was skipped.
func makeRuns(minutes ...float64) []github.WorkflowRun {
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	runs := make([]github.WorkflowRun, len(minutes))
	for i, m := range minutes {
		began := start.Add(time.Duration(i) * time.Hour)
		job := github.Job{
			Name:        "build",
			Conclusion:  "success",
			StartedAt:   began,
			CompletedAt: began.Add(time.Duration(m * float64(time.Minute))),
		}
		if m == 0 {
			job.Conclusion = "skipped"
		}
		runs[i] = github.WorkflowRun{
			RunNumber:    i + 1,
			RunStartedAt: began,
			Jobs:         []github.Job{job},
		}
	}
	return runs
}

// Real case from a public repository: a run re-run 13 hours after the first
// attempt showed a "13h42m" duration.
func TestReRunsAreIgnored(t *testing.T) {
	runs := makeRuns(10, 10, 10, 10, 10, 10, 10, 10)
	runs[5].RunAttempt = 2
	runs[5].Jobs[0].CompletedAt = runs[5].Jobs[0].StartedAt.Add(13 * time.Hour)

	if s := Summarize(runs); s.Max != 10*time.Minute {
		t.Errorf("slowest = %v, want 10m (re-runs must be ignored)", s.Max)
	}
	if _, found := FindRegression(runs); found {
		t.Error("a re-run caused a false regression")
	}
}

func TestRunsWhereEveryJobWasSkippedAreIgnored(t *testing.T) {
	// The zeros would make the baseline median 0 and turn every real run into a "regression".
	reg, found := FindRegression(makeRuns(10, 0, 10, 0, 10, 0, 10, 10, 10, 10, 10))
	if found {
		t.Errorf("skipped runs caused a false regression: %+v", reg)
	}
	if s := Summarize(makeRuns(0, 8, 0, 6, 10)); s.Min != 6*time.Minute {
		t.Errorf("fastest = %v, want 6m (skipped runs must not count as 0s)", s.Min)
	}
}

func TestFindRegression(t *testing.T) {
	tests := []struct {
		name         string
		minutes      []float64
		wantFound    bool
		wantSlow     int     // run number of the first slow run
		wantFast     int     // run number of the last fast run
		wantBaseline float64 // minutes
	}{
		{
			name:      "too few runs to judge",
			minutes:   []float64{10, 10, 10, 30, 30, 30},
			wantFound: false,
		},
		{
			name:      "stable but noisy (like real CI)",
			minutes:   []float64{8.4, 5.7, 6.0, 6.6, 7.4, 7.2, 8.5, 9.4, 8.0, 7.2, 8.4, 6.9, 7.5},
			wantFound: false,
		},
		{
			name:         "clear jump that stays (11 → 27 min)",
			minutes:      []float64{11, 10, 11, 11, 10, 11, 27, 26, 27, 27},
			wantFound:    true,
			wantSlow:     7,
			wantFast:     6,
			wantBaseline: 11,
		},
		{
			name:      "one-off spike",
			minutes:   []float64{10, 10, 10, 10, 10, 25, 10, 10, 10},
			wantFound: false,
		},
		{
			name:      "slow for only two runs, then recovered",
			minutes:   []float64{10, 10, 10, 10, 10, 25, 25, 10, 10},
			wantFound: false,
		},
		{
			name:      "jump in the newest runs is not confirmed yet",
			minutes:   []float64{10, 10, 10, 10, 10, 10, 25, 25},
			wantFound: false,
		},
		{
			name:      "big ratio but tiny absolute change (1m → 1m50s)",
			minutes:   []float64{1, 1, 1, 1, 1, 1.8, 1.8, 1.8},
			wantFound: false,
		},
		{
			name:      "big absolute but small ratio (60m → 70m)",
			minutes:   []float64{60, 60, 60, 60, 60, 70, 70, 70},
			wantFound: false,
		},
		{
			name:         "one outlier in the baseline does not hide a jump",
			minutes:      []float64{10, 40, 10, 10, 10, 25, 25, 25},
			wantFound:    true,
			wantSlow:     6,
			wantFast:     5,
			wantBaseline: 10,
		},
		{
			name:      "regression that has already recovered is not reported",
			minutes:   []float64{10, 10, 10, 10, 10, 25, 25, 25, 25, 10, 10, 10},
			wantFound: false,
		},
		{
			// Real durations from a public repository: CI that swings between 5 and
			// 10 minutes. Three slow-ish runs in a row passed the first three rules,
			// then CI was normal again. This was a false positive before rule 4.
			name: "noise: three slow-ish runs in a row on noisy CI",
			minutes: []float64{
				6.8, 15.3, 5.8, 9.6, 5.7, 6.4, // baseline median 6m25s (one 15m spike)
				10.0, 8.7, 10.4, // passed rules 1-3 by chance
				7.3, 7.4, 9.4, 8.5, 6.2, 7.2, 5.7, 7.5, 7.4, 7.9, 7.4, 9.5, 6.0,
				7.9, 7.0, 6.4, 6.8, 6.3, 8.8, 9.9, 6.5, 7.3, 6.5, 5.9, 5.7, 8.3,
			},
			wantFound: false,
		},
		{
			name: "fixed, then slow again: report the most recent jump",
			minutes: []float64{
				10, 10, 10, 10, 10, 25, 25, 25, 25, // first regression (runs 6-9)
				10, 10, 10, 10, 10, // fixed
				30, 30, 30, // second regression (runs 15-17)
			},
			wantFound:    true,
			wantSlow:     15,
			wantFast:     14,
			wantBaseline: 10,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg, found := FindRegression(makeRuns(tt.minutes...))

			if found != tt.wantFound {
				t.Fatalf("found = %v, want %v (regression: %+v)", found, tt.wantFound, reg)
			}
			if !found {
				return
			}
			if reg.Slow.RunNumber != tt.wantSlow {
				t.Errorf("first slow run = #%d, want #%d", reg.Slow.RunNumber, tt.wantSlow)
			}
			if reg.Fast.RunNumber != tt.wantFast {
				t.Errorf("last fast run = #%d, want #%d", reg.Fast.RunNumber, tt.wantFast)
			}
			if want := time.Duration(tt.wantBaseline * float64(time.Minute)); reg.Baseline != want {
				t.Errorf("baseline = %v, want %v", reg.Baseline, want)
			}
		})
	}
}

func TestFindRegressionIgnoresInputOrder(t *testing.T) {
	runs := makeRuns(11, 10, 11, 11, 10, 11, 27, 26, 27, 27)

	// The GitHub API returns newest first; the result must not depend on order.
	newestFirst := slices.Clone(runs)
	slices.Reverse(newestFirst)

	reg, found := FindRegression(newestFirst)
	if !found || reg.Slow.RunNumber != 7 {
		t.Fatalf("newest-first input: found=%v slow=#%d, want found=true slow=#7", found, reg.Slow.RunNumber)
	}

	// And it must not reorder the caller's slice.
	if newestFirst[0].RunNumber != 10 {
		t.Errorf("FindRegression modified its input: first element is #%d, want #10", newestFirst[0].RunNumber)
	}
}

func TestRegressionIncrease(t *testing.T) {
	reg, found := FindRegression(makeRuns(11, 11, 11, 11, 11, 27, 27, 27))
	if !found {
		t.Fatal("expected a regression")
	}
	if got, want := reg.Increase(), 16*time.Minute; got != want {
		t.Errorf("increase = %v, want %v", got, want)
	}
}

func TestMedian(t *testing.T) {
	m := time.Minute
	tests := []struct {
		name string
		in   []time.Duration
		want time.Duration
	}{
		{"empty", nil, 0},
		{"one", []time.Duration{5 * m}, 5 * m},
		{"odd count, unsorted", []time.Duration{9 * m, 1 * m, 5 * m}, 5 * m},
		{"even count averages the middle two", []time.Duration{1 * m, 2 * m, 3 * m, 4 * m}, 150 * time.Second},
		{"outlier does not move it", []time.Duration{10 * m, 10 * m, 10 * m, 10 * m, 40 * m}, 10 * m},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := slices.Clone(tt.in)
			if got := Median(tt.in); got != tt.want {
				t.Errorf("median = %v, want %v", got, tt.want)
			}
			if !slices.Equal(in, tt.in) {
				t.Errorf("median modified its input")
			}
		})
	}
}

func TestSummarize(t *testing.T) {
	s := Summarize(makeRuns(8, 6, 10, 7, 9))
	if s.Median != 8*time.Minute || s.Min != 6*time.Minute || s.Max != 10*time.Minute {
		t.Errorf("summary = %+v, want median 8m, min 6m, max 10m", s)
	}
	if (Summarize(nil) != Summary{}) {
		t.Errorf("summary of no runs should be zero")
	}
}

// withJobs gives run r n jobs that ran (splitting its time) and skipped skipped jobs.
func withJobs(r github.WorkflowRun, n, skipped int) github.WorkflowRun {
	job := r.Jobs[0]
	r.Jobs = nil
	for range n {
		r.Jobs = append(r.Jobs, job)
	}
	for range skipped {
		r.Jobs = append(r.Jobs, github.Job{Name: "skipped", Conclusion: "skipped"})
	}
	return r
}

// Real case from a public repository: a path filter skipped the tests on
// docs-only commits. Five such runs in a row made the next full run look like
// a regression, though CI had only gone back to normal.
func TestPartialRunsAreIgnored(t *testing.T) {
	runs := makeRuns(5, 5, 5, 1, 5, 5, 1, 1, 1, 1, 1, 5, 5, 5, 5, 5)
	for i, r := range runs {
		if r.Duration() == time.Minute {
			runs[i] = withJobs(r, 3, 1) // tests skipped
		} else {
			runs[i] = withJobs(r, 9, 1) // a job skipped in every run, e.g. "on failure"
		}
	}
	if reg, found := FindRegression(runs); found {
		t.Errorf("partial runs caused a false regression: #%d", reg.Slow.RunNumber)
	}
	if s := Summarize(runs); s.Partial != 6 || s.Min != 5*time.Minute {
		t.Errorf("Summarize = %+v, want 6 partial runs left out and fastest 5m", s)
	}
}

func TestRunsWithChangedJobsAreKept(t *testing.T) {
	tests := []struct {
		name      string
		after     func(github.WorkflowRun) github.WorkflowRun
		wantFound bool
	}{
		// Someone added jobs (e.g. a new OS in the matrix) and CI got slower:
		// that must still be found.
		{"jobs added", func(r github.WorkflowRun) github.WorkflowRun { return withJobs(r, 6, 0) }, true},
		// Fewer jobs but none skipped: they were removed from the workflow, a real change.
		{"jobs removed", func(r github.WorkflowRun) github.WorkflowRun { return withJobs(r, 2, 0) }, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runs := makeRuns(10, 10, 10, 10, 10, 10, 20, 20, 20, 20, 20, 20, 20, 20)
			for i := range runs {
				if i < 6 {
					runs[i] = withJobs(runs[i], 4, 0)
				} else {
					runs[i] = tt.after(runs[i])
				}
			}
			if _, found := FindRegression(runs); found != tt.wantFound {
				t.Errorf("found = %v, want %v", found, tt.wantFound)
			}
			if s := Summarize(runs); s.Partial != 0 {
				t.Errorf("%d runs left out as partial, want 0", s.Partial)
			}
		})
	}
}

func TestUsualJobCountPrefersMoreJobsOnATie(t *testing.T) {
	runs := makeRuns(1, 1, 1, 1)
	runs[0], runs[1] = withJobs(runs[0], 3, 0), withJobs(runs[1], 3, 0)
	runs[2], runs[3] = withJobs(runs[2], 9, 0), withJobs(runs[3], 9, 0)
	if got := usualJobCount(runs); got != 9 {
		t.Errorf("usualJobCount = %d, want 9", got)
	}
	slices.Reverse(runs) // the answer must not depend on the order of runs
	if got := usualJobCount(runs); got != 9 {
		t.Errorf("reversed: usualJobCount = %d, want 9", got)
	}
}
