package detectors

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arpitmanitripathi/ci-doctor/github"
)

var _ Detector = DockerCache{}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}

func TestParseBuildKit(t *testing.T) {
	layers := parseBuildKit(readLines(t, "testdata/buildkit_slow.txt"))

	var names []string
	for _, l := range layers {
		names = append(names, l.name)
	}
	want := []string{
		"[base 1/4] FROM docker.io/library/rust:1-bookworm@sha256:" + strings.Repeat("b", 64),
		"[base 2/4] RUN apt-get update && apt-get install -y libssl-dev",
		"[base 3/4] RUN cargo install cargo-nextest",
		"[base 4/4] WORKDIR /app",
		"[app 1/2] COPY --from=base /usr/local/cargo/bin/cargo-nextest /usr/local/bin/",
		"[app 2/2] COPY . .",
	}
	// [internal], [auth], "importing cache", "exporting" are not layers, and the
	// repeated FROM header is one layer, not two.
	if !slices.Equal(names, want) {
		t.Fatalf("layers:\n got  %q\n want %q", names, want)
	}

	from := layers[0]
	if from.image != "docker.io/library/rust:1-bookworm" || from.digest != "sha256:"+strings.Repeat("b", 64) {
		t.Errorf("FROM = %q @ %q", from.image, from.digest)
	}
	if from.key != "base FROM docker.io/library/rust:1-bookworm" {
		t.Errorf("FROM key = %q: the digest must not be part of the identity", from.key)
	}
	if cargo := layers[2]; cargo.cached || cargo.duration != 574200*time.Millisecond || cargo.key != "base RUN cargo install cargo-nextest" {
		t.Errorf("cargo layer = %+v, want not cached, 574.2s, key without position", cargo)
	}

	fast := parseBuildKit(readLines(t, "testdata/buildkit_fast.txt"))
	if !fast[2].cached || fast[2].duration != 0 {
		t.Errorf("fast cargo layer = %+v, want cached", fast[2])
	}
}

