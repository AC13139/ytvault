package worker

// The pauses of the download queue (Issue #75, #76, #85).
//
// One thing stops the queue, and it clears by itself:
//
//   - YouTube refuses the session as a bot. The block lasts a few
//     minutes, and the videos that failed during it often go through
//     after it (Issue #76).
//
// The account cookies the browser rotated are a different thing: they do
// not stop the queue. yt-dlp goes on as a guest when it cannot use them,
// and the downloads that go through as a guest are the majority — a queue
// that stops for the cookies stops for nothing (Issue #85). A task that
// could not be fetched waits for new cookies instead, and the queue goes
// on with the other tasks.
//
// A task that runs into either of them is not given up on: it waits in the
// queue, with the reason on it, and is tried again when the session has
// cooled down.

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	"ytvault/internal/models"
	"ytvault/internal/store"
	"ytvault/internal/ytdlp"
)

// cookieState is what the last check of the account cookies found.
//
// The states are kept apart because they mean different things to the
// queue: a task that waits for the cookies is only let go when a check
// says that they work (Issue #83, #85).
type cookieState int

const (
	// cookieUnknown means that no check was made yet, or that the last
	// check failed without saying anything about the cookies.
	cookieUnknown cookieState = iota
	// cookieOK means that the cookies still work.
	cookieOK
	// cookieStale means that the browser rotated them.
	cookieStale
)

// PauseReason says why the download queue is paused.
type PauseReason string

const (
	// PauseNone means the queue is running.
	PauseNone PauseReason = ""
	// PauseRateLimit is YouTube throttling the session (Issue #28).
	PauseRateLimit PauseReason = "rate_limited"
	// PauseBotCheck is YouTube refusing the session as a bot (Issue #76).
	PauseBotCheck PauseReason = "bot_check"
	// PauseCookieInvalid is not a pause of the queue: it is the reason a
	// task waits for new cookies. The queue goes on with the other tasks
	// (Issue #85).
	PauseCookieInvalid PauseReason = "cookie_invalid"
)

const (
	// botCheckCooldown is how long the queue stays away from YouTube
	// after a bot check, and botCheckCooldownMax the longest pause. The
	// blocks that were measured last a few minutes, so the pause is
	// short and grows with every hit (Issue #76).
	botCheckCooldown    = 5 * time.Minute
	botCheckCooldownMax = 15 * time.Minute
	// cookieCheckInterval is the smallest gap between two checks of the
	// account cookies. Every check is one request to YouTube, and a
	// session that is talked to too often is a session that gets limited
	// (Issue #28, #75).
	cookieCheckInterval = 30 * time.Minute
	// cookieCheckRetry is the gap after a check that failed for a reason
	// of its own: the cookies may well work, and the tasks that wait for
	// them should not wait long for the answer (Issue #85).
	cookieCheckRetry = 5 * time.Minute
	// watchInterval is how often the worker looks at the state of the
	// session.
	watchInterval = 30 * time.Second
)

// QueuePause reports why the download queue is paused and until when.
//
// A rate limit outlasts a bot check, and it is the pause that is waited
// out (Issue #28, #76). The cookies are not a pause of the queue: a
// download may go through as a guest, and the queue that stops for the
// cookies stops for nothing (Issue #85).
func (w *Worker) QueuePause() (PauseReason, time.Time, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()

	reason := PauseNone
	var until time.Time
	if w.rateLimitUntil.After(now) {
		reason, until = PauseRateLimit, w.rateLimitUntil
	}
	if w.botCheckUntil.After(now) && w.botCheckUntil.After(until) {
		reason, until = PauseBotCheck, w.botCheckUntil
	}
	if reason == PauseNone {
		return PauseNone, time.Time{}, false
	}
	return reason, until, true
}

// PauseInfo describes a pause of the queue, for the view.
type PauseInfo struct {
	// Reason says why the queue is paused.
	Reason PauseReason
	// Until is when the queue looks at the session again.
	Until time.Time
}

