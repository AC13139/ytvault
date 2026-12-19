// Package worker executes index and download tasks against real YouTube sources.
package worker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ytvault/internal/models"
	"ytvault/internal/store"
	"ytvault/internal/ytdlp"
)

// Worker executes tasks using yt-dlp.
type Worker struct {
	store       *store.Store
	downloadDir string

	mu      sync.Mutex
	cancels map[string]*dispatch // taskID → the attempt that runs it
	// nextToken numbers the attempts, so that the bookkeeping of one
	// attempt cannot delete the entry of the next one (Issue #64).
	nextToken uint64
	// dlGate hands the download slots to the waiting downloads. A download
	// that continues an earlier one gets the next free slot (Issue #68).
	dlGate   *dlGate
	srcLocks map[string]*sync.Mutex // sourceID → per-source serialization
	// seriesMu serializes the freezing of the series directory names, so
	// two sources organized at the same moment cannot be given the same
	// one.
	seriesMu sync.Mutex
	// nextDownloadAt is the earliest moment the next download may start.
	// YouTube counts the requests of a session, and a burst of them is what
	// gets it limited (Issue #28), so two downloads must not begin at the
	// same time. It is a watermark: it only moves forward, and a worker
	// reserves its slot under the lock before it waits, so two workers
	// arriving together queue behind each other instead of starting
	// together (Issue #28).
	nextDownloadAt time.Time
	// pendingStartAt is the slot the next waiting download reserved for
	// itself. It is what the Tasks view counts down to.
	pendingStartAt time.Time
	// rateLimitUntil is when the session may be talked to again. It is set
	// when YouTube limits the session, and lengthened when it happens again.
	rateLimitUntil   time.Time
	rateLimitStrikes int
	// botCheckUntil is when YouTube may be talked to again after it
	// refused the session as a bot, and botCheckStrikes how often that
	// happened (Issue #76).
	botCheckUntil   time.Time
	botCheckStrikes int
	// cookiesPath is the file the account cookies are in. Without it the
	// queue cannot check them (Issue #75).
	cookiesPath string
	// cookieFileMu serializes reading the cookies file with storing its
	// signature, so that the watcher and an upload cannot overwrite each
	// other with an older reading (Issue #98).
	cookieFileMu sync.Mutex
	// cookieSig is the last content of the cookies file the worker saw,
	// and cookieSigSet whether it has a baseline to compare against
	// (Issue #98).
	cookieSig    cookieFileSignature
	cookieSigSet bool
	// cookieChangedAt is when the worker saw the content of the cookies
	// file change. A task that was postponed before that moment may run
	// (Issue #98).
	cookieChangedAt time.Time
	// cookieCheckWanted asks the watcher to check the cookies on its next
	// tick even though the regular interval has not passed: the file
	// changed (Issue #98).
	cookieCheckWanted bool
	// lastCookieCheck is when the cookies were checked the last time.
	lastCookieCheck time.Time
	// cookieState is what the last check of the account cookies found
	// (Issue #75).
	cookieState cookieState
	// cookieCheckMsg is what that check said.
	cookieCheckMsg string
	// cookieCheckErr is why the last check could not be made, if it
	// could not. A check that failed says nothing about the cookies
	// (Issue #91).
	cookieCheckErr string
	// cookieOverrideAt is when the user said that the account cookies
	// are new. It releases the tasks that wait for them (Issue #91).
	cookieOverrideAt time.Time
	// cookieOKAt is when a check last found the account cookies working.
	// A task that was postponed before that moment may run (Issue #91).
	cookieOKAt time.Time
	// stallTimeoutOverride overrides the setting the watchdog reads. It
	// is set by tests; a zero value uses the setting (Issue #77).
	stallTimeoutOverride time.Duration
	// recentAttempts is the sliding window of the last download attempts:
	// true for one that succeeded, false for one that failed. It is what
	// the adaptive interval measures the failure rate over (Issue #78).
	recentAttempts []bool
	// lastIntervalFactor is the multiplier of the last calculation, so
	// that a change is logged once (Issue #78).
	lastIntervalFactor int
	// checkRunning tells whether a check of the cookies is running, and
	// checkPending whether another one is wanted (Issue #75).
	checkRunning bool
	checkPending bool
	// checkCancel ends the check that is running, so that a worker that
	// stops does not leave a yt-dlp behind (Issue #91).
	checkCancel context.CancelFunc
	// watcherRunning tells whether the watcher that keeps an eye on the
	// session is running, and watcherStop is what ends it.
	watcherRunning bool
	watcherStopped bool
	watcherStop    chan struct{}
}

// dispatch is one attempt at a task: the cancel of its context and the
// number that tells it apart from the attempts that came before and after
// it.
type dispatch struct {
	cancel context.CancelFunc
	token  uint64
}

// Option configures a Worker at construction time.
type Option func(*Worker)

// WithCookiesPath tells the worker where the account cookies are, so that
// it can check them before a download is refused because of them
// (Issue #75).
func WithCookiesPath(path string) Option {
	return func(w *Worker) { w.cookiesPath = path }
}

