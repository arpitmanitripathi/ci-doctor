package detectors

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/arpitmanitripathi/ci-doctor/analyze"
)

// layer is one Dockerfile instruction as BuildKit reports it in a plain-text
// build log (what docker/build-push-action and `docker buildx build` print):
//
//	#17 [base 2/3] RUN apk add --no-cache file git
//	#17 CACHED
//
//	#18 [base 3/3] RUN cargo install cargo-nextest
//	#18 DONE 574.2s
type layer struct {
	name     string        // as printed: "[base 3/3] RUN cargo install cargo-nextest"
	key      string        // identity across builds: prefix + instruction, without "3/3"
	cached   bool          // reused from the build cache
	duration time.Duration // from "DONE 574.2s"; 0 if cached
	image    string        // FROM layers: the image as written, e.g. "docker.io/library/rust:1-bookworm"
	digest   string        // FROM layers: what the tag resolved to, e.g. "sha256:70bd..."
}

var (
	// "#17 rest": every BuildKit progress line starts with a vertex number.
	vertexLine = regexp.MustCompile(`^#(\d+) (.+)$`)
	// "[base 2/3] RUN ...": the prefix (stage and/or platform) is optional, e.g. "[2/2] RUN ...".
	layerHeader = regexp.MustCompile(`^\[(?:(.+) )?\d+/\d+\] (.+)$`)
	// "DONE 574.2s"
	layerDone = regexp.MustCompile(`^DONE (\d+(?:\.\d+)?)s$`)
	// "FROM docker.io/library/rust:1-bookworm@sha256:<64 hex>"
	fromLine = regexp.MustCompile(`^FROM (\S+?)(?:@(sha256:[0-9a-f]{64}))?$`)
)

// parseBuildKit returns the layers in a build log, in the order they first appear.
//
// BuildKit interleaves output of layers that run at the same time, so the same
// "#17 [base 2/3] ..." header can appear more than once; it is the same layer.
// Numbers restart in every build, so a header with a known number but a
// different name starts a new layer.
func parseBuildKit(lines []string) []layer {
	var layers []layer
	current := make(map[string]int) // vertex number → index in layers

	for _, line := range lines {
		m := vertexLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		num, text := m[1], m[2]

		if text[0] == '[' { // a header: "[base 2/3] RUN ..." or "[internal] ..."
			h := layerHeader.FindStringSubmatch(text)
			if h == nil {
				delete(current, num) // "[internal]", "[auth]": not a Dockerfile layer
				continue
			}
			if i, ok := current[num]; ok && layers[i].name == text {
				continue // the same layer, printed again
			}
			l := layer{name: text, key: h[1] + " " + h[2]}
			if f := fromLine.FindStringSubmatch(h[2]); f != nil {
				l.image, l.digest = f[1], f[2]
				l.key = h[1] + " FROM " + f[1] // the digest must not be part of the identity
			}
			current[num] = len(layers)
			layers = append(layers, l)
			continue
		}

		i, ok := current[num]
		if !ok {
			continue
		}
		if text == "CACHED" {
			layers[i].cached = true
		} else if d := layerDone.FindStringSubmatch(text); d != nil && layers[i].duration == 0 {
			secs, _ := strconv.ParseFloat(d[1], 64) // the regex guarantees a number
			layers[i].duration = time.Duration(secs * float64(time.Second))
		}
	}
	return layers
}

// DockerCache reports Docker build layers that were cached in the fast run and
// rebuilt in the slow run, and base images whose tag now points to a different
// image.
type DockerCache struct{}

func (DockerCache) Name() string { return "docker-cache" }

const dockerMaxRebuilt = 3 // rebuilt layers listed as evidence

func (dc DockerCache) Detect(ctx context.Context, in Input) ([]Finding, error) {
	var findings []Finding
	for _, jl := range in.Logs {
		for _, p := range pairSteps(jl.Fast, jl.Slow) {
			fast := parseBuildKit(jl.FastLog[p.Fast.Number])
			slow := parseBuildKit(jl.SlowLog[p.Slow.Number])
			if f, ok := dc.compare(fast, slow, p.Slow.Name, jl.Slow.Name); ok {
				findings = append(findings, f)
			}
		}
	}
	return findings, nil
}