func TestParseBuildKitEdgeCases(t *testing.T) {
	tests := []struct {
		name  string
		lines []string
		want  []string // keys
	}{
		{"unnamed single stage", []string{"#4 [2/2] RUN make", "#4 DONE 3.0s"}, []string{" RUN make"}},
		{"platforms are different layers", []string{
			"#4 [linux/amd64 build 2/2] RUN make", "#5 [linux/arm64 build 2/2] RUN make",
		}, []string{"linux/amd64 build RUN make", "linux/arm64 build RUN make"}},
		{"numbers restart in a second build", []string{
			"#4 [base 2/2] RUN make", "#4 DONE 3.0s",
			"#4 [base 2/2] RUN make test", "#4 CACHED",
		}, []string{"base RUN make", "base RUN make test"}},
		{"not BuildKit output", []string{"Run docker build .", "#!/bin/sh", "# comment"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := keys(parseBuildKit(tt.lines)); !slices.Equal(got, tt.want) {
				t.Errorf("keys = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestParseBuildKitStatusAfterInternalReuse(t *testing.T) {
	// #4 is first a layer, then reused by an [internal] vertex in a second build.
	// The second "DONE" belongs to the internal vertex, not to the layer.
	layers := parseBuildKit([]string{
		"#4 [base 2/2] RUN make", "#4 CACHED",
		"#4 [internal] load build context", "#4 DONE 9.0s",
	})
	if len(layers) != 1 || !layers[0].cached || layers[0].duration != 0 {
		t.Errorf("layers = %+v, want one cached layer with no duration", layers)
	}
}

// dockerJobs puts a BuildKit log into step 2 ("Build and push") of a job pair.
func dockerJobs(fast, slow []string) JobLogs {
	steps := []github.Step{{Number: 1, Name: "Checkout"}, {Number: 2, Name: "Build and push"}}
	return JobLogs{
		Fast:    github.Job{Name: "image", Steps: steps},
		Slow:    github.Job{Name: "image", Steps: steps},
		FastLog: map[int][]string{2: fast},
		SlowLog: map[int][]string{2: slow},
	}
}

// The origin story: the floating tag rust:1-bookworm moved to a new image, and
// every layer after FROM, including a ~10 minute cargo install, was rebuilt.
func TestDockerCacheBaseImageChanged(t *testing.T) {
	in := Input{Logs: []JobLogs{dockerJobs(
		readLines(t, "testdata/buildkit_fast.txt"),
		readLines(t, "testdata/buildkit_slow.txt"),
	)}}

	got, err := DockerCache{}.Detect(context.Background(), in)
	if err != nil || len(got) != 1 {
		t.Fatalf("got %d findings (err %v), want 1", len(got), err)
	}
	f := got[0]

	// 41.3s + 574.2s + 0s = 10m15.5s, which rounds up to 10m16s.
	if want := `Docker build cache lost in step "Build and push" (job "image"): 3 layers rebuilt, 10m16s of build time`; f.Summary != want {
		t.Errorf("Summary:\n got  %s\n want %s", f.Summary, want)
	}
	wantEvidence := []string{
		"base image docker.io/library/rust:1-bookworm changed: sha256:aaaaaaaaaaaa… → sha256:bbbbbbbbbbbb…",
		"cache broke at: [base 2/4] RUN apt-get update && apt-get install -y libssl-dev",
		"rebuilt: [base 3/4] RUN cargo install cargo-nextest (9m34s)",
		"rebuilt: [base 2/4] RUN apt-get update && apt-get install -y libssl-dev (41s)",
		"rebuilt: [base 4/4] WORKDIR /app (0s)",
	}
	if !slices.Equal(f.Evidence, wantEvidence) {
		t.Errorf("Evidence:\n got  %q\n want %q", f.Evidence, wantEvidence)
	}
	if !strings.Contains(f.Fix, "@sha256:") || !strings.Contains(f.Fix, "Dependabot") {
		t.Errorf("Fix = %q, want the pin-by-digest advice", f.Fix)
	}
}

func TestDockerCacheLostWithoutBaseChange(t *testing.T) {
	fast := []string{
		"#5 [1/3] FROM docker.io/library/node:22@sha256:" + strings.Repeat("c", 64), "#5 DONE 0.0s",
		"#6 [2/3] COPY . .", "#6 CACHED",
		"#7 [3/3] RUN npm ci", "#7 CACHED",
	}
	slow := []string{
		"#5 [1/3] FROM docker.io/library/node:22@sha256:" + strings.Repeat("c", 64), "#5 DONE 0.0s",
		"#6 [2/3] COPY . .", "#6 DONE 0.4s",
		"#7 [3/3] RUN npm ci", "#7 DONE 95.0s",
	}
	got, _ := DockerCache{}.Detect(context.Background(), Input{Logs: []JobLogs{dockerJobs(fast, slow)}})
	if len(got) != 1 {
		t.Fatalf("got %d findings, want 1", len(got))
	}
	f := got[0]
	if strings.Contains(strings.Join(f.Evidence, "\n"), "base image") {
		t.Errorf("same digest must not be reported as a base change: %q", f.Evidence)
	}
	if f.Evidence[0] != "cache broke at: [2/3] COPY . ." {
		t.Errorf("Evidence[0] = %q, want the COPY layer", f.Evidence[0])
	}
	if !strings.Contains(f.Fix, "COPY . .") {
		t.Errorf("Fix = %q, want the copy-order advice", f.Fix)
	}
}

func TestDockerCacheSilentCases(t *testing.T) {
	cachedBuild := []string{"#6 [1/2] FROM docker.io/library/alpine:3@sha256:" + strings.Repeat("d", 64), "#7 [2/2] RUN make", "#7 CACHED"}
	builtBoth := []string{"#7 [2/2] RUN make", "#7 DONE 30.0s"}

	tests := []struct {
		name       string
		fast, slow []string
	}{
		{"cached both times", cachedBuild, cachedBuild},
		{"built both times (no cache in use)", builtBoth, builtBoth},
		{"built before, cached now (improvement)", builtBoth, cachedBuild},
		{"no Docker build in this job", []string{"go test ./..."}, []string{"go test ./..."}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _ := DockerCache{}.Detect(context.Background(), Input{Logs: []JobLogs{dockerJobs(tt.fast, tt.slow)}})
			if len(got) != 0 {
				t.Errorf("want no finding, got %+v", got)
			}
		})
	}
}

func TestShortDigest(t *testing.T) {
	if got := short("sha256:" + strings.Repeat("e", 64)); got != "sha256:eeeeeeeeeeee…" {
		t.Errorf("short = %q", got)
	}
	if got := short("sha256:abc"); got != "sha256:abc" {
		t.Errorf("short of a short value = %q, want unchanged", got)
	}
}
