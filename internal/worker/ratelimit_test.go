package worker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ytvault/internal/models"
	"ytvault/internal/store"
	"ytvault/internal/ytdlp"
)

// fakeRateLimitedYTDLP puts a yt-dlp at the front of PATH that always fails
// the way a rate-limited session does, and records how often it was called.
func fakeRateLimitedYTDLP(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "calls")
	script := "#!/bin/sh\n" +
		"printf 'CALL\\n' >> \"$FAKE_YTDLP_CALLS\"\n" +
		"echo \"ERROR: [youtube] X: Video unavailable. This content isn't available, try again later.\" >&2\n" +
		"echo \"The current session has been rate-limited by YouTube for up to an hour.\" >&2\n" +
		"exit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "yt-dlp"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_YTDLP_CALLS", argsFile)
	return argsFile
}

// ytDLPCalls counts how often the fake yt-dlp was called.
func ytDLPCalls(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	return strings.Count(string(data), "CALL")
}

// TestRateLimitStopsTheQueue: after YouTube limits the session, the next
// download must not talk to YouTube at all. Hammering a limited session only
// extends the block (Issue #28).
func TestRateLimitStopsTheQueue(t *testing.T) {
	callsFile := fakeRateLimitedYTDLP(t)

	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	downloadDir := t.TempDir()
	w := New(s, downloadDir)
	src, err := s.CreateCollection("Chan")
	if err != nil {
		t.Fatal(err)
	}
	first, _, err := s.AddVideoToCollection(src.ID, "vid1", "One", "https://www.youtube.com/watch?v=one", "Chan", 60, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := s.AddVideoToCollection(src.ID, "vid2", "Two", "https://www.youtube.com/watch?v=two", "Chan", 60, nil, false)
	if err != nil {
		t.Fatal(err)
	}

	// The first download hits the rate limit.
	err = w.runDownload(context.Background(), models.Task{ID: "task_1", EntityID: first.ID})
	if err == nil {
		t.Fatal("the download should have failed")
	}
	if !isRateLimited(err) {
		t.Fatalf("the failure is not a rate limit: %v", err)
	}
	if calls := ytDLPCalls(t, callsFile); calls != 1 {
		t.Fatalf("yt-dlp was called %d times, want 1", calls)
	}

	// The second one must not reach YouTube at all.
	err = w.runDownload(context.Background(), models.Task{ID: "task_2", EntityID: second.ID})
	if err == nil {
		t.Fatal("the download should have failed")
	}
	if !isRateLimited(err) {
		t.Fatalf("the failure is not a rate limit: %v", err)
	}
	if calls := ytDLPCalls(t, callsFile); calls != 1 {
		t.Fatalf("yt-dlp was called %d times, want 1: the queue kept talking to a limited session", calls)
	}
	if !strings.Contains(err.Error(), "队列已暂停") {
		t.Fatalf("the failure does not say the queue is paused: %v", err)
	}
}

// TestRateLimitPauseEnds: the pause is over when the session has cooled
// down.
func TestRateLimitPauseEnds(t *testing.T) {
	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := New(s, t.TempDir())

	if _, paused := w.rateLimitPause(); paused {
		t.Fatal("a fresh worker is not paused")
	}
	w.noteRateLimit()
	until, paused := w.rateLimitPause()
	if !paused {
		t.Fatal("the worker should be paused after a rate limit")
	}
	if !until.After(time.Now()) {
		t.Fatalf("the pause is already over: %s", until)
	}
	// A pause that has passed does not hold the queue.
	w.mu.Lock()
	w.rateLimitUntil = time.Now().Add(-time.Second)
	w.mu.Unlock()
	if _, paused := w.rateLimitPause(); paused {
		t.Fatal("a pause that has passed still holds the queue")
	}
}

// TestRateLimitCooldownGrows: a session that is limited again waits longer.
func TestRateLimitCooldownGrows(t *testing.T) {
	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := New(s, t.TempDir())

	w.noteRateLimit()
	first, _ := w.rateLimitPause()
	w.noteRateLimit()
	second, _ := w.rateLimitPause()
	if !second.After(first) {
		t.Fatalf("the pause did not grow: %s then %s", first, second)
	}
}

// fakeRefusedYTDLP puts a yt-dlp at the front of PATH that always fails the
// way a refused session does, and records how often it was called.
//
// The cookies are stale in the runs that say so: the browser rotated them,
// and yt-dlp says so in a warning (Issue #75).
func fakeRefusedYTDLP(t *testing.T, staleCookies bool) string {
	t.Helper()
	dir := t.TempDir()
	callsFile := filepath.Join(dir, "calls")
	script := "#!/bin/sh\n" +
		"printf 'CALL\\n' >> \"$FAKE_YTDLP_CALLS\"\n"
	if staleCookies {
		script += "echo \"WARNING: [youtube] The provided YouTube account cookies are no longer valid.\" >&2\n"
	}
	script += "echo \"ERROR: [youtube] dq: Sign in to confirm you're not a bot.\" >&2\n" +
		"exit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "yt-dlp"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_YTDLP_CALLS", callsFile)
	return callsFile
}