// compare looks at one build step in both runs.
func (dc DockerCache) compare(fast, slow []layer, step, job string) (Finding, bool) {
	var rebuilt []layer // cached before, built now; in log order
	var added time.Duration
	for _, p := range matchLayers(fast, slow) {
		if f, s := fast[p.Fast], slow[p.Slow]; f.cached && !s.cached {
			rebuilt = append(rebuilt, s)
			added += s.duration
		}
	}
	if len(rebuilt) == 0 {
		return Finding{}, false
	}
	var baseChanged []string // evidence lines
	for _, c := range baseChanges(fast, slow) {
		baseChanged = append(baseChanged, fmt.Sprintf("base image %s changed: %s → %s",
			quote(c.image), short(c.from), short(c.to)))
	}

	f := Finding{
		Detector: dc.Name(),
		Summary: fmt.Sprintf("Docker build cache lost in step %q (job %q): %d layers rebuilt, %s of build time",
			step, job, len(rebuilt), added.Round(time.Second)),
	}
	f.Evidence = append(f.Evidence, baseChanged...)
	// In log order, the first rebuilt layer is where the cache broke: every
	// layer after a changed one must be rebuilt too.
	f.Evidence = append(f.Evidence, "cache broke at: "+quote(rebuilt[0].name))

	slowest := slices.Clone(rebuilt)
	slices.SortStableFunc(slowest, func(a, b layer) int { return cmp.Compare(b.duration, a.duration) })
	for _, l := range slowest[:min(dockerMaxRebuilt, len(slowest))] {
		f.Evidence = append(f.Evidence, fmt.Sprintf("rebuilt: %s (%s)", quote(l.name), l.duration.Round(time.Second)))
	}

	if len(baseChanged) > 0 {
		f.Fix = "The base image tag now points to a different image, so the layers after FROM could " +
			"not be reused. Pin the base image by digest (FROM image:tag@sha256:...) so it only changes " +
			"when you choose, and let Dependabot or Renovate open pull requests to update the pin."
	} else {
		f.Fix = "The first rebuilt layer is where the cache broke. Usually a file it copies changed " +
			"(\"COPY . .\" copies everything: copy dependency files first, install, then copy the rest), " +
			"a build argument changed, or the build cache was not available (check cache-from and cache-to)."
	}
	return f, true
}

// matchLayers pairs the same layers of two builds; layers found in only one
// build (the Dockerfile changed there) are left out.
func matchLayers(fast, slow []layer) []analyze.Pair {
	var out []analyze.Pair
	for _, p := range analyze.Match(keys(fast), keys(slow)) {
		if p.Fast >= 0 && p.Slow >= 0 {
			out = append(out, p)
		}
	}
	return out
}

// baseChange is a base image whose tag resolved to a different image.
type baseChange struct {
	image    string // as BuildKit prints it: "docker.io/library/rust:1-bookworm"
	from, to string // digests in the fast and the slow run
}

func baseChanges(fast, slow []layer) []baseChange {
	var out []baseChange
	for _, p := range matchLayers(fast, slow) {
		f, s := fast[p.Fast], slow[p.Slow]
		if f.digest != "" && s.digest != "" && f.digest != s.digest {
			out = append(out, baseChange{image: s.image, from: f.digest, to: s.digest})
		}
	}
	return out
}

func keys(layers []layer) []string {
	ks := make([]string, len(layers))
	for i, l := range layers {
		ks[i] = l.key
	}
	return ks
}

// short shortens a digest for display: "sha256:70bd7ddea8b6…".
func short(digest string) string {
	if len(digest) > len("sha256:")+12 {
		return digest[:len("sha256:")+12] + "…"
	}
	return digest
}