// Pause reports the pause of the queue, if there is one.
//
// The queue is paused when YouTube refuses the session. It is also
// waiting, without being paused, when every task that waits is waiting
// for new cookies: nothing can run then, and the view has to say so
// (Issue #85).
func (w *Worker) Pause() (PauseInfo, bool) {
	reason, until, paused := w.QueuePause()
	if !paused {
		if w.waitingForCookies() {
			return PauseInfo{Reason: PauseCookieInvalid}, true
		}
		return PauseInfo{}, false
	}
	// A moment that has passed is no moment to count down to: the queue
	// looks at the session again, and the view says how long that is
	// left rather than a negative number.
	if !until.After(time.Now()) {
		until = time.Now()
	}
	return PauseInfo{Reason: reason, Until: until}, true
}

// waitingForCookies tells whether the queue has nothing to do but wait for
// new cookies.
//
// It is the case when every task that waits is waiting for the cookies
// and nothing runs: the queue is not stopped, but it cannot go on either,
// and the view has to say that (Issue #85).
func (w *Worker) waitingForCookies() bool {
	tasks := w.store.ListQueuedDownloadTasks()
	if len(tasks) == 0 {
		return false
	}
	for _, t := range tasks {
		if t.DeferReason != string(PauseCookieInvalid) {
			return false
		}
		if w.cookieWaitOver(t) {
			// The task may run: the queue is not waiting for the
			// cookies.
			return false
		}
	}
	// A download that waits for its slot is work that is on its way.
	return len(w.DispatchedTasks()) == 0
}

// noteBotCheck records that YouTube refused the session and says until
// when the queue stays away from it.
//
// The pause grows with every hit: a session that is refused again and
// again is not going to get better sooner (Issue #76).
func (w *Worker) noteBotCheck() time.Time {
	w.mu.Lock()
	w.botCheckStrikes++
	pause := botCheckCooldown
	for i := 1; i < w.botCheckStrikes && pause < botCheckCooldownMax; i++ {
		pause *= 2
	}
	if pause > botCheckCooldownMax {
		pause = botCheckCooldownMax
	}
	w.botCheckUntil = time.Now().Add(pause)
	until := w.botCheckUntil
	w.mu.Unlock()

	log.Printf("worker: youtube refused the session as a bot; the queue waits %s (until %s)",
		pause, until.Format("2006-01-02 15:04:05"))
	w.StartWatcher()
	return until
}

// noteCookieInvalid records that the account cookies are no longer valid.
//
// The queue does not stop for it: yt-dlp goes on as a guest, and the
// downloads that go through as a guest are the majority. The task that
// could not be fetched waits for new cookies instead (Issue #85).
func (w *Worker) noteCookieInvalid() {
	w.mu.Lock()
	changed := w.cookieState != cookieStale
	w.cookieState = cookieStale
	w.cookieCheckMsg = "cookies 已失效（浏览器把它们轮转了），请重新导出 cookies。"
	// The verdict about the cookies replaces the reason why a check
	// could not be made: the cookies are known now.
	w.cookieCheckErr = ""
	w.mu.Unlock()
	if changed {
		log.Printf("worker: the account cookies are no longer valid")
	}
	w.StartWatcher()
}

// liftExpiredPause ends a pause that is over, and reports whether there was
// one.
//
// A pause that is over is not a pause any more, so the queue does not
// report it — but the tasks that waited for it are still waiting, and they
// are started again (Issue #28, #76).
func (w *Worker) liftExpiredPause() bool {
	w.mu.Lock()
	now := time.Now()
	expired := false
	if !w.rateLimitUntil.IsZero() && !w.rateLimitUntil.After(now) {
		w.rateLimitUntil = time.Time{}
		expired = true
	}
	if !w.botCheckUntil.IsZero() && !w.botCheckUntil.After(now) {
		w.botCheckUntil = time.Time{}
		expired = true
	}
	w.mu.Unlock()
	return expired
}