// queuedDownload adds a video to a collection and returns its queued
// download task.
func queuedDownload(t *testing.T, s *store.Store, videoID string) models.Task {
	t.Helper()
	src, err := s.CreateCollection("Chan")
	if err != nil {
		t.Fatal(err)
	}
	_, task, err := s.AddVideoToCollection(src.ID, videoID, "Video "+videoID,
		"https://www.youtube.com/watch?v="+videoID, "Chan", 60, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if task == nil {
		t.Fatal("no task was created")
	}
	return *task
}

// TestBotCheckPostponesTheTask: a session that YouTube refuses as a bot
// clears by itself. The task waits in the queue instead of being given up
// on, and the next download does not talk to YouTube at all (Issue #76).
func TestBotCheckPostponesTheTask(t *testing.T) {
	callsFile := fakeRefusedYTDLP(t, false)

	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := New(s, t.TempDir())
	defer w.Stop()

	task := queuedDownload(t, s, "vid1")
	w.execute(context.Background(), task, 1, nil)

	got, ok := s.GetTask(task.ID)
	if !ok {
		t.Fatal("the task is gone")
	}
	if got.Status != models.TaskStatusQueued {
		t.Fatalf("the task is %s, want it to wait in the queue", got.Status)
	}
	if got.ErrorCode != "bot_check" {
		t.Fatalf("the error code is %q, want %q", got.ErrorCode, "bot_check")
	}
	if got.DeferReason != "bot_check" {
		t.Fatalf("the defer reason is %q, want %q", got.DeferReason, "bot_check")
	}
	if got.DeferAttempts != 1 {
		t.Fatalf("the task was postponed %d times, want 1", got.DeferAttempts)
	}
	if got.RetryAfter == nil || !got.RetryAfter.After(time.Now()) {
		t.Fatalf("the task has no moment to be tried again: %v", got.RetryAfter)
	}

	// The queue is paused, and it says why.
	reason, until, paused := w.QueuePause()
	if !paused || reason != PauseBotCheck {
		t.Fatalf("the queue is not paused for a bot check: %q", reason)
	}
	if !until.After(time.Now()) {
		t.Fatalf("the pause is already over: %s", until)
	}

	// The second download does not reach YouTube: the queue is paused.
	second := queuedDownload(t, s, "vid2")
	w.execute(context.Background(), second, 2, nil)
	if calls := ytDLPCalls(t, callsFile); calls != 1 {
		t.Fatalf("yt-dlp was called %d times, want 1: the queue kept talking to a refused session", calls)
	}
	got, _ = s.GetTask(second.ID)
	if got.Status != models.TaskStatusQueued || got.DeferReason != "bot_check" {
		t.Fatalf("the second task is %s (%q), want it to wait in the queue", got.Status, got.DeferReason)
	}
	// A task that waits for the queue does not spend a postponement of
	// its own: it was not even tried.
	if got.DeferAttempts != 0 {
		t.Fatalf("the second task spent %d postponements, want 0", got.DeferAttempts)
	}
}

// TestBotCheckGivesUpAfterTheLimit: a session that is refused over and over
// must not keep the task talking to YouTube for ever (Issue #76).
func TestBotCheckGivesUpAfterTheLimit(t *testing.T) {
	fakeRefusedYTDLP(t, false)

	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := New(s, t.TempDir())
	defer w.Stop()

	// The gap between two downloads is kept short, so that the attempts
	// of this test do not take half a minute.
	cfg := s.GetConfig()
	cfg.DownloadIntervalSeconds = 1
	if err := s.UpdateConfig(cfg); err != nil {
		t.Fatal(err)
	}

	task := queuedDownload(t, s, "vid1")
	limit := w.maxDeferAttempts()
	for i := 1; i <= limit; i++ {
		// The pause is over: the task is tried again.
		w.mu.Lock()
		w.botCheckUntil = time.Now().Add(-time.Second)
		w.mu.Unlock()
		w.execute(context.Background(), task, uint64(i), nil)
		got, _ := s.GetTask(task.ID)
		if got.Status != models.TaskStatusQueued {
			t.Fatalf("attempt %d left the task %s, want it to wait in the queue", i, got.Status)
		}
		if got.DeferAttempts != i {
			t.Fatalf("attempt %d spent %d postponements, want %d", i, got.DeferAttempts, i)
		}
	}
	// The next attempt is the last one: the task is given up on.
	w.mu.Lock()
	w.botCheckUntil = time.Now().Add(-time.Second)
	w.mu.Unlock()
	w.execute(context.Background(), task, uint64(limit+1), nil)
	got, _ := s.GetTask(task.ID)
	if got.Status != models.TaskStatusFailed {
		t.Fatalf("the task is %s, want it to be given up on", got.Status)
	}
	if got.ErrorCode != "bot_check" {
		t.Fatalf("the error code is %q, want %q", got.ErrorCode, "bot_check")
	}
}

// TestBotCheckIsRetriedAfterTheCooldown: the block is over, and the task
// that waited for it is tried again instead of staying in the queue for
// ever (Issue #76).
func TestBotCheckIsRetriedAfterTheCooldown(t *testing.T) {
	fakeRefusedYTDLP(t, false)

	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := New(s, t.TempDir())
	defer w.Stop()

	// The gap between two downloads is kept short, so that the retry of
	// this test does not take half a minute.
	cfg := s.GetConfig()
	cfg.DownloadIntervalSeconds = 1
	if err := s.UpdateConfig(cfg); err != nil {
		t.Fatal(err)
	}

	task := queuedDownload(t, s, "vid1")
	w.execute(context.Background(), task, 1, nil)

	got, _ := s.GetTask(task.ID)
	if got.DeferAttempts != 1 {
		t.Fatalf("the task was postponed %d times, want 1", got.DeferAttempts)
	}

	// The block is over: the watcher lifts the pause and starts the task
	// again.
	w.mu.Lock()
	w.botCheckUntil = time.Now().Add(-time.Second)
	w.mu.Unlock()
	w.tick()

	// The task was tried again, and it was refused again: it waits for
	// the next cooldown.
	deadline := time.Now().Add(20 * time.Second)
	for {
		got, _ = s.GetTask(task.ID)
		if got.DeferAttempts >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the task was not tried again: it was postponed %d times", got.DeferAttempts)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestStaleCookiesPostponeTheTask: the account cookies the browser rotated
// are no longer accepted. The task waits for a new export, and the queue
// goes on with the other tasks: a download may still go through as a
// guest, so the queue does not stop for the cookies (Issue #75, #85).
func TestStaleCookiesPostponeTheTask(t *testing.T) {
	callsFile := fakeRefusedYTDLP(t, true)

	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := New(s, t.TempDir())
	defer w.Stop()

	task := queuedDownload(t, s, "vid1")
	w.execute(context.Background(), task, 1, nil)

	got, ok := s.GetTask(task.ID)
	if !ok {
		t.Fatal("the task is gone")
	}
	if got.Status != models.TaskStatusQueued {
		t.Fatalf("the task is %s, want it to wait in the queue", got.Status)
	}
	// The stale cookies are named, not the bot check they cause.
	if got.ErrorCode != "cookie_invalid" {
		t.Fatalf("the error code is %q, want %q", got.ErrorCode, "cookie_invalid")
	}
	if got.DeferReason != "cookie_invalid" {
		t.Fatalf("the defer reason is %q, want %q", got.DeferReason, "cookie_invalid")
	}
	if !strings.Contains(got.ErrorMessage, "cookies") {
		t.Fatalf("the message does not say what to do: %q", got.ErrorMessage)
	}
	// Only a person ends this wait, so there is no moment to count down
	// to.
	if got.RetryAfter != nil {
		t.Fatalf("the task has a retry moment %s, want none", got.RetryAfter)
	}

	// The queue is not paused: the other tasks go on (Issue #85).
	if _, _, paused := w.QueuePause(); paused {
		t.Fatalf("the queue is paused for the stale cookies, want it to go on")
	}

	// The task waits: it is not started again while the cookies are
	// stale.
	w.rememberCookieCheck(cookieStale, "cookies 已失效", time.Now())
	before := ytDLPCalls(t, callsFile)
	w.resumeQueue()
	time.Sleep(200 * time.Millisecond)
	if calls := ytDLPCalls(t, callsFile); calls != before {
		t.Fatalf("yt-dlp was called %d times, want %d: the task did not wait for the cookies", calls, before)
	}
}

// TestTheTaskGoesOnWhenNewCookiesCome: a task that waited for new cookies
// is tried again as soon as the cookies work (Issue #85).
func TestTheTaskGoesOnWhenNewCookiesCome(t *testing.T) {
	fakeRefusedYTDLP(t, true)

	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := New(s, t.TempDir())
	defer w.Stop()

	cfg := s.GetConfig()
	cfg.DownloadIntervalSeconds = 1
	if err := s.UpdateConfig(cfg); err != nil {
		t.Fatal(err)
	}

	task := queuedDownload(t, s, "vid1")
	w.execute(context.Background(), task, 1, nil)
	got, _ := s.GetTask(task.ID)
	if got.DeferReason != "cookie_invalid" {
		t.Fatalf("the defer reason is %q, want %q", got.DeferReason, "cookie_invalid")
	}

	// The cookies work again: the task that waited for them goes on.
	w.CookieVerdictFound(ytdlp.CookieVerdict{Valid: true, Message: "cookies 有效。"})
	w.resumeQueue()

	deadline := time.Now().Add(20 * time.Second)
	for {
		got, _ = s.GetTask(task.ID)
		if got.DeferAttempts >= 2 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the task was not tried again: it was postponed %d times", got.DeferAttempts)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestTheWaitingTaskKeepsItsAttempt: a task that waits for new cookies
// must not spend one of its attempts on a guess. Neither a check that
// failed nor a restart says anything about the cookies, and the task may
// be given up on after three rounds (Issue #85).
func TestTheWaitingTaskKeepsItsAttempt(t *testing.T) {
	fakeRefusedYTDLP(t, true)

	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := New(s, t.TempDir())
	defer w.Stop()

	task := queuedDownload(t, s, "vid1")
	w.execute(context.Background(), task, 1, nil)
	got, _ := s.GetTask(task.ID)
	if got.DeferAttempts != 1 {
		t.Fatalf("the task was postponed %d times, want 1", got.DeferAttempts)
	}

	// A restart: the new worker knows nothing about the cookies yet. The
	// task that waits for them is left alone.
	restarted := New(s, t.TempDir())
	defer restarted.Stop()
	restarted.resumeQueue()
	time.Sleep(200 * time.Millisecond)
	got, _ = s.GetTask(task.ID)
	if got.DeferAttempts != 1 {
		t.Fatalf("the task spent an attempt on a guess: %d postponements", got.DeferAttempts)
	}
	if got.Status != models.TaskStatusQueued {
		t.Fatalf("the task is %s, want it to wait in the queue", got.Status)
	}
}

// TestTheQueuePicksUpTheWaitingTasks: a task that waits in the queue is
// picked up by the watcher. A queue that has work waiting and nobody
// running it is a queue that stands still (Issue #87).
func TestTheQueuePicksUpTheWaitingTasks(t *testing.T) {
	fakeRefusedYTDLP(t, false)

	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := New(s, t.TempDir())
	defer w.Stop()

	cfg := s.GetConfig()
	cfg.DownloadIntervalSeconds = 1
	if err := s.UpdateConfig(cfg); err != nil {
		t.Fatal(err)
	}

	task := queuedDownload(t, s, "vid1")
	// Nobody runs the task: it waits in the queue.
	w.tick()

	deadline := time.Now().Add(20 * time.Second)
	for {
		got, _ := s.GetTask(task.ID)
		if got.DeferAttempts >= 1 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the task was not picked up: it waits for nobody")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// fakeCookiesRefusedYTDLP puts a yt-dlp at the front of PATH that refuses
// a run that carries the account cookies and succeeds without them.
//
// It records what every run was: a run with the cookies is a CALL, a run
// without them is a GUEST.
func fakeCookiesRefusedYTDLP(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	callsFile := filepath.Join(dir, "calls")
	script := "#!/bin/sh\n" +
		"has_cookies=\n" +
		"for a in \"$@\"; do if [ \"$a\" = \"--cookies\" ]; then has_cookies=1; fi; done\n" +
		"if [ -n \"$has_cookies\" ]; then\n" +
		"  printf 'CALL\\n' >> \"$FAKE_YTDLP_CALLS\"\n" +
		"  echo \"WARNING: [youtube] The provided YouTube account cookies are no longer valid.\" >&2\n" +
		"  echo \"ERROR: [youtube] dq: Sign in to confirm you're not a bot.\" >&2\n" +
		"  exit 1\n" +
		"fi\n" +
		"printf 'GUEST\\n' >> \"$FAKE_YTDLP_CALLS\"\n" +
		"echo /downloads/Show/ep.mp4\n"
	if err := os.WriteFile(filepath.Join(dir, "yt-dlp"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_YTDLP_CALLS", callsFile)
	return callsFile
}

// writeCookieFile writes a cookie file and says when it was written.
func writeCookieFile(t *testing.T, path string, when time.Time) {
	t.Helper()
	content := "# Netscape HTTP Cookie File\n" +
		".youtube.com\tTRUE\t/\tTRUE\t1799999999\tSID\tlogin-value\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

// TestTheVideoIsFetchedAsAGuestWhenTheCookiesAreRefused: a video that
// anybody may watch is still there for a guest. A session the browser
// rotated must not keep such a video from being fetched (Issue #90).
func TestTheVideoIsFetchedAsAGuestWhenTheCookiesAreRefused(t *testing.T) {
	callsFile := fakeCookiesRefusedYTDLP(t)

	cookies := filepath.Join(t.TempDir(), "cookies.txt")
	writeCookieFile(t, cookies, time.Now())
	t.Setenv("YTVAULT_COOKIES_PATH", cookies)

	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := New(s, t.TempDir(), WithCookiesPath(cookies))
	defer w.Stop()

	task := queuedDownload(t, s, "vid1")
	w.execute(context.Background(), task, 1, nil)

	got, ok := s.GetTask(task.ID)
	if !ok {
		t.Fatal("the task is gone")
	}
	if got.Status != models.TaskStatusSucceeded {
		t.Fatalf("the task is %s (%s), want it to be done", got.Status, got.ErrorMessage)
	}
	data, err := os.ReadFile(callsFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "GUEST") {
		t.Fatalf("the video was not fetched as a guest: %q", data)
	}
}

// TestTheWaitingTaskGoesOnWhenTheCookiesAreExportedAgain: a task that
// waits for new cookies waits for the file to be replaced, and it does
// not wait for a check that may never come (Issue #91).
func TestTheWaitingTaskGoesOnWhenTheCookiesAreExportedAgain(t *testing.T) {
	fakeRefusedYTDLP(t, true)

	cookies := filepath.Join(t.TempDir(), "cookies.txt")
	writeCookieFile(t, cookies, time.Now())

	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := New(s, t.TempDir(), WithCookiesPath(cookies))
	defer w.Stop()

	task := queuedDownload(t, s, "vid1")
	w.execute(context.Background(), task, 1, nil)
	got, _ := s.GetTask(task.ID)
	if got.DeferReason != "cookie_invalid" {
		t.Fatalf("the defer reason is %q, want %q", got.DeferReason, "cookie_invalid")
	}

	// The cookies are exported again: the file is replaced.
	writeCookieFile(t, cookies, time.Now().Add(time.Minute))
	w.CookiesChanged()

	deadline := time.Now().Add(20 * time.Second)
	for {
		got, _ = s.GetTask(task.ID)
		if got.DeferAttempts >= 2 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the task was not tried again: it was postponed %d times", got.DeferAttempts)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestTheUserCanReleaseTheTasksThatWaitForTheCookies: the check of the
// cookies can fail on an exit where the check itself cannot be made, and
// then nobody can tell the queue that the cookies are good again. A
// person can (Issue #91).
func TestTheUserCanReleaseTheTasksThatWaitForTheCookies(t *testing.T) {
	fakeRefusedYTDLP(t, true)

	cookies := filepath.Join(t.TempDir(), "cookies.txt")
	writeCookieFile(t, cookies, time.Now())

	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := New(s, t.TempDir(), WithCookiesPath(cookies))
	defer w.Stop()

	task := queuedDownload(t, s, "vid1")
	w.execute(context.Background(), task, 1, nil)
	got, _ := s.GetTask(task.ID)
	if got.DeferReason != "cookie_invalid" {
		t.Fatalf("the defer reason is %q, want %q", got.DeferReason, "cookie_invalid")
	}

	w.AssumeCookiesNew()

	deadline := time.Now().Add(20 * time.Second)
	for {
		got, _ = s.GetTask(task.ID)
		if got.DeferAttempts >= 2 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the task was not tried again: it was postponed %d times", got.DeferAttempts)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestTheWaitingTaskSurvivesAnUnrelatedWrite: a download that was cut off
// records the bytes it fetched and moves the task. That must not look
// like a new postponement: the task still goes on when the cookies are
// exported again (Issue #91).
func TestTheWaitingTaskSurvivesAnUnrelatedWrite(t *testing.T) {
	fakeRefusedYTDLP(t, true)

	cookies := filepath.Join(t.TempDir(), "cookies.txt")
	writeCookieFile(t, cookies, time.Now())

	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := New(s, t.TempDir(), WithCookiesPath(cookies))
	defer w.Stop()

	task := queuedDownload(t, s, "vid1")
	w.execute(context.Background(), task, 1, nil)
	got, _ := s.GetTask(task.ID)
	if got.DeferReason != "cookie_invalid" {
		t.Fatalf("the defer reason is %q, want %q", got.DeferReason, "cookie_invalid")
	}

	// The cookies are exported again, right after the task was
	// postponed...
	writeCookieFile(t, cookies, got.DeferredAt.Add(time.Millisecond))
	// ...and the task is written to for another reason afterwards.
	time.Sleep(50 * time.Millisecond)
	if err := s.SetTaskPartialBytes(task.ID, 1234); err != nil {
		t.Fatal(err)
	}
	w.CookiesChanged()

	deadline := time.Now().Add(20 * time.Second)
	for {
		got, _ = s.GetTask(task.ID)
		if got.DeferAttempts >= 2 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the task was not tried again: it was postponed %d times", got.DeferAttempts)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// fakeStallingYTDLP puts a yt-dlp at the front of PATH that writes the
// given pieces of bytes into the file of the download, one every delay,
// and then either exits or hangs.
//
// A pieces of 0 means that it writes nothing at all.
func fakeStallingYTDLP(t *testing.T, bits int, delay time.Duration, hang bool) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"out=\"\"\n" +
		"while [ $# -gt 0 ]; do if [ \"$1\" = \"-o\" ]; then shift; out=\"$1\"; fi; shift; done\n" +
		"d=$(dirname \"$out\")\n" +
		"mkdir -p \"$d\"\n" +
		"f=\"$d/x [vid1].mp4.part\"\n"
	for i := 0; i < bits; i++ {
		script += "printf '0123456789' >> \"$f\"\n"
		if delay > 0 {
			script += "sleep " + fmt.Sprintf("%.3f", delay.Seconds()) + "\n"
		}
	}
	if hang {
		script += "sleep 30\nexit 0\n"
	} else {
		script += "echo /downloads/Show/ep.mp4\nexit 0\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "yt-dlp"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// TestTheWatchdogCancelsADownloadThatFetchesNothing: a download that is
// connected but fetches no byte holds the download slot and nothing else
// notices. The watchdog cancels it so the task can be tried again
// (Issue #77).
func TestTheWatchdogCancelsADownloadThatFetchesNothing(t *testing.T) {
	fakeStallingYTDLP(t, 0, 0, true)

	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := New(s, t.TempDir())
	w.stallTimeoutOverride = 150 * time.Millisecond
	defer w.Stop()

	task := queuedDownload(t, s, "vid1")
	start := time.Now()
	w.execute(context.Background(), task, 1, nil)

	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("the watchdog did not cancel the stalled download: it took %s", elapsed)
	}
	got, ok := s.GetTask(task.ID)
	if !ok {
		t.Fatal("the task is gone")
	}
	if got.Status != models.TaskStatusFailed {
		t.Fatalf("the task is %s, want it failed", got.Status)
	}
	if got.ErrorCode != "stalled" {
		t.Fatalf("the error code is %q, want %q", got.ErrorCode, "stalled")
	}
	if !strings.Contains(got.ErrorMessage, "进展") {
		t.Fatalf("the message does not say what happened: %q", got.ErrorMessage)
	}
}

// TestTheWatchdogLeavesASlowDownloadAlone: a download that keeps fetching
// bytes — however slowly — is not stalled and must not be cancelled
// (Issue #77).
func TestTheWatchdogLeavesASlowDownloadAlone(t *testing.T) {
	fakeStallingYTDLP(t, 8, 50*time.Millisecond, false)

	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := New(s, t.TempDir())
	// The timeout is shorter than the whole download, so a watchdog that
	// only counts the time would cancel it; the bytes keep changing.
	w.stallTimeoutOverride = 150 * time.Millisecond
	defer w.Stop()

	task := queuedDownload(t, s, "vid1")
	w.execute(context.Background(), task, 1, nil)

	got, ok := s.GetTask(task.ID)
	if !ok {
		t.Fatal("the task is gone")
	}
	if got.Status != models.TaskStatusSucceeded {
		t.Fatalf("the task is %s (%s), want it succeeded: the slow download was cancelled", got.Status, got.ErrorMessage)
	}
}

// TestTheWatchdogQueuesTheTaskToContinueFromItsBytes: a stalled download
// that left bytes on disk is queued to continue from them instead of
// failing for good (Issue #77, #64).
func TestTheWatchdogQueuesTheTaskToContinueFromItsBytes(t *testing.T) {
	fakeStallingYTDLP(t, 1, 0, true)

	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := New(s, t.TempDir())
	w.stallTimeoutOverride = 150 * time.Millisecond
	defer w.Stop()

	task := queuedDownload(t, s, "vid1")
	w.execute(context.Background(), task, 1, nil)

	got, ok := s.GetTask(task.ID)
	if !ok {
		t.Fatal("the task is gone")
	}
	if got.Status != models.TaskStatusQueued {
		t.Fatalf("the task is %s (%s), want it queued to continue", got.Status, got.ErrorMessage)
	}
	if !got.Resume {
		t.Fatal("the task was not queued to resume from its bytes")
	}
	if got.PartialBytes <= 0 {
		t.Fatalf("the bytes of the stalled download were not kept: %d", got.PartialBytes)
	}
}

// fakeCookieCheckYTDLP puts a yt-dlp at the front of PATH that answers a
// cookie check as valid (the check runs with --skip-download) and refuses
// a download with stale cookies. It records every call.
func fakeCookieCheckYTDLP(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	callsFile := filepath.Join(dir, "calls")
	script := "#!/bin/sh\n" +
		"for a in \"$@\"; do\n" +
		"  if [ \"$a\" = \"--skip-download\" ]; then\n" +
		"    printf 'CALL CHECK\\n' >> \"$FAKE_YTDLP_CALLS\"\n" +
		"    echo 'jNQXAC9IVRw'\n" +
		"    exit 0\n" +
		"  fi\n" +
		"done\n" +
		"printf 'CALL DOWNLOAD\\n' >> \"$FAKE_YTDLP_CALLS\"\n" +
		"echo \"WARNING: [youtube] The provided YouTube account cookies are no longer valid.\" >&2\n" +
		"echo \"ERROR: [youtube] dq: Sign in to confirm you're not a bot.\" >&2\n" +
		"exit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "yt-dlp"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_YTDLP_CALLS", callsFile)
	return callsFile
}

// cookieChecks counts how often the fake yt-dlp was called for a cookie
// check rather than for a download.
func cookieChecks(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	return strings.Count(string(data), "CHECK")
}

// TestAnExternalCookieExportReleasesTheWaitingTask: a scheduled export on
// the host replaces the cookies file while the app runs. The worker has to
// notice the new content, check it and release the tasks that wait for new
// cookies without an upload through the API (Issue #98).
func TestAnExternalCookieExportReleasesTheWaitingTask(t *testing.T) {
	callsFile := fakeCookieCheckYTDLP(t)

	cookies := filepath.Join(t.TempDir(), "cookies.txt")
	old := time.Now().Add(-time.Hour)
	original := "# Netscape HTTP Cookie File\n" +
		".youtube.com\tTRUE\t/\tTRUE\t1799999999\tSID\told-login\n"
	if err := os.WriteFile(cookies, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(cookies, old, old); err != nil {
		t.Fatal(err)
	}

	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := s.GetConfig()
	cfg.DownloadIntervalSeconds = 1
	if err := s.UpdateConfig(cfg); err != nil {
		t.Fatal(err)
	}
	// The baseline is recorded when the worker is created.
	w := New(s, t.TempDir(), WithCookiesPath(cookies))
	defer w.Stop()

	task := queuedDownload(t, s, "vid1")
	w.execute(context.Background(), task, 1, nil)
	got, _ := s.GetTask(task.ID)
	if got.DeferReason != "cookie_invalid" {
		t.Fatalf("the defer reason is %q, want %q", got.DeferReason, "cookie_invalid")
	}
	deferredAt := deferredAt(got)

	// A scheduled export writes new cookies by atomic rename and keeps
	// the old timestamp: the content, not the mtime, says they are new.
	replacement := "# Netscape HTTP Cookie File\n" +
		".youtube.com\tTRUE\t/\tTRUE\t1799999999\tSID\tnew-login\n"
	tmp := filepath.Join(filepath.Dir(cookies), "cookies.txt.new")
	if err := os.WriteFile(tmp, []byte(replacement), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(tmp, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, cookies); err != nil {
		t.Fatal(err)
	}

	w.tick()

	if changedAt := w.CookieFileChangedAt(); !changedAt.After(deferredAt) {
		t.Fatalf("the export was not detected: changedAt=%s deferredAt=%s", changedAt, deferredAt)
	}

	deadline := time.Now().Add(20 * time.Second)
	for {
		got, _ = s.GetTask(task.ID)
		if got.DeferAttempts >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the waiting task was not released: it was postponed %d times", got.DeferAttempts)
		}
		time.Sleep(50 * time.Millisecond)
	}
	// The new cookies are checked without waiting for the regular
	// interval.
	checkDeadline := time.Now().Add(20 * time.Second)
	for {
		if cookieChecks(t, callsFile) > 0 {
			return
		}
		if time.Now().After(checkDeadline) {
			t.Fatal("the new cookies were not checked")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestAnExternalCookieExportIsDetectedHoweverItIsWritten: an atomic
// rename, an in-place rewrite and a copy that keeps the old timestamp all
// carry new cookies; writing the same content again does not (Issue #98).
func TestAnExternalCookieExportIsDetectedHoweverItIsWritten(t *testing.T) {
	writes := []struct {
		name  string
		write func(t *testing.T, path, content string, old time.Time)
	}{
		{"atomic rename", func(t *testing.T, path, content string, _ time.Time) {
			tmp := path + ".new"
			if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(tmp, path); err != nil {
				t.Fatal(err)
			}
		}},
		{"in-place rewrite", func(t *testing.T, path, content string, _ time.Time) {
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"keeps the old timestamp", func(t *testing.T, path, content string, old time.Time) {
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range writes {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "cookies.txt")
			old := time.Now().Add(-time.Hour)
			write := func(content string) {
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(path, old, old); err != nil {
					t.Fatal(err)
				}
			}
			write("old")
			s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
			if err != nil {
				t.Fatal(err)
			}
			w := New(s, t.TempDir(), WithCookiesPath(path))
			defer w.Stop()
			w.detectCookieFileChange()
			if !w.CookieFileChangedAt().IsZero() {
				t.Fatal("the first look is not a change")
			}

			tc.write(t, path, "new", old)
			w.detectCookieFileChange()
			if w.CookieFileChangedAt().IsZero() {
				t.Fatalf("%s: the new content was not detected", tc.name)
			}

			// Writing the same content again is not a new session.
			before := w.CookieFileChangedAt()
			time.Sleep(time.Millisecond)
			tc.write(t, path, "new", old)
			w.detectCookieFileChange()
			if !w.CookieFileChangedAt().Equal(before) {
				t.Fatalf("%s: the same content counted as a new export", tc.name)
			}
		})
	}
}

// TestAnUnchangedCookieFileDoesNotTriggerACheck: writing the same cookies
// again must not spend a request on YouTube; a real change is checked even
// when the queue is idle (Issue #98).
func TestAnUnchangedCookieFileDoesNotTriggerACheck(t *testing.T) {
	callsFile := fakeCookieCheckYTDLP(t)

	cookies := filepath.Join(t.TempDir(), "cookies.txt")
	content := "# Netscape HTTP Cookie File\n" +
		".youtube.com\tTRUE\t/\tTRUE\t1799999999\tSID\told-login\n"
	if err := os.WriteFile(cookies, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := New(s, t.TempDir(), WithCookiesPath(cookies))
	defer w.Stop()

	// The first tick records the baseline and does not talk to YouTube.
	w.tick()
	if calls := ytDLPCalls(t, callsFile); calls != 0 {
		t.Fatalf("the baseline was checked %d times, want 0", calls)
	}

	// Writing the same cookies again (with a new timestamp) is not a new
	// export: no check, no release.
	if err := os.WriteFile(cookies, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	w.tick()
	time.Sleep(200 * time.Millisecond)
	if calls := ytDLPCalls(t, callsFile); calls != 0 {
		t.Fatalf("the unchanged cookies were checked %d times, want 0", calls)
	}
	if !w.CookieFileChangedAt().IsZero() {
		t.Fatal("the unchanged cookies were reported as a new export")
	}

	// A new export is checked even when the queue is idle.
	if err := os.WriteFile(cookies, []byte(content+"extra\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.tick()
	deadline := time.Now().Add(10 * time.Second)
	for {
		valid, known, msg := w.CookieStatus()
		if known && valid {
			if cookieChecks(t, callsFile) == 0 {
				t.Fatal("the changed cookies were marked valid without a check")
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the changed cookies were not checked: valid=%v known=%v msg=%q", valid, known, msg)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestATruncatedCookieFileIsNotANewExport: a writer that truncates the
// file before it writes the new cookies must not look like a new export
// while it is empty (Issue #98).
func TestATruncatedCookieFileIsNotANewExport(t *testing.T) {
	cookies := filepath.Join(t.TempDir(), "cookies.txt")
	original := "# Netscape HTTP Cookie File\n" +
		".youtube.com\tTRUE\t/\tTRUE\t1799999999\tSID\told-login\n"
	if err := os.WriteFile(cookies, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := New(s, t.TempDir(), WithCookiesPath(cookies))
	defer w.Stop()

	if err := os.WriteFile(cookies, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w.detectCookieFileChange()
	if !w.CookieFileChangedAt().IsZero() {
		t.Fatal("an empty file was taken for a new export")
	}

	replacement := "# Netscape HTTP Cookie File\n" +
		".youtube.com\tTRUE\t/\tTRUE\t1799999999\tSID\tnew-login\n"
	if err := os.WriteFile(cookies, []byte(replacement), 0o600); err != nil {
		t.Fatal(err)
	}
	w.detectCookieFileChange()
	if w.CookieFileChangedAt().IsZero() {
		t.Fatal("the completed export was not detected")
	}
}
