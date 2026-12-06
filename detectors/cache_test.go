package detectors

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/arpitmanitripathi/ci-doctor/github"
)

var _ Detector = Cache{}

func TestCacheEvents(t *testing.T) {
	tests := []struct {
		name  string
		lines []string
		want  []cacheResult
	}{
		{"exact hit prints two lines, counts once", []string{
			"Cache hit for: node-cache-Linux-x64-npm-abc123",
			"Received 64 MB of 64 MB (100.0%), 80.0 MBs/sec",
			"Cache restored successfully",
			"Cache restored from key: node-cache-Linux-x64-npm-abc123",
		}, []cacheResult{cacheExact}},
		{"fallback key", []string{
			"Cache hit for restore-key: node-cache-Linux-x64-npm-",
			"Cache restored from key: node-cache-Linux-x64-npm-old999",
		}, []cacheResult{cachePartial}},
		{"restored, exactness not logged", []string{
			"Cache restored from key: go-Linux-1.27-abc",
		}, []cacheResult{cacheRestored}},
		{"actions/cache miss", []string{
			"Cache not found for input keys: cargo-Linux-abc, cargo-Linux-",
		}, []cacheResult{cacheMiss}},
		{"setup-node miss", []string{"npm cache is not found"}, []cacheResult{cacheMiss}},
		{"setup-go miss", []string{"Cache is not found"}, []cacheResult{cacheMiss}},
		{"restore failed", []string{
			"##[warning]Failed to restore: getCacheEntry failed: connect ETIMEDOUT",
		}, []cacheResult{cacheMiss}},
		{"two caches in one step (composite action)", []string{
			"Cache hit for: go-mod-abc",
			"Cache restored from key: go-mod-abc",
			"Cache not found for input keys: go-build-abc",
		}, []cacheResult{cacheExact, cacheMiss}},
		{"look-alike lines are not events", []string{
			"echo \"Cache hit for: nothing\"", // a script printing text, not the action
			"Cache saved with key: x",
			"Cache hit occurred on the primary key x, not saving cache.",
			"Cache Size: ~64 MB (66714603 B)",
		}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []cacheResult
			for _, e := range cacheEvents(tt.lines) {
				got = append(got, e.result)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("event %d = %v, want %v", i, got[i], tt.want[i])
				}
			}
		})
	}
}

// cacheJobs builds a job pair: step 1 "Checkout", step 2 "Set up Node" (with
// the given cache log lines), step 3 "Install". The slow job took 9 minutes longer.
func cacheJobs(fastCache, slowCache []string) JobLogs {
	steps := []github.Step{
		{Number: 1, Name: "Checkout", Conclusion: "success", StartedAt: t0, CompletedAt: t0.Add(time.Second)},
		{Number: 2, Name: "Set up Node", Conclusion: "success", StartedAt: t0, CompletedAt: t0.Add(time.Second)},
		{Number: 3, Name: "Install", Conclusion: "success", StartedAt: t0, CompletedAt: t0.Add(time.Second)},
	}
	job := func(minutes int) github.Job {
		return github.Job{Name: "test", Conclusion: "success", StartedAt: t0,
			CompletedAt: t0.Add(time.Duration(minutes) * time.Minute), Steps: steps}
	}
	return JobLogs{
		Fast:    job(3),
		Slow:    job(12),
		FastLog: map[int][]string{1: {"Syncing repository"}, 2: fastCache, 3: {"added 900 packages in 40s"}},
		SlowLog: map[int][]string{1: {"Syncing repository"}, 2: slowCache, 3: {"added 900 packages in 9m"}},
	}
}

