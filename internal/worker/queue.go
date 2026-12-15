package worker

// The queue of the downloads that wait for a slot (Issue #68).
//
// At most MaxConcurrent downloads run at the same time. Which of the
// waiting downloads gets the next free slot used to be the order in which
// they arrived, so a task that continues a download waited behind every
// task that was queued after it — including a whole batch that was created
// long after it. The gate serves the tasks that continue a download first,
// so they are the next ones to run.
//
// The gate does not interrupt a download that is already running: it only
// decides who gets the next slot.

import (
	"context"
	"sync"
)

// dlWaiter is one download that waits for a slot.
type dlWaiter struct {
	// ready is closed when the slot is handed to this download.
	ready chan struct{}
	// granted tells whether the slot was already handed to this
	// download. The lock of the gate guards it.
	granted bool
}

// dlGate hands the download slots to the waiting downloads.
//
// The slots are the ones the old semaphore had: at most MaxConcurrent
// downloads run at the same time (Issue #28).
//
// The queue has three tiers, and each of them is served in the order it
// arrived:
//   - takeover: the attempt that takes over the slot of the attempt that
//     just failed;
//   - resume: the downloads that continue an earlier one;
//   - normal: the downloads that fetch a video from the start.
type dlGate struct {
	mu       sync.Mutex
	slots    int
	used     int
	takeover []*dlWaiter
	resume   []*dlWaiter
	normal   []*dlWaiter
}

// newDLGate creates a gate with the given number of slots.
func newDLGate(slots int) *dlGate {
	if slots < 1 {
		slots = 1
	}
	return &dlGate{slots: slots}
}

// setSlots sets how many downloads may run at the same time.
//
// The downloads that are already running are not interrupted: the smaller
// number of slots only means that no new download starts until enough of
// them are done.
func (g *dlGate) setSlots(n int) {
	if n < 1 {
		n = 1
	}
	g.mu.Lock()
	g.slots = n
	g.grantLocked()
	g.mu.Unlock()
}

// reserve registers a download that waits for a slot and returns its
// waiter.
//
// A download that continues an earlier one goes into the resume tier, so
// that it does not wait behind the downloads that fetch a video from the
// start (Issue #68).
func (g *dlGate) reserve(resume bool) *dlWaiter {
	w := &dlWaiter{ready: make(chan struct{})}
	g.mu.Lock()
	if resume {
		g.resume = append(g.resume, w)
	} else {
		g.normal = append(g.normal, w)
	}
	g.grantLocked()
	g.mu.Unlock()
	return w
}

// reserveTakeover registers the attempt that takes over the slot of the
// attempt that has just failed.
//
// It is the next one to get a slot: the slot it takes over is free right
// away, and the task continues instead of waiting for the whole queue
// (Issue #68).
func (g *dlGate) reserveTakeover() *dlWaiter {
	w := &dlWaiter{ready: make(chan struct{})}
	g.mu.Lock()
	g.takeover = append(g.takeover, w)
	g.grantLocked()
	g.mu.Unlock()
	return w
}

// wait registers a download and waits until it gets a slot.
func (g *dlGate) wait(ctx context.Context, resume bool) error {
	return g.await(ctx, g.reserve(resume))
}

// await waits until the waiter gets a slot.
//
// A download that is cancelled while it waits gives its place back: the
// queue must not count a slot that nobody uses.
func (g *dlGate) await(ctx context.Context, w *dlWaiter) error {
	select {
	case <-w.ready:
		return nil
	default:
	}
	select {
	case <-w.ready:
		return nil
	case <-ctx.Done():
		g.mu.Lock()
		granted := w.granted
		if !granted {
			g.removeLocked(w)
		}
		g.mu.Unlock()
		if granted {
			// The slot was handed over while the wait was cancelled:
			// give it back, or it would be lost.
			g.release()
		}
		return ctx.Err()
	}
}

// release hands the slot of a finished download to the next one.
func (g *dlGate) release() {
	g.mu.Lock()
	if g.used > 0 {
		g.used--
	}
	g.grantLocked()
	g.mu.Unlock()
}

// discard takes a reserved place out of the queue. It is used when the
// attempt that reserved it could not be queued after all.
func (g *dlGate) discard(w *dlWaiter) {
	if w == nil {
		return
	}
	g.mu.Lock()
	granted := w.granted
	if !granted {
		g.removeLocked(w)
	}
	g.mu.Unlock()
	if granted {
		// The slot was already handed to a place nobody takes: give it
		// back.
		g.release()
	}
}

// grantLocked hands the free slots to the waiting downloads: the ones that
// take over a slot first, then the ones that continue a download, and the
// others in the order they arrived.
func (g *dlGate) grantLocked() {
	for g.used < g.slots {
		var w *dlWaiter
		switch {
		case len(g.takeover) > 0:
			w, g.takeover = g.takeover[0], g.takeover[1:]
		case len(g.resume) > 0:
			w, g.resume = g.resume[0], g.resume[1:]
		case len(g.normal) > 0:
			w, g.normal = g.normal[0], g.normal[1:]
		default:
			return
		}
		w.granted = true
		g.used++
		close(w.ready)
	}
}

// isGranted tells whether the waiter has been given a slot.
func (g *dlGate) isGranted(w *dlWaiter) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return w.granted
}

// removeLocked takes a cancelled download out of the queue.
func (g *dlGate) removeLocked(w *dlWaiter) {
	g.takeover = removeWaiter(g.takeover, w)
	g.resume = removeWaiter(g.resume, w)
	g.normal = removeWaiter(g.normal, w)
}

// removeWaiter takes one waiter out of a queue.
func removeWaiter(queue []*dlWaiter, w *dlWaiter) []*dlWaiter {
	for i, cur := range queue {
		if cur == w {
			return append(queue[:i], queue[i+1:]...)
		}
	}
	return queue
}
