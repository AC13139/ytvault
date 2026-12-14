package worker

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"ytvault/internal/models"
	"ytvault/internal/store"
)

// waitForTaskStop waits until the task is finished and its final status is
// written, so the test does not leave a goroutine writing to the temporary
// state file.
func waitForTaskStop(t *testing.T, w *Worker, s *store.Store, taskID string) {
	t.Helper()
	_ = w.CancelTask(taskID)
	for i := 0; i < 300; i++ {
		got, ok := s.GetTask(taskID)
		if ok && got.Status != models.TaskStatusQueued && got.Status != models.TaskStatusRunning {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("task %s did not stop", taskID)
}

func newTestWorker(t *testing.T) (*Worker, *store.Store) {
	t.Helper()
	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	return New(s, t.TempDir()), s
}

// TestDownloadIntervalFollowsTheConfig: the gap between two yt-dlp runs is
// the configured interval, so a user can slow the queue down (Issue #28).
func TestDownloadIntervalFollowsTheConfig(t *testing.T) {
	w, s := newTestWorker(t)

	if err := s.UpdateConfig(models.Config{MaxConcurrent: 1, DownloadIntervalSeconds: 1}); err != nil {
		t.Fatal(err)
	}
	if got := w.downloadInterval(); got < time.Second || got > 2*time.Second {
		t.Fatalf("the interval is %s, want between 1s and 2s", got)
	}

	if err := s.UpdateConfig(models.Config{MaxConcurrent: 1, DownloadIntervalSeconds: 30}); err != nil {
		t.Fatal(err)
	}
	got := w.downloadInterval()
	if got < 30*time.Second || got > 35*time.Second {
		t.Fatalf("the interval is %s, want between 30s and 35s", got)
	}
}

// TestDownloadIntervalDefaultsToFiveSeconds: a worker without a config keeps
// the gap the app used before the setting existed.
func TestDownloadIntervalDefaultsToFiveSeconds(t *testing.T) {
	w := &Worker{}
	got := w.downloadInterval()
	if got < downloadPause || got > downloadPause+downloadPauseJitter {
		t.Fatalf("the interval is %s, want between %s and %s", got, downloadPause, downloadPause+downloadPauseJitter)
	}
}

// TestStartTaskRefusesADoubleStartAtTheSameMoment: two starts that arrive
// together must not both run the same download.
func TestStartTaskRefusesADoubleStartAtTheSameMoment(t *testing.T) {
	w, s := newTestWorker(t)
	if err := s.UpdateConfig(models.Config{MaxConcurrent: 1, DownloadIntervalSeconds: 300}); err != nil {
		t.Fatal(err)
	}
	src, err := s.CreateCollection("Chan")
	if err != nil {
		t.Fatal(err)
	}
	item, _, err := s.AddVideoToCollection(src.ID, "vid1", "One", "https://www.youtube.com/watch?v=one", "Chan", 60, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateDownloadTask(item.ID)
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	started := 0
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := w.StartTask(task.ID); err == nil {
				mu.Lock()
				started++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if started != 1 {
		t.Fatalf("%d starts went through, want exactly 1", started)
	}

	waitForTaskStop(t, w, s, task.ID)
}

// TestAFailedTaskCanBeRetriedRightAway: the worker hands a finished task
// back before the store writes the new status, so a retry that arrives in
// that window is not refused.
func TestAFailedTaskCanBeRetriedRightAway(t *testing.T) {
	w, s := newTestWorker(t)
	src, err := s.CreateCollection("Chan")
	if err != nil {
		t.Fatal(err)
	}
	item, _, err := s.AddVideoToCollection(src.ID, "vid1", "One", "https://www.youtube.com/watch?v=one", "Chan", 60, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateDownloadTask(item.ID)
	if err != nil {
		t.Fatal(err)
	}

	// The task is dispatched and then fails.
	if _, err := w.StartTask(task.ID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		if got, ok := s.GetTask(task.ID); ok && got.Status == models.TaskStatusFailed {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	got, ok := s.GetTask(task.ID)
	if !ok || got.Status != models.TaskStatusFailed {
		t.Fatalf("the task is %v, want failed", got)
	}

	// The retry is not refused, whatever the timing is.
	if _, err := s.RequeueTask(task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.StartTask(task.ID); err != nil {
		t.Fatalf("the retry was refused: %v", err)
	}

	waitForTaskStop(t, w, s, task.ID)
}

// TestNextDownloadStartReportsTheReservedSlot: the queue has to be able to
// say when the next download begins.
func TestNextDownloadStartReportsTheReservedSlot(t *testing.T) {
	w, s := newTestWorker(t)
	if err := s.UpdateConfig(models.Config{MaxConcurrent: 1, DownloadIntervalSeconds: 30}); err != nil {
		t.Fatal(err)
	}

	// Nothing reserved yet: the next download may start now.
	if got := w.NextDownloadStart(); !got.IsZero() {
		t.Fatalf("next start = %s, want the zero time", got)
	}

	// A worker reserves a slot 30 seconds out and waits for it.
	reserved := make(chan time.Time, 1)
	go func() {
		if err := w.waitDownloadPause(context.Background()); err != nil {
			reserved <- time.Time{}
			return
		}
		reserved <- time.Now()
	}()

	// The reservation is visible before the wait is over.
	deadline := time.Now().Add(2 * time.Second)
	var next time.Time
	for time.Now().Before(deadline) {
		next = w.NextDownloadStart()
		if !next.IsZero() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if next.IsZero() {
		t.Fatal("the queue does not know when the next download starts")
	}
	if left := time.Until(next); left <= 0 || left > 36*time.Second {
		t.Fatalf("the next download starts in %s, want within the 30s interval plus jitter", left)
	}

	// The wait itself is not part of the test's budget.
	<-reserved
}

// TestRateLimitCooldownIsReportedOnItsOwn: a session that YouTube limited
// is paused, and the queue says so instead of promising a start.
func TestRateLimitCooldownIsReportedOnItsOwn(t *testing.T) {
	w := &Worker{}
	w.noteRateLimit()

	until, paused := w.RateLimitUntil()
	if !paused {
		t.Fatal("the queue does not know about the cooldown")
	}
	if left := time.Until(until); left <= 0 || left > rateLimitCooldown {
		t.Fatalf("the cooldown ends in %s, want within %s", left, rateLimitCooldown)
	}
	// The pacing says nothing about the cooldown: a download that is
	// limited fails, it does not start later.
	if next := w.NextDownloadStart(); !next.IsZero() {
		t.Fatalf("next start = %s, want none while the session is limited", next)
	}
}

// TestStartTaskRefusesADispatchedTask: a task that waits for its slot keeps
// the queued status, so a second start must not run it twice.
func TestStartTaskRefusesADispatchedTask(t *testing.T) {
	w, s := newTestWorker(t)
	if err := s.UpdateConfig(models.Config{MaxConcurrent: 1, DownloadIntervalSeconds: 300}); err != nil {
		t.Fatal(err)
	}
	src, err := s.CreateCollection("Chan")
	if err != nil {
		t.Fatal(err)
	}
	item, _, err := s.AddVideoToCollection(src.ID, "vid1", "One", "https://www.youtube.com/watch?v=one", "Chan", 60, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateDownloadTask(item.ID)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := w.StartTask(task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.StartTask(task.ID); err == nil {
		t.Fatal("the task was dispatched twice")
	}

	// Stop the download, and wait for it to be gone, so the test does not
	// leave a goroutine writing to the temporary state file.
	waitForTaskStop(t, w, s, task.ID)
}

// TestATaskThatWasCutOffIsQueuedAgainToContinue: a download that failed
// with bytes on disk is queued again and continues from them, instead of
// failing for good (Issue #64).
func TestATaskThatWasCutOffIsQueuedAgainToContinue(t *testing.T) {
	w, s := newTestWorker(t)
	if err := s.UpdateConfig(models.Config{MaxConcurrent: 1, DownloadIntervalSeconds: 1}); err != nil {
		t.Fatal(err)
	}
	src, err := s.CreateCollection("Chan")
	if err != nil {
		t.Fatal(err)
	}
	// A URL yt-dlp refuses without touching the network.
	item, _, err := s.AddVideoToCollection(src.ID, "vid1", "One", "not-a-url", "Chan", 60, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateDownloadTask(item.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The bytes an interrupted transfer left behind.
	dir := filepath.Join(w.downloadDir, "Chan")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "One [vid1].mp4.part"), make([]byte, 100), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.FailTask(task.ID, "network", "cut off"); err != nil {
		t.Fatal(err)
	}
	requeued, err := s.ResumeTask(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.StartTask(requeued.ID); err != nil {
		t.Fatal(err)
	}

	// The task is queued again to continue from the partial file.
	continued := false
	for i := 0; i < 300; i++ {
		got, ok := s.GetTask(task.ID)
		if ok && got.Status == models.TaskStatusQueued && got.ResumeAttempts >= 1 {
			continued = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !continued {
		got, _ := s.GetTask(task.ID)
		t.Fatalf("the task was not queued again to continue: %+v", got)
	}

	waitForTaskStop(t, w, s, task.ID)
}