// New creates a Worker. downloadDir is where video files are saved.
func New(s *store.Store, downloadDir string, opts ...Option) *Worker {
	// srcLocks must exist before the first lockSource call: writing into a
	// nil map panics, and that took the process down on the first series
	// download (Issue #21).
	w := &Worker{
		store:       s,
		downloadDir: downloadDir,
		cancels:     make(map[string]*dispatch),
		srcLocks:    make(map[string]*sync.Mutex),
	}
	for _, opt := range opts {
		opt(w)
	}
	// The baseline is taken now: a file replaced in the first tick
	// interval after startup must still read as a change (Issue #98).
	w.detectCookieFileChange()
	return w
}

// DispatchQueuedDownloads hands the queued download tasks to the worker.
//
// A restart stops the attempts that were waiting for a slot: their
// goroutines die with the process, and the tasks stay queued. Nothing else
// would run them, so the queue is rebuilt when the app starts (Issue #68).
//
// The tasks that continue a download are put at the front of the queue, so
// they do not wait behind the tasks that were queued after them.
//
// The tasks that wait for new cookies are not picked up here: they wait
// for a check that says whether the cookies work, so that a restart does
// not spend an attempt of theirs (Issue #85).
func (w *Worker) DispatchQueuedDownloads() int {
	started := 0
	for _, t := range w.runnableTasks() {
		if _, err := w.StartTask(t.ID); err != nil {
			log.Printf("worker: could not pick up the queued task %s: %v", t.ID, err)
			continue
		}
		started++
	}
	return started
}

