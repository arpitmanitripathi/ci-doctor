package detectors

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// cacheResult is what one cache restore did, ranked from worst to best.
type cacheResult int

// iota counts up from 0 inside a const block: cacheMiss = 0, cachePartial = 1, ...
const (
	cacheMiss     cacheResult = iota // nothing restored (or the restore failed)
	cachePartial                     // a fallback key (restore-keys) matched: an older cache
	cacheRestored                    // restored; the log does not say if the key was exact
	cacheExact                       // the exact key matched
)

func (r cacheResult) String() string {
	return [...]string{"miss", "partial hit", "hit", "exact hit"}[r]
}

// cacheEvent is one cache restore found in a step's log.
type cacheEvent struct {
	result cacheResult
	line   string // the log line that showed it
}

// Messages printed by actions/cache, the actions/setup-* actions, and the
// @actions/cache library they all use. Taken from their source code.
var (
	// "Cache hit for: KEY" (exact) and "Cache hit for restore-key: KEY" (fallback).
	cacheHitFor = regexp.MustCompile(`^Cache hit for(?: (restore-key))?: \S`)
	// "Cache restored from key: KEY", printed after both kinds of hit.
	cacheRestoredFrom = regexp.MustCompile(`^Cache restored from key: \S`)
	// "Cache not found for input keys: ..." (actions/cache),
	// "npm cache is not found", "Cache is not found" (setup-node/python/go/java).
	cacheNotFound = regexp.MustCompile(`^(?:Cache not found for input keys: |(?:\S+ )?[Cc]ache is not found$)`)
	// "##[warning]Failed to restore: ..." (the library, e.g. on a network error).
	cacheFailed = regexp.MustCompile(`^(?:##\[warning\])?Failed to restore: `)
)

// cacheEvents returns the cache restores in a step's log, in order.
//
// One restore can print two lines ("Cache hit for: K" then "Cache restored
// from key: K"), so "restored from" only counts when no "hit for" came just
// before it.
func cacheEvents(lines []string) []cacheEvent {
	var events []cacheEvent
	sawHitFor := false
	for _, line := range lines {
		switch m := cacheHitFor.FindStringSubmatch(line); {
		case m != nil:
			r := cacheExact
			if m[1] == "restore-key" {
				r = cachePartial
			}
			events = append(events, cacheEvent{r, line})
			sawHitFor = true
		case cacheRestoredFrom.MatchString(line):
			if !sawHitFor {
				events = append(events, cacheEvent{cacheRestored, line})
			}
			sawHitFor = false
		case cacheNotFound.MatchString(line), cacheFailed.MatchString(line):
			events = append(events, cacheEvent{cacheMiss, line})
			sawHitFor = false
		}
	}
	return events
}

// Cache reports dependency caches that stopped hitting.
//
// A cache miss rarely slows the cache step itself (restoring nothing is fast);
// the cost shows up in later steps that rebuild or re-download what the cache
// held. So this compares cache results in the jobs that got slower, not the
// time of the cache step.
type Cache struct{}

func (Cache) Name() string { return "dependency-cache" }

func (c Cache) Detect(ctx context.Context, in Input) ([]Finding, error) {
	var findings []Finding
	for _, jl := range in.Logs {
		for _, p := range pairSteps(jl.Fast, jl.Slow) {
			before := cacheEvents(jl.FastLog[p.Fast.Number])
			after := cacheEvents(jl.SlowLog[p.Slow.Number])

			// A step can restore several caches (e.g. modules and build output).
			for i := range min(len(before), len(after)) {
				b, a := before[i], after[i]
				if a.result >= b.result || a.result == cacheRestored {
					continue // not worse (or unclear: "hit" might still be exact)
				}
				findings = append(findings, Finding{
					Detector: c.Name(),
					Summary: fmt.Sprintf("Cache %s → %s in step %q (job %q, job %s → %s)",
						b.result, a.result, p.Slow.Name, jl.Slow.Name,
						jl.Fast.Duration().Round(time.Second), jl.Slow.Duration().Round(time.Second)),
					Evidence: []string{"fast: " + quote(b.line), "slow: " + quote(a.line)},
					Fix:      cacheFix(a.result),
				})
			}
		}
	}
	return findings, nil
}

func cacheFix(r cacheResult) string {
	if r == cachePartial {
		return "Only a fallback key (restore-keys) matched, so part of the work was redone. " +
			"This is normal for one run after a lockfile changes. If it keeps happening, " +
			"the cache key includes something that changes on every run (a date, a commit SHA, " +
			"a file that is rewritten during the build)."
	}
	return strings.Join([]string{
		"No cache matched. Common causes: the key changed (lockfile, tool version, runner OS",
		"or image), or the cache was evicted (GitHub removes caches unused for 7 days, and the",
		"oldest ones when a repository uses more than its cache storage limit).",
		"Compare the keys above.",
	}, " ")
}
