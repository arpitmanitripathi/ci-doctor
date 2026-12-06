package detectors

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/arpitmanitripathi/ci-doctor/github"
)

var _ Detector = DockerPin{}

const multiStage = `# syntax=docker/dockerfile:1
ARG RUST_VERSION=1
ARG DISTROLESS="gcr.io/distroless/cc"

FROM --platform=$BUILDPLATFORM rust:${RUST_VERSION}-bookworm AS base
ARG STAGE_ONLY=ignored
RUN apt-get update && \
    apt-get install -y libssl-dev

FROM base AS builder
RUN cargo install cargo-nextest

from ${DISTROLESS}@sha256:` + "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc" + ` AS runtime
COPY --from=builder /usr/local/cargo/bin/cargo-nextest /bin/

FROM \
    node:22
FROM scratch
FROM ${UNKNOWN_IMAGE}
FROM ${STAGE_ONLY}
`

func TestParseFroms(t *testing.T) {
	got := parseFroms(multiStage)

	want := []fromInstr{
		{line: 5, image: "rust:1-bookworm"},
		{line: 10, image: ""}, // an earlier stage, not an image
		{line: 13, image: "gcr.io/distroless/cc@sha256:" + strings.Repeat("c", 64), pinned: true},
		{line: 16, image: "node:22"}, // continuation: starts on line 16
		{line: 18, image: ""},        // scratch
		{line: 19, image: ""},        // variable without a value
		{line: 20, image: ""},        // ARG declared inside a stage cannot be used in FROM
	}
	if len(got) != len(want) {
		t.Fatalf("got %d FROM lines, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		g := got[i]
		if g.line != w.line || g.image != w.image || g.pinned != w.pinned {
			t.Errorf("FROM %d = line %d %q pinned=%v; want line %d %q pinned=%v",
				i, g.line, g.image, g.pinned, w.line, w.image, w.pinned)
		}
	}
	if got[3].text != "FROM node:22" {
		t.Errorf("continuation text = %q, want the lines joined", got[3].text)
	}
}

func TestSubstitute(t *testing.T) {
	args := map[string]string{"V": "1", "EMPTY": ""}
	tests := []struct {
		in, want string
		ok       bool
	}{
		{"rust:$V", "rust:1", true},
		{"rust:${V}-slim", "rust:1-slim", true},
		{"rust:${MISSING:-2}", "rust:2", true},
		{"rust:${EMPTY:-3}", "rust:3", true},
		{"rust:${MISSING}", "rust:${MISSING}", false},
		{"rust:1", "rust:1", true},
	}
	for _, tt := range tests {
		got, ok := substitute(tt.in, args)
		if got != tt.want || ok != tt.ok {
			t.Errorf("substitute(%q) = %q, %v; want %q, %v", tt.in, got, ok, tt.want, tt.ok)
		}
	}
}

func TestNormalizeImage(t *testing.T) {
	tests := map[string]string{
		"rust:1-bookworm":                   "docker.io/library/rust:1-bookworm",
		"rust":                              "docker.io/library/rust:latest",
		"bitnami/redis:7":                   "docker.io/bitnami/redis:7",
		"docker.io/library/rust:1-bookworm": "docker.io/library/rust:1-bookworm",
		"ghcr.io/acme/tool":                 "ghcr.io/acme/tool:latest",
		"localhost:5000/name/app":           "localhost:5000/name/app:latest",
		"localhost/app:1":                   "localhost/app:1",
		"rust:1@sha256:abc":                 "docker.io/library/rust:1",
	}
	for in, want := range tests {
		if got := normalizeImage(in); got != want {
			t.Errorf("normalizeImage(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDockerfilePath(t *testing.T) {
	tests := []struct {
		name  string
		lines []string
		want  string // "" means not ok
	}{
		{"file input (real format)", []string{
			"##[group]Run docker/build-push-action@v6", "with:",
			"  context: ./test", "  file: ./test/multi.Dockerfile", "  push: true", "env:",
			"#1 [internal] load build definition from multi.Dockerfile",
		}, "test/multi.Dockerfile"},
		{"context input plus BuildKit's file name", []string{
			"with:", "  context: ./backend", "  push: true",
			"#1 [internal] load build definition from Dockerfile",
		}, "backend/Dockerfile"},
		{"docker build -f flag", []string{
			"##[group]Run docker build -f docker/app.Dockerfile -t app .",
			"#1 [internal] load build definition from app.Dockerfile",
		}, "docker/app.Dockerfile"},
		{"--file= flag", []string{"##[group]Run docker buildx build --file=ci/Dockerfile ."}, "ci/Dockerfile"},
		{"nothing known: repository root", []string{"#1 [internal] load build definition from Dockerfile"}, "Dockerfile"},
		{"expression not expanded in the log", []string{"with:", "  file: ${{ matrix.file }}"}, ""},
		{"path escapes the repository", []string{"with:", "  file: ../../etc/passwd"}, ""},
		{"remote context", []string{"with:", "  context: https://github.com/acme/app.git#main"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := dockerfilePath(tt.lines)
			if ok != (tt.want != "") || got != tt.want {
				t.Errorf("got %q, %v; want %q", got, ok, tt.want)
			}
		})
	}
}

// fakeFiles is a FileFetcher that serves files from a map, keyed by path.
type fakeFiles struct {
	files    map[string]string
	requests []string
}

func (f *fakeFiles) FileContent(ctx context.Context, repo, path, ref string) ([]byte, error) {
	f.requests = append(f.requests, repo+" "+path+" "+ref)
	content, ok := f.files[path]
	if !ok {
		return nil, github.ErrNotFound
	}
	return []byte(content), nil
}

// pinInput is the origin story as detector input: run #6 fast, run #7 slow,
// rust:1-bookworm moved from digest a… to b…, and the build used Dockerfile.
func pinInput(t *testing.T, files FileFetcher) Input {
	fast := readLines(t, "testdata/buildkit_fast.txt")
	slow := append([]string{"with:", "  context: .", "  push: true"}, readLines(t, "testdata/buildkit_slow.txt")...)
	in := Input{Repo: "acme/app", Logs: []JobLogs{dockerJobs(fast, slow)}, Files: files}
	in.Fast.RunNumber, in.Slow.RunNumber = 6, 7
	in.Slow.HeadSHA = "7777777777777777777777777777777777777777"
	return in
}

func TestDockerPin(t *testing.T) {
	files := &fakeFiles{files: map[string]string{"Dockerfile": multiStage}}

	got, err := DockerPin{}.Detect(context.Background(), pinInput(t, files))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"acme/app Dockerfile 7777777777777777777777777777777777777777"}; strings.Join(files.requests, "|") != want[0] {
		t.Errorf("requests = %q, want %q (the slow run's commit)", files.requests, want)
	}
	if len(got) != 1 {
		t.Fatalf("got %d findings, want 1 (only the FROM whose tag moved): %+v", len(got), got)
	}
	f := got[0]
	if want := "Dockerfile line 5 uses a floating tag: FROM --platform=$BUILDPLATFORM rust:${RUST_VERSION}-bookworm AS base"; f.Summary != want {
		t.Errorf("Summary:\n got  %s\n want %s", f.Summary, want)
	}
	if !strings.Contains(f.Evidence[0], "sha256:aaaaaaaaaaaa… in run #6 and sha256:bbbbbbbbbbbb… in run #7") {
		t.Errorf("Evidence[0] = %q", f.Evidence[0])
	}
}

func TestDockerPinSilentOrError(t *testing.T) {
	pinned := strings.Replace(multiStage, "rust:${RUST_VERSION}-bookworm AS base",
		"rust:${RUST_VERSION}-bookworm@sha256:"+strings.Repeat("b", 64)+" AS base", 1)

	t.Run("already pinned", func(t *testing.T) {
		got, err := DockerPin{}.Detect(context.Background(), pinInput(t, &fakeFiles{files: map[string]string{"Dockerfile": pinned}}))
		if err != nil || len(got) != 0 {
			t.Errorf("got %v, %v; want silence", got, err)
		}
	})
	t.Run("no base image changed", func(t *testing.T) {
		files := &fakeFiles{files: map[string]string{"Dockerfile": multiStage}}
		in := pinInput(t, files)
		in.Logs[0].SlowLog = in.Logs[0].FastLog
		got, err := DockerPin{}.Detect(context.Background(), in)
		if err != nil || len(got) != 0 || len(files.requests) != 0 {
			t.Errorf("got %v, %v, %d requests; want silence and no request", got, err, len(files.requests))
		}
	})
	t.Run("Dockerfile not found", func(t *testing.T) {
		_, err := DockerPin{}.Detect(context.Background(), pinInput(t, &fakeFiles{}))
		if !errors.Is(err, github.ErrNotFound) {
			t.Errorf("err = %v, want ErrNotFound so the user is told why the check did not run", err)
		}
	})
	t.Run("no file access", func(t *testing.T) {
		got, err := DockerPin{}.Detect(context.Background(), pinInput(t, nil))
		if err != nil || len(got) != 0 {
			t.Errorf("got %v, %v; want silence", got, err)
		}
	})
}

// Shape seen in a large real Dockerfile: a global ARG whose default is a stage
// name, so "FROM ${GO_IMAGE}" is a stage, not an image.
func TestParseFromsVariableNamingAStage(t *testing.T) {
	got := parseFroms("ARG GO_IMAGE=go-builder-base\n" +
		"FROM golang:1.27-alpine AS go-builder-base\n" +
		"FROM ${GO_IMAGE} AS go-builder\n")
	if len(got) != 2 || got[0].image != "golang:1.27-alpine" || got[1].image != "" {
		t.Errorf("got %+v, want the golang image and then a stage reference", got)
	}
}

// fakeRegistry is a DigestResolver with a fixed answer.
type fakeRegistry struct {
	digest string
	err    error
	asked  []string
}

func (f *fakeRegistry) Digest(ctx context.Context, image string) (string, error) {
	f.asked = append(f.asked, image)
	return f.digest, f.err
}

func TestDockerPinSuggestsPinnedLine(t *testing.T) {
	current := "sha256:" + strings.Repeat("d", 64)
	slowDigest := "sha256:" + strings.Repeat("b", 64)
	line := "FROM --platform=$BUILDPLATFORM rust:${RUST_VERSION}-bookworm"

	tests := []struct {
		name       string
		registry   DigestResolver
		wantDigest string
		wantSource string
	}{
		{"current digest from the registry", &fakeRegistry{digest: current}, current, "what the tag points to now"},
		{"registry failed: digest from the slow run", &fakeRegistry{err: errors.New("timeout")}, slowDigest, "run #7 (registry lookup failed: timeout)"},
		{"registry turned off", nil, slowDigest, "run #7 (registry lookup turned off)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := pinInput(t, &fakeFiles{files: map[string]string{"Dockerfile": multiStage}})
			in.Registry = tt.registry

			got, err := DockerPin{}.Detect(context.Background(), in)
			if err != nil || len(got) != 1 {
				t.Fatalf("got %v, %v", got, err)
			}
			ev := got[0].Evidence
			want := "replace with: " + line + "@" + tt.wantDigest + " AS base"
			if ev[2] != want {
				t.Errorf("suggestion:\n got  %s\n want %s", ev[2], want)
			}
			if !strings.Contains(ev[3], tt.wantSource) {
				t.Errorf("source = %q, want it to mention %q", ev[3], tt.wantSource)
			}
		})
	}

	reg := &fakeRegistry{digest: current}
	in := pinInput(t, &fakeFiles{files: map[string]string{"Dockerfile": multiStage}})
	in.Registry = reg
	DockerPin{}.Detect(context.Background(), in)
	if len(reg.asked) != 1 || reg.asked[0] != "docker.io/library/rust:1-bookworm" {
		t.Errorf("registry asked for %q, want the full image name with the ARG resolved", reg.asked)
	}
}

func TestPinnedTextKeepsTheLineAsWritten(t *testing.T) {
	d := "sha256:" + strings.Repeat("e", 64)
	tests := map[string]string{
		"FROM rust:1":                          "FROM rust:1@" + d,
		"from node:22 as build":                "from node:22@" + d + " as build",
		"FROM --platform=linux/amd64 alpine:3": "FROM --platform=linux/amd64 alpine:3@" + d,
	}
	for in, want := range tests {
		f := parseFroms(in)[0]
		before := f.parts[f.imageAt]
		if got := f.pinnedText(d); got != want {
			t.Errorf("pinnedText(%q) = %q, want %q", in, got, want)
		}
		if f.parts[f.imageAt] != before {
			t.Errorf("pinnedText modified the parsed instruction: %q", f.parts[f.imageAt])
		}
	}
}

func TestPrintableStripsTerminalEscapes(t *testing.T) {
	evil := "FROM rust:1\x1b]0;pwned\x07\x1b[2J AS base"
	if got := quote(evil); strings.ContainsAny(got, "\x1b\x07") {
		t.Errorf("quote kept control characters: %q", got)
	}
	if got := printable("a\tb\r\nc"); got != "a\tbc" {
		t.Errorf("printable = %q, want tabs kept and other control characters removed", got)
	}
}
