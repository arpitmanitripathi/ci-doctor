package detectors

import (
	"context"
	"strings"
	"testing"

	"github.com/arpitmanitripathi/ci-doctor/github"
)

var _ Detector = RunnerImage{}

// setUpJob returns "Set up job" log lines shaped like real ones. The
// Provisioner block comes first and has its own "Version:" line.
func setUpJob(image, version string) []string {
	return []string{
		"Current runner version: '2.338.2'",
		"##[group]Runner Image Provisioner",
		"Version: 20261111.635",
		"Cloud: Azure",
		"##[endgroup]",
		"##[group]Operating System",
		"Ubuntu",
		"##[endgroup]",
		"##[group]Runner Image",
		"Image: " + image,
		"Version: " + version,
		"Included Software: https://github.com/actions/runner-images/blob/x/Readme.md",
		"Image Release: https://github.com/actions/runner-images/releases/tag/" + image + "%2F" + version,
		"##[endgroup]",
		"Prepare workflow directory",
	}
}

func TestParseRunnerImage(t *testing.T) {
	tests := []struct {
		name  string
		lines []string
		want  runnerImage
		ok    bool
	}{
		{
			name:  "ubuntu, ignoring the Provisioner's Version line",
			lines: setUpJob("ubuntu-26.04", "20261129.15.1"),
			want: runnerImage{"ubuntu-26.04", "20261129.15.1",
				"https://github.com/actions/runner-images/releases/tag/ubuntu-26.04%2F20261129.15.1"},
			ok: true,
		},
		{
			name:  "windows",
			lines: []string{"##[group]Runner Image", "Image: windows-2025-vs2026", "Version: 20261129.326.1", "##[endgroup]"},
			want:  runnerImage{Name: "windows-2025-vs2026", Version: "20261129.326.1"},
			ok:    true,
		},
		{
			name: "release URL that is not GitHub's is dropped",
			lines: []string{"##[group]Runner Image", "Image: macos-26-arm64", "Version: 20261130.0538.1",
				"Image Release: https://evil.example/notes", "##[endgroup]"},
			want: runnerImage{Name: "macos-26-arm64", Version: "20261130.0538.1"},
			ok:   true,
		},
		{
			name:  "self-hosted runner: no block",
			lines: []string{"Current runner version: '2.338.2'", "Runner name: 'build-box-1'", "Prepare workflow directory"},
			ok:    false,
		},
		{
			name:  "only the Provisioner block",
			lines: []string{"##[group]Runner Image Provisioner", "Version: 20261111.635", "##[endgroup]"},
			ok:    false,
		},
		{
			name:  "block without a version",
			lines: []string{"##[group]Runner Image", "Image: ubuntu-26.04", "##[endgroup]"},
			ok:    false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parseRunnerImage(tt.lines)
			if ok != tt.ok || got != tt.want {
				t.Errorf("got %+v, %v; want %+v, %v", got, ok, tt.want, tt.ok)
			}
		})
	}
}

// imageJobs builds a job pair whose "Set up job" step (number 1) prints the given lines.
func imageJobs(name string, fast, slow []string) JobLogs {
	steps := []github.Step{{Number: 2, Name: "Build"}, {Number: 1, Name: "Set up job"}}
	return JobLogs{
		Fast:    github.Job{Name: name, Steps: steps},
		Slow:    github.Job{Name: name, Steps: steps},
		FastLog: map[int][]string{1: fast, 2: {"Version: 9.9.9"}},
		SlowLog: map[int][]string{1: slow, 2: {"Version: 9.9.9"}},
	}
}

func TestRunnerImage(t *testing.T) {
	old := setUpJob("ubuntu-26.04", "20261122.9.1")
	weekly := setUpJob("ubuntu-26.04", "20261129.15.1")
	newOS := setUpJob("ubuntu-28.04", "20261129.1.1")
	selfHosted := []string{"Current runner version: '2.338.2'"}

	tests := []struct {
		name       string
		fast, slow []string
		want       string // Summary prefix, "" for no finding
	}{
		{"same image", old, old, ""},
		{"weekly update", old, weekly, "Runner image updated: ubuntu-26.04 20261122.9.1 → 20261129.15.1"},
		{"OS changed", weekly, newOS, "Runner OS changed: ubuntu-26.04 → ubuntu-28.04"},
		{"self-hosted in one run: cannot compare", old, selfHosted, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _ := RunnerImage{}.Detect(context.Background(), Input{Logs: []JobLogs{imageJobs("build", tt.fast, tt.slow)}})
			if tt.want == "" {
				if len(got) != 0 {
					t.Errorf("want no finding, got %+v", got)
				}
				return
			}
			if len(got) != 1 || !strings.HasPrefix(got[0].Summary, tt.want) {
				t.Fatalf("got %+v, want one finding starting %q", got, tt.want)
			}
			last := got[0].Evidence[len(got[0].Evidence)-1]
			if !strings.HasPrefix(last, "release notes: "+releasePrefix) {
				t.Errorf("last evidence = %q, want the release notes link", last)
			}
		})
	}
}

func TestRunnerImageReportsEachChangeOnce(t *testing.T) {
	old := setUpJob("ubuntu-26.04", "20261122.9.1")
	weekly := setUpJob("ubuntu-26.04", "20261129.15.1")
	in := Input{Logs: []JobLogs{
		imageJobs("build", old, weekly),
		imageJobs("test", old, weekly), // same change on another ubuntu job
		imageJobs("build-mac", setUpJob("macos-26-arm64", "1"), setUpJob("macos-26-arm64", "2")),
	}}

	got, _ := RunnerImage{}.Detect(context.Background(), in)

	if len(got) != 2 {
		t.Errorf("got %d findings, want 2 (one per distinct change): %+v", len(got), got)
	}
}
