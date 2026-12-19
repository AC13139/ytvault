package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ytvault/internal/models"
)

// waitForTasks waits until no task is queued or running, so that a test does
// not pull the temporary directory away while a download is still writing.
func waitForTasks(t *testing.T, app *App) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		busy := false
		for _, task := range app.store.ListTasks() {
			if task.Status == models.TaskStatusQueued || task.Status == models.TaskStatusRunning {
				busy = true
				break
			}
		}
		if !busy {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the queued downloads did not finish")
}

// postDownloadAll calls the bulk download endpoint with the given query.
func postDownloadAll(t *testing.T, app *App, query string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/media/download-all-pending"+query, nil)
	rec := httptest.NewRecorder()
	app.Routes().ServeHTTP(rec, req)
	return rec
}

// TestDownloadAllPendingNeedsASource: queueing every source at once is what
// got a production session rate-limited — one click put 212 videos into the
// queue. It now takes an explicit "all" (Issue #28).
func TestDownloadAllPendingNeedsASource(t *testing.T) {
	app := newTestApp(t)
	rec := postDownloadAll(t, app, "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["error"] == nil {
		t.Fatalf("the error says nothing: %v", body)
	}
}

// TestDownloadAllPendingWithAllIsAccepted: the explicit form works.
func TestDownloadAllPendingWithAllIsAccepted(t *testing.T) {
	app := newTestApp(t)
	rec := postDownloadAll(t, app, "?all=1")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusAccepted, rec.Body.String())
	}
}

// TestDownloadAllPendingLeavesGoneVideosAlone: a video that is known to be
// gone is not queued again — there is nothing to retry, and every retry is
// another request (Issue #28).
func TestDownloadAllPendingLeavesGoneVideosAlone(t *testing.T) {
	app := newTestApp(t)
	src, err := app.store.CreateCollection("Chan")
	if err != nil {
		t.Fatal(err)
	}
	gone, _, err := app.store.AddVideoToCollection(src.ID, "vidGone", "Gone", "https://www.youtube.com/watch?v=gone", "Chan", 60, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	retryable, _, err := app.store.AddVideoToCollection(src.ID, "vidRate", "Rate limited", "https://www.youtube.com/watch?v=rate", "Chan", 60, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.store.UpdateMediaItemFailure(gone.ID, models.MediaItemStatusFailed, "", "unavailable", "这个视频已经不可用。"); err != nil {
		t.Fatal(err)
	}
	if err := app.store.UpdateMediaItemFailure(retryable.ID, models.MediaItemStatusFailed, "", "rate_limited", "YouTube 对这次会话限流了。"); err != nil {
		t.Fatal(err)
	}

	rec := postDownloadAll(t, app, "?source="+src.ID)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	waitForTasks(t, app)

	// What matters is which items got a download task: the gone one must
	// not have one, the rate-limited one must.
	queued := map[string]bool{}
	for _, task := range app.store.ListTasks() {
		if task.Type == "download" {
			queued[task.EntityID] = true
		}
	}
	if queued[gone.ID] {
		t.Fatal("the gone video was queued again")
	}
	if !queued[retryable.ID] {
		t.Fatal("the rate-limited video was not queued")
	}
}

// TestDownloadAllPendingWithSelectedIDs: the UI sends the items it shows
// after filtering and pagination, so only those are queued.
func TestDownloadAllPendingWithSelectedIDs(t *testing.T) {
	fakeYTDLP(t)
	app := newTestApp(t)
	if err := app.store.UpdateConfig(models.Config{MaxConcurrent: 1, DownloadIntervalSeconds: 1}); err != nil {
		t.Fatal(err)
	}
	src, err := app.store.CreateCollection("Chan")
	if err != nil {
		t.Fatal(err)
	}
	first, _, err := app.store.AddVideoToCollection(src.ID, "vidA", "A", "https://www.youtube.com/watch?v=a", "Chan", 60, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := app.store.AddVideoToCollection(src.ID, "vidB", "B", "https://www.youtube.com/watch?v=b", "Chan", 60, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	hidden, _, err := app.store.AddVideoToCollection(src.ID, "vidC", "C", "https://www.youtube.com/watch?v=c", "Chan", 60, nil, false)
	if err != nil {
		t.Fatal(err)
	}

	body := `{"ids":["` + first.ID + `","` + second.ID + `","missing-id"]}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/media/download-all-pending", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	app.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	waitForTasks(t, app)

	queued := map[string]bool{}
	for _, task := range app.store.ListTasks() {
		if task.Type == "download" {
			queued[task.EntityID] = true
		}
	}
	if !queued[first.ID] || !queued[second.ID] {
		t.Fatal("a selected media item was not queued")
	}
	if queued[hidden.ID] {
		t.Fatal("a media item outside the selection was queued")
	}
}

// TestDownloadAllPendingRejectsBadSelectionBodies: the selected-ID form
// requires a JSON body with an ids array.
func TestDownloadAllPendingRejectsBadSelectionBodies(t *testing.T) {
	app := newTestApp(t)
	for _, tc := range []struct {
		name string
		ct   string
		body string
	}{
		{name: "malformed", ct: "application/json", body: "{"},
		{name: "missing ids", ct: "application/json", body: "{}"},
		{name: "wrong content type", ct: "text/plain", body: `{"ids":["x"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/media/download-all-pending", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.ct)
			rec := httptest.NewRecorder()
			app.Routes().ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
			}
		})
	}
}
