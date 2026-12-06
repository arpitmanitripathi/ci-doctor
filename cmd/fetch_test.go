package cmd

import (
	"slices"
	"testing"
	"time"

	"github.com/arpitmanitripathi/ci-doctor/analyze"
)

func TestPickLogJobs(t *testing.T) {
	m := time.Minute
	jd := func(name string, fast, slow time.Duration, isNew, gone bool) analyze.JobDiff {
		return analyze.JobDiff{Timing: analyze.Timing{Name: name, Fast: fast, Slow: slow, New: isNew, Gone: gone}}
	}
	// Already sorted by time added, largest first, like DiffRuns returns it.
	diff := []analyze.JobDiff{
		jd("e2e", 0, 10*m, true, false), // new: nothing to compare with
		jd("build", 5*m, 14*m, false, false),
		jd("test", 3*m, 8*m, false, false),
		jd("lint", 1*m, 3*m, false, false),
		jd("docs", 1*m, 2*m, false, false), // a 4th slowed job: over the limit
		jd("unit", 2*m, 2*m, false, false), // added no time
	}

	var got []string
	for _, d := range pickLogJobs(diff) {
		got = append(got, d.Name)
	}
	if want := []string{"build", "test", "lint"}; !slices.Equal(got, want) {
		t.Errorf("picked %v, want %v", got, want)
	}

	if got := pickLogJobs([]analyze.JobDiff{jd("unit", 2*m, m, false, false)}); len(got) != 0 {
		t.Errorf("no job got slower, but picked %v", got)
	}
}
