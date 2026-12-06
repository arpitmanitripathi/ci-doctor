package detectors

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/arpitmanitripathi/ci-doctor/github"
)

var _ Detector = Reruns{}

// history builds runs oldest → newest from a pattern: '.' is a first-attempt
// run, a digit is a run that needed that many attempts, and '|' marks where the
// slowdown starts (the next run is the first slow run).
func history(pattern string) Input {
	var in Input
	n := 0
	for _, c := range pattern {
		if c == '|' {
			in.Slow.RunStartedAt = t0.Add(time.Duration(n) * time.Hour)
			continue
		}
		attempt := 1
		if c != '.' {
			attempt = int(c - '0') // '3' → 3: subtracting the character '0' gives the digit's value
		}
		n++
		in.Runs = append(in.Runs, github.WorkflowRun{
			RunNumber:    n,
			RunAttempt:   attempt,
			RunStartedAt: t0.Add(time.Duration(n-1) * time.Hour),
			HTMLURL:      "https://github.com/acme/app/actions/runs/" + string(rune('0'+n%10)),
		})
	}
	return in
}

func TestReruns(t *testing.T) {
	tests := []struct {
		name      string
		pattern   string
		wantFound bool
	}{
		{"no re-runs", "..........|......", false},
		{"re-runs appear with the slowdown", "..........|.2.2.3", true},
		{"one re-run is not a pattern", "..........|...2..", false},
		{"flaky all along (like a real repo, ~25%)", "2...2...2...|2...2...", false},
		{"flaky before, much more after", "2.........|2222..", true},
		{"high share but only 2 runs after", "..........|22", true},
		{"re-runs only before the slowdown", "2.2.2.2...|......", false},
		{"no runs before (rate 0) still needs 2 re-runs", "|2.....", false},
		{"no runs at all", "|", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Reruns{}.Detect(context.Background(), history(tt.pattern))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if found := len(got) > 0; found != tt.wantFound {
				t.Fatalf("found = %v, want %v (%+v)", found, tt.wantFound, got)
			}
		})
	}
}

func TestRerunsFindingContent(t *testing.T) {
	got, _ := Reruns{}.Detect(context.Background(), history("2.........|.2.3.2.2.2.2"))
	if len(got) != 1 {
		t.Fatalf("got %d findings, want 1", len(got))
	}
	f := got[0]

	if want := "6 of 12 (before: 1 of 10)"; !strings.Contains(f.Summary, want) {
		t.Errorf("Summary = %q, want it to contain %q", f.Summary, want)
	}
	if len(f.Evidence) != rerunMaxEvidence {
		t.Errorf("got %d evidence lines, want %d (capped)", len(f.Evidence), rerunMaxEvidence)
	}
	if want := "#14 needed 3 attempts: "; !strings.HasPrefix(f.Evidence[1], want) {
		t.Errorf("Evidence[1] = %q, want prefix %q", f.Evidence[1], want)
	}
	for _, e := range f.Evidence {
		if !strings.HasSuffix(e, "/attempts/1") {
			t.Errorf("evidence %q should link to the failed first attempt", e)
		}
	}
}

func TestRate(t *testing.T) {
	if r := rate(0, 0); r != 0 {
		t.Errorf("rate(0, 0) = %v, want 0", r)
	}
	if r := rate(1, 4); r != 0.25 {
		t.Errorf("rate(1, 4) = %v, want 0.25", r)
	}
}