// downloadGate returns the gate that hands out the download slots, and
// tells it how many slots there are.
//
// The number of slots follows the setting, so a change of the setting
// takes effect at the next download (Issue #28).
func (w *Worker) downloadGate() *dlGate {
	maxC := w.store.GetConfig().MaxConcurrent
	if maxC < 1 {
		maxC = 1
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.dlGate == nil {
		w.dlGate = newDLGate(maxC)
	} else {
		w.dlGate.setSlots(maxC)
	}
	return w.dlGate
}

// sourceMutex returns the per-source lock, creating it on first use.
func (w *Worker) sourceMutex(sourceID string) *sync.Mutex {
	w.mu.Lock()
	defer w.mu.Unlock()
	mu := w.srcLocks[sourceID]
	if mu == nil {
		mu = &sync.Mutex{}
		w.srcLocks[sourceID] = mu
	}
	return mu
}

// lockSource serializes series-layout work per source so concurrent
// downloads of the same source cannot race on planning and renaming.
// Returns the unlock function.
func (w *Worker) lockSource(sourceID string) func() {
	mu := w.sourceMutex(sourceID)
	mu.Lock()
	return func() { mu.Unlock() }
}

// sourceLockPoll is how often lockSourceCtx re-tries a lock that is taken.
const sourceLockPoll = 100 * time.Millisecond

// lockSourceCtx is lockSource for a caller that may have to wait it out. A
// download holds its source's lock for the whole download, so a reorganize
// queued behind one polls instead of blocking, and stops as soon as ctx is
// cancelled.
func (w *Worker) lockSourceCtx(ctx context.Context, sourceID string) (func(), error) {
	for {
		mu := w.sourceMutex(sourceID)
		if mu.TryLock() {
			return func() { mu.Unlock() }, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(sourceLockPoll):
		}
	}
}

// CancelTask stops a running task.
func (w *Worker) CancelTask(taskID string) error {
	w.mu.Lock()
	d, ok := w.cancels[taskID]
	w.mu.Unlock()
	if !ok {
		return fmt.Errorf("task %s is not running or already finished", taskID)
	}
	d.cancel()
	return nil
}

// StartTask atomically marks the task as running then executes it in a
// goroutine. Returns the task in running state. Callers get a 202-style
// response immediately; the goroutine updates the task on completion.
func (w *Worker) StartTask(taskID string) (models.Task, error) {
	// Verify task is queued before starting
	task, ok := w.store.GetTask(taskID)
	if !ok {
		return models.Task{}, fmt.Errorf("task %s not found", taskID)
	}
	if task.Status != models.TaskStatusQueued {
		return models.Task{}, fmt.Errorf("task %s is %s, not queued", taskID, task.Status)
	}
	// A task that is already dispatched keeps its status queued while it
	// waits for a slot, so a second start would run the same download
	// twice. The check and the booking happen under one lock, so two
	// starts at the same moment cannot both get through.
	ctx, cancel := context.WithCancel(context.Background())
	w.mu.Lock()
	if _, dispatched := w.cancels[taskID]; dispatched {
		w.mu.Unlock()
		cancel()
		return models.Task{}, fmt.Errorf("task %s is already running or queued", taskID)
	}
	token := w.nextAttempt()
	w.cancels[taskID] = &dispatch{cancel: cancel, token: token}
	w.mu.Unlock()
	w.run(ctx, cancel, token, task, nil)
	return task, nil
}

// nextAttempt numbers an attempt at a task. The lock must be held.
func (w *Worker) nextAttempt() uint64 {
	w.nextToken++
	return w.nextToken
}

// run executes the task in a goroutine and cleans up its bookkeeping.
//
// Only the entry of this attempt is removed: a task that was queued again
// while this attempt was ending has an entry of its own by now (Issue #64).
//
// The reserved waiter is the slot the attempt before this one kept for it:
// a task that continues a download takes over the slot of the attempt that
// failed, so that it does not wait behind the whole queue (Issue #68).
func (w *Worker) run(ctx context.Context, cancel context.CancelFunc, token uint64, task models.Task, reserved *dlWaiter) {
	go func() {
		defer func() {
			cancel()
			w.mu.Lock()
			if cur, ok := w.cancels[task.ID]; ok && cur.token == token {
				delete(w.cancels, task.ID)
			}
			w.mu.Unlock()
		}()
		w.execute(ctx, task, token, reserved)
	}()
}

// queueResume puts a failed attempt back into the queue and hands the task
// to the next attempt.
//
// The queueing and the booking happen under one lock: the task is never
// queued without anybody running it, which would leave it waiting for
// nobody (Issue #64).
//
// The waiter is the place the next attempt keeps in the queue. It is
// reserved before the attempt that is ending gives its slot up, so that
// the task continues at the front of the queue (Issue #68).
func (w *Worker) queueResume(task models.Task, waiter *dlWaiter) (models.Task, error) {
	w.mu.Lock()
	requeued, err := w.store.RequeueForResume(task.ID)
	if err != nil {
		w.mu.Unlock()
		return models.Task{}, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	token := w.nextAttempt()
	// The attempt that is ending hands the task over to the next one.
	w.cancels[task.ID] = &dispatch{cancel: cancel, token: token}
	w.mu.Unlock()
	w.run(ctx, cancel, token, requeued, waiter)
	return requeued, nil
}

func (w *Worker) execute(ctx context.Context, task models.Task, token uint64, reserved *dlWaiter) {
	var execErr error
	// gate is the queue of the downloads, set for a download task. The
	// failure handling needs it to keep the place of the next attempt
	// (Issue #68).
	var gate *dlGate
	// noAutoResume tells the failure handling that this attempt must not
	// be queued for another one on its own.
	noAutoResume := false
	// deferred tells the failure handling that the task waits in the
	// queue for a session that has cooled down, instead of having run
	// (Issue #75, #76).
	deferred := false
	switch task.Type {
	case "index":
		// Mark running immediately for index tasks
		updated, err := w.store.MarkTaskRunning(task.ID)
		if err != nil {
			log.Printf("worker: mark running %s: %v", task.ID, err)
			execErr = err
		} else {
			execErr = w.runIndex(updated)
		}
	case "download":
		// Respect max concurrent downloads — stay queued until slot available
		gate = w.downloadGate()
		// The waiter is the place in the queue. A download that continues
		// an earlier one goes into the tier in front of the downloads that
		// fetch a video from the start, so that it is the next one to get a
		// slot (Issue #68).
		waiter := reserved
		if waiter == nil {
			waiter = gate.reserve(task.Resume)
		}
		if err := gate.await(ctx, waiter); err != nil {
			execErr = fmt.Errorf("cancelled while waiting for download slot: %w", err)
		} else {
			// The slot is ours until the download is done. It is given up
			// when this attempt returns, so that the next attempt of a
			// task that continues on its own can take it over
			// (Issue #68).
			released := false
			release := func() {
				if !released {
					released = true
					gate.release()
				}
			}
			defer release()
			// A session that cannot be talked to right now must not be
			// asked: the task waits in the queue instead of failing
			// (Issue #75, #76).
			if reason, until, paused := w.QueuePause(); paused {
				w.deferForPause(task, reason, until)
				deferred = true
			} else if err := w.rateLimitWait(); err != nil {
				execErr = err
			} else if err := w.waitDownloadPause(ctx); err != nil {
				// Pause between two downloads, so the requests of a
				// batch do not arrive as one burst (Issue #28).
				execErr = err
			} else {
				// The slot is ours and the interval has passed: the
				// task runs from here on. A task that is still waiting
				// its turn stays queued, so the Tasks view can say
				// when it will start.
				//
				// The task that comes back from the store carries the
				// count of its automatic resumes, which the store
				// raises when the attempt starts (Issue #68).
				updated, err := w.store.MarkTaskRunning(task.ID)
				if err != nil {
					// The store does not know this task as queued any
					// more, so the download must not run. The task
					// must not be queued for a resume either: the
					// count of its automatic resumes would never go
					// up, and the task would be queued for ever
					// (Issue #68).
					log.Printf("worker: mark running %s: %v", task.ID, err)
					execErr = err
					noAutoResume = true
				} else {
					task = updated
					execErr = w.runDownload(ctx, task)
				}
			}
		}
	case "reorganize":
		// One-time library migration (Issue #15). No download semaphore —
		// it moves files rather than fetching them from the network.
		if _, err := w.store.MarkTaskRunning(task.ID); err != nil {
			log.Printf("worker: mark running %s: %v", task.ID, err)
			execErr = err
		} else {
			execErr = w.runReorganize(ctx, task)
		}
	default:
		execErr = fmt.Errorf("unknown task type: %s", task.Type)
	}

	// The task is done with the worker: release it before the status
	// changes, so a retry that arrives right now can dispatch it again.
	w.releaseTask(task.ID, token)

	if deferred {
		// The task waits in the queue for a session that has cooled
		// down. It was not tried, so there is nothing to report
		// (Issue #75, #76).
		return
	}

	if execErr != nil {
		code := failureCode(execErr)
		if ctx.Err() != nil {
			// The user gave up on this task: what was downloaded so far
			// is dropped, so a later retry starts from the top
			// (Issue #64).
			w.DiscardTaskData(task)
			// There is nothing left to continue from: the bytes are gone.
			if err := w.store.SetTaskPartialBytes(task.ID, 0); err != nil {
				log.Printf("worker: could not clear the partial download of task %s: %v", task.ID, err)
			}
			code = "cancelled"
			execErr = fmt.Errorf("task cancelled by user")
			log.Printf("worker: task %s (%s) cancelled", task.ID, task.Type)
			w.recordDownloadOutcome(task, false, code)
			if err := w.store.FailTask(task.ID, code, execErr.Error()); err != nil {
				log.Printf("worker: fail task %s: %v", task.ID, err)
			}
			return
		}
		// The outcome of this attempt is what the adaptive interval
		// measures its failure rate over (Issue #78).
		w.recordDownloadOutcome(task, false, code)
		// The bytes an interrupted transfer left behind are recorded on
		// the task: they are what a resume continues from, and the view
		// says so without walking the media directory (Issue #64).
		bytes := w.partialBytes(task)
		if err := w.store.SetTaskPartialBytes(task.ID, bytes); err != nil {
			log.Printf("worker: could not record the partial download of task %s: %v", task.ID, err)
		}
		// A failure that clears by itself is waited out instead of being
		// given up on: the task waits in the queue and is tried again
		// when the session has cooled down (Issue #75, #76).
		if reason, ok := deferrableFailure(code); ok {
			until := w.noteFailure(reason)
			if w.canDefer(task) {
				message := deferMessage(reason, until, task.DeferAttempts+1, w.maxDeferAttempts())
				var retryAt *time.Time
				if reason != PauseCookieInvalid {
					// The task is tried again when the session has
					// cooled down.
					moment := until
					retryAt = &moment
				}
				// The cookies are waited for as long as they stay
				// invalid, and only a person can end that wait: the
				// task waits with no moment to count down to
				// (Issue #85).
				w.deferTask(task, reason, message, retryAt, true)
				return
			}
			// The task has used up its postponements: it fails for
			// good. The queue stays away from the session that
			// refused it; the cookies are not such a session, and
			// the queue goes on with the other tasks (Issue #85).
		}
		// A download that was cut off mid-transfer keeps what it
		// fetched. The task goes back into the queue and continues from
		// there, at the front of it: a task that continues a download
		// does not wait behind the tasks that are queued after it
		// (Issue #64, #68).
		//
		// Only the failures that a second attempt can get past are
		// continued on their own: a video that is gone, a session that
		// is blocked or a login that is missing would fail the same way
		// again, and talking to YouTube again is the thing that makes it
		// worse. The partial files are kept in every case, so a person
		// can still continue the download by hand.
		if !noAutoResume && w.canAutoResume(task, code, bytes) {
			log.Printf("worker: task %s was cut off after %d bytes; it is queued again to continue from there",
				task.ID, bytes)
			// The place of the next attempt is reserved before this
			// attempt gives its slot up, so that the task continues
			// instead of waiting for the whole queue (Issue #68).
			var waiter *dlWaiter
			if gate != nil {
				waiter = gate.reserveTakeover()
			}
			if _, err := w.queueResume(task, waiter); err != nil {
				log.Printf("worker: could not queue task %s for a resume: %v", task.ID, err)
				if waiter != nil {
					// The place is not used: take it out of the queue.
					gate.discard(waiter)
				}
				if err := w.store.FailTask(task.ID, code, execErr.Error()); err != nil {
					log.Printf("worker: fail task %s: %v", task.ID, err)
				}
				return
			}
			return
		}
		log.Printf("worker: task %s (%s) failed: %v", task.ID, task.Type, execErr)
		if err := w.store.FailTask(task.ID, code, execErr.Error()); err != nil {
			log.Printf("worker: fail task %s: %v", task.ID, err)
		}
		return
	}
	log.Printf("worker: task %s (%s) succeeded", task.ID, task.Type)
	w.recordDownloadOutcome(task, true, "")
	if err := w.store.SucceedTask(task.ID); err != nil {
		log.Printf("worker: succeed task %s: %v", task.ID, err)
	}
}

// releaseTask hands a finished task back to the queue. The task keeps its
// status until the store writes the new one, and a start is refused for
// anything that is not queued, so the two cannot overlap.
//
// Only the entry of this attempt is removed: the attempt that took over
// after this one has an entry of its own (Issue #64).
func (w *Worker) releaseTask(taskID string, token uint64) {
	w.mu.Lock()
	if cur, ok := w.cancels[taskID]; ok && cur.token == token {
		delete(w.cancels, taskID)
	}
	w.mu.Unlock()
}

func (w *Worker) runIndex(task models.Task) error {
	src, ok := w.store.GetSource(task.EntityID)
	if !ok {
		return fmt.Errorf("source %s not found", task.EntityID)
	}

	log.Printf("worker: indexing source %s (%q) kind=%s dateAfter=%q", src.ID, src.URL, src.Kind, task.DateAfter)
	title, posterURL, videos, err := ytdlp.Index(src.URL, task.DateAfter)
	if err != nil {
		return fmt.Errorf("index %s: %w", src.URL, err)
	}
	log.Printf("worker: index result for %s: title=%q videos=%d", src.ID, title, len(videos))
	for i, v := range videos {
		if i < 5 {
			log.Printf("worker:   [%d] id=%q title=%q url=%q", i, v.ID, v.Title, v.URL)
		}
	}

	// Update the source title with the real name from yt-dlp
	if title != "" {
		if err := w.store.UpdateSourceTitle(src.ID, title); err != nil {
			log.Printf("worker: update title for source %s: %v", src.ID, err)
		}
	}

	// Auto-download poster if not already set
	if posterURL != "" && src.PosterPath == "" {
		posterDir := filepath.Join(w.downloadDir, ".posters")
		if err := os.MkdirAll(posterDir, 0o755); err == nil {
			posterPath := filepath.Join(posterDir, src.ID+".jpg")
			if err := downloadPoster(posterURL, posterPath); err != nil {
				log.Printf("worker: poster download for source %s: %v", src.ID, err)
			} else {
				if err := w.store.UpdateSourcePoster(src.ID, posterPath, posterURL); err != nil {
					log.Printf("worker: update poster for source %s: %v", src.ID, err)
				} else {
					log.Printf("worker: poster saved for source %s", src.ID)
				}
			}
		}
	}

	items := make([]models.MediaItem, len(videos))
	for i, v := range videos {
		items[i] = models.MediaItem{
			SourceID:      src.ID,
			VideoID:       v.ID,
			Title:         v.Title,
			Channel:       v.Channel,
			URL:           v.URL,
			Duration:      v.Duration,
			PlaylistIndex: i + 1, // 1-based
			Status:        models.MediaItemStatusPending,
		}
		if v.UploadDate != "" {
			if t, err := time.Parse("20060102", v.UploadDate); err == nil {
				items[i].UploadDate = &t
			}
		}
	}

	created, err := w.store.CreateMediaItems(items)
	if err != nil {
		return err
	}
	log.Printf("worker: created %d new media item(s) for source %s", len(created), src.ID)

	// Auto-download: queue and start the downloads for the new videos.
	//
	// Only the videos this index found are queued. Queueing the whole
	// pending list of the source would put its backlog into the queue as
	// well, and a burst like that is what gets a session limited
	// (Issue #28).
	log.Printf("worker: source %s autoDownload=%v created=%d", src.ID, task.AutoDownload, len(created))
	if task.AutoDownload && len(created) > 0 {
		newIDs := make([]string, 0, len(created))
		for _, it := range created {
			newIDs = append(newIDs, it.ID)
		}
		dlTasks, err := w.store.CreateDownloadTasksForItems(newIDs)
		if err != nil {
			log.Printf("worker: auto-download setup for source %s: %v", src.ID, err)
			return nil // index itself succeeded
		}
		for _, dt := range dlTasks {
			if _, err := w.StartTask(dt.ID); err != nil {
				log.Printf("worker: auto-start download task %s: %v", dt.ID, err)
			}
		}
		log.Printf("worker: auto-started %d download task(s) for source %s", len(dlTasks), src.ID)
	}

	// Auto-cleanup: -1 = keep forever, 0 = use global default, >0 = specific days
	retDays := src.RetentionDays
	if retDays == -1 {
		retDays = 0
	} else if retDays == 0 {
		retDays = w.store.GetConfig().DefaultRetentionDays
	}
	if retDays > 0 {
		filePaths, removed := w.store.CleanupSource(src.ID, retDays)
		if removed > 0 {
			for _, fp := range filePaths {
				os.Remove(fp)
			}
			log.Printf("worker: auto-cleanup removed %d old item(s) for source %s", removed, src.ID)
		}
	}

	return nil
}

func (w *Worker) runDownload(ctx context.Context, task models.Task) (err error) {
	// A session that YouTube limited is remembered, so that the queue stops
	// talking to it (Issue #28).
	defer func() {
		if isRateLimited(err) {
			w.noteRateLimit()
		}
	}()

	item, ok := w.store.GetMediaItem(task.EntityID)
	if !ok {
		return fmt.Errorf("media item %s not found", task.EntityID)
	}

	// A session that YouTube limited must not be talked to again before it
	// has cooled down. The queue waits instead of hammering the same block
	// (Issue #28).
	if err := w.rateLimitWait(); err != nil {
		return err
	}
	// A PO token provider that comes up after the app started is worth
	// picking up. The check is remembered for a few minutes, so this costs
	// nothing most of the time (Issue #29).
	ytdlp.RefreshPOTokenProvider()
	w.noteDownloadStarted()

	log.Printf("worker: downloading %q — %q", item.VideoID, item.Title)
	if err := w.store.UpdateMediaItemStatus(item.ID, models.MediaItemStatusDownloading, "", "", 0); err != nil {
		return err
	}

	// Series mode takes over path planning (season dirs, episode numbers,
	// NFO, thumbnails). Legacy template behavior is untouched when disabled.
	if src, ok := w.store.GetSource(item.SourceID); ok && w.seriesOptions(src).Enabled {
		return w.runDownloadSeries(ctx, task, item)
	}

	cfg := w.store.GetConfig()
	// Use playlist-specific template if the source is a playlist or collection
	tmpl := cfg.FilenameTemplate
	if src, ok := w.store.GetSource(item.SourceID); ok && (src.Kind == models.SourceKindPlaylist || src.Kind == models.SourceKindCollection) {
		tmpl = cfg.PlaylistTemplate
	}
	// Replace playlist-specific template vars — yt-dlp doesn't have playlist
	// context when downloading individual video URLs
	if src, ok := w.store.GetSource(item.SourceID); ok {
		// Sanitize title for path safety (critical for user-named collections)
		title := store.SanitizeCollectionName(src.Title)
		// A literal % in the name would be read as a yt-dlp output field
		// and expanded into the path. %% is yt-dlp's escape for a
		// literal percent sign.
		title = strings.ReplaceAll(title, "%", "%%")
		tmpl = strings.Replace(tmpl, "%(playlist_title,uploader,channel,id)s", title, 1)
	}
	if item.PlaylistIndex > 0 {
		tmpl = strings.Replace(tmpl, "%(playlist_index)03d", fmt.Sprintf("%03d", item.PlaylistIndex), 1)
	}
	// A download that writes straight into the media directory leaves its
	// partial files there. A task that resumes keeps them, so yt-dlp
	// continues where it stopped; every other attempt starts from the top
	// (Issue #64).
	if !task.Resume {
		w.removeVideoPartials(item.VideoID)
	}
	filePath, err := w.downloadWatched(ctx, task, false, func(c context.Context) (string, error) {
		return ytdlp.Download(c, item.URL, w.downloadDir, tmpl, cfg.VideoFormat)
	})
	if err != nil && isCookieInvalid(err) {
		// The account cookies were refused. A video that anybody may
		// watch is still there for a guest, so the download is tried
		// once without them before the task waits for a new export
		// (Issue #90).
		w.noteCookieInvalid()
		filePath, err = w.downloadAsGuest(ctx, task, item, tmpl, cfg.VideoFormat)
	}
	if err != nil {
		dlErr := fmt.Errorf("download %s: %w", item.URL, err)
		_ = w.store.UpdateMediaItemFailure(item.ID, models.MediaItemStatusFailed, "", failureCode(dlErr), dlErr.Error())
		return dlErr
	}

	// Get file size
	var fileSize int64
	if fi, err := os.Stat(filePath); err == nil {
		fileSize = fi.Size()
	}
	// A download that goes through says the session works again: the
	// strikes of the pauses it caused are cleared (Issue #76).
	w.noteDownloadSucceeded()
	return w.store.UpdateMediaItemStatus(item.ID, models.MediaItemStatusDone, filePath, "", fileSize)
}

// downloadAsGuest downloads a video without the account cookies.
//
// The account cookies were refused. A video that anybody may watch is
// still there for a guest, so it is tried once without them: only a video
// that really needs the account — a members-only or a private one — waits
// for a new export of the cookies (Issue #90).
//
// The failure that is reported is the one of the guest attempt, except
// when the guest is refused the video as well: then the account is what
// is missing, and the task waits for new cookies.
func (w *Worker) downloadAsGuest(ctx context.Context, task models.Task, item models.MediaItem, tmpl, format string) (string, error) {
	path, err := w.downloadWatched(ctx, task, false, func(c context.Context) (string, error) {
		return ytdlp.DownloadGuest(c, item.URL, w.downloadDir, tmpl, format)
	})
	if err == nil {
		log.Printf("worker: the video was fetched as a guest; the account cookies were refused")
		return path, nil
	}
	if needsTheAccount(err) {
		// The video needs the account after all: the account is what is
		// missing, and the task waits for new cookies.
		log.Printf("worker: the video needs the account as well; the task waits for new cookies")
		return "", ytdlp.NewError(ytdlp.KindCookieInvalid, ytdlp.StderrOf(err), err)
	}
	return "", err
}

// needsTheAccount tells whether a guest was refused a video that only the
// account may see.
//
// A video that is really gone is not such a video: it is gone for
// everybody, and waiting for new cookies would not bring it back
// (Issue #90).
func needsTheAccount(err error) bool {
	kind, ok := ytdlp.KindOf(err)
	if !ok {
		return false
	}
	switch kind {
	case ytdlp.KindAuth, ytdlp.KindAgeGate:
		// The age gate is answered from the session: a guest gets it
		// as well, and waits for the cookies.
		return true
	case ytdlp.KindUnavail:
		return !ytdlp.VideoIsGone(ytdlp.StderrOf(err))
	}
	return false
}

// isCookieInvalid tells whether a failure is the account cookies being
// refused (Issue #75).
func isCookieInvalid(err error) bool {
	kind, ok := ytdlp.KindOf(err)
	return ok && kind == ytdlp.KindCookieInvalid
}

// downloadPoster downloads an image from url and saves it to destPath.
// Validates content type and enforces a 2MB size limit.
func downloadPoster(url, destPath string) error {
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return fmt.Errorf("fetch: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	ct := resp.Header.Get("Content-Type")
	if !strings.HasPrefix(ct, "image/") {
		return fmt.Errorf("not an image: %s", ct)
	}

	// Limit to 2MB
	limited := io.LimitReader(resp.Body, 2<<20)
	tmp := destPath + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, limited); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	f.Close()
	return os.Rename(tmp, destPath)
}

// failureCode says what kind of failure it was.
//
// The codes exist so that a video that is gone can be told apart from a
// session that was rate-limited: the first needs no action, the second
// clears by itself and the queue should wait (Issue #6).
func failureCode(err error) string {
	if errors.Is(err, errStalledDownload) {
		return "stalled"
	}
	var yerr *ytdlp.Error
	if errors.As(err, &yerr) {
		switch yerr.Kind {
		case ytdlp.KindRateLimit:
			return "rate_limited"
		case ytdlp.KindBotCheck:
			return "bot_check"
		case ytdlp.KindAgeGate:
			return "age_gate"
		case ytdlp.KindCaptcha:
			return "captcha"
		case ytdlp.KindAuth:
			return "auth_required"
		case ytdlp.KindUnavail:
			return "unavailable"
		case ytdlp.KindInternal:
			return "extractor_internal"
		case ytdlp.KindNetwork:
			return "network"
		case ytdlp.KindFormatUnavailable:
			return "format_unavailable"
		case ytdlp.KindNoFormats:
			return "no_formats"
		case ytdlp.KindCookieInvalid:
			return "cookie_invalid"
		}
	}
	return "execution_failed"
}

// downloadPause is the default pause between two yt-dlp runs, and
// downloadPauseJitter the spread around it. YouTube throttles a session by
// the number of requests it sees; a queue that empties itself in seconds is
// what got a production session limited for an hour (Issue #28).
//
// The wiki asks for 5 to 10 seconds between downloads, so the pause is five
// seconds plus up to five of jitter. The base is configurable (Settings →
// Download interval); these are the values a fresh install uses.
const (
	downloadPause       = 5 * time.Second
	downloadPauseJitter = 5 * time.Second
)

// downloadInterval returns the gap between two yt-dlp runs. The base is the
// configured interval; the jitter is added on top so a batch of downloads
// does not arrive as a metronome.
//
// The jitter never exceeds the base, so a one second setting stays under
// two seconds and the default keeps the five to ten seconds the wiki asks
// for.
func (w *Worker) downloadInterval() time.Duration {
	configured := w.baseDownloadInterval()
	base := configured * time.Duration(w.intervalFactor())
	jitter := configured
	if jitter > downloadPauseJitter {
		jitter = downloadPauseJitter
	}
	if jitter <= 0 {
		return base
	}
	return base + time.Duration(rand.Int63n(int64(jitter)))
}

// baseDownloadInterval returns the configured gap between two yt-dlp runs,
// before the jitter and before the adaptive factor.
func (w *Worker) baseDownloadInterval() time.Duration {
	base := downloadPause
	if w.store != nil {
		if secs := w.store.GetConfig().DownloadIntervalSeconds; secs > 0 {
			base = time.Duration(secs) * time.Second
		}
	}
	return base
}

// rateLimitCooldown is how long the session is left alone after YouTube
// limits it, and rateLimitCooldownMax the longest pause. The limit lasts "up
// to an hour"; the first pause is shorter, so one bad minute does not stall
// the queue for an hour, and a repeated hit lengthens it.
const (
	rateLimitCooldown    = 10 * time.Minute
	rateLimitCooldownMax = 60 * time.Minute
)

// waitDownloadPause waits until the previous download is old enough for the
// next one to start, and reserves the slot while it waits.
//
// The reservation is what makes the pause hold. Two workers that arrive at
// the same time used to read the same old timestamp, wait the same time and
// then start together — a burst of two requests, which is what gets a
// session limited (Issue #28). Reserving the slot under the lock makes the
// second one queue behind the first.
func (w *Worker) waitDownloadPause(ctx context.Context) error {
	pause := w.downloadInterval()

	w.mu.Lock()
	now := time.Now()
	start := now
	if w.nextDownloadAt.After(start) {
		start = w.nextDownloadAt
	}
	// The next worker has to wait for this one, so the watermark moves on by
	// the pause.
	w.nextDownloadAt = start.Add(pause)
	// The slot reserved here is the one the queue counts down to. A later
	// reservation is further out, so it never replaces an earlier one that
	// is still ahead of us.
	if w.pendingStartAt.IsZero() || !w.pendingStartAt.After(now) || start.Before(w.pendingStartAt) {
		w.pendingStartAt = start
	}
	w.mu.Unlock()

	wait := start.Sub(now)
	if wait <= 0 {
		return nil
	}
	select {
	case <-time.After(wait):
		return nil
	case <-ctx.Done():
		// The reservation is abandoned: nobody is going to start at that
		// slot, so the queue must not count down to it.
		w.mu.Lock()
		if w.pendingStartAt.Equal(start) {
			w.pendingStartAt = time.Time{}
		}
		w.mu.Unlock()
		return ctx.Err()
	}
}

// noteDownloadStarted records that a download is starting.
func (w *Worker) noteDownloadStarted() {
	base := w.baseDownloadInterval() * time.Duration(w.intervalFactor())
	w.mu.Lock()
	// The watermark only moves forward: a worker that is already waiting has
	// reserved its slot, and this must not hand that slot back.
	if earliest := time.Now().Add(base); earliest.After(w.nextDownloadAt) {
		w.nextDownloadAt = earliest
	}
	w.mu.Unlock()
}

// NextDownloadStart reports when the next queued download is expected to
// begin: the slot it reserved, or the pacing watermark, whichever is
// earlier. A zero time means the next download may start now.
//
// The Tasks view counts down to this moment, so a queue that is waiting for
// its turn says so instead of looking stuck.
func (w *Worker) NextDownloadStart() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	// The slot a waiting download reserved is the earliest one there is.
	next := w.nextDownloadAt
	if p := w.pendingStartAt; p.After(now) && p.Before(next) {
		next = p
	}
	if !next.After(now) {
		return time.Time{}
	}
	return next
}

// RateLimitUntil reports the end of a rate-limit cooldown, and whether the
// session is cooling down at all. A limited session is not talked to, so
// the queue says so rather than promising a start.
func (w *Worker) RateLimitUntil() (time.Time, bool) {
	return w.rateLimitPause()
}

// IsDispatched reports whether the worker has already picked a task up. A
// dispatched task keeps its queued status while it waits for its slot, so
// the view has to know the difference: it can be stopped, but not started
// again.
func (w *Worker) IsDispatched(taskID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.cancels[taskID]
	return ok
}

// DispatchedTasks returns the ids of the tasks the worker is running or
// waiting to run.
func (w *Worker) DispatchedTasks() map[string]bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make(map[string]bool, len(w.cancels))
	for id := range w.cancels {
		out[id] = true
	}
	return out
}