// noteDownloadSucceeded clears the strikes of the session: a download that
// goes through says the session works again (Issue #76).
func (w *Worker) noteDownloadSucceeded() {
	w.mu.Lock()
	w.botCheckStrikes = 0
	w.mu.Unlock()
}

// noteFailure records that a failure of this kind has to be waited out, and
// reports until when.
func (w *Worker) noteFailure(reason PauseReason) time.Time {
	switch reason {
	case PauseBotCheck:
		return w.noteBotCheck()
	case PauseCookieInvalid:
		// The cookies are stale. The queue does not stop for that — a
		// download may go through as a guest — but the task that could
		// not waits for new cookies (Issue #85).
		w.noteCookieInvalid()
	}
	return time.Time{}
}

// deferMessage is what the view says about a task that was refused and is
// tried again later.
func deferMessage(reason PauseReason, until time.Time, attempt, max int) string {
	switch reason {
	case PauseBotCheck:
		return fmt.Sprintf("因机器人检测被推迟，将在 %s 重试（第 %d/%d 次）。", until.Format("15:04"), attempt, max)
	case PauseCookieInvalid:
		return fmt.Sprintf("cookies 已失效，这个任务在等新的 cookies（重新导出后会自动继续，第 %d/%d 次）。", attempt, max)
	}
	return pauseMessage(reason, until)
}

// deferrableFailure are the failures that clear by themselves: the queue
// waits for the session to cool down and tries the task again.
//
// A video that is gone does not clear by itself, and neither does a
// network failure that keeps coming back (Issue #75, #76).
func deferrableFailure(code string) (PauseReason, bool) {
	switch code {
	case "bot_check":
		return PauseBotCheck, true
	case "cookie_invalid":
		return PauseCookieInvalid, true
	}
	return PauseNone, false
}

// canDefer reports whether the task may be postponed once more.
//
// The count is the one the task carries: a task that is postponed over and
// over would keep talking to YouTube, which is the thing that makes the
// session worse (Issue #76).
func (w *Worker) canDefer(task models.Task) bool {
	if task.Type != "download" {
		return false
	}
	return task.DeferAttempts < w.maxDeferAttempts()
}

// maxDeferAttempts is how often a task is postponed, as the setting says
// (Issue #76).
func (w *Worker) maxDeferAttempts() int {
	n := w.store.GetConfig().MaxBotCheckRetries
	if n < 1 {
		n = store.DefaultMaxBotCheckRetries
	}
	return n
}

// deferTask puts a task back into the queue because the session cannot be
// talked to right now.
//
// The task keeps its error, so the view can say why it waits, and it is
// tried again when the session has cooled down (Issue #75, #76).
func (w *Worker) deferTask(task models.Task, reason PauseReason, message string, retryAt *time.Time, countAttempt bool) {
	attempts := task.DeferAttempts
	if countAttempt {
		attempts++
	}
	if _, err := w.store.DeferTask(task.ID, string(reason), message, retryAt, attempts); err != nil {
		log.Printf("worker: could not postpone task %s: %v", task.ID, err)
		if err := w.store.FailTask(task.ID, string(reason), message); err != nil {
			log.Printf("worker: fail task %s: %v", task.ID, err)
		}
		return
	}
	log.Printf("worker: task %s is postponed: %s", task.ID, message)
}

// deferForPause postpones a task because the queue is paused.
//
// The task did not fail: it was not even tried. It waits its turn like any
// other queued task, and it says why (Issue #75, #76).
func (w *Worker) deferForPause(task models.Task, reason PauseReason, until time.Time) {
	moment := until
	w.deferTask(task, reason, pauseMessage(reason, until), &moment, false)
}

// pauseMessage is what the view says about a task that waits for the
// session.
func pauseMessage(reason PauseReason, until time.Time) string {
	switch reason {
	case PauseBotCheck:
		return fmt.Sprintf("因机器人检测被推迟，将在 %s 重试。", until.Format("15:04"))
	case PauseRateLimit:
		return fmt.Sprintf("YouTube 限流了这次会话，队列已暂停，%s 之后再继续。", until.Format("15:04"))
	}
	return "队列已暂停，稍后继续。"
}

