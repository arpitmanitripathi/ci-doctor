package detectors

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/arpitmanitripathi/ci-doctor/github"
)

// FileFetcher reads a file from the repository at a commit. *github.Client
// implements it; tests use a fake. Accepting an interface instead of the
// concrete client keeps detectors testable without a network.
type FileFetcher interface {
	FileContent(ctx context.Context, repo, path, ref string) ([]byte, error)
}

// DigestResolver looks up the digest an image tag points to now.
// *registry.Client implements it.
type DigestResolver interface {
	Digest(ctx context.Context, image string) (string, error)
}

// fromInstr is one FROM instruction in a Dockerfile.
type fromInstr struct {
	line    int      // 1-based line number where the instruction starts
	text    string   // the instruction as written (continuation lines joined)
	parts   []string // the words of text; parts[imageAt] is the image as written
	imageAt int
	image   string // the image after ARG substitution; "" if not an image (scratch, a stage) or unresolved
	pinned  bool   // the image has an @sha256: digest
}

var argRef = regexp.MustCompile(`\$\{(\w+)(?::-([^}]*))?\}|\$(\w+)`)

// parseFroms returns the FROM instructions of a Dockerfile.
//
// Handled: line continuations ("\" at the end), comments, flags such as
// --platform, "AS name", FROM lines that name an earlier stage, "scratch", and
// variables from ARG instructions before the first FROM (the only ARGs a FROM
// line can use). Build arguments passed by the workflow are not known, so the
// ARG default is used.
func parseFroms(dockerfile string) []fromInstr {
	var froms []fromInstr
	args := make(map[string]string)
	stages := make(map[string]bool)

	for _, ins := range instructions(dockerfile) {
		keyword, rest, _ := strings.Cut(ins.text, " ")
		switch strings.ToUpper(keyword) {
		case "ARG":
			if len(froms) > 0 {
				continue // an ARG inside a stage cannot be used in FROM lines
			}
			name, value, _ := strings.Cut(strings.TrimSpace(rest), "=")
			args[name] = strings.Trim(value, `"'`)

		case "FROM":
			f := fromInstr{line: ins.line, text: ins.text, parts: strings.Fields(ins.text)}
			f.imageAt = 1
			for f.imageAt < len(f.parts) && strings.HasPrefix(f.parts[f.imageAt], "--") {
				f.imageAt++ // --platform=... and other flags
			}
			if f.imageAt == len(f.parts) {
				continue
			}
			fields := f.parts[f.imageAt:]
			ref, ok := substitute(fields[0], args)
			if len(fields) >= 3 && strings.EqualFold(fields[1], "AS") {
				stages[strings.ToLower(fields[2])] = true
			}
			if ok && strings.ToLower(ref) != "scratch" && !stages[strings.ToLower(ref)] {
				f.image = ref
				f.pinned = strings.Contains(ref, "@sha256:")
			}
			froms = append(froms, f)
		}
	}
	return froms
}

// pinnedText returns the instruction with digest added to the image, keeping
// everything else as written: "FROM rust:1 AS base" → "FROM rust:1@sha256:… AS base".
func (f fromInstr) pinnedText(digest string) string {
	parts := slices.Clone(f.parts) // do not modify f's slice
	parts[f.imageAt] += "@" + digest
	return strings.Join(parts, " ")
}

// instruction is one Dockerfile instruction, with continuation lines joined.
type instruction struct {
	line int
	text string
}

func instructions(dockerfile string) []instruction {
	var out []instruction
	var cur strings.Builder // efficient string building, like Java's StringBuilder
	start := 0
	for i, raw := range strings.Split(dockerfile, "\n") {
		line := strings.TrimSpace(strings.TrimRight(raw, "\r"))
		if cur.Len() == 0 && (line == "" || strings.HasPrefix(line, "#")) {
			continue // blank line or comment between instructions
		}
		if cur.Len() == 0 {
			start = i + 1
		}
		if body, more := strings.CutSuffix(line, "\\"); more {
			cur.WriteString(strings.TrimSpace(body) + " ")
			continue
		}
		cur.WriteString(line)
		out = append(out, instruction{line: start, text: strings.TrimSpace(cur.String())})
		cur.Reset()
	}
	return out
}

// substitute replaces $VAR, ${VAR} and ${VAR:-default} using args. ok is false
// if a variable has no value, because then the image is unknown.
func substitute(s string, args map[string]string) (string, bool) {
	ok := true
	out := argRef.ReplaceAllStringFunc(s, func(m string) string {
		g := argRef.FindStringSubmatch(m)
		name, def := g[1], g[2]
		if name == "" {
			name = g[3]
		}
		if v := args[name]; v != "" {
			return v
		}
		if def != "" {
			return def
		}
		ok = false
		return m
	})
	return out, ok
}

// normalizeImage writes an image reference the way BuildKit prints it, so a
// Dockerfile's "rust:1-bookworm" matches the log's
// "docker.io/library/rust:1-bookworm". Any digest is dropped.
func normalizeImage(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	first, _, hasSlash := strings.Cut(ref, "/")
	// The first part is a registry if it looks like a host: "ghcr.io", "localhost:5000".
	if !hasSlash || !strings.ContainsAny(first, ".:") && first != "localhost" {
		if !hasSlash {
			ref = "library/" + ref
		}
		ref = "docker.io/" + ref
	}
	// A tag is a ":" after the last "/" (a ":" before it is a registry port).
	if !strings.Contains(ref[strings.LastIndex(ref, "/")+1:], ":") {
		ref += ":latest"
	}
	return ref
}

