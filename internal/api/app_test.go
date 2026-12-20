package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"ytvault/internal/models"
)

func newTestApp(t *testing.T) *App {
	t.Helper()
	app, err := NewApp(Config{
		DataPath:    filepath.Join(t.TempDir(), "state.json"),
		DownloadDir: t.TempDir(),
		CookiesPath: filepath.Join(t.TempDir(), "cookies.txt"),
		Version:     "test",
		Commit:      "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func TestCreateSourceReturnsNormalizedChannelMetadata(t *testing.T) {
	app := newTestApp(t)
	body := []byte(`{"kind":"channel","url":"http://www.youtube.com/@SpeechLab-m7o"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/sources", bytes.NewReader(body))
	w := httptest.NewRecorder()

	app.Routes().ServeHTTP(w, req)

	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Source struct {
			Kind              string `json:"kind"`
			URL               string `json:"url"`
			InputURL          string `json:"inputUrl"`
			Title             string `json:"title"`
			Locator           string `json:"locator"`
			PathKind          string `json:"pathKind"`
			PathLabel         string `json:"pathLabel"`
			IntakeStage       string `json:"intakeStage"`
			NextAction        string `json:"nextAction"`
			ValidationSummary string `json:"validationSummary"`
		} `json:"source"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Source.Kind != "channel" {
		t.Fatalf("kind = %q", resp.Source.Kind)
	}
	if resp.Source.URL != "https://www.youtube.com/@SpeechLab-m7o" {
		t.Fatalf("url = %q", resp.Source.URL)
	}
	if resp.Source.InputURL != "http://www.youtube.com/@SpeechLab-m7o" {
		t.Fatalf("inputUrl = %q", resp.Source.InputURL)
	}
	if resp.Source.Title != "Channel (pending index)" {
		t.Fatalf("title = %q", resp.Source.Title)
	}
	if resp.Source.Locator != "@SpeechLab-m7o" {
		t.Fatalf("locator = %q", resp.Source.Locator)
	}
	if resp.Source.PathKind != "handle" || resp.Source.PathLabel != "@handle" {
		t.Fatalf("path = %q / %q", resp.Source.PathKind, resp.Source.PathLabel)
	}
	if resp.Source.IntakeStage != "validated" {
		t.Fatalf("intakeStage = %q", resp.Source.IntakeStage)
	}
	if !strings.Contains(resp.Source.NextAction, "Live indexing/download") {
		t.Fatalf("nextAction = %q", resp.Source.NextAction)
	}
	if !strings.Contains(resp.Source.ValidationSummary, "channel source") {
		t.Fatalf("validationSummary = %q", resp.Source.ValidationSummary)
	}
}

func TestIndexShowsSourceProfileDetails(t *testing.T) {
	app := newTestApp(t)
	body := []byte(`{"kind":"channel","url":"http://www.youtube.com/@SpeechLab-m7o"}`)
	postReq := httptest.NewRequest(http.MethodPost, "/api/v1/sources", bytes.NewReader(body))
	postW := httptest.NewRecorder()
	app.Routes().ServeHTTP(postW, postReq)
	if postW.Code != http.StatusCreated {
		t.Fatalf("create status = %d body=%s", postW.Code, postW.Body.String())
	}

	getReq := httptest.NewRequest(http.MethodGet, "/", nil)
	getW := httptest.NewRecorder()
	app.Routes().ServeHTTP(getW, getReq)
	if getW.Code != http.StatusOK {
		t.Fatalf("index status = %d", getW.Code)
	}
	page := getW.Body.String()
	for _, want := range []string{
		"Channel (pending index)",
		"https://www.youtube.com/@SpeechLab-m7o",
		"channel",
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("index missing %q", want)
		}
	}
}

func TestIndexExposesSourceAndMediaFilterSortControls(t *testing.T) {
	app := newTestApp(t)
	body := []byte(`{"kind":"channel","url":"http://www.youtube.com/@SpeechLab-m7o"}`)
	postReq := httptest.NewRequest(http.MethodPost, "/api/v1/sources", bytes.NewReader(body))
	postW := httptest.NewRecorder()
	app.Routes().ServeHTTP(postW, postReq)
	if postW.Code != http.StatusCreated {
		t.Fatalf("create status = %d body=%s", postW.Code, postW.Body.String())
	}

	srcs := app.store.ListSources()
	if len(srcs) != 1 {
		t.Fatalf("sources = %d, want 1", len(srcs))
	}
	uploadDate := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if _, err := app.store.CreateMediaItems([]models.MediaItem{{
		SourceID:   srcs[0].ID,
		VideoID:    "abc123",
		Title:      "A & B <Test>",
		Duration:   90,
		UploadDate: &uploadDate,
		Status:     models.MediaItemStatusDone,
	}, {
		SourceID: srcs[0].ID,
		VideoID:  "def456",
		Title:    "No upload date",
		Status:   models.MediaItemStatusDone,
	}}); err != nil {
		t.Fatal(err)
	}

	getW := httptest.NewRecorder()
	app.Routes().ServeHTTP(getW, httptest.NewRequest(http.MethodGet, "/", nil))
	if getW.Code != http.StatusOK {
		t.Fatalf("index status = %d", getW.Code)
	}
	page := getW.Body.String()
	for _, want := range []string{
		`id="source-kind-filter"`,
		`id="source-sort"`,
		`id="sources-no-match"`,
		`id="media-search"`,
		`id="media-sort"`,
		`id="media-no-match"`,
		`data-kind="channel"`,
		`data-created="`,
		`data-title="A &amp; B &lt;Test&gt;"`,
		`data-duration="90"`,
		`data-downloaded="`,
		`data-uploaded="` + strconv.FormatInt(uploadDate.Unix(), 10) + `"`,
		`data-uploaded="0"`,
		`value="uploaded-desc"`,
		`value="uploaded-asc"`,
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("index missing %q", want)
		}
	}
}

func TestExecuteTaskEndpointCanFailStub(t *testing.T) {
	app := newTestApp(t)
	createBody := []byte(`{"kind":"video","url":"https://www.youtube.com/watch?v=abc123"}`)
	createReq := httptest.NewRequest(http.MethodPost, "/api/v1/sources", bytes.NewReader(createBody))
	createW := httptest.NewRecorder()
	app.Routes().ServeHTTP(createW, createReq)
	if createW.Code != http.StatusCreated {
		t.Fatalf("create status = %d body=%s", createW.Code, createW.Body.String())
	}

	var createResp struct {
		Task struct {
			ID string `json:"id"`
		} `json:"task"`
	}
	if err := json.Unmarshal(createW.Body.Bytes(), &createResp); err != nil {
		t.Fatal(err)
	}

	executeReq := httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+createResp.Task.ID+"/execute", bytes.NewReader([]byte(`{"mode":"fail_stub"}`)))
	executeW := httptest.NewRecorder()
	app.Routes().ServeHTTP(executeW, executeReq)
	if executeW.Code != http.StatusOK {
		t.Fatalf("execute status = %d body=%s", executeW.Code, executeW.Body.String())
	}

	var executeResp struct {
		Task struct {
			ID           string `json:"id"`
			Status       string `json:"status"`
			ErrorCode    string `json:"errorCode"`
			ErrorMessage string `json:"errorMessage"`
			CompletedAt  string `json:"completedAt"`
		} `json:"task"`
		Execution struct {
			Mode string `json:"mode"`
		} `json:"execution"`
	}
	if err := json.Unmarshal(executeW.Body.Bytes(), &executeResp); err != nil {
		t.Fatal(err)
	}
	if executeResp.Task.ID != createResp.Task.ID {
		t.Fatalf("task id = %q want %q", executeResp.Task.ID, createResp.Task.ID)
	}
	if executeResp.Task.Status != "failed" {
		t.Fatalf("status = %q", executeResp.Task.Status)
	}
	if executeResp.Task.ErrorCode != "FAIL_STUB" {
		t.Fatalf("errorCode = %q", executeResp.Task.ErrorCode)
	}
	if !strings.Contains(executeResp.Task.ErrorMessage, "fail_stub") {
		t.Fatalf("errorMessage = %q", executeResp.Task.ErrorMessage)
	}
	if executeResp.Task.CompletedAt == "" {
		t.Fatal("expected completedAt to be set")
	}
	if executeResp.Execution.Mode != "fail_stub" {
		t.Fatalf("execution mode = %q", executeResp.Execution.Mode)
	}

	listReq := httptest.NewRequest(http.MethodGet, "/api/v1/tasks", nil)
	listW := httptest.NewRecorder()
	app.Routes().ServeHTTP(listW, listReq)
	if listW.Code != http.StatusOK {
		t.Fatalf("list status = %d body=%s", listW.Code, listW.Body.String())
	}

	var listResp struct {
		Items []struct {
			ID           string `json:"id"`
			Status       string `json:"status"`
			ErrorCode    string `json:"errorCode"`
			ErrorMessage string `json:"errorMessage"`
		} `json:"items"`
	}
	if err := json.Unmarshal(listW.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Items) != 1 {
		t.Fatalf("task count = %d", len(listResp.Items))
	}
	if listResp.Items[0].ID != createResp.Task.ID || listResp.Items[0].Status != "failed" {
		t.Fatalf("persisted task = %+v", listResp.Items[0])
	}
	if listResp.Items[0].ErrorCode != "FAIL_STUB" {
		t.Fatalf("persisted errorCode = %q", listResp.Items[0].ErrorCode)
	}
}