// resumeQueue starts the tasks that can run now.
//
// It is the way the queue keeps itself fed: a task that was postponed, that
// was re-queued or that waited for a moment to come is started again as
// soon as it can run (Issue #87).
//
// The queue is only resumed when nothing holds it any more: a rate limit
// that is still running keeps the tasks waiting (Issue #28).
func (w *Worker) resumeQueue() {
	if _, _, paused := w.QueuePause(); paused {
		return
	}
	for _, t := range w.runnableTasks() {
		if w.IsDispatched(t.ID) {
			continue
		}
		if _, err := w.StartTask(t.ID); err != nil {
			log.Printf("worker: could not start the waiting task %s: %v", t.ID, err)
		}
	}
}

// runnableTasks returns the queued download tasks that can run now.
//
// A task that waits for new cookies waits for a person: only a new export
// ends that wait, so it is left alone until the cookie file is replaced
// or the user says that the cookies are new (Issue #85, #91).
//
// A task that waits for a session that has cooled down is not held back
// here: the cooldown is the pause of the queue, and the queue is only
// asked for tasks when it is not paused (Issue #76).
func (w *Worker) runnableTasks() []models.Task {
	var out []models.Task
	for _, t := range w.store.ListQueuedDownloadTasks() {
		if t.DeferReason == string(PauseCookieInvalid) && !w.cookieWaitOver(t) {
			continue
		}
		out = append(out, t)
	}
	return out
}

// cookieWaitOver tells whether a task that waits for new cookies may run
// now.
//
// The wait ends when the cookie file was replaced after the task was
// postponed, when the user says that the cookies are new, or when a check
// found that the cookies work (Issue #91).
//
// A check that could not be made does not end the wait and does not begin
// one: the check is a hint, and on an exit where it cannot be made it
// would keep the queue waiting for cookies that are fine (Issue #91).
func (w *Worker) cookieWaitOver(t models.Task) bool {
	moment := deferredAt(t)
	// A new export releases the tasks before the check: the check can
	// fail on an exit where it cannot be made, and waiting for it would
	// keep the queue waiting for cookies that are fine (Issue #91, #98).
	if w.cookieFileChangedAfter(moment) {
		return true
	}
	if w.cookieContentChangedAfter(moment) {
		return true
	}
	if w.cookieOverrideAfter(moment) {
		return true
	}
	return w.cookiesWorkSince(moment)
}

// deferredAt says when the task was postponed the last time.
//
// It is the moment the postponement happened, not the moment the task
// was last written: a download that was cut off records its bytes and
// moves the task, and that must not look like a new postponement
// (Issue #91).
func deferredAt(t models.Task) time.Time {
	if !t.DeferredAt.IsZero() {
		return t.DeferredAt
	}
	// A task that was stored before the moment was kept: the moment it
	// was last written is the best guess.
	return t.UpdatedAt
}

// cookieFileChangedAfter tells whether the cookie file was written after
// the given moment.
//
// The file is what a person replaces when they export the cookies again,
// and the app never writes it itself: yt-dlp works on a copy of it
// (Issue #75).
func (w *Worker) cookieFileChangedAfter(moment time.Time) bool {
	if w.cookiesPath == "" {
		return false
	}
	fi, err := os.Stat(w.cookiesPath)
	if err != nil {
		return false
	}
	return fi.ModTime().After(moment)
}

// cookieContentChangedAfter tells whether the worker saw a new export
// (different content) after the given moment (Issue #98).
//
// The mtime is not enough: a copy that keeps the old timestamps writes
// new cookies without moving it.
func (w *Worker) cookieContentChangedAfter(moment time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cookieChangedAt.After(moment)
}

// cookieOverrideAfter tells whether the user released the tasks that wait
// for cookies after the given moment.
func (w *Worker) cookieOverrideAfter(moment time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cookieOverrideAt.After(moment)
}