// noteRateLimit records that YouTube limited the session and lengthens the
// pause. Talking to a limited session only extends the block.
func (w *Worker) noteRateLimit() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.rateLimitStrikes++
	pause := rateLimitCooldown
	for i := 1; i < w.rateLimitStrikes && pause < rateLimitCooldownMax; i++ {
		pause *= 2
	}
	if pause > rateLimitCooldownMax {
		pause = rateLimitCooldownMax
	}
	w.rateLimitUntil = time.Now().Add(pause)
	log.Printf("worker: youtube limited the session; the queue waits %s (until %s)",
		pause, w.rateLimitUntil.Format("2006-01-02 15:04:05"))
}

// rateLimitPause reports whether the session is still cooling down, and
// until when.
func (w *Worker) rateLimitPause() (time.Time, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.rateLimitUntil.IsZero() || time.Now().After(w.rateLimitUntil) {
		return time.Time{}, false
	}
	return w.rateLimitUntil, true
}

// rateLimitWait returns the error a download has to fail with while the
// session is cooling down, and nil when the session may be talked to.
func (w *Worker) rateLimitWait() error {
	until, paused := w.rateLimitPause()
	if !paused {
		return nil
	}
	return &ytdlp.Error{
		Kind: ytdlp.KindRateLimit,
		Msg: fmt.Sprintf("YouTube 对这次会话限流了。队列已暂停，%s 之后再继续。",
			until.Format("2006-01-02 15:04:05")),
	}
}

// isRateLimited reports whether a failure is YouTube limiting the session.
func isRateLimited(err error) bool {
	var yerr *ytdlp.Error
	if !errors.As(err, &yerr) {
		return false
	}
	return yerr.Kind == ytdlp.KindRateLimit
}
