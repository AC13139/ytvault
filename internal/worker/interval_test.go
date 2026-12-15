package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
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

// TestTheTaskIsGivenUpAfterMaxResumeTimes: a download that is cut off
// continues on its own, but only as often as the setting says. After that
// the task fails for good instead of talking to YouTube again
// (Issue #68).
func TestTheTaskIsGivenUpAfterMaxResumeTimes(t *testing.T) {
	fakeCutOffYTDLP(t)

	w, s := newTestWorker(t)
	if err := s.UpdateConfig(models.Config{
		MaxConcurrent:           1,
		DownloadIntervalSeconds: 1,
		MaxResumeTimes:          1,
		Series: &models.SeriesSettings{
			Enabled:           true,
			RootFolder:        "Series",
			SeasonGranularity: "year",
			EpisodeNumbering:  "date",
			WriteNFO:          false,
			WriteThumbnails:   false,
			EpisodeFileFormat: models.DefaultEpisodeFileFormat,
		},
	}); err != nil {
		t.Fatal(err)
	}
	src, err := s.CreateCollection("Chan")
	if err != nil {
		t.Fatal(err)
	}
	item, _, err := s.AddVideoToCollection(src.ID, "vid1", "One", "https://www.youtube.com/watch?v=vid1", "Chan", 60, nil, false)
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

	// The task is given up on: it fails for good.
	gaveUp := false
	for i := 0; i < 300; i++ {
		got, ok := s.GetTask(task.ID)
		if ok && got.Status == models.TaskStatusFailed {
			gaveUp = true
			// The count is one for the attempt that became a candidate
			// and one more for the attempt that ran.
			if got.ResumeAttempts != 2 {
				t.Fatalf("resume attempts = %d, want 2", got.ResumeAttempts)
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !gaveUp {
		got, _ := s.GetTask(task.ID)
		t.Fatalf("the task was not given up on: %+v", got)
	}

	waitForTaskStop(t, w, s, task.ID)
}

// fakeLoggingCutOffYTDLP is fakeCutOffYTDLP, but it writes the path of
// every download it starts into a log file, so that a test can see in
// which order the downloads ran (Issue #68).
func fakeLoggingCutOffYTDLP(t *testing.T, logPath string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"out=''\n" +
		"prev=''\n" +
		"for a in \"$@\"; do\n" +
		"  if [ \"$prev\" = '-o' ]; then out=\"$a\"; fi\n" +
		"  prev=\"$a\"\n" +
		"done\n" +
		"if [ -n \"$out\" ]; then\n" +
		"  printf '%s\\n' \"$out\" >> " + logPath + "\n" +
		"  printf 'the bytes that arrived' > \"$out.part\"\n" +
		"fi\n" +
		"echo 'ERROR: unable to download video data: <urlopen error timed out>' >&2\n" +
		"exit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "yt-dlp"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// TestAContinuedDownloadRunsBeforeTheWaitingOnes: a download that was cut
// off continues at the front of the queue. The task that waits behind it
// must not take the slot the continuation is entitled to (Issue #68).
func TestAContinuedDownloadRunsBeforeTheWaitingOnes(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "downloads.log")
	fakeLoggingCutOffYTDLP(t, logPath)

	w, s := newTestWorker(t)
	if err := s.UpdateConfig(models.Config{
		MaxConcurrent:           1,
		DownloadIntervalSeconds: 1,
		MaxResumeTimes:          1,
		Series: &models.SeriesSettings{
			Enabled:           true,
			RootFolder:        "Series",
			SeasonGranularity: "year",
			EpisodeNumbering:  "date",
			WriteNFO:          false,
			WriteThumbnails:   false,
			EpisodeFileFormat: models.DefaultEpisodeFileFormat,
		},
	}); err != nil {
		t.Fatal(err)
	}
	src, err := s.CreateCollection("Chan")
	if err != nil {
		t.Fatal(err)
	}
	first, _, err := s.AddVideoToCollection(src.ID, "vid1", "One", "https://www.youtube.com/watch?v=vid1", "Chan", 60, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := s.AddVideoToCollection(src.ID, "vid2", "Two", "https://www.youtube.com/watch?v=vid2", "Chan", 60, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	cutOff, err := s.CreateDownloadTask(first.ID)
	if err != nil {
		t.Fatal(err)
	}
	waiting, err := s.CreateDownloadTask(second.ID)
	if err != nil {
		t.Fatal(err)
	}

	// The first task starts and is cut off. The second one queues behind
	// it.
	if _, err := w.StartTask(cutOff.ID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 300; i++ {
		got, ok := s.GetTask(cutOff.ID)
		if ok && got.Status == models.TaskStatusRunning {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := w.StartTask(waiting.ID); err != nil {
		t.Fatal(err)
	}

	// The continuation of the first task runs before the second task gets
	// the slot. The staging dir of a task is in the path of its download.
	cutOffPath := stagingDir(w.downloadDir, cutOff.ID)
	waitingPath := stagingDir(w.downloadDir, waiting.ID)
	order := ""
	for i := 0; i < 600; i++ {
		data, err := os.ReadFile(logPath)
		if err == nil {
			order = string(data)
		}
		if strings.Count(order, cutOffPath) >= 2 && strings.Contains(order, waitingPath) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	firstRun := strings.Index(order, cutOffPath)
	secondRun := strings.Index(order[firstRun+1:], cutOffPath)
	other := strings.Index(order, waitingPath)
	if firstRun < 0 || secondRun < 0 {
		t.Fatalf("the first task did not continue: %q", order)
	}
	if other >= 0 && other < firstRun+1+secondRun {
		t.Fatalf("the waiting task ran before the continuation: %q", order)
	}

	waitForTaskStop(t, w, s, cutOff.ID)
	waitForTaskStop(t, w, s, waiting.ID)
}

// TestTheQueuedDownloadsArePickedUpAgain: a restart stops the attempts
// that were waiting for a slot, and the tasks stay queued. Nothing else
// would run them, so the worker picks them up again (Issue #68).
func TestTheQueuedDownloadsArePickedUpAgain(t *testing.T) {
	// A yt-dlp that fails at once, so that the task is done without
	// touching the network.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "yt-dlp"), []byte("#!/bin/sh\necho 'ERROR: nope' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	w, s := newTestWorker(t)
	if err := s.UpdateConfig(models.Config{MaxConcurrent: 1, DownloadIntervalSeconds: 300}); err != nil {
		t.Fatal(err)
	}
	src, err := s.CreateCollection("Chan")
	if err != nil {
		t.Fatal(err)
	}
	item, _, err := s.AddVideoToCollection(src.ID, "vid1", "One", "https://www.youtube.com/watch?v=vid1", "Chan", 60, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateDownloadTask(item.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The task is queued, but nobody runs it: this is what a restart
	// leaves behind.
	if got := w.DispatchQueuedDownloads(); got != 1 {
		t.Fatalf("picked up %d task(s), want 1", got)
	}

	// The task is on its way.
	waitForTaskStop(t, w, s, task.ID)
}