// cookiesWorkSince tells whether a check of the account cookies found
// them working after the given moment.
//
// The moment matters: a check that found the cookies working before the
// task was postponed says nothing about them now, and releasing the task
// on it would spend its attempts on a guess (Issue #85, #91).
//
// A check that failed says nothing about the cookies either way: it is
// not an answer, and the wait goes on (Issue #91).
func (w *Worker) cookiesWorkSince(moment time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cookieState == cookieOK && w.cookieOKAt.After(moment)
}

// ── The watcher ───────────────────────────────────────────────────────────────

// StartWatcher starts the goroutine that keeps an eye on the session.
//
// It lifts a pause that is over and starts the tasks that waited for it,
// and it checks the cookies when a download is waiting, so that invalid
// cookies are found before a download is refused because of them
// (Issue #75, #76).
//
// A watcher that was stopped is not started again: the worker is on its
// way down, and a goroutine that nobody ends is a goroutine that outlives
// the process' owner.
func (w *Worker) StartWatcher() {
	w.mu.Lock()
	if w.watcherRunning || w.watcherStopped {
		w.mu.Unlock()
		return
	}
	w.watcherRunning = true
	w.watcherStop = make(chan struct{})
	stop := w.watcherStop
	w.mu.Unlock()

	go w.watch(stop)
}

// Stop stops the watcher.
func (w *Worker) Stop() {
	w.mu.Lock()
	stop := w.watcherStop
	w.watcherStop = nil
	w.watcherRunning = false
	w.watcherStopped = true
	cancel := w.checkCancel
	w.checkCancel = nil
	w.mu.Unlock()
	if stop != nil {
		close(stop)
	}
	// A check that is running is ended with the worker (Issue #91).
	if cancel != nil {
		cancel()
	}
}

// watch is the loop of the watcher.
func (w *Worker) watch(stop chan struct{}) {
	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			w.tick()
		}
	}
}

// tick does the periodic work of the watcher.
func (w *Worker) tick() {
	// The cookies file may have been replaced outside the app: a
	// scheduled export is the way the cookies come back (Issue #98).
	w.detectCookieFileChange()
	if _, _, paused := w.QueuePause(); paused {
		// The session is refused: the tasks wait for the cooldown to be
		// over (Issue #28, #76).
		return
	}
	// A pause that is over: the tasks that waited for it are started
	// again (Issue #28, #76).
	w.liftExpiredPause()
	// The queue runs: the tasks that wait in it are picked up. A task
	// that was postponed, re-queued or that waited for a moment to come
	// is not left waiting for nobody (Issue #87).
	w.resumeQueue()
	// The cookies are checked now and then, so that invalid cookies are
	// found before a download is refused because of them (Issue #75).
	//
	// The check runs in its own goroutine: it talks to YouTube, and a
	// route that is cut off makes it wait for its timeout. The watcher
	// must go on feeding the queue while it does (Issue #91).
	if w.cookieCheckRequested() || w.cookieCheckDue() {
		go w.checkCookies()
	}
}

// queueBusy reports whether there is work waiting: a download in the queue
// or one that runs.
//
// A task that waits for new cookies counts: the check is what tells that
// the cookies work again, and the file may also have been replaced
// outside the app (Issue #85).
func (w *Worker) queueBusy() bool {
	for _, t := range w.store.ListTasks() {
		if t.Type != "download" {
			continue
		}
		if t.Status == models.TaskStatusQueued || t.Status == models.TaskStatusRunning {
			return true
		}
	}
	return false
}

// cookieCheckDue reports whether the cookies are due for a check.
//
// The check only happens when it can matter: when a download is waiting.
// Every check is a request to YouTube, and a session that is talked to too
// often is a session that gets limited (Issue #28, #75).
func (w *Worker) cookieCheckDue() bool {
	w.mu.Lock()
	last := w.lastCookieCheck
	w.mu.Unlock()
	if time.Since(last) < cookieCheckInterval {
		return false
	}
	return w.queueBusy()
}