// dockerfilePath finds which Dockerfile a build step used, from the step's log:
//
//  1. the "file:" input of docker/build-push-action (relative to the repository root),
//  2. a -f / --file flag of "docker build" or "docker buildx build",
//  3. the "context:" input plus the file name BuildKit prints
//     ("load build definition from Dockerfile"),
//  4. that file name at the repository root.
//
// ok is false if the path is unsafe or cannot be known (e.g. it uses ${{ }}).
func dockerfilePath(lines []string) (p string, ok bool) {
	var file, flag, context string
	name, nameSeen := "Dockerfile", false
	inWith := false
	for _, line := range lines {
		switch {
		case line == "with:":
			inWith = true
		case inWith && !strings.HasPrefix(line, "  "):
			inWith = false
		case inWith:
			key, value, _ := strings.Cut(strings.TrimSpace(line), ": ")
			switch key {
			case "file":
				file = value
			case "context":
				context = value
			}
		}
		if f := buildFileFlag.FindStringSubmatch(line); f != nil && flag == "" {
			flag = f[1]
		}
		if _, n, found := strings.Cut(line, "[internal] load build definition from "); found && !nameSeen {
			name, nameSeen = n, true // the first build in the step
		}
	}

	switch {
	case file != "":
		p = file
	case flag != "":
		p = flag
	case context != "":
		p = path.Join(context, name)
	default:
		p = name
	}
	p = strings.TrimPrefix(p, "./")
	if strings.Contains(p, "${{") || strings.Contains(p, "://") || !github.ValidFilePath(p) {
		return "", false
	}
	return p, true
}

// "docker build -f docker/app.Dockerfile ." or "docker buildx build --file=x ."
var buildFileFlag = regexp.MustCompile(`docker (?:buildx )?build\b.*?\s(?:-f|--file)[= ](\S+)`)

// DockerPin points to the Dockerfile line of a base image that moved: a FROM
// with a floating tag (no @sha256: digest) whose tag resolved to a different
// image in the slow run than in the fast run.
type DockerPin struct{}

func (DockerPin) Name() string { return "docker-pin" }

func (dp DockerPin) Detect(ctx context.Context, in Input) ([]Finding, error) {
	if in.Files == nil {
		return nil, nil
	}
	var findings []Finding
	var errs []error
	seen := make(map[string]bool) // the same Dockerfile line can show up in several jobs

	for _, jl := range in.Logs {
		for _, p := range pairSteps(jl.Fast, jl.Slow) {
			slowLines := jl.SlowLog[p.Slow.Number]
			changes := baseChanges(parseBuildKit(jl.FastLog[p.Fast.Number]), parseBuildKit(slowLines))
			if len(changes) == 0 {
				continue
			}
			file, ok := dockerfilePath(slowLines)
			if !ok {
				errs = append(errs, fmt.Errorf("could not tell which Dockerfile step %q used", p.Slow.Name))
				continue
			}
			content, err := in.Files.FileContent(ctx, in.Repo, file, in.Slow.HeadSHA)
			if err != nil {
				errs = append(errs, err)
				continue
			}

			for _, from := range parseFroms(string(content)) {
				if from.image == "" || from.pinned {
					continue
				}
				for _, c := range changes {
					key := fmt.Sprintf("%s:%d", file, from.line)
					if normalizeImage(from.image) != normalizeImage(c.image) || seen[key] {
						continue
					}
					seen[key] = true
					digest, source := dp.suggestDigest(ctx, in, from.image, c)
					findings = append(findings, Finding{
						Detector: dp.Name(),
						Summary:  fmt.Sprintf("%s line %d uses a floating tag: %s", file, from.line, quote(from.text)),
						Evidence: []string{
							fmt.Sprintf("the tag resolved to %s in run #%d and %s in run #%d",
								short(c.from), in.Fast.RunNumber, short(c.to), in.Slow.RunNumber),
							fmt.Sprintf("Dockerfile read at commit %.7s", in.Slow.HeadSHA),
							// Not quote(): the line must stay whole to be pasted.
							"replace with: " + printable(from.pinnedText(digest)),
							source,
						},
						Fix: "Pin the image by digest so it only changes in a reviewed pull request. " +
							"Dependabot (package-ecosystem: docker) or Renovate keeps the pin up to date.",
					})
				}
			}
		}
	}
	// Errors only matter if they kept us from finding anything.
	if len(findings) == 0 && len(errs) > 0 {
		return nil, errors.Join(errs...) // one error holding all of them
	}
	return findings, nil
}

// suggestDigest picks the digest for the pinned line: the tag's current digest
// from the registry, or, if that is not possible, the digest the tag had in the
// slow run. It also returns a line saying where the digest came from.
func (DockerPin) suggestDigest(ctx context.Context, in Input, image string, c baseChange) (digest, source string) {
	if in.Registry == nil {
		return c.to, fmt.Sprintf("digest: what the tag pointed to in run #%d (registry lookup turned off)", in.Slow.RunNumber)
	}
	d, err := in.Registry.Digest(ctx, normalizeImage(image))
	if err != nil {
		return c.to, fmt.Sprintf("digest: what the tag pointed to in run #%d (registry lookup failed: %s)",
			in.Slow.RunNumber, quote(err.Error()))
	}
	return d, "digest: what the tag points to now, from the registry"
}
