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

func osStat(path string) (os.FileInfo, error) { return os.Stat(path) }

func isNotExistErr(err error) bool { return err != nil && os.IsNotExist(err) }

func mkDirsAndWrite(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

// TestUpdateConfigPatchPreservesSeries: a legacy-style config PUT that omits
// the series key must not clear saved series settings (Issue #15 / models).
func TestUpdateConfigPatchPreservesSeries(t *testing.T) {
	app := newTestApp(t)

	// First save WITH series settings.
	first := map[string]any{
		"folderFormat": "channel",
		"fileFormat":   "date_title",
		"series": map[string]any{
			"enabled":           true,
			"seasonGranularity": "year",
			"episodeNumbering":  "date",
			"rootFolder":        "Series",
			"writeNfo":          true,
			"writeThumbnails":   true,
		},
	}
	b, _ := json.Marshal(first)
	req := httptest.NewRequest(http.MethodPut, "/api/v1/config", bytes.NewReader(b))
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("first save status %d: %s", w.Code, w.Body.String())
	}

	// Then a legacy PUT with only the old fields.
	legacy := map[string]any{"folderFormat": "channel", "fileFormat": "title", "maxConcurrent": 2}
	b, _ = json.Marshal(legacy)
	req = httptest.NewRequest(http.MethodPut, "/api/v1/config", bytes.NewReader(b))
	w = httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("legacy save status %d: %s", w.Code, w.Body.String())
	}

	cfg := app.store.GetConfig()
	if cfg.Series == nil || !cfg.Series.Enabled {
		t.Fatalf("series settings were clobbered by legacy save: %+v", cfg.Series)
	}
	if cfg.FileFormat != "title" || cfg.MaxConcurrent != 2 {
		t.Errorf("legacy fields not applied: %+v", cfg)
	}

	// Explicit null clears series.
	b = []byte(`{"series":null}`)
	req = httptest.NewRequest(http.MethodPut, "/api/v1/config", bytes.NewReader(b))
	w = httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("null save status %d", w.Code)
	}
	if cfg2 := app.store.GetConfig(); cfg2.Series != nil && cfg2.Series.Enabled {
		t.Fatalf("explicit null did not disable series: %+v", cfg2.Series)
	}
}

// TestPutSourceSeriesOverride: override set / cleared via the API.
func TestPutSourceSeriesOverride(t *testing.T) {
	app := newTestApp(t)
	src, err := app.store.CreateCollection("Show")
	if err != nil {
		t.Fatal(err)
	}

	force := true
	ov := models.SeriesOverride{Enabled: &force}
	b, _ := json.Marshal(ov)
	req := httptest.NewRequest(http.MethodPut, "/api/v1/sources/"+src.ID+"/series", bytes.NewReader(b))
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("put series status %d: %s", w.Code, w.Body.String())
	}
	got, _ := app.store.GetSource(src.ID)
	if got.Series == nil || got.Series.Enabled == nil || !*got.Series.Enabled {
		t.Fatalf("override not saved: %+v", got.Series)
	}

	req = httptest.NewRequest(http.MethodPut, "/api/v1/sources/"+src.ID+"/series", bytes.NewReader([]byte("null")))
	w = httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("clear series status %d", w.Code)
	}
	got, _ = app.store.GetSource(src.ID)
	if got.Series != nil {
		t.Fatalf("override not cleared: %+v", got.Series)
	}

	// Unknown source → 404.
	req = httptest.NewRequest(http.MethodPut, "/api/v1/sources/src_999/series", bytes.NewReader([]byte("{}")))
	w = httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown source status %d", w.Code)
	}
}

// TestReorganizeEndpointValidation: unknown source → 404, duplicate active
// task → 409, accepted run → 202 with a queued reorganize task.
func TestReorganizeEndpointValidation(t *testing.T) {
	app := newTestApp(t)
	src, err := app.store.CreateCollection("Show")
	if err != nil {
		t.Fatal(err)
	}

	do := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/media/reorganize", bytes.NewReader([]byte(body)))
		w := httptest.NewRecorder()
		app.Routes().ServeHTTP(w, req)
		return w
	}

	if w := do(`{"sourceId":"src_999","dryRun":true}`); w.Code != http.StatusNotFound {
		t.Errorf("unknown source → %d, want 404", w.Code)
	}

	w := do(`{"sourceId":"` + src.ID + `","dryRun":true}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("accepted run → %d, want 202: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Task models.Task `json:"task"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Task.Type != "reorganize" || resp.Task.Status != models.TaskStatusQueued {
		t.Fatalf("task wrong: %+v", resp.Task)
	}
	// The endpoint runs the task in a goroutine that saves the state file
	// when it finishes. Let it finish before the test's temp dirs are
	// removed, or the save can race the cleanup.
	waitForTask(t, app, resp.Task.ID)

	// Duplicate active task for the same scope → 409. Deterministic: the
	// blocking task is created via the store and never started, so the
	// dedup check always finds it queued.
	src2, err := app.store.CreateCollection("Other")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.store.CreateReorganizeTask(src2.ID, false); err != nil {
		t.Fatal(err)
	}
	if w := do(`{"sourceId":"` + src2.ID + `","dryRun":true}`); w.Code != http.StatusConflict {
		t.Errorf("duplicate → %d, want 409", w.Code)
	}
}