// checkCookies asks yt-dlp whether the account cookies still work.
//
// The check costs one request to YouTube, so it only runs when it is worth
// it: when a download is waiting (Issue #75).
//
// Only one check runs at a time. A second one would talk to YouTube twice
// for the same answer, and the two would race over the cookie file.
func (w *Worker) checkCookies() {
	path := w.cookiesPath
	if path == "" {
		return
	}
	if _, err := os.Stat(path); err != nil {
		// There are no cookies: there is nothing to check, and a
		// download without them is a download as a guest.
		return
	}
	w.mu.Lock()
	if w.checkRunning {
		// A check is already running. It is asked to run again when it
		// is done, because the cookies may have changed in between.
		w.checkPending = true
		w.mu.Unlock()
		return
	}
	wanted := w.cookieCheckWanted
	if !wanted && time.Since(w.lastCookieCheck) < cookieCheckInterval && !w.checkPending {
		w.mu.Unlock()
		return
	}
	if w.watcherStopped {
		// The worker is stopping: no check is worth starting.
		w.mu.Unlock()
		return
	}
	// The check is ended when the worker stops: it talks to YouTube, and
	// a yt-dlp that is left behind would keep talking after the app is
	// gone (Issue #91).
	ctx, cancel := context.WithCancel(context.Background())
	w.checkRunning = true
	w.cookieCheckWanted = false
	w.checkPending = false
	w.checkCancel = cancel
	w.lastCookieCheck = time.Now()
	w.mu.Unlock()
	defer cancel()

	defer func() {
		w.mu.Lock()
		w.checkRunning = false
		w.checkCancel = nil
		pending := w.checkPending
		w.checkPending = false
		if pending {
			// The cookies changed while the check was running: the
			// next check is due now rather than after the interval.
			w.lastCookieCheck = time.Now().Add(-cookieCheckInterval)
		}
		w.mu.Unlock()
		if pending {
			go w.checkCookies()
		}
	}()

	// The verdict is the one the view gets, so that the button in the
	// view and the queue never disagree about the same file (Issue #83).
	//
	// What the check found holds from when it began: a check that began
	// before a task was postponed does not say the cookies work after
	// it (Issue #91).
	started := time.Now()
	verdict := ytdlp.CheckCookieFile(ctx, path)
	switch {
	case verdict.Stale:
		// The cookies are stale, even when the check itself got
		// through: the browser rotated them and yt-dlp says so.
		log.Printf("worker: the account cookies are no longer valid")
		w.rememberCookieCheck(cookieStale, verdict.Message, started)
	case verdict.Failed:
		log.Printf("worker: the cookie check could not be made: %s", verdict.Message)
		if ytdlp.Classify(verdict.Output) == ytdlp.KindBotCheck {
			// The session was refused, not the cookies: what the last
			// check said about them stands.
			log.Printf("worker: youtube refused the session while the cookies were checked")
			w.noteBotCheck()
		}
		// The check failed, not the cookies: what the last check said
		// about them stands. A guess would spend an attempt of a task
		// that waits for the cookies (Issue #85).
		//
		// The next check comes sooner: the answer may be one request
		// away, and a task that waits for the cookies should not wait
		// long for it.
		w.rememberCookieCheckFailure(verdict.Message)
		w.mu.Lock()
		w.lastCookieCheck = time.Now().Add(-cookieCheckInterval + cookieCheckRetry)
		w.mu.Unlock()
	default:
		log.Printf("worker: the account cookies are valid")
		w.rememberCookieCheck(cookieOK, verdict.Message, started)
		// The cookies work again: the tasks that waited for them may
		// run (Issue #85).
		w.resumeQueue()
	}
}

// rememberCookieCheck keeps what the last check of the cookies found, so
// that the view can say it without checking again (Issue #75).
func (w *Worker) rememberCookieCheck(state cookieState, message string, at time.Time) {
	w.mu.Lock()
	w.cookieState = state
	w.cookieCheckMsg = message
	w.cookieCheckErr = ""
	if state == cookieOK {
		w.cookieOKAt = at
	}
	w.mu.Unlock()
}