func TestRunTaskEndpointTransitionsQueuedToSucceeded(t *testing.T) {
	app := newTestApp(t)
	createBody := []byte(`{"kind":"video","url":"https://www.youtube.com/watch?v=abc123"}`)
	createReq := httptest.NewRequest(http.MethodPost, "/api/v1/sources", bytes.NewReader(createBody))
	createW := httptest.NewRecorder()
	app.Routes().ServeHTTP(createW, createReq)
	if createW.Code != http.StatusCreated {
		t.Fatalf("create status = %d body=%s", createW.Code, createW.Body.String())
	}

	var createResp struct {
		Task struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"task"`
	}
	if err := json.Unmarshal(createW.Body.Bytes(), &createResp); err != nil {
		t.Fatal(err)
	}
	if createResp.Task.Status != "queued" {
		t.Fatalf("queued status = %q", createResp.Task.Status)
	}

	runReq := httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+createResp.Task.ID+"/run", bytes.NewReader([]byte(`{}`)))
	runW := httptest.NewRecorder()
	app.Routes().ServeHTTP(runW, runReq)
	if runW.Code != http.StatusOK {
		t.Fatalf("run status = %d body=%s", runW.Code, runW.Body.String())
	}

	var runResp struct {
		Task struct {
			ID          string `json:"id"`
			Status      string `json:"status"`
			CompletedAt string `json:"completedAt"`
		} `json:"task"`
	}
	if err := json.Unmarshal(runW.Body.Bytes(), &runResp); err != nil {
		t.Fatal(err)
	}
	if runResp.Task.ID != createResp.Task.ID {
		t.Fatalf("task id = %q want %q", runResp.Task.ID, createResp.Task.ID)
	}
	if runResp.Task.Status != "succeeded" {
		t.Fatalf("run status = %q", runResp.Task.Status)
	}
	if runResp.Task.CompletedAt == "" {
		t.Fatal("expected completedAt to be set")
	}

	listReq := httptest.NewRequest(http.MethodGet, "/api/v1/tasks", nil)
	listW := httptest.NewRecorder()
	app.Routes().ServeHTTP(listW, listReq)
	if listW.Code != http.StatusOK {
		t.Fatalf("list status = %d body=%s", listW.Code, listW.Body.String())
	}

	var listResp struct {
		Items []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(listW.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Items) != 1 {
		t.Fatalf("task count = %d", len(listResp.Items))
	}
	if listResp.Items[0].ID != createResp.Task.ID || listResp.Items[0].Status != "succeeded" {
		t.Fatalf("persisted task = %+v", listResp.Items[0])
	}
}

func TestExecuteTaskEndpointRejectsTerminalTaskRerun(t *testing.T) {
	app := newTestApp(t)
	createBody := []byte(`{"kind":"video","url":"https://www.youtube.com/watch?v=abc123"}`)
	createReq := httptest.NewRequest(http.MethodPost, "/api/v1/sources", bytes.NewReader(createBody))
	createW := httptest.NewRecorder()
	app.Routes().ServeHTTP(createW, createReq)
	if createW.Code != http.StatusCreated {
		t.Fatalf("create status = %d body=%s", createW.Code, createW.Body.String())
	}

	var createResp struct {
		Task struct {
			ID string `json:"id"`
		} `json:"task"`
	}
	if err := json.Unmarshal(createW.Body.Bytes(), &createResp); err != nil {
		t.Fatal(err)
	}

	t.Run("succeeded task returns 409", func(t *testing.T) {
		runReq := httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+createResp.Task.ID+"/execute", bytes.NewReader([]byte(`{"mode":"stub"}`)))
		runW := httptest.NewRecorder()
		app.Routes().ServeHTTP(runW, runReq)
		if runW.Code != http.StatusOK {
			t.Fatalf("first execute status = %d body=%s", runW.Code, runW.Body.String())
		}

		rerunReq := httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+createResp.Task.ID+"/execute", bytes.NewReader([]byte(`{"mode":"stub"}`)))
		rerunW := httptest.NewRecorder()
		app.Routes().ServeHTTP(rerunW, rerunReq)
		if rerunW.Code != http.StatusConflict {
			t.Fatalf("rerun status = %d body=%s", rerunW.Code, rerunW.Body.String())
		}
		if !strings.Contains(rerunW.Body.String(), `"code":"task_not_runnable"`) {
			t.Fatalf("rerun body=%s", rerunW.Body.String())
		}
		if !strings.Contains(rerunW.Body.String(), "status succeeded") {
			t.Fatalf("rerun body=%s", rerunW.Body.String())
		}
	})

	t.Run("failed task returns 409", func(t *testing.T) {
		app := newTestApp(t)
		createReq := httptest.NewRequest(http.MethodPost, "/api/v1/sources", bytes.NewReader(createBody))
		createW := httptest.NewRecorder()
		app.Routes().ServeHTTP(createW, createReq)
		if createW.Code != http.StatusCreated {
			t.Fatalf("create status = %d body=%s", createW.Code, createW.Body.String())
		}
		var failedCreateResp struct {
			Task struct {
				ID string `json:"id"`
			} `json:"task"`
		}
		if err := json.Unmarshal(createW.Body.Bytes(), &failedCreateResp); err != nil {
			t.Fatal(err)
		}

		failReq := httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+failedCreateResp.Task.ID+"/execute", bytes.NewReader([]byte(`{"mode":"fail_stub"}`)))
		failW := httptest.NewRecorder()
		app.Routes().ServeHTTP(failW, failReq)
		if failW.Code != http.StatusOK {
			t.Fatalf("first fail execute status = %d body=%s", failW.Code, failW.Body.String())
		}

		rerunReq := httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+failedCreateResp.Task.ID+"/execute", bytes.NewReader([]byte(`{"mode":"stub"}`)))
		rerunW := httptest.NewRecorder()
		app.Routes().ServeHTTP(rerunW, rerunReq)
		if rerunW.Code != http.StatusConflict {
			t.Fatalf("rerun status = %d body=%s", rerunW.Code, rerunW.Body.String())
		}
		if !strings.Contains(rerunW.Body.String(), `"code":"task_not_runnable"`) {
			t.Fatalf("rerun body=%s", rerunW.Body.String())
		}
		if !strings.Contains(rerunW.Body.String(), "status failed") {
			t.Fatalf("rerun body=%s", rerunW.Body.String())
		}
	})
}

func TestListSourceMediaReturnsNotFoundForUnknownSource(t *testing.T) {
	app := newTestApp(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/sources/src_999/media", nil)
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"code":"source_not_found"`) {
		t.Fatalf("body = %s", w.Body.String())
	}
}