// waitForTask blocks until a started task leaves the queued/running states.
func waitForTask(t *testing.T, app *App, id string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		task, ok := app.store.GetTask(id)
		if ok && task.Status != models.TaskStatusQueued && task.Status != models.TaskStatusRunning {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("task %s did not finish", id)
}

// TestSeriesPlanPreview: read-only plan returns episodes without touching disk.
func TestSeriesPlanPreview(t *testing.T) {
	app := newTestApp(t)
	src, err := app.store.CreateCollection("My Show")
	if err != nil {
		t.Fatal(err)
	}
	date := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)
	item, _, err := app.store.AddVideoToCollection(src.ID, "vid1", "Ep 1", "https://www.youtube.com/watch?v=vid1", "Chan", 60, &date, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.store.UpdateMediaItemStatus(item.ID, models.MediaItemStatusDone, filepath.Join(app.downloadDir, "old", "ep.mp4"), "", 10); err != nil {
		t.Fatal(err)
	}
	enabled := true
	_ = app.store.UpdateSourceSeries(src.ID, &models.SeriesOverride{Enabled: &enabled})
	global := app.store.GetConfig()
	global.Series.Enabled = true
	_ = app.store.UpdateConfig(global)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/sources/"+src.ID+"/series/plan", nil)
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("plan status %d: %s", w.Code, w.Body.String())
	}
	var plan struct {
		Episodes []struct {
			VideoPath     string `json:"videoPath"`
			SeasonDir     string `json:"seasonDir"`
			EpisodeNumber int    `json:"episodeNumber"`
		} `json:"episodes"`
		MissingDates int `json:"missingDates"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if len(plan.Episodes) != 1 {
		t.Fatalf("episodes = %d, want 1: %s", len(plan.Episodes), w.Body.String())
	}
	if plan.Episodes[0].SeasonDir != "Season 2026" {
		t.Errorf("season dir = %q", plan.Episodes[0].SeasonDir)
	}
	if _, err := osStat(plan.Episodes[0].VideoPath); !isNotExistErr(err) {
		t.Error("preview must not write files")
	}
	_ = plan.MissingDates
}

// TestReorganizePreviewEndpoint: preview reports wouldMove for unorganized files.
func TestReorganizePreviewEndpoint(t *testing.T) {
	app := newTestApp(t)
	src, err := app.store.CreateCollection("My Show")
	if err != nil {
		t.Fatal(err)
	}
	date := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)
	item, _, err := app.store.AddVideoToCollection(src.ID, "vid1", "Ep 1", "https://www.youtube.com/watch?v=vid1", "Chan", 60, &date, false)
	if err != nil {
		t.Fatal(err)
	}
	// Create the legacy file on disk so the preview counts it as movable.
	oldPath := filepath.Join(app.downloadDir, "legacy", "ep.mp4")
	if err := mkDirsAndWrite(oldPath, "data"); err != nil {
		t.Fatal(err)
	}
	_ = app.store.UpdateMediaItemStatus(item.ID, models.MediaItemStatusDone, oldPath, "", 4)
	enabled := true
	_ = app.store.UpdateSourceSeries(src.ID, &models.SeriesOverride{Enabled: &enabled})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/media/reorganize/preview?sourceId="+src.ID, nil)
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("preview status %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Previews []struct {
			SourceID  string `json:"sourceId"`
			Enabled   bool   `json:"enabled"`
			WouldMove int    `json:"wouldMove"`
		} `json:"previews"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Previews) != 1 || !resp.Previews[0].Enabled || resp.Previews[0].WouldMove != 1 {
		t.Fatalf("preview wrong: %+v", resp.Previews)
	}
}

// TestReorganizeResultShortShowsRenumbered: an episode that took another
// number is visible in the one-line summary of the run.
func TestReorganizeResultShortShowsRenumbered(t *testing.T) {
	result := `{"dryRun":false,"migrated":3,"skipped":0,"failed":0,"renumbered":1,"renumberDetails":["Ep: episode 2026030201 → 2026030202 (2026030201 is claimed by other.nfo)"]}`
	out := reorganizeResultShort(result)
	if !strings.Contains(out, "1 renumbered") {
		t.Fatalf("the summary does not mention the renumber: %q", out)
	}
}
