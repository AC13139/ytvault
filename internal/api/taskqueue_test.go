package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ytvault/internal/models"
)

// waitForTasksStop waits until the tasks are finished and their final status
// is written, so the test does not leave a goroutine writing to the
// temporary state file.
func waitForTasksStop(t *testing.T, app *App, tasks []models.Task) {
	t.Helper()
	for _, task := range tasks {
		_ = app.worker.CancelTask(task.ID)
	}
	for i := 0; i < 300; i++ {
		done := true
		for _, task := range tasks {
			got, ok := app.store.GetTask(task.ID)
			if !ok || got.Status == models.TaskStatusQueued || got.Status == models.TaskStatusRunning {
				done = false
			}
		}
		if done {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the downloads did not stop")
}

// TestIndexExposesTheTaskQueueControls: the Tasks view needs the sort
// control, the updated column and the queue countdown.
func TestIndexExposesTheTaskQueueControls(t *testing.T) {
	app := newTestApp(t)
	body := []byte(`{"kind":"channel","url":"http://www.youtube.com/@SpeechLab-m7o"}`)
	postReq := httptest.NewRequest(http.MethodPost, "/api/v1/sources", bytes.NewReader(body))
	postW := httptest.NewRecorder()
	app.Routes().ServeHTTP(postW, postReq)
	if postW.Code != http.StatusCreated {
		t.Fatalf("create status = %d body=%s", postW.Code, postW.Body.String())
	}

	getW := httptest.NewRecorder()
	app.Routes().ServeHTTP(getW, httptest.NewRequest(http.MethodGet, "/", nil))
	if getW.Code != http.StatusOK {
		t.Fatalf("index status = %d", getW.Code)
	}
	page := getW.Body.String()
	for _, want := range []string{
		`id="task-sort"`,
		`id="task-queue-note"`,
		`id="task-card-title"`,
		`<th>Updated</th>`,
		`data-updated="`,
		`function sortTasks(`,
		`function renderTaskQueue(`,
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("index missing %q", want)
		}
	}
}

// TestTaskQueueStatusCountsTheDownloads: the endpoint reports how many
// downloads wait and how many run.
func TestTaskQueueStatusCountsTheDownloads(t *testing.T) {
	app := newTestApp(t)
	src, err := app.store.CreateCollection("Chan")
	if err != nil {
		t.Fatal(err)
	}
	item, _, err := app.store.AddVideoToCollection(src.ID, "vid1", "One", "https://www.youtube.com/watch?v=one", "Chan", 60, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	task, err := app.store.CreateDownloadTask(item.ID)
	if err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/tasks/queue", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	var got struct {
		Total            int    `json:"total"`
		Queued           int    `json:"queued"`
		QueuedDownloads  int    `json:"queuedDownloads"`
		RunningDownloads int    `json:"runningDownloads"`
		IntervalSeconds  int    `json:"intervalSeconds"`
		NextStartAt      string `json:"nextStartAt"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Total != 1 || got.Queued != 1 || got.QueuedDownloads != 1 {
		t.Fatalf("counts = %+v, want one queued download", got)
	}
	if got.RunningDownloads != 0 {
		t.Fatalf("running downloads = %d, want 0", got.RunningDownloads)
	}
	if got.IntervalSeconds != 5 {
		t.Fatalf("interval = %d, want the default 5", got.IntervalSeconds)
	}
	// Nothing has reserved a slot yet, so there is no countdown.
	if got.NextStartAt != "" {
		t.Fatalf("next start = %q, want none", got.NextStartAt)
	}

	// A running task is no longer queued.
	if _, err := app.store.MarkTaskRunning(task.ID); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	app.Routes().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/tasks/queue", nil))
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.QueuedDownloads != 0 || got.RunningDownloads != 1 {
		t.Fatalf("counts = %+v, want one running download", got)
	}
}

// TestTaskQueueCountdownShowsWhileTheQueueWaits: a download that waits for
// its turn is queued, not running, and the view says when it will start.
func TestTaskQueueCountdownShowsWhileTheQueueWaits(t *testing.T) {
	// A yt-dlp that fails at once: the first download ends quickly and the
	// second one waits out the interval.
	fakeYTDLP(t)

	app := newTestApp(t)
	if err := app.store.UpdateConfig(models.Config{MaxConcurrent: 1, DownloadIntervalSeconds: 120}); err != nil {
		t.Fatal(err)
	}
	src, err := app.store.CreateCollection("Chan")
	if err != nil {
		t.Fatal(err)
	}
	items, err := app.store.CreateMediaItems([]models.MediaItem{
		{SourceID: src.ID, VideoID: "vid1", Title: "One", URL: "https://www.youtube.com/watch?v=vid1", Status: models.MediaItemStatusPending},
		{SourceID: src.ID, VideoID: "vid2", Title: "Two", URL: "https://www.youtube.com/watch?v=vid2", Status: models.MediaItemStatusPending},
	})
	if err != nil {
		t.Fatal(err)
	}
	var tasks []models.Task
	for _, item := range items {
		task, err := app.store.CreateDownloadTask(item.ID)
		if err != nil {
			t.Fatal(err)
		}
		tasks = append(tasks, task)
		if _, err := app.worker.StartTask(task.ID); err != nil {
			t.Fatal(err)
		}
	}
	// Stop the downloads, and wait for them to be gone, so the test does not
	// leave a goroutine behind.
	defer waitForTasksStop(t, app, tasks)

	// The queue waits out the interval, so the download is queued and the
	// countdown knows when it starts.
	deadline := time.Now().Add(5 * time.Second)
	var status struct {
		QueuedDownloads  int    `json:"queuedDownloads"`
		RunningDownloads int    `json:"runningDownloads"`
		NextStartAt      string `json:"nextStartAt"`
		NextStartInSecs  int    `json:"nextStartInSeconds"`
	}
	for time.Now().Before(deadline) {
		w := httptest.NewRecorder()
		app.Routes().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/tasks/queue", nil))
		if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil {
			t.Fatal(err)
		}
		// The wait ends when exactly one download waits for its turn:
		// the moment before the first one starts, both of them are still
		// queued, and that is not the state the page is checked in.
		if status.NextStartAt != "" && status.QueuedDownloads == 1 && status.RunningDownloads == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if status.NextStartAt == "" {
		t.Fatal("the queue does not know when the next download starts")
	}
	if status.QueuedDownloads < 1 || status.RunningDownloads != 0 {
		t.Fatalf("counts = %+v, want a queued download and nothing running", status)
	}
	if status.NextStartInSecs <= 0 || status.NextStartInSecs > 125 {
		t.Fatalf("the countdown says %d seconds, want the 120s interval", status.NextStartInSecs)
	}

	// And the page carries the countdown to the browser.
	pageW := httptest.NewRecorder()
	app.Routes().ServeHTTP(pageW, httptest.NewRequest(http.MethodGet, "/", nil))
	page := pageW.Body.String()
	if !strings.Contains(page, `data-queued="1"`) {
		t.Fatal("the page does not carry the queued count")
	}
	if !strings.Contains(page, `data-running="0"`) {
		t.Fatal("the page does not carry the running count")
	}
	if strings.Contains(page, `data-next-start="0"`) {
		t.Fatal("the page does not carry the countdown")
	}
}

// fakeYTDLP puts a yt-dlp at the front of PATH that fails at once, so a test
// never reaches YouTube.
func fakeYTDLP(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\necho 'ERROR: [youtube] X: Video unavailable.' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "yt-dlp"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// TestADispatchedTaskCanBeStoppedFromTheView: a task that waits for its
// turn keeps the queued status, so the view has to offer a stop and not a
// start that would be refused.
func TestADispatchedTaskCanBeStoppedFromTheView(t *testing.T) {
	fakeYTDLP(t)

	app := newTestApp(t)
	if err := app.store.UpdateConfig(models.Config{MaxConcurrent: 1, DownloadIntervalSeconds: 300}); err != nil {
		t.Fatal(err)
	}
	src, err := app.store.CreateCollection("Chan")
	if err != nil {
		t.Fatal(err)
	}
	items, err := app.store.CreateMediaItems([]models.MediaItem{
		{SourceID: src.ID, VideoID: "vid1", Title: "One", URL: "https://www.youtube.com/watch?v=vid1", Status: models.MediaItemStatusPending},
		{SourceID: src.ID, VideoID: "vid2", Title: "Two", URL: "https://www.youtube.com/watch?v=vid2", Status: models.MediaItemStatusPending},
	})
	if err != nil {
		t.Fatal(err)
	}
	var tasks []models.Task
	for _, item := range items {
		task, err := app.store.CreateDownloadTask(item.ID)
		if err != nil {
			t.Fatal(err)
		}
		tasks = append(tasks, task)
		if _, err := app.worker.StartTask(task.ID); err != nil {
			t.Fatal(err)
		}
	}
	defer waitForTasksStop(t, app, tasks)

	// Wait until the worker has picked both tasks up.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(app.worker.DispatchedTasks()) == len(tasks) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(app.worker.DispatchedTasks()) != len(tasks) {
		t.Fatalf("dispatched = %d, want %d", len(app.worker.DispatchedTasks()), len(tasks))
	}

	pageW := httptest.NewRecorder()
	app.Routes().ServeHTTP(pageW, httptest.NewRequest(http.MethodGet, "/", nil))
	page := pageW.Body.String()
	if !strings.Contains(page, `cancelTask('`+tasks[0].ID+`')`) {
		t.Fatal("a dispatched task has no stop button")
	}
	if strings.Contains(page, `startTask('`+tasks[0].ID+`')`) {
		t.Fatal("a dispatched task still offers a start")
	}

	// And the bulk stop reaches it.
	stopW := httptest.NewRecorder()
	app.Routes().ServeHTTP(stopW, httptest.NewRequest(http.MethodPost, "/api/v1/tasks/stop-all", nil))
	var stopped struct {
		Stopped int `json:"stopped"`
	}
	if err := json.Unmarshal(stopW.Body.Bytes(), &stopped); err != nil {
		t.Fatal(err)
	}
	if stopped.Stopped == 0 {
		t.Fatal("the bulk stop did not reach the queued tasks")
	}
}

// TestUpdateConfigRejectsAnAbsurdInterval: the setting is checked before it
// is stored.
func TestUpdateConfigRejectsAnAbsurdInterval(t *testing.T) {
	app := newTestApp(t)
	req := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(`{"downloadIntervalSeconds":0}`))
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s, want 400", w.Code, w.Body.String())
	}
	if got := app.store.GetConfig().DownloadIntervalSeconds; got != 5 {
		t.Fatalf("download interval = %d, want the default 5", got)
	}
}

// TestUpdateConfigAcceptsTheDownloadInterval: the interval is a setting.
func TestUpdateConfigAcceptsTheDownloadInterval(t *testing.T) {
	app := newTestApp(t)
	req := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(`{"downloadIntervalSeconds":30}`))
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	if got := app.store.GetConfig().DownloadIntervalSeconds; got != 30 {
		t.Fatalf("download interval = %d, want 30", got)
	}

	// The UI offers the value it was given.
	getW := httptest.NewRecorder()
	app.Routes().ServeHTTP(getW, httptest.NewRequest(http.MethodGet, "/api/v1/config", nil))
	var resp struct {
		Config models.Config `json:"config"`
	}
	if err := json.Unmarshal(getW.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Config.DownloadIntervalSeconds != 30 {
		t.Fatalf("download interval = %d, want 30", resp.Config.DownloadIntervalSeconds)
	}
}

// TestResumeTaskQueuesTheDownloadToContinue: a download that was cut off is
// queued again to continue from the bytes it fetched, and a task without
// partial files cannot be resumed (Issue #64).
func TestResumeTaskQueuesTheDownloadToContinue(t *testing.T) {
	fakeYTDLP(t)

	app := newTestApp(t)
	if err := app.store.UpdateConfig(models.Config{MaxConcurrent: 1, DownloadIntervalSeconds: 300}); err != nil {
		t.Fatal(err)
	}
	src, err := app.store.CreateCollection("Chan")
	if err != nil {
		t.Fatal(err)
	}
	item, _, err := app.store.AddVideoToCollection(src.ID, "vid1", "One", "https://www.youtube.com/watch?v=vid1", "Chan", 60, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	task, err := app.store.CreateDownloadTask(item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.store.FailTask(task.ID, "network", "cut off"); err != nil {
		t.Fatal(err)
	}

	// There is nothing to continue from yet.
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+task.ID+"/resume", nil))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s, want 400", w.Code, w.Body.String())
	}

	// The bytes an interrupted transfer left behind are recorded on the
	// task by the worker.
	if err := app.store.SetTaskPartialBytes(task.ID, 100); err != nil {
		t.Fatal(err)
	}

	w = httptest.NewRecorder()
	app.Routes().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+task.ID+"/resume", nil))
	if w.Code != http.StatusAccepted {
		t.Fatalf("status = %d body=%s, want 202", w.Code, w.Body.String())
	}
	var resp struct {
		Task models.Task `json:"task"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	// The task is queued, not run on the spot: it waits for its turn and
	// for the download interval like every other download.
	if resp.Task.Status != models.TaskStatusQueued {
		t.Fatalf("the task is %s, want queued", resp.Task.Status)
	}
	if !resp.Task.Resume {
		t.Fatal("the task was queued without the resume mark")
	}

	waitForTasksStop(t, app, []models.Task{task})
}

// TestTheTaskRowOffersAResumeForACutOffDownload: the row of a download that
// was cut off offers to continue it, and a task without partial files does
// not (Issue #64).
func TestTheTaskRowOffersAResumeForACutOffDownload(t *testing.T) {
	app := newTestApp(t)
	src, err := app.store.CreateCollection("Chan")
	if err != nil {
		t.Fatal(err)
	}
	item, _, err := app.store.AddVideoToCollection(src.ID, "vid1", "One", "https://www.youtube.com/watch?v=vid1", "Chan", 60, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	task, err := app.store.CreateDownloadTask(item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.store.FailTask(task.ID, "network", "cut off"); err != nil {
		t.Fatal(err)
	}

	page := func() string {
		w := httptest.NewRecorder()
		app.Routes().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("index status = %d", w.Code)
		}
		return w.Body.String()
	}
	if strings.Contains(page(), "resumeTask('"+task.ID+"')") {
		t.Fatal("a task without partial files offers a resume")
	}

	dir := filepath.Join(app.downloadDir, "Chan")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "One [vid1].mp4.part"), make([]byte, 100), 0o644); err != nil {
		t.Fatal(err)
	}
	// The worker records the bytes on the task; that is what the view
	// reads.
	if err := app.store.SetTaskPartialBytes(task.ID, 100); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page(), "resumeTask('"+task.ID+"')") {
		t.Fatal("a task with partial files does not offer a resume")
	}
}