func TestListSourceMediaReturnsEmptyArrayForNewSource(t *testing.T) {
	app := newTestApp(t)
	createBody := []byte(`{"kind":"video","url":"https://www.youtube.com/watch?v=abc123"}`)
	createReq := httptest.NewRequest(http.MethodPost, "/api/v1/sources", bytes.NewReader(createBody))
	createW := httptest.NewRecorder()
	app.Routes().ServeHTTP(createW, createReq)
	if createW.Code != http.StatusCreated {
		t.Fatalf("create status = %d", createW.Code)
	}
	var createResp struct {
		Source struct {
			ID string `json:"id"`
		} `json:"source"`
	}
	if err := json.Unmarshal(createW.Body.Bytes(), &createResp); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/sources/"+createResp.Source.ID+"/media", nil)
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Items []any `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Items) != 0 {
		t.Fatalf("expected empty items, got %d", len(resp.Items))
	}
}

func TestDownloadAllReturnsErrorForUnknownSource(t *testing.T) {
	app := newTestApp(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/sources/src_999/download-all", nil)
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"code":"create_tasks_failed"`) {
		t.Fatalf("body = %s", w.Body.String())
	}
}

func TestDownloadAllReturnsZeroCountForSourceWithNoMedia(t *testing.T) {
	app := newTestApp(t)
	createBody := []byte(`{"kind":"video","url":"https://www.youtube.com/watch?v=abc123"}`)
	createReq := httptest.NewRequest(http.MethodPost, "/api/v1/sources", bytes.NewReader(createBody))
	createW := httptest.NewRecorder()
	app.Routes().ServeHTTP(createW, createReq)
	if createW.Code != http.StatusCreated {
		t.Fatalf("create status = %d", createW.Code)
	}
	var createResp struct {
		Source struct {
			ID string `json:"id"`
		} `json:"source"`
	}
	if err := json.Unmarshal(createW.Body.Bytes(), &createResp); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/sources/"+createResp.Source.ID+"/download-all", nil)
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Count int `json:"count"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Count != 0 {
		t.Fatalf("expected count=0, got %d", resp.Count)
	}
}

// fakeCookieYTDLP puts a yt-dlp at the front of PATH that answers a check
// of the cookies the way yt-dlp does: it warns that the account cookies
// are no longer valid and goes on as a guest.
func fakeCookieYTDLP(t *testing.T, stale bool) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n"
	if stale {
		script += "echo \"WARNING: [youtube] The provided YouTube account cookies are no longer valid. They have likely been rotated in the browser.\" >&2\n"
	}
	script += "echo '[]'\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "yt-dlp"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// TestTheCookieCheckAndTheQueueAgree: the button in the view and the queue
// must not contradict each other about the same cookie file. yt-dlp says
// that the cookies are no longer valid in a warning and goes on as a guest,
// so the exit code alone does not tell (Issue #83).
func TestTheCookieCheckAndTheQueueAgree(t *testing.T) {
	fakeCookieYTDLP(t, true)

	app := newTestApp(t)
	cookies := ".youtube.com\tTRUE\t/\tFALSE\t0\tSID\tsession\n"
	if err := os.WriteFile(app.cookiesPath, []byte(cookies), 0o600); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/cookies/validate", nil)
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("validate status = %d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Valid   bool   `json:"valid"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Valid {
		t.Fatalf("the stale cookies are reported as valid: %s", resp.Message)
	}
	if !strings.Contains(resp.Message, "cookies") {
		t.Fatalf("the message does not say what to do: %q", resp.Message)
	}

	// The queue sees the same file, and it says the same thing.
	valid, known, message := app.worker.CookieStatus()
	if !known {
		t.Fatal("the queue does not know the state of the cookies")
	}
	if valid {
		t.Fatalf("the queue says the stale cookies are valid: %q", message)
	}

	// The status endpoint is the view of the queue: it agrees too.
	statusReq := httptest.NewRequest(http.MethodGet, "/api/v1/cookies/status", nil)
	statusW := httptest.NewRecorder()
	app.Routes().ServeHTTP(statusW, statusReq)
	var status struct {
		Valid   *bool  `json:"valid"`
		Message string `json:"validationMessage"`
	}
	if err := json.Unmarshal(statusW.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.Valid == nil {
		t.Fatalf("the status says nothing about the cookies: %s", statusW.Body.String())
	}
	if *status.Valid {
		t.Fatalf("the status says the stale cookies are valid: %s", statusW.Body.String())
	}
}

// TestTheCookieCheckSaysTheValidCookiesAreValid: the other half of the
// same agreement (Issue #83).
func TestTheCookieCheckSaysTheValidCookiesAreValid(t *testing.T) {
	fakeCookieYTDLP(t, false)

	app := newTestApp(t)
	cookies := ".youtube.com\tTRUE\t/\tFALSE\t0\tSID\tsession\n"
	if err := os.WriteFile(app.cookiesPath, []byte(cookies), 0o600); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/cookies/validate", nil)
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	var resp struct {
		Valid bool `json:"valid"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Valid {
		t.Fatalf("the valid cookies are reported as invalid: %s", w.Body.String())
	}
	valid, known, _ := app.worker.CookieStatus()
	if !known || !valid {
		t.Fatalf("the queue does not agree with the check: valid=%v known=%v", valid, known)
	}
}

// TestTheUserCanSayTheCookiesAreNew: the check of the cookies can fail on
// an exit where the check itself cannot be made, and then nobody can tell
// the queue that the cookies are good again. The button in the view is
// the way out (Issue #91).
func TestTheUserCanSayTheCookiesAreNew(t *testing.T) {
	fakeCookieYTDLP(t, true)

	app := newTestApp(t)
	cookies := ".youtube.com\tTRUE\t/\tFALSE\t0\tSID\tsession\n"
	if err := os.WriteFile(app.cookiesPath, []byte(cookies), 0o600); err != nil {
		t.Fatal(err)
	}

	// The check says that the cookies are no longer valid.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/cookies/validate", nil)
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("validate status = %d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Valid  bool   `json:"valid"`
		Stale  bool   `json:"stale"`
		Failed bool   `json:"failed"`
		Msg    string `json:"message"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Stale {
		t.Fatalf("the rotated cookies are not reported as stale: %+v", resp)
	}
	if resp.Failed {
		t.Fatalf("the check got through, so it did not fail: %+v", resp)
	}

	// The user says that the cookies are new.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/cookies/assume-valid", nil)
	w = httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("assume-valid status = %d body=%s", w.Code, w.Body.String())
	}

	// The queue does not claim the cookies are stale any more: it waits
	// for the next download to say the truth.
	valid, known, message := app.worker.CookieStatus()
	if known {
		t.Fatalf("the queue still calls the cookies stale: valid=%v message=%q", valid, message)
	}
}

// TestTheIndexPageHasNoFormatArtifacts: the page is built through
// fmt.Sprintf, so a literal % in its text has to be written %%. An
// unescaped one swallows the next argument (the auto-refresh script) and
// breaks the whole page — the right side ends up empty (reported on the
// page served by :latest after #78, before v1.5.0).
func TestTheIndexPageHasNoFormatArtifacts(t *testing.T) {
	app := newTestApp(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("index status = %d", w.Code)
	}
	page := w.Body.String()
	if strings.Contains(page, "%!") {
		// Show the first offending line: the marker carries what was
		// swallowed.
		line := ""
		for _, l := range strings.Split(page, "\n") {
			if strings.Contains(l, "%!") {
				line = l
				break
			}
		}
		if len(line) > 160 {
			line = line[:160]
		}
		t.Fatalf("the page carries a fmt.Sprintf error marker (an unescaped %% in the template?): %s", line)
	}
	// Both sides have to be there: the menu and the content it opens.
	for _, marker := range []string{
		`id="tab-tasks"`, `<h1 class="page-title">Tasks</h1>`, `id="tab-cookies"`,
		"Automatic periodic export", "cookie-sync/README.md", "//&lt;NAS&gt;/&lt;share&gt;/.../data/cookies.txt",
	} {
		if !strings.Contains(page, marker) {
			t.Fatalf("the page is missing %s", marker)
		}
	}
	// The cookie-sync section must escape the placeholder, not emit a tag.
	if strings.Contains(page, "<NAS>") {
		t.Fatal("the cookie-sync example leaks a raw <NAS> tag")
	}
	// The auto-refresh script has to be in its own slot at the end.
	if !strings.Contains(page, "ambientPoll") {
		t.Fatal("the auto-refresh script is missing from the page")
	}
}

// TestTheCookieStatusReportsTheDetectedChange: the status says when the
// worker last saw the cookies file content change, so a replacement made
// outside the app is visible without uploading through the API (Issue #98).
func TestTheCookieStatusReportsTheDetectedChange(t *testing.T) {
	fakeCookieYTDLP(t, false)

	app := newTestApp(t)
	body := ".youtube.com\tTRUE\t/\tFALSE\t0\tSID\tsession\n"
	req := httptest.NewRequest(http.MethodPost, "/api/v1/cookies", strings.NewReader(body))
	req.Header.Set("Content-Type", "text/plain")
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("upload status = %d body=%s", w.Code, w.Body.String())
	}

	statusReq := httptest.NewRequest(http.MethodGet, "/api/v1/cookies/status", nil)
	statusW := httptest.NewRecorder()
	app.Routes().ServeHTTP(statusW, statusReq)
	var status struct {
		ChangedAt *time.Time `json:"cookieFileChangedAt"`
	}
	if err := json.Unmarshal(statusW.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.ChangedAt == nil || status.ChangedAt.IsZero() {
		t.Fatalf("the status does not say when the cookies changed: %s", statusW.Body.String())
	}
}

// TestTheCookieStatusCacheDropsAnExternallyChangedFile: a new export can
// keep the old mtime. The 5-minute status cache must not keep showing the
// verdict about the old file (Issue #98).
func TestTheCookieStatusCacheDropsAnExternallyChangedFile(t *testing.T) {
	fakeCookieYTDLP(t, true)

	app := newTestApp(t)
	defer app.worker.Stop()
	cookies := ".youtube.com\tTRUE\t/\tFALSE\t0\tSID\tsession\n"
	if err := os.WriteFile(app.cookiesPath, []byte(cookies), 0o600); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/cookies/validate", nil)
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("validate status = %d body=%s", w.Code, w.Body.String())
	}

	// The worker sees new content after the check began.
	time.Sleep(time.Millisecond)
	app.worker.CookiesChanged()

	statusReq := httptest.NewRequest(http.MethodGet, "/api/v1/cookies/status", nil)
	statusW := httptest.NewRecorder()
	app.Routes().ServeHTTP(statusW, statusReq)
	var status struct {
		ValidatedAt *time.Time `json:"validatedAt"`
	}
	if err := json.Unmarshal(statusW.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.ValidatedAt != nil {
		t.Fatalf("the status served the cached verdict about the old file: %s", statusW.Body.String())
	}
}

// TestIndexShowsMediaFailureReason: a failed media row shows its latest
// failure reason beside the failed status, escaped.
func TestIndexShowsMediaFailureReason(t *testing.T) {
	app := newTestApp(t)
	src, err := app.store.CreateCollection("Chan")
	if err != nil {
		t.Fatal(err)
	}
	item, _, err := app.store.AddVideoToCollection(src.ID, "vidFail", "Broken", "https://www.youtube.com/watch?v=vidFail", "Chan", 60, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	reason := "download failed: <script>alert(1)</script> & more"
	if err := app.store.UpdateMediaItemFailure(item.ID, models.MediaItemStatusFailed, "", "network", reason); err != nil {
		t.Fatal(err)
	}

	fallback, _, err := app.store.AddVideoToCollection(src.ID, "vidFallback", "Fallback", "https://www.youtube.com/watch?v=vidFallback", "Chan", 60, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	task, err := app.store.CreateDownloadTask(fallback.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.store.FailTask(task.ID, "network", "  task failure\n  reason  "); err != nil {
		t.Fatal(err)
	}
	if err := app.store.UpdateMediaItemFailure(fallback.ID, models.MediaItemStatusFailed, "", "network", ""); err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("index status = %d", w.Code)
	}
	page := w.Body.String()
	if !strings.Contains(page, `class="media-failed-reason"`) {
		t.Fatal("the failed media row has no failure reason line")
	}
	if !strings.Contains(page, `failed · download failed: &lt;script&gt;alert(1)&lt;/script&gt; &amp; more`) {
		t.Fatal("the failed media row does not show the escaped reason")
	}
	if !strings.Contains(page, `failed · task failure reason`) {
		t.Fatal("the failed media row does not show the latest failed task reason")
	}
	if strings.Contains(page, reason) {
		t.Fatal("the failure reason was rendered unescaped")
	}
}
