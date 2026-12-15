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

// TestTheGateServesAResumeBeforeTheWaitingDownloads: a task that continues
// a download gets the next free slot, even when other downloads are
// waiting for it. A task that was queued long ago must not wait behind
// everything that was queued after it (Issue #68).
func TestTheGateServesAResumeBeforeTheWaitingDownloads(t *testing.T) {
	g := newDLGate(1)
	// The only slot is taken.
	if err := g.wait(context.Background(), false); err != nil {
		t.Fatal(err)
	}

	// A download that waits its turn, and one that continues an earlier
	// download behind it.
	waiting := g.reserve(false)
	resume := g.reserve(true)

	g.release()

	if !g.isGranted(resume) {
		t.Fatal("the continuing download did not get the free slot")
	}
	if g.isGranted(waiting) {
		t.Fatal("the waiting download got the slot before the continuing one")
	}
}

// TestTheGateKeepsTheOrderOfTheOtherDownloads: the downloads that do not
// continue an earlier one are still served in the order they arrived.
func TestTheGateKeepsTheOrderOfTheOtherDownloads(t *testing.T) {
	g := newDLGate(1)
	if err := g.wait(context.Background(), false); err != nil {
		t.Fatal(err)
	}

	first := g.reserve(false)
	second := g.reserve(false)

	g.release()
	if !g.isGranted(first) {
		t.Fatal("the first download did not get the free slot")
	}
	if g.isGranted(second) {
		t.Fatal("the second download got the slot before the first one")
	}
}

// TestTheGateGivesTheSlotOfACancelledDownloadBack: a download that is
// cancelled while it waits must not keep the slot it never used.
func TestTheGateGivesTheSlotOfACancelledDownloadBack(t *testing.T) {
	g := newDLGate(1)
	if err := g.wait(context.Background(), false); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	waiter := g.reserve(false)
	done := make(chan error, 1)
	go func() { done <- g.await(ctx, waiter) }()

	cancel()
	if err := <-done; err == nil {
		t.Fatal("the cancelled download did not report the cancellation")
	}

	// The slot of the cancelled download is free again.
	g.release()
	next := g.reserve(false)
	if !g.isGranted(next) {
		t.Fatal("the free slot was not handed to the next download")
	}
}

// TestTheGateServesTheTakeoverFirst: the attempt that takes over the slot
// of the attempt that just failed is the next one to get a slot, even
// ahead of the downloads that are already waiting to continue
// (Issue #68).
func TestTheGateServesTheTakeoverFirst(t *testing.T) {
	g := newDLGate(1)
	if err := g.wait(context.Background(), false); err != nil {
		t.Fatal(err)
	}

	waiting := g.reserve(false)
	resume := g.reserve(true)
	takeover := g.reserveTakeover()

	g.release()

	if !g.isGranted(takeover) {
		t.Fatal("the attempt that takes over the slot did not get it")
	}
	if g.isGranted(resume) || g.isGranted(waiting) {
		t.Fatal("a waiting download got the slot before the takeover")
	}
}

// TestTheGateKeepsTheOrderOfTheResumes: the downloads that continue an
// earlier one are served in the order they arrived, so that the one that
// waits longest does not wait the longest.
func TestTheGateKeepsTheOrderOfTheResumes(t *testing.T) {
	g := newDLGate(1)
	if err := g.wait(context.Background(), false); err != nil {
		t.Fatal(err)
	}

	first := g.reserve(true)
	second := g.reserve(true)

	g.release()
	if !g.isGranted(first) {
		t.Fatal("the first continuing download did not get the free slot")
	}
	if g.isGranted(second) {
		t.Fatal("the second continuing download got the slot before the first one")
	}
}
