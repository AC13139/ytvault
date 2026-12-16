package worker

// The pauses of the download queue (Issue #75, #76).
//
// Two things stop the queue, and both of them clear by themselves:
//
//   - YouTube refuses the session as a bot. The block lasts a few
//     minutes, and the videos that failed during it often go through
//     after it (Issue #76).
//   - The account cookies the browser rotated are no longer accepted.
//     Only a new export fixes that, and every request with the old
//     cookies is refused (Issue #75).
//
// A task that runs into either of them is not given up on: it waits in the
// queue, with the reason on it, and is tried again when the session has
// cooled down.

import (
	"fmt"
	"log"
	"os"
	"time"

	"ytvault/internal/models"
	"ytvault/internal/store"
	"ytvault/internal/ytdlp"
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
	// PauseCookieInvalid is the account cookies no longer being accepted
	// (Issue #75).
	PauseCookieInvalid PauseReason = "cookie_invalid"
)

const (
	// botCheckCooldown is how long the queue stays away from YouTube
	// after a bot check, and botCheckCooldownMax the longest pause. The
	// blocks that were measured last a few minutes, so the pause is
	// short and grows with every hit (Issue #76).
	botCheckCooldown    = 5 * time.Minute
	botCheckCooldownMax = 15 * time.Minute
	// cookieCooldown is how long the queue waits before it looks at the
	// cookies again, and cookieCooldownMax the longest wait (Issue #75).
	cookieCooldown    = 5 * time.Minute
	cookieCooldownMax = 30 * time.Minute
	// cookiePauseGiveUp is how long the queue waits for cookies that stay
	// invalid before it tries the downloads anyway. A queue that waits
	// for ever is a queue that never runs.
	cookiePauseGiveUp = time.Hour
	// cookieCheckInterval is the smallest gap between two checks of the
	// account cookies. Every check is one request to YouTube, and a
	// session that is talked to too often is a session that gets limited
	// (Issue #28, #75).
	cookieCheckInterval = 30 * time.Minute
	// watchInterval is how often the worker looks at the state of the
	// session.
	watchInterval = 30 * time.Second
)