func TestCache(t *testing.T) {
	hit := []string{"Cache hit for: node-abc", "Cache restored from key: node-abc"}
	partial := []string{"Cache hit for restore-key: node-", "Cache restored from key: node-old"}
	restored := []string{"Cache restored from key: node-abc"}
	miss := []string{"npm cache is not found"}

	tests := []struct {
		name       string
		fast, slow []string
		want       string // expected Summary prefix, "" for no finding
	}{
		{"hit → miss", hit, miss, "Cache exact hit → miss"},
		{"hit → fallback", hit, partial, "Cache exact hit → partial hit"},
		{"restored → miss", restored, miss, "Cache hit → miss"},
		{"miss → hit is an improvement", miss, hit, ""},
		{"hit both times", hit, hit, ""},
		{"exact → unclear restore is not reported", hit, restored, ""},
		{"no cache in this workflow", nil, nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Cache{}.Detect(context.Background(), Input{Logs: []JobLogs{cacheJobs(tt.fast, tt.slow)}})
			if err != nil {
				t.Fatal(err)
			}
			if tt.want == "" {
				if len(got) != 0 {
					t.Errorf("want no finding, got %+v", got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("got %d findings, want 1: %+v", len(got), got)
			}
			f := got[0]
			if !strings.HasPrefix(f.Summary, tt.want) {
				t.Errorf("Summary = %q, want prefix %q", f.Summary, tt.want)
			}
			if !strings.Contains(f.Summary, `"Set up Node"`) || !strings.Contains(f.Summary, "3m0s → 12m0s") {
				t.Errorf("Summary = %q, want the step name and the job's times", f.Summary)
			}
			if len(f.Evidence) != 2 || !strings.HasPrefix(f.Evidence[0], "fast: ") || !strings.HasPrefix(f.Evidence[1], "slow: ") {
				t.Errorf("Evidence = %q, want the fast and slow log lines", f.Evidence)
			}
		})
	}
}

func TestCacheWithoutLogs(t *testing.T) {
	got, err := Cache{}.Detect(context.Background(), Input{})
	if err != nil || len(got) != 0 {
		t.Errorf("without logs: got %v, %v; want silence", got, err)
	}
}

func TestPairStepsWithRepeatedNames(t *testing.T) {
	step := func(n int, name string) github.Step { return github.Step{Number: n, Name: name} }
	fast := github.Job{Steps: []github.Step{step(1, "Run actions/cache@v4"), step(2, "Build"), step(3, "Run actions/cache@v4")}}
	// The slow run has an extra step at the front, so every number shifted.
	slow := github.Job{Steps: []github.Step{step(1, "Lint"), step(2, "Run actions/cache@v4"), step(3, "Build"), step(4, "Run actions/cache@v4")}}

	got := pairSteps(fast, slow)

	want := [][2]int{{1, 2}, {2, 3}, {3, 4}} // fast number → slow number
	if len(got) != len(want) {
		t.Fatalf("got %d pairs, want %d", len(got), len(want))
	}
	for i, p := range got {
		if p.Fast.Number != want[i][0] || p.Slow.Number != want[i][1] {
			t.Errorf("pair %d = %d→%d, want %d→%d", i, p.Fast.Number, p.Slow.Number, want[i][0], want[i][1])
		}
	}
}

func TestQuoteShortensLongLines(t *testing.T) {
	long := strings.Repeat("x", 500)
	if q := quote(long); len(q) > maxQuote+len("…") {
		t.Errorf("quote kept %d bytes, want at most %d", len(q), maxQuote)
	}
	if q := quote("  short  "); q != "short" {
		t.Errorf("quote = %q, want trimmed", q)
	}
}

func TestQuoteNeverCutsACharacterInHalf(t *testing.T) {
	// "é" is 2 bytes. 159 x's put byte 160 inside the é.
	line := strings.Repeat("x", 159) + "é" + strings.Repeat("y", 50)
	q := quote(line)
	if !utf8.ValidString(q) {
		t.Errorf("quote produced invalid UTF-8: %q", q[len(q)-8:])
	}
	if want := strings.Repeat("x", 159) + "…"; q != want {
		t.Errorf("quote = %q…, want it to stop before the é", q[150:])
	}
}
