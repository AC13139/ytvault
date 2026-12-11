package worker

import (
	"context"
	"sync"
	"testing"
	"time"
)

// TestDownloadPauseReservesTheSlot: a download that waits for the pause
// reserves the slot, so the next one waits behind it.
//
// The pause between two downloads only works if the second worker learns
// that the first one is already coming. Reading the timestamp and writing
// it are two separate steps, so two workers that arrive together used to
// read the same old value, wait the same time and then start together —
// a burst of two requests, which is what gets a session limited (Issue #28).
func TestDownloadPauseReservesTheSlot(t *testing.T) {
	w := &Worker{}

	// The first download reserves the slot and goes.
	if err := w.waitDownloadPause(context.Background()); err != nil {
		t.Fatal(err)
	}

	// The second one must wait for it rather than start beside it.
	before := time.Now()
	if err := w.waitDownloadPause(context.Background()); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(before); elapsed < downloadPause {
		t.Fatalf("the second download waited only %s, want at least %s", elapsed, downloadPause)
	}
}

// TestDownloadPauseSerializesConcurrentWorkers: two workers that start a
// download at the same time must not both talk to YouTube right away.
func TestDownloadPauseSerializesConcurrentWorkers(t *testing.T) {
	w := &Worker{}

	var wg sync.WaitGroup
	starts := make([]time.Time, 2)
	for i := range starts {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_ = w.waitDownloadPause(context.Background())
			starts[i] = time.Now()
			w.noteDownloadStarted()
		}(i)
	}
	wg.Wait()

	// The two workers run in an unknown order, so the gap is the distance
	// between them, not the difference of the two slots.
	gap := starts[1].Sub(starts[0])
	if gap < 0 {
		gap = -gap
	}
	if gap < downloadPause {
		t.Fatalf("two workers started %s apart, the pause did not serialize them", gap)
	}
}

// TestNoteDownloadStartedKeepsTheReservation: a download that starts must
// not hand back the slot a waiting worker already reserved.
func TestNoteDownloadStartedKeepsTheReservation(t *testing.T) {
	w := &Worker{}

	// A worker reserves the slot for a download that starts later.
	w.mu.Lock()
	reserved := time.Now().Add(time.Hour)
	w.nextDownloadAt = reserved
	w.mu.Unlock()

	w.noteDownloadStarted()

	w.mu.Lock()
	got := w.nextDownloadAt
	w.mu.Unlock()
	if !got.Equal(reserved) {
		t.Fatalf("the reserved slot moved from %s to %s", reserved, got)
	}
}
