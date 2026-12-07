package cmd

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/arpitmanitripathi/ci-doctor/analyze"
	"github.com/arpitmanitripathi/ci-doctor/detectors"
)

func TestColumns(t *testing.T) {
	m := time.Minute
	tests := []struct {
		name string
		in   analyze.Timing
		want string
	}{
		{"slower", analyze.Timing{Fast: 5 * m, Slow: 21 * m}, "5m0s\t→ 21m0s\t+16m0s"},
		{"new: did not run in the fast run", analyze.Timing{Slow: 10 * m, New: true}, "–\t→ 10m0s\t+10m0s"},
		{"gone: did not run in the slow run", analyze.Timing{Fast: m, Gone: true}, "1m0s\t→ –\t-1m0s"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := columns(newSlowdown(tt.in)); got != tt.want {
				t.Errorf("columns() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSlowdownsKeepsTheTopChanges(t *testing.T) {
	m := time.Minute
	job := func(name string, delta time.Duration, steps ...analyze.Timing) analyze.JobDiff {
		return analyze.JobDiff{Timing: analyze.Timing{Name: name, Fast: m, Slow: m + delta}, Steps: steps}
	}
	step := func(name string, delta time.Duration) analyze.Timing {
		return analyze.Timing{Name: name, Slow: delta}
	}
	diff := []analyze.JobDiff{ // sorted largest first, as DiffRuns returns it
		job("j1", 9*m, step("s1", 5*m), step("s2", 2*m), step("s3", m), step("s4", m)),
		job("j2", 8*m, step("tiny", 500*time.Millisecond)),
		job("j3", 7*m), job("j4", 6*m), job("j5", 5*m), job("j6", 4*m),
	}
	got := slowdowns(diff)
	if len(got) != maxJobs || got[0].Name != "j1" || got[maxJobs-1].Name != "j5" {
		t.Errorf("jobs = %+v, want the top %d", got, maxJobs)
	}
	if len(got[0].Steps) != maxSteps {
		t.Errorf("steps of j1 = %d, want %d", len(got[0].Steps), maxSteps)
	}
	if len(got[1].Steps) != 0 {
		t.Errorf("a step under 1s should be left out: %+v", got[1].Steps)
	}

	none := slowdowns([]analyze.JobDiff{job("faster", -m)})
	if none == nil || len(none) != 0 {
		t.Errorf("no slower job: got %#v, want an empty, non-nil slice", none)
	}
}

// sampleReport is a regression report as analyzeRuns would build it.
func sampleReport(findings []detectors.Finding, logsChecked bool) report {
	m := time.Minute
	return report{
		Repo: "acme/app", Workflow: "ci.yml", Branch: "main", Runs: 30, Status: statusRegression,
		Median: seconds(12 * m), Fastest: seconds(4 * m), Slowest: seconds(22 * m),
		Regression: &regressionReport{
			Date: "2026-03-05", Before: seconds(5 * m), After: seconds(21*m + 400*time.Millisecond),
			LastFast:  runRef{6, "https://github.com/acme/app/actions/runs/6", strings.Repeat("a", 40)},
			FirstSlow: runRef{7, "https://github.com/acme/app/actions/runs/7", strings.Repeat("b", 40)},
			Jobs: []slowdown{{
				Name: "build", Fast: seconds(4 * m), Slow: seconds(20 * m), Added: seconds(16 * m),
				Steps: []slowdown{{Name: "Build image", Fast: seconds(m), Slow: seconds(17 * m), Added: seconds(16 * m)}},
			}},
			Findings:    findings,
			LogsChecked: logsChecked,
		},
	}
}

var sampleFinding = detectors.Finding{
	Detector: "docker-pin",
	Summary:  "Dockerfile line 1 uses a floating tag: FROM rust:1",
	Evidence: []string{"replace with: FROM rust:1@sha256:abc"},
	Fix:      "Pin the image by digest.",
}

func TestWriteText(t *testing.T) {
	tests := []struct {
		name    string
		r       report
		want    []string // lines that must appear, in this order
		notWant []string
	}{
		{
			name: "regression with a finding",
			r:    sampleReport([]detectors.Finding{sampleFinding}, true),
			want: []string{
				"acme/app · ci.yml · branch main · 30 successful runs",
				"Durations: median 12m0s (fastest 4m0s, slowest 22m0s)",
				"REGRESSION",
				"CI got slower at run #7 (2026-03-05): 5m0s → 21m0s (+16m0s)",
				"Last fast run:  #6      https://github.com/acme/app/actions/runs/6",
				"WHERE the time went (run #6 → #7)",
				"  build          4m0s  → 20m0s  +16m0s",
				"    Build image  1m0s  → 17m0s  +16m0s",
				"WHAT changed",
				"  [docker-pin] Dockerfile line 1 uses a floating tag: FROM rust:1",
				"    - replace with: FROM rust:1@sha256:abc",
				"    Fix: Pin the image by digest.",
			},
			notWant: []string{"No known cause", "left out"},
		},
		{
			name: "no known cause",
			r:    sampleReport([]detectors.Finding{}, true),
			want: []string{
				"WHAT changed",
				"  No known cause found. Compare the two runs:",
				"    fast: https://github.com/acme/app/actions/runs/6",
				"    slow: https://github.com/acme/app/actions/runs/7",
			},
			notWant: []string{"could not run"},
		},
		{
			name: "no known cause, logs not checked",
			r:    sampleReport(nil, false),
			want: []string{"No known cause found, but the checks that read logs could not run"},
		},
		{
			name: "no slower job",
			r: func() report {
				r := sampleReport(nil, true)
				r.Regression.Jobs = nil
				return r
			}(),
			want:    []string{"No job got slower. The time may have gone to waiting for runners."},
			notWant: []string{"do not add up"},
		},
		{
			name:    "no regression, partial runs left out",
			r:       report{Repo: "acme/app", Workflow: "ci.yml", Branch: "main", Runs: 30, Status: statusNoRegression, Median: seconds(time.Minute), PartialRuns: 6},
			want:    []string{"Durations: median 1m0s", "6 runs left out: they skipped jobs most runs ran", "No regression found"},
			notWant: []string{"REGRESSION", "WHAT changed", "That is many"},
		},
		{
			name: "many partial runs",
			r:    report{Repo: "acme/app", Workflow: "ci.yml", Branch: "main", Runs: 30, Status: statusNoRegression, PartialRuns: 11},
			want: []string{"11 runs left out", "That is many: runs of this workflow often do different work"},
		},
		{
			name:    "no runs",
			r:       report{Repo: "acme/app", Workflow: "ci.yml", Branch: "dev", Status: statusNoRuns},
			want:    []string{"branch dev · 0 successful runs", "No successful runs found on this branch."},
			notWant: []string{"Durations"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer // an io.Writer in memory: what would have gone to the terminal
			writeText(&buf, tt.r)
			out := buf.String()

			rest := out
			for _, w := range tt.want {
				i := strings.Index(rest, w)
				if i < 0 {
					t.Fatalf("missing (or out of order) %q in:\n%s", w, out)
				}
				rest = rest[i+len(w):]
			}
			for _, nw := range tt.notWant {
				if strings.Contains(out, nw) {
					t.Errorf("unexpected %q in:\n%s", nw, out)
				}
			}
		})
	}
}

func TestWriteJSON(t *testing.T) {
	var buf bytes.Buffer
	if err := writeJSON(&buf, sampleReport([]detectors.Finding{sampleFinding}, true)); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		`"status": "regression"`,
		`"median_seconds": 720`,
		`"after_seconds": 1260`, // 21m0.4s rounds to whole seconds
		`"commit": "bbbbbbb`,
		`"added_seconds": 960`,
		`"detector": "docker-pin"`,
		`"logs_checked": true`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in:\n%s", want, out)
		}
	}
	for _, notWant := range []string{`"new"`, `"removed"`, `<`, `"Detector"`} {
		if strings.Contains(out, notWant) {
			t.Errorf("unexpected %s in:\n%s", notWant, out)
		}
	}

	// It must be valid JSON that a script can read back.
	var back map[string]any
	if err := json.Unmarshal(buf.Bytes(), &back); err != nil {
		t.Fatalf("not valid JSON: %v", err)
	}
}

func TestWriteJSONShapes(t *testing.T) {
	tests := []struct {
		name string
		r    report
		want string
	}{
		{"no known cause is an empty list, not null", sampleReport([]detectors.Finding{}, true), `"findings": []`},
		{"no regression has no regression object", report{Status: statusNoRegression}, `"status": "no_regression"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := writeJSON(&buf, tt.r); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(buf.String(), tt.want) {
				t.Errorf("missing %s in:\n%s", tt.want, buf.String())
			}
			if tt.r.Regression == nil && strings.Contains(buf.String(), `"regression":`) {
				t.Errorf("regression should be left out:\n%s", buf.String())
			}
		})
	}
}
