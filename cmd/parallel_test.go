package cmd

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestParallelCallsEveryIndexOnce(t *testing.T) {
	const n = 50
	calls := make([]int, n) // each goroutine writes only its own index: no lock needed

	parallel(context.Background(), n, 5, func(i int) {
		calls[i]++
	})

	for i, c := range calls {
		if c != 1 {
			t.Errorf("index %d called %d times, want 1", i, c)
		}
	}
}

func TestParallelRespectsTheLimit(t *testing.T) {
	var running, peak atomic.Int32 // atomic: safe to change from many goroutines at once

	parallel(context.Background(), 30, 5, func(i int) {
		now := running.Add(1)
		// Remember the highest number of calls running at the same time.
		for {
			old := peak.Load()
			if now <= old || peak.CompareAndSwap(old, now) {
				break
			}
		}
		time.Sleep(5 * time.Millisecond) // overlap with other calls
		running.Add(-1)
	})

	if p := peak.Load(); p > 5 {
		t.Errorf("%d calls ran at once, want at most 5", p)
	}
	if p := peak.Load(); p < 2 {
		t.Errorf("at most %d call ran at once: nothing ran in parallel", p)
	}
}

func TestParallelStopsStartingWorkWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var started atomic.Int32

	parallel(ctx, 100, 2, func(i int) {
		if started.Add(1) == 3 {
			cancel() // e.g. the token turned out to be invalid
		}
		time.Sleep(time.Millisecond)
	})

	// The 2 running calls and at most a couple more may start; not all 100.
	if s := started.Load(); s > 6 {
		t.Errorf("%d calls started after cancel, want only the few already running", s)
	}
}