// rememberCookieCheckFailure keeps the reason why the last check could
// not be made, without changing what the last check concluded.
//
// A check that failed says nothing about the cookies, and the reason it
// failed is what the user needs to see: on an exit where YouTube cannot
// be reached, "the check failed" is the whole story (Issue #91).
func (w *Worker) rememberCookieCheckFailure(message string) {
	w.mu.Lock()
	w.cookieCheckErr = message
	w.mu.Unlock()
}

// CookieCheckError says why the last check of the cookies could not be
// made, if it could not.
//
// It is empty when the last check worked.
func (w *Worker) CookieCheckError() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cookieCheckErr
}

// CookieStatus reports what the last check of the account cookies found,
// and whether there was a check at all (Issue #75).
func (w *Worker) CookieStatus() (valid bool, known bool, message string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch w.cookieState {
	case cookieOK:
		return true, true, w.cookieCheckMsg
	case cookieStale:
		return false, true, w.cookieCheckMsg
	default:
		return false, false, w.cookieCheckMsg
	}
}

// CookieVerdictFound tells the worker what a check of the cookies found.
//
// It is how the button in the view and the queue end up with the same
// answer about the same file (Issue #83).
//
// A check that failed says nothing about the cookies, so it changes
// nothing: the verdict of the last check stands (Issue #85).
func (w *Worker) CookieVerdictFound(v ytdlp.CookieVerdict) {
	at := v.At
	if at.IsZero() {
		at = time.Now()
	}
	switch {
	case v.Stale:
		w.rememberCookieCheck(cookieStale, v.Message, at)
	case v.Valid:
		w.rememberCookieCheck(cookieOK, v.Message, at)
		// The cookies work again: the tasks that waited for them may
		// run (Issue #85).
		w.resumeQueue()
	case v.Failed:
		w.rememberCookieCheckFailure(v.Message)
	}
}

// AssumeCookiesNew tells the worker that the user says the account
// cookies are new.
//
// The check of the cookies can fail on an exit where the check itself
// cannot be made, and then nobody can tell the queue that the cookies
// are good again (Issue #91). A person can: this is what releases the
// tasks that wait for the cookies.
func (w *Worker) AssumeCookiesNew() {
	w.mu.Lock()
	w.cookieOverrideAt = time.Now()
	// The cookies are not known to be good: the next download or check
	// says the truth.
	w.cookieState = cookieUnknown
	w.cookieOKAt = time.Time{}
	w.cookieCheckMsg = "已按你的确认放行（还没有验证）。"
	w.cookieCheckErr = ""
	w.mu.Unlock()
	log.Printf("worker: the user says the account cookies are new; the tasks that wait for them may run")
	w.resumeQueue()
}

// CookiesChanged tells the worker that the cookies file has been replaced,
// so that the queue can look at them right away (Issue #75).
func (w *Worker) CookiesChanged() {
	// The file the worker compares against is the new one; the next
	// tick must not find the same change again (Issue #98).
	w.cookieFileMu.Lock()
	sig, ok := readCookieFileSignature(w.cookiesPath)
	now := time.Now()
	w.mu.Lock()
	if ok {
		w.cookieSig = sig
		w.cookieSigSet = true
	}
	w.cookieChangedAt = now
	// The verdict of the last check is about the old file.
	w.cookieState = cookieUnknown
	w.cookieCheckMsg = ""
	w.cookieCheckErr = ""
	w.cookieOKAt = time.Time{}
	// The check runs right away instead of waiting for the next tick.
	w.cookieCheckWanted = true
	w.mu.Unlock()
	w.cookieFileMu.Unlock()
	w.StartWatcher()
	go w.checkCookies()
	// The file is new: the tasks that waited for the cookies may run
	// (Issue #91).
	w.resumeQueue()
}