// TestRetryAllFailedKeepsThePartialDownload: a batch retry must not throw
// away the bytes a cut off download already fetched. Such a task is queued
// to continue from them, and it goes to the front of the queue
// (Issue #64, #68).
func TestRetryAllFailedKeepsThePartialDownload(t *testing.T) {
	fakeYTDLP(t)

	app := newTestApp(t)
	if err := app.store.UpdateConfig(models.Config{MaxConcurrent: 1, DownloadIntervalSeconds: 300}); err != nil {
		t.Fatal(err)
	}
	src, err := app.store.CreateCollection("Chan")
	if err != nil {
		t.Fatal(err)
	}
	item, _, err := app.store.AddVideoToCollection(src.ID, "vid1", "One", "https://www.youtube.com/watch?v=vid1", "Chan", 60, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	task, err := app.store.CreateDownloadTask(item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.store.FailTask(task.ID, "network", "cut off"); err != nil {
		t.Fatal(err)
	}
	// The bytes an interrupted transfer left behind.
	if err := app.store.SetTaskPartialBytes(task.ID, 100); err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/tasks/retry-failed", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s, want 200", w.Code, w.Body.String())
	}
	var resp struct {
		Retried int `json:"retried"`
		Resumed int `json:"resumed"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Resumed != 1 {
		t.Fatalf("resumed = %d, want 1", resp.Resumed)
	}

	got, ok := app.store.GetTask(task.ID)
	if !ok {
		t.Fatal("the task is gone")
	}
	if got.PartialBytes != 100 {
		t.Fatalf("partial bytes = %d, want 100", got.PartialBytes)
	}
	if !got.Resume {
		t.Fatal("the task was queued without the resume mark")
	}

	waitForTasksStop(t, app, []models.Task{task})
}

// TestUpdateConfigAcceptsTheMaxResumeTimes: how often a cut off download
// continues on its own is a setting, and it is checked like the other
// numbers (Issue #68).
func TestUpdateConfigAcceptsTheMaxResumeTimes(t *testing.T) {
	app := newTestApp(t)
	req := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(`{"maxResumeTimes":5}`))
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	if got := app.store.GetConfig().MaxResumeTimes; got != 5 {
		t.Fatalf("max resume times = %d, want 5", got)
	}

	// A value that is out of range is refused.
	req = httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(`{"maxResumeTimes":0}`))
	w = httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s, want 400", w.Code, w.Body.String())
	}
	if got := app.store.GetConfig().MaxResumeTimes; got != 5 {
		t.Fatalf("max resume times = %d, want the 5 that was saved", got)
	}
}

// TestClearCompletedTasksWithSelectedIDs: the Tasks page clears only the
// completed tasks currently visible, not every completed task.
func TestClearCompletedTasksWithSelectedIDs(t *testing.T) {
	app := newTestApp(t)
	src, err := app.store.CreateCollection("Chan")
	if err != nil {
		t.Fatal(err)
	}
	makeFailed := func(vid string) models.Task {
		item, _, err := app.store.AddVideoToCollection(src.ID, vid, vid, "https://www.youtube.com/watch?v="+vid, "Chan", 60, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		task, err := app.store.CreateDownloadTask(item.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := app.store.FailTask(task.ID, "network", "failed"); err != nil {
			t.Fatal(err)
		}
		return task
	}
	visible := makeFailed("vidA")
	hidden := makeFailed("vidB")

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/tasks", strings.NewReader(`{"ids":["`+visible.ID+`"]}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	app.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if _, ok := app.store.GetTask(visible.ID); ok {
		t.Fatal("the selected completed task was not removed")
	}
	if _, ok := app.store.GetTask(hidden.ID); !ok {
		t.Fatal("a task outside the selection was removed")
	}
}
