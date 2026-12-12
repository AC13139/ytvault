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
	defer func() {
		for _, task := range tasks {
			_ = app.worker.CancelTask(task.ID)
		}
		for i := 0; i < 200; i++ {
			gone := true
			for _, task := range tasks {
				if err := app.worker.CancelTask(task.ID); err == nil {
					gone = false
				}
			}
			if gone {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()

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
		if status.NextStartAt != "" && status.QueuedDownloads > 0 && status.RunningDownloads == 0 {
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