// QueuePause reports why the download queue is paused and until when.
//
// The cookies come first: while they are invalid, every request is refused,
// so a queue that goes on talking to YouTube only makes the session
// worse. A rate limit outlasts a bot check, and it is the pause that is
// waited out (Issue #28, #75, #76).
func (w *Worker) QueuePause() (PauseReason, time.Time, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()

	if !w.cookiePauseSince.IsZero() && now.Sub(w.cookiePauseSince) <= cookiePauseGiveUp {
		return PauseCookieInvalid, w.cookieUntil, true
	}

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
func (w *Worker) Pause() (PauseInfo, bool) {
	reason, until, paused := w.QueuePause()
	if !paused {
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

// noteCookieInvalid records that the account cookies are no longer valid
// and says until when the queue looks at them again.
//
// The queue does not talk to YouTube while it waits: a request with cookies
// that YouTube rejects is a request that is refused (Issue #75).
func (w *Worker) noteCookieInvalid() time.Time {
	w.mu.Lock()
	w.cookieStrikes++
	pause := cookieCooldown
	for i := 1; i < w.cookieStrikes && pause < cookieCooldownMax; i++ {
		pause *= 2
	}
	if pause > cookieCooldownMax {
		pause = cookieCooldownMax
	}
	if w.cookiePauseSince.IsZero() {
		w.cookiePauseSince = time.Now()
	}
	w.cookieUntil = time.Now().Add(pause)
	until := w.cookieUntil
	w.mu.Unlock()

	log.Printf("worker: the account cookies are no longer valid; the queue waits for new cookies (until %s)",
		until.Format("2006-01-02 15:04:05"))
	w.StartWatcher()
	return until
}

// liftPause ends a pause of the queue.
//
// The strikes are not cleared: a session that is refused again and again
// has to wait longer every time. They are cleared when a download goes
// through, because then the session works again (Issue #76).
func (w *Worker) liftPause(reason PauseReason) {
	w.mu.Lock()
	switch reason {
	case PauseRateLimit:
		w.rateLimitUntil = time.Time{}
	case PauseBotCheck:
		w.botCheckUntil = time.Time{}
	case PauseCookieInvalid:
		w.cookieUntil = time.Time{}
		w.cookiePauseSince = time.Time{}
	}
	w.mu.Unlock()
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
	// The cookies are waited for as long as they stay invalid, and the
	// queue gives up waiting for them after a while (Issue #75).
	if !w.cookiePauseSince.IsZero() && now.Sub(w.cookiePauseSince) > cookiePauseGiveUp {
		w.cookieUntil = time.Time{}
		w.cookiePauseSince = time.Time{}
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
	w.cookieStrikes = 0
	w.mu.Unlock()
}

// noteFailure records that a failure of this kind has to be waited out, and
// reports until when.
func (w *Worker) noteFailure(reason PauseReason) time.Time {
	switch reason {
	case PauseBotCheck:
		return w.noteBotCheck()
	case PauseCookieInvalid:
		return w.noteCookieInvalid()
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
		return fmt.Sprintf("cookies 已失效，请重新导出 cookies 后重试（第 %d/%d 次）。", attempt, max)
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
	log.Printf("worker: task %s is postponed until the session has cooled down: %s", task.ID, message)
}

// deferForPause postpones a task because the queue is paused.
//
// The task did not fail: it was not even tried. It waits its turn like any
// other queued task, and it says why (Issue #75, #76).
func (w *Worker) deferForPause(task models.Task, reason PauseReason, until time.Time) {
	var retryAt *time.Time
	if reason != PauseCookieInvalid {
		// The cookies are waited for as long as they stay invalid, and
		// only a person can end that wait, so there is no moment to
		// count down to (Issue #75).
		moment := until
		retryAt = &moment
	}
	w.deferTask(task, reason, pauseMessage(reason, until), retryAt, false)
}

// pauseMessage is what the view says about a task that waits for the
// session.
func pauseMessage(reason PauseReason, until time.Time) string {
	switch reason {
	case PauseBotCheck:
		return fmt.Sprintf("因机器人检测被推迟，将在 %s 重试。", until.Format("15:04"))
	case PauseCookieInvalid:
		return "cookies 已失效，请重新导出 cookies 后重试；队列会先停下来等新的 cookies。"
	case PauseRateLimit:
		return fmt.Sprintf("YouTube 限流了这次会话，队列已暂停，%s 之后再继续。", until.Format("15:04"))
	}
	return "队列已暂停，稍后继续。"
}

// resumeQueue starts the tasks that waited for the session to cool down.
//
// The queue is only resumed when nothing holds it any more: a rate limit
// that is still running keeps the tasks waiting (Issue #28).
func (w *Worker) resumeQueue() {
	if _, _, paused := w.QueuePause(); paused {
		return
	}
	for _, t := range w.store.ListQueuedDownloadTasks() {
		if w.IsDispatched(t.ID) {
			continue
		}
		if _, err := w.StartTask(t.ID); err != nil {
			log.Printf("worker: could not start the postponed task %s: %v", t.ID, err)
		}
	}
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
	w.mu.Unlock()
	if stop != nil {
		close(stop)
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
	reason, _, paused := w.QueuePause()
	if paused {
		if reason == PauseCookieInvalid {
			// The cookies are what the queue waits for. They are
			// checked again, and the queue resumes as soon as they
			// work (Issue #75).
			w.checkCookies()
		}
		return
	}
	// A pause that is over: the tasks that waited for it are started
	// again (Issue #28, #76).
	if w.liftExpiredPause() {
		w.resumeQueue()
		return
	}
	// The cookies are checked now and then, so that invalid cookies are
	// found before a download is refused because of them (Issue #75).
	if w.cookieCheckDue() {
		w.checkCookies()
	}
}

// queueBusy reports whether there is work waiting: a download in the queue
// or one that runs.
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
// it: when a download is waiting, and while the queue waits for the cookies
// (Issue #75).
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
	if time.Since(w.lastCookieCheck) < cookieCheckInterval && !w.checkPending {
		w.mu.Unlock()
		return
	}
	w.checkRunning = true
	w.checkPending = false
	w.lastCookieCheck = time.Now()
	w.mu.Unlock()

	defer func() {
		w.mu.Lock()
		w.checkRunning = false
		pending := w.checkPending
		w.checkPending = false
		w.mu.Unlock()
		if pending {
			// The cookies changed while the check was running: it
			// runs again.
			go w.checkCookies()
		}
	}()

	valid, out := ytdlp.CheckCookies(path)
	switch {
	case ytdlp.CookieInvalid(out):
		// The cookies are stale, even when the check itself got
		// through: the browser rotated them and yt-dlp says so.
		log.Printf("worker: the account cookies are no longer valid")
		w.rememberCookieCheck(false, "cookies 已失效（浏览器把它们轮转了），请重新导出 cookies。")
		w.noteCookieInvalid()
	case !valid && ytdlp.Classify(out) == ytdlp.KindBotCheck:
		log.Printf("worker: youtube refused the session while the cookies were checked")
		w.rememberCookieCheck(false, "YouTube 拒绝了这次检查（机器人检测）。")
		w.noteBotCheck()
	case !valid:
		log.Printf("worker: the cookie check failed for another reason")
		w.rememberCookieCheck(false, "cookies 的检查失败了。")
	default:
		log.Printf("worker: the account cookies are valid")
		w.rememberCookieCheck(true, "cookies 有效。")
		// The cookies work again: the queue may go on.
		w.liftPause(PauseCookieInvalid)
		w.resumeQueue()
	}
}

// rememberCookieCheck keeps what the last check of the cookies found, so
// that the view can say it without checking again (Issue #75).
func (w *Worker) rememberCookieCheck(valid bool, message string) {
	w.mu.Lock()
	w.cookieCheckKnown = true
	w.cookieCheckValid = valid
	w.cookieCheckMsg = message
	w.mu.Unlock()
}

// CookieStatus reports what the last check of the account cookies found,
// and whether there was a check at all (Issue #75).
func (w *Worker) CookieStatus() (valid bool, known bool, message string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cookieCheckValid, w.cookieCheckKnown, w.cookieCheckMsg
}

// CookiesChanged tells the worker that the cookies file has been replaced,
// so that the queue can look at them right away (Issue #75).
func (w *Worker) CookiesChanged() {
	w.mu.Lock()
	// The verdict of the last check is about the old file.
	w.cookieCheckKnown = false
	w.cookieCheckValid = false
	w.cookieCheckMsg = ""
	// The check runs right away instead of waiting for the next tick.
	w.checkPending = true
	w.mu.Unlock()
	w.StartWatcher()
	go w.checkCookies()
}
