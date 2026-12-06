package cmd

import (
	"context"
	"sync"
)

// maxParallel is how many requests run at once. GitHub asks clients not to
// send many requests at the same moment, and big job lists are heavy for its
// servers, so this stays small.
const maxParallel = 5

// parallel calls fn(i) for every i from 0 to n-1, at most limit at a time, and
// returns when all calls have finished. Once ctx is cancelled, calls that have
// not started yet are skipped.
//
// Each call must only write to its own index of any shared slice. Different
// indexes are different memory, so no lock is needed, and wg.Wait guarantees
// the caller sees every write once parallel returns.
func parallel(ctx context.Context, n, limit int, fn func(i int)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, limit) // a buffered channel used as a counter of busy slots

	for i := range n {
		select {
		case slots <- struct{}{}: // take a slot; blocks while `limit` calls are running
		case <-ctx.Done(): // cancelled while waiting for a slot: start nothing more
			wg.Wait()
			return
		}
		// wg.Go starts fn in a new goroutine and counts it, so wg.Wait waits for it.
		// Since Go 1.22 each loop iteration has its own i, so every goroutine sees
		// its own value.
		wg.Go(func() {
			defer func() { <-slots }() // free the slot, even if fn panics
			fn(i)
		})
	}
	wg.Wait()
}
