package store

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"ytvault/internal/models"
)

func newSeriesTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func enableSeries(s *Store, t *testing.T) {
	t.Helper()
	err := s.UpdateConfig(models.Config{
		Series: &models.SeriesSettings{
			Enabled:           true,
			SeasonGranularity: "year",
			EpisodeNumbering:  "date",
			RootFolder:        "Series",
			WriteNFO:          true,
			WriteThumbnails:   false,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestGetConfigSeriesDefaults: old state files without config.series still
// yield usable, disabled-by-default series settings.
func TestGetConfigSeriesDefaults(t *testing.T) {
	s := newSeriesTestStore(t)
	cfg := s.GetConfig()
	if cfg.Series == nil {
		t.Fatal("series settings must never be nil from GetConfig")
	}
	if cfg.Series.Enabled {
		t.Error("series must default to disabled")
	}
	if cfg.Series.RootFolder != "Series" || cfg.Series.SeasonGranularity != "year" || cfg.Series.EpisodeNumbering != "date" {
		t.Errorf("unexpected defaults: %+v", cfg.Series)
	}
	if cfg.Series.EpisodeFileFormat != models.DefaultEpisodeFileFormat {
		t.Errorf("episode file format default missing: %q", cfg.Series.EpisodeFileFormat)
	}
}

// TestUpdateMediaItemLayoutAndStatusIndependence: layout writes never clobber
// status, and status writes never clobber series fields.
func TestUpdateMediaItemLayoutAndStatusIndependence(t *testing.T) {
	s := newSeriesTestStore(t)
	src, err := s.CreateCollection("Show")
	if err != nil {
		t.Fatal(err)
	}
	date := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)
	item, _, err := s.AddVideoToCollection(src.ID, "vid1", "Ep 1", "https://www.youtube.com/watch?v=vid1", "Chan", 60, &date, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateMediaItemStatus(item.ID, models.MediaItemStatusDone, "/old/ep.mp4", "", 100); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateMediaItemMeta(item.ID, nil, "The plot"); err != nil {
		t.Fatal(err)
	}

	err = s.UpdateMediaItemLayout(item.ID, models.MediaLayout{
		FilePath:  "/dl/Series/Show/Season 2026/ep.mp4",
		NFOPath:   "/dl/Series/Show/Season 2026/ep.nfo",
		SeasonKey: "2026", SeasonNumber: 2026, EpisodeNumber: 2026030201,
		EpisodeTitle: "Ep 1",
	})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := s.GetMediaItem(item.ID)
	if !ok {
		t.Fatal("item lost")
	}
	if got.Status != models.MediaItemStatusDone || got.FilePath != "/dl/Series/Show/Season 2026/ep.mp4" {
		t.Errorf("status/filePath wrong: %+v", got)
	}
	if got.Description != "The plot" || got.SeasonKey != "2026" {
		t.Errorf("series fields wrong: %+v", got)
	}

	// A status update clears FilePath (legacy download-start behavior) but
	// must leave series fields untouched.
	_ = s.UpdateMediaItemStatus(item.ID, models.MediaItemStatusDownloading, "", "", 0)
	got, _ = s.GetMediaItem(item.ID)
	if got.SeasonKey != "2026" || got.EpisodeNumber != 2026030201 {
		t.Errorf("status write clobbered series fields: %+v", got)
	}
}

// TestUpdateSourceSeriesAndTitle: override set/clear + frozen title.
func TestUpdateSourceSeriesAndTitle(t *testing.T) {
	s := newSeriesTestStore(t)
	src, err := s.CreateCollection("Show")
	if err != nil {
		t.Fatal(err)
	}
	force := true
	if err := s.UpdateSourceSeries(src.ID, &models.SeriesOverride{Enabled: &force}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetSource(src.ID)
	if got.Series == nil || got.Series.Enabled == nil || !*got.Series.Enabled {
		t.Fatalf("override not stored: %+v", got.Series)
	}
	if err := s.UpdateSourceSeries(src.ID, nil); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetSource(src.ID)
	if got.Series != nil {
		t.Fatalf("override not cleared: %+v", got.Series)
	}
	if err := s.UpdateSourceSeriesTitle(src.ID, "My Series Name"); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetSource(src.ID)
	if got.SeriesTitle != "My Series Name" {
		t.Errorf("series title not frozen: %q", got.SeriesTitle)
	}
}

// TestCreateReorganizeTaskDedup: a second active task for the same scope is
// rejected; a finished one does not block a new task.
func TestCreateReorganizeTaskDedup(t *testing.T) {
	s := newSeriesTestStore(t)
	src, err := s.CreateCollection("Show")
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateReorganizeTask(src.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if task.DryRun != true || task.Type != "reorganize" {
		t.Fatalf("task fields wrong: %+v", task)
	}
	if _, err := s.CreateReorganizeTask(src.ID, false); err == nil {
		t.Fatal("expected duplicate-active rejection")
	}
	// Different scope is allowed.
	if _, err := s.CreateReorganizeTask("", false); err != nil {
		t.Fatalf("global scope should be allowed: %v", err)
	}
	// Complete the first → scope unblocked.
	if err := s.SucceedTask(task.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.SetTaskResult(task.ID, `{"migrated":1}`); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetTask(task.ID)
	if got.Result == "" {
		t.Error("task result not stored")
	}
	if _, err := s.CreateReorganizeTask(src.ID, false); err != nil {
		t.Fatalf("reorganize should be allowed after completion: %v", err)
	}
}

// TestListAllMediaItems: cross-source enumeration.
func TestListAllMediaItems(t *testing.T) {
	s := newSeriesTestStore(t)
	a, _ := s.CreateCollection("A")
	b, _ := s.CreateCollection("B")
	date := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	_, _, _ = s.AddVideoToCollection(a.ID, "v1", "T1", "https://www.youtube.com/watch?v=v1", "", 0, &date, false)
	_, _, _ = s.AddVideoToCollection(b.ID, "v2", "T2", "https://www.youtube.com/watch?v=v2", "", 0, &date, false)
	if n := len(s.ListAllMediaItems()); n != 2 {
		t.Errorf("ListAllMediaItems = %d, want 2", n)
	}
}

// TestUpdateMediaItemLayoutKeepsRowWhenSaveFails: when the state file cannot
// be written, the row in memory must keep its old layout. Otherwise the next
// successful save persists a path that is not on disk, and the episode
// disappears from the library (Issue #21).
func TestUpdateMediaItemLayoutKeepsRowWhenSaveFails(t *testing.T) {
	dir := t.TempDir()
	s, err := New(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	src, err := s.CreateCollection("Show")
	if err != nil {
		t.Fatal(err)
	}
	date := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)
	item, _, err := s.AddVideoToCollection(src.ID, "vid1", "Ep 1", "https://www.youtube.com/watch?v=vid1", "Chan", 60, &date, false)
	if err != nil {
		t.Fatal(err)
	}
	old := models.MediaLayout{
		FilePath: "/dl/old.mp4", NFOPath: "/dl/old.nfo", SeasonKey: "2026",
		SeasonNumber: 2026, EpisodeNumber: 2026030201, EpisodeTitle: "Ep 1",
	}
	if err := s.UpdateMediaItemLayout(item.ID, old); err != nil {
		t.Fatal(err)
	}

	// Make the state directory read-only so the save fails.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Skipf("cannot make the state dir read-only: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	newLayout := models.MediaLayout{
		FilePath: "/dl/new.mp4", NFOPath: "/dl/new.nfo", SeasonKey: "2026",
		SeasonNumber: 2026, EpisodeNumber: 2026030202, EpisodeTitle: "Ep 1",
	}
	if err := s.UpdateMediaItemLayout(item.ID, newLayout); err == nil {
		t.Fatal("expected the save to fail")
	}

	got, ok := s.GetMediaItem(item.ID)
	if !ok {
		t.Fatal("item lost")
	}
	if got.FilePath != old.FilePath || got.NFOPath != old.NFOPath || got.EpisodeNumber != old.EpisodeNumber {
		t.Errorf("row kept the failed write: %+v, want %+v", got, old)
	}
}

// TestUpdateMediaItemStatusKeepsRowWhenSaveFails: the same for the status
// write, which the worker uses to record a moved file.
func TestUpdateMediaItemStatusKeepsRowWhenSaveFails(t *testing.T) {
	dir := t.TempDir()
	s, err := New(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	src, err := s.CreateCollection("Show")
	if err != nil {
		t.Fatal(err)
	}
	item, _, err := s.AddVideoToCollection(src.ID, "vid1", "Ep 1", "https://www.youtube.com/watch?v=vid1", "Chan", 60, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateMediaItemStatus(item.ID, models.MediaItemStatusDone, "/dl/old.mp4", "", 100); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(dir, 0o500); err != nil {
		t.Skipf("cannot make the state dir read-only: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	if err := s.UpdateMediaItemStatus(item.ID, models.MediaItemStatusDone, "/dl/new.mp4", "", 200); err == nil {
		t.Fatal("expected the save to fail")
	}
	got, _ := s.GetMediaItem(item.ID)
	if got.FilePath != "/dl/old.mp4" || got.FileSize != 100 {
		t.Errorf("row kept the failed write: %+v", got)
	}
}

// TestUpdateMediaItemFailureKeepsTheCode: the code says what kind of
// failure it was, so a video that is gone can be told apart from a session
// that was rate-limited (Issue #6).
func TestUpdateMediaItemFailureKeepsTheCode(t *testing.T) {
	s := newSeriesTestStore(t)
	src, err := s.CreateCollection("Chan")
	if err != nil {
		t.Fatal(err)
	}
	item, _, err := s.AddVideoToCollection(src.ID, "vid1", "Title", "https://www.youtube.com/watch?v=vid1", "Chan", 60, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateMediaItemFailure(item.ID, models.MediaItemStatusFailed, "", "rate_limited", "YouTube 对这次会话限流了。"); err != nil {
		t.Fatal(err)
	}
	got, ok := s.GetMediaItem(item.ID)
	if !ok {
		t.Fatal("item lost")
	}
	if got.ErrorCode != "rate_limited" {
		t.Fatalf("error code = %q", got.ErrorCode)
	}
	if got.ErrorMsg == "" {
		t.Fatal("error message is empty")
	}

	// A success clears the code again.
	if err := s.UpdateMediaItemStatus(item.ID, models.MediaItemStatusDone, "/downloads/ep.mp4", "", 12); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetMediaItem(item.ID)
	if got.ErrorCode != "" {
		t.Fatalf("the error code survived a success: %q", got.ErrorCode)
	}
}

// TestCreateDownloadTasksForItemsOnlyTheGivenOnes: the scheduler queues the
// videos an index has just found, not the whole pending list of the source.
// Queueing the backlog as well is what got a session limited (Issue #28).
func TestCreateDownloadTasksForItemsOnlyTheGivenOnes(t *testing.T) {
	s := newSeriesTestStore(t)
	src, err := s.CreateCollection("Chan")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i := 0; i < 3; i++ {
		vid := fmt.Sprintf("vid%d", i)
		item, _, err := s.AddVideoToCollection(src.ID, vid, "Title", "https://www.youtube.com/watch?v="+vid, "Chan", 60, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, item.ID)
	}

	tasks, err := s.CreateDownloadTasksForItems(ids[:2])
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 2 {
		t.Fatalf("expected 2 tasks, got %d", len(tasks))
	}
	for _, task := range tasks {
		if task.EntityID == ids[2] {
			t.Fatal("a task was created for an item that was not in the list")
		}
	}
}
