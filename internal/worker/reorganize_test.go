package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ytvault/internal/mediaserver"
	"ytvault/internal/models"
	"ytvault/internal/store"
)

// setupSeriesWorker builds a store with a collection source holding done
// media items backed by real files, and a worker over a temp download dir.
// All items carry upload dates AND descriptions so no yt-dlp probe (network)
// is ever triggered.
func setupSeriesWorker(t *testing.T, nItems int) (*Worker, *store.Store, string, []models.MediaItem) {
	t.Helper()
	downloadDir := t.TempDir()
	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	err = s.UpdateConfig(models.Config{Series: &models.SeriesSettings{
		Enabled:           true,
		SeasonGranularity: "year",
		EpisodeNumbering:  "date",
		RootFolder:        "Series",
		WriteNFO:          true,
		WriteThumbnails:   false, // no network in tests
	}})
	if err != nil {
		t.Fatal(err)
	}
	src, err := s.CreateCollection("My Show")
	if err != nil {
		t.Fatal(err)
	}

	var items []models.MediaItem
	dates := []time.Time{
		time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC), // same day → seq 2
		time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC),
	}
	for i := 0; i < nItems; i++ {
		legacyDir := filepath.Join(downloadDir, "legacy-chan")
		oldPath := filepath.Join(legacyDir, "old"+itoaW(i)+".mp4")
		if err := os.MkdirAll(legacyDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(oldPath, []byte("video"+itoaW(i)), 0o644); err != nil {
			t.Fatal(err)
		}
		var date *time.Time
		if i < len(dates) {
			d := dates[i]
			date = &d
		}
		item, _, err := s.AddVideoToCollection(src.ID, "vid"+itoaW(i), "Episode "+itoaW(i), "https://www.youtube.com/watch?v=vid"+itoaW(i), "Chan", 60, date, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.UpdateMediaItemStatus(item.ID, models.MediaItemStatusDone, oldPath, "", 100); err != nil {
			t.Fatal(err)
		}
		if err := s.UpdateMediaItemMeta(item.ID, nil, "Plot "+itoaW(i)); err != nil {
			t.Fatal(err)
		}
		// Re-fetch so the snapshot carries status/filePath.
		fresh, ok := s.GetMediaItem(item.ID)
		if !ok {
			t.Fatal("item lost after setup")
		}
		items = append(items, fresh)
	}
	return New(s, downloadDir), s, downloadDir, items
}

func itoaW(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}

func runReorganizeNow(t *testing.T, w *Worker, sourceID string, dryRun bool) *reorganizeSummary {
	t.Helper()
	task, err := w.store.CreateReorganizeTask(sourceID, dryRun)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.runReorganize(context.Background(), task); err != nil {
		t.Fatalf("runReorganize: %v", err)
	}
	// runReorganize is the orchestrator body; execute() owns the task
	// lifecycle. Mirror its success path so dedup logic sees a finished task.
	if err := w.store.SucceedTask(task.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := w.store.GetTask(task.ID)
	var s reorganizeSummary
	if err := jsonUnmarshal([]byte(got.Result), &s); err != nil {
		t.Fatalf("task result not valid JSON: %v (%q)", err, got.Result)
	}
	return &s
}

// TestReorganizeMigration: files move into the series layout, state is
// written back, legacy dirs are cleaned, and tvshow.nfo exists.
func TestReorganizeMigration(t *testing.T) {
	w, s, downloadDir, items := setupSeriesWorker(t, 3)
	summary := runReorganizeNow(t, w, items[0].SourceID, false)

	if summary.Migrated != 3 || summary.Failed != 0 {
		t.Fatalf("summary wrong: %+v", summary)
	}

	for i, orig := range items {
		got, ok := s.GetMediaItem(orig.ID)
		if !ok {
			t.Fatal("item lost")
		}
		if got.Status != models.MediaItemStatusDone {
			t.Errorf("item %d status = %s", i, got.Status)
		}
		if !filepath.IsAbs(got.FilePath) || !hasPrefix(got.FilePath, filepath.Join(downloadDir, "Series")) {
			t.Errorf("item %d not under Series root: %s", i, got.FilePath)
		}
		if dir := filepath.Base(filepath.Dir(got.FilePath)); dir != "Season 2026" {
			t.Errorf("item %d season dir = %q", i, dir)
		}
		if got.SeasonKey != "2026" || got.SeasonNumber != 2026 {
			t.Errorf("item %d season fields: %q/%d", i, got.SeasonKey, got.SeasonNumber)
		}
		if got.NFOPath == "" {
			t.Errorf("item %d nfo path empty", i)
		}
		if _, err := os.Stat(got.FilePath); err != nil {
			t.Errorf("item %d file missing: %v", i, err)
		}
		if _, err := os.Stat(got.NFOPath); err != nil {
			t.Errorf("item %d nfo missing: %v", i, err)
		}
		// Same-day items must not share an episode number (D1).
		_ = i
	}
	g1, _ := s.GetMediaItem(items[0].ID)
	g2, _ := s.GetMediaItem(items[1].ID)
	if g1.EpisodeNumber == g2.EpisodeNumber {
		t.Errorf("same-day collision: %d", g1.EpisodeNumber)
	}
	if g1.EpisodeNumber != 2026030201 || g2.EpisodeNumber != 2026030202 {
		t.Errorf("date codes wrong: %d / %d", g1.EpisodeNumber, g2.EpisodeNumber)
	}

	// tvshow.nfo written at the series root; legacy dir cleaned up.
	tvshow := filepath.Join(downloadDir, "Series", "My Show", "tvshow.nfo")
	if _, err := os.Stat(tvshow); err != nil {
		t.Errorf("tvshow.nfo missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(downloadDir, "legacy-chan")); !os.IsNotExist(err) {
		t.Errorf("legacy dir not removed: %v", err)
	}
}

// TestReorganizeIdempotent: a second run skips everything already organized.
func TestReorganizeIdempotent(t *testing.T) {
	w, s, _, items := setupSeriesWorker(t, 2)
	first := runReorganizeNow(t, w, items[0].SourceID, false)
	if first.Migrated != 2 {
		t.Fatalf("first run migrated %d", first.Migrated)
	}
	paths := map[string]string{}
	for _, it := range items {
		got, _ := s.GetMediaItem(it.ID)
		paths[it.ID] = got.FilePath
	}
	second := runReorganizeNow(t, w, items[0].SourceID, false)
	if second.Migrated != 0 || second.Skipped != 2 {
		t.Fatalf("second run not idempotent: migrated=%d skipped=%d", second.Migrated, second.Skipped)
	}
	for _, it := range items {
		got, _ := s.GetMediaItem(it.ID)
		if got.FilePath != paths[it.ID] {
			t.Errorf("file path changed on rerun: %s → %s", paths[it.ID], got.FilePath)
		}
	}
}

// TestReorganizeDryRun: preview touches no files and reports the move count.
func TestReorganizeDryRun(t *testing.T) {
	w, s, downloadDir, items := setupSeriesWorker(t, 1)
	summary := runReorganizeNow(t, w, items[0].SourceID, true)
	if summary.DryRun != true || summary.Migrated != 1 {
		t.Fatalf("dry run summary wrong: %+v", summary)
	}
	got, _ := s.GetMediaItem(items[0].ID)
	if !hasPrefix(got.FilePath, filepath.Join(downloadDir, "legacy-chan")) {
		t.Errorf("dry run moved the file: %s", got.FilePath)
	}
	if _, err := os.Stat(filepath.Join(downloadDir, "Series")); !os.IsNotExist(err) {
		t.Error("dry run created the Series tree")
	}
}

// TestReorganizeSkipsActiveAndMissing: downloading items and items whose file
// vanished are skipped, never migrated.
func TestReorganizeSkipsActiveAndMissing(t *testing.T) {
	w, s, _, items := setupSeriesWorker(t, 2)
	// Item 0: file deleted from disk after download.
	if err := os.Remove(items[0].FilePath); err != nil {
		t.Fatal(err)
	}
	// Item 1: active download in progress.
	if err := s.UpdateMediaItemStatus(items[1].ID, models.MediaItemStatusDownloading, "", "", 0); err != nil {
		t.Fatal(err)
	}
	summary := runReorganizeNow(t, w, items[0].SourceID, false)
	if summary.Migrated != 0 {
		t.Fatalf("nothing should have migrated: %+v", summary)
	}
	if summary.Skipped != 2 {
		t.Fatalf("expected 2 skips, got %d: %+v", summary.Skipped, summary)
	}
}

// TestReorganizeDisabledFails: a scoped task for a source without series
// enabled fails with a clear message.
func TestReorganizeDisabledFails(t *testing.T) {
	w, s, _, items := setupSeriesWorker(t, 1)
	// Disable globally AND ensure no per-source override.
	cfg := s.GetConfig()
	cfg.Series.Enabled = false
	if err := s.UpdateConfig(cfg); err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateReorganizeTask(items[0].SourceID, false)
	if err != nil {
		t.Fatal(err)
	}
	// Exercise the full execute() path so failure marking matches production.
	w.execute(context.Background(), task, 0, nil)
	got, _ := s.GetTask(task.ID)
	if got.Status != models.TaskStatusFailed {
		t.Errorf("task status = %s", got.Status)
	}
	if got.ErrorMessage == "" {
		t.Error("failure message missing")
	}
}

// TestBuildSeriesPlanInput guards the CRITICAL regression fix: the freshly
// downloading item (status "downloading") must be part of the plan input,
// otherwise the plan lookup fails and every series download errors out.
func TestBuildSeriesPlanInput(t *testing.T) {
	siblings := []models.MediaItem{
		{ID: "m1", Status: models.MediaItemStatusDone},
		{ID: "m2", Status: models.MediaItemStatusDone},
	}
	current := models.MediaItem{ID: "m3", Status: models.MediaItemStatusDownloading}

	got := buildSeriesPlanInput(siblings, current)
	if len(got) != 3 || got[2].ID != "m3" {
		t.Fatalf("current item missing from plan input: %d entries", len(got))
	}

	// Already present (re-download of a done item) → no duplicate.
	withCurrent := []models.MediaItem{siblings[0], siblings[1], current}
	if got := buildSeriesPlanInput(withCurrent, current); len(got) != 3 {
		t.Fatalf("duplicate plan input: %d entries", len(got))
	}

	// Sanity: with the fix, Plan must find the current item.
	eps := mediaserver.Plan(testSeriesOpts(), "/dl", "Show", planItems(buildSeriesPlanInput(siblings, current)), nil)
	found := false
	for _, e := range eps {
		if e.ItemID == "m3" {
			found = true
		}
	}
	if !found {
		t.Fatal("plan does not contain the downloading item")
	}
}

func testSeriesOpts() mediaserver.Options {
	return mediaserver.Options{
		Enabled:           true,
		SeasonGranularity: mediaserver.GranularityYear,
		EpisodeNumbering:  mediaserver.NumberingDate,
		RootFolder:        "Series",
		WriteNFO:          true,
		WriteThumbnails:   false,
		EpisodeFileFormat: "{{date}} - {{title}} S{{season}}E{{episode}}",
	}
}

// TestReorganizeRemovesStaleSidecars (Issue #21): the NFO and thumbnail
// recorded for an item must not outlive its move. Left behind, they are
// orphan metadata a media server still lists as episodes. Files ytvault never
// recorded are left alone.
func TestReorganizeRemovesStaleSidecars(t *testing.T) {
	w, s, downloadDir, items := setupSeriesWorker(t, 2)
	if summary := runReorganizeNow(t, w, items[0].SourceID, false); summary.Migrated != 2 {
		t.Fatalf("first run migrated %d", summary.Migrated)
	}
	oldDir := filepath.Join(downloadDir, "Series", "My Show", "Season 2026")

	// A thumbnail ytvault recorded in the state.
	first, _ := s.GetMediaItem(items[0].ID)
	thumb := strings.TrimSuffix(first.FilePath, filepath.Ext(first.FilePath)) + "-thumb.jpg"
	writeFileW(t, thumb, "thumb")
	layout := models.MediaLayout{
		FilePath: first.FilePath, ThumbnailPath: thumb, NFOPath: first.NFOPath,
		SeasonKey: first.SeasonKey, SeasonNumber: first.SeasonNumber,
		EpisodeNumber: first.EpisodeNumber, EpisodeTitle: first.EpisodeTitle,
	}
	if err := s.UpdateMediaItemLayout(items[0].ID, layout); err != nil {
		t.Fatal(err)
	}
	// A file the user placed next to the videos is not ytvault's to remove.
	writeFileW(t, filepath.Join(oldDir, "notes.txt"), "keep")

	// A finer season granularity moves every item into new directories.
	cfg := s.GetConfig()
	cfg.Series.SeasonGranularity = mediaserver.GranularityMonth
	if err := s.UpdateConfig(cfg); err != nil {
		t.Fatal(err)
	}
	summary := runReorganizeNow(t, w, items[0].SourceID, false)
	if summary.Migrated != 2 || summary.Failed != 0 {
		t.Fatalf("second run: %+v", summary)
	}

	if names := listFilesWithSuffix(t, oldDir, ""); len(names) != 1 || names[0] != "notes.txt" {
		t.Errorf("files left in the old season dir: %v, want only notes.txt", names)
	}
	if summary.Audit != nil {
		t.Errorf("audit reported findings on a clean layout: %+v", summary.Audit)
	}
}

// TestReorganizeRepairsEpisodeNFO (Issue #21): an item already at its planned
// path gets its episode NFO back when the file is gone, or was rewritten by a
// media server without an episode number. The video is not touched.
func TestReorganizeRepairsEpisodeNFO(t *testing.T) {
	w, s, _, items := setupSeriesWorker(t, 2)
	runReorganizeNow(t, w, items[0].SourceID, false)

	missing, _ := s.GetMediaItem(items[0].ID)
	if err := os.Remove(missing.NFOPath); err != nil {
		t.Fatal(err)
	}
	clobbered, _ := s.GetMediaItem(items[1].ID)
	rewritten := "<episodedetails><title>T</title><plot>P</plot><year>2026</year></episodedetails>"
	if err := os.WriteFile(clobbered.NFOPath, []byte(rewritten), 0o644); err != nil {
		t.Fatal(err)
	}

	// A preview repairs nothing.
	if preview := runReorganizeNow(t, w, items[0].SourceID, true); preview.Migrated != 0 {
		t.Fatalf("preview reported moves: %+v", preview)
	}
	if _, err := os.Stat(missing.NFOPath); !os.IsNotExist(err) {
		t.Fatalf("preview wrote an NFO: %v", err)
	}

	summary := runReorganizeNow(t, w, items[0].SourceID, false)
	if summary.Migrated != 0 || summary.Repaired != 2 || summary.Failed != 0 {
		t.Fatalf("summary: %+v", summary)
	}
	for _, before := range []models.MediaItem{missing, clobbered} {
		got, _ := s.GetMediaItem(before.ID)
		if got.FilePath != before.FilePath {
			t.Errorf("video moved during repair: %s → %s", before.FilePath, got.FilePath)
		}
		season, episode, ok, err := mediaserver.ReadEpisodeNumbers(got.NFOPath)
		if err != nil || !ok || season != got.SeasonNumber || episode != got.EpisodeNumber {
			t.Errorf("item %s: nfo numbers %d/%d ok=%v err=%v, want %d/%d",
				before.VideoID, season, episode, ok, err, got.SeasonNumber, got.EpisodeNumber)
		}
	}
}

// TestReorganizeDoesNotOrphanMissingVideo: when the video is gone from the
// path the state records (renamed by hand), reorganize must not write an NFO
// next to a file that does not exist.
func TestReorganizeDoesNotOrphanMissingVideo(t *testing.T) {
	w, s, _, items := setupSeriesWorker(t, 1)
	runReorganizeNow(t, w, items[0].SourceID, false)
	it, _ := s.GetMediaItem(items[0].ID)
	if err := os.Remove(it.NFOPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(it.FilePath, it.FilePath+".moved"); err != nil {
		t.Fatal(err)
	}

	summary := runReorganizeNow(t, w, items[0].SourceID, false)
	if summary.Migrated != 0 || summary.Repaired != 0 || summary.Failed != 0 {
		t.Fatalf("summary: %+v", summary)
	}
	if _, err := os.Stat(it.NFOPath); !os.IsNotExist(err) {
		t.Errorf("NFO written next to a missing video: %v", err)
	}
}

// TestReorganizeAudit: every run ends with a read-only audit of the series
// directory. Findings are reported in the task result; no file is touched.
func TestReorganizeAudit(t *testing.T) {
	w, _, downloadDir, items := setupSeriesWorker(t, 1)
	if first := runReorganizeNow(t, w, items[0].SourceID, false); first.Audit != nil {
		t.Fatalf("clean library reported findings: %+v", first.Audit)
	}
	season := filepath.Join(downloadDir, "Series", "My Show", "Season 2026")
	orphan := filepath.Join(season, "ghost.nfo")
	writeFileW(t, orphan, "<episodedetails><title>Ghost</title><season>2026</season><episode>2026030201</episode></episodedetails>")

	// The orphan reuses the real episode's number: one duplicate, one orphan.
	summary := runReorganizeNow(t, w, items[0].SourceID, false)
	if summary.Audit == nil {
		t.Fatal("audit missing from the summary")
	}
	if a := summary.Audit; a.OrphanNFOs != 1 || a.DuplicateEpisodeNumbers != 1 || a.MissingEpisodeNumbers != 0 || len(a.Details) != 2 {
		t.Errorf("audit = %+v", *a)
	}
	if _, err := os.Stat(orphan); err != nil {
		t.Errorf("audit must not touch files: %v", err)
	}
	if preview := runReorganizeNow(t, w, items[0].SourceID, true); preview.Audit == nil || preview.Audit.OrphanNFOs != 1 {
		t.Errorf("preview audit = %+v", preview.Audit)
	}
}

// TestReorganizeWaitsForSourceLock: a reorganize must not lay out a source
// while a download of the same source holds its lock, or the two race on the
// same season.
func TestReorganizeWaitsForSourceLock(t *testing.T) {
	w, s, _, items := setupSeriesWorker(t, 1)
	src, ok := s.GetSource(items[0].SourceID)
	if !ok {
		t.Fatal("source lost")
	}
	unlock := w.lockSource(src.ID)

	summary := &reorganizeSummary{}
	done := make(chan error, 1)
	go func() {
		task := models.Task{ID: "t-wait", Type: "reorganize", EntityID: src.ID}
		done <- w.reorganizeSource(context.Background(), task, src, w.seriesOptions(src), summary)
	}()

	select {
	case err := <-done:
		t.Fatalf("reorganize ran while the source lock was held: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("reorganize: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reorganize did not resume once the lock was released")
	}
	if summary.Migrated != 1 {
		t.Errorf("migrated = %d, want 1", summary.Migrated)
	}
}

// TestReorganizeWaitIsCancellable: waiting for that lock must honour cancel.
func TestReorganizeWaitIsCancellable(t *testing.T) {
	w, s, _, items := setupSeriesWorker(t, 1)
	src, _ := s.GetSource(items[0].SourceID)
	unlock := w.lockSource(src.ID)
	defer unlock()

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	summary := &reorganizeSummary{}
	task := models.Task{ID: "t-cancel", Type: "reorganize", EntityID: src.ID}
	err := w.reorganizeSource(ctx, task, src, w.seriesOptions(src), summary)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	if summary.Migrated != 0 {
		t.Errorf("migrated = %d while the source lock was held", summary.Migrated)
	}
}

// TestReorganizeRollsBackSidecarsWhenStateFails: when the state cannot be
// saved, the video goes back and the NFO written at the new location goes
// with it. Left behind, that NFO is metadata without a video — the extra
// episode a media server lists (Issue #21).
func TestReorganizeRollsBackSidecarsWhenStateFails(t *testing.T) {
	w, s, downloadDir, items := setupSeriesWorker(t, 1)
	summary := &reorganizeSummary{}
	src, ok := s.GetSource(items[0].SourceID)
	if !ok {
		t.Fatal("source lost")
	}
	opts := w.seriesOptions(src)

	// Plan the layout, then make the state file unwritable before the move.
	eps := mediaserver.Plan(opts, downloadDir, "My Show", planItems(doneOnly(s.ListMediaItemsBySource(src.ID))), extMap(doneOnly(s.ListMediaItemsBySource(src.ID))))
	if len(eps) != 1 {
		t.Fatalf("planned %d episodes, want 1", len(eps))
	}
	statePath := filepath.Join(filepath.Dir(mustStatePath(t, s)), "state.json")
	if err := os.Chmod(filepath.Dir(statePath), 0o500); err != nil {
		t.Skipf("cannot make the state dir read-only: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(statePath), 0o700) })

	live, _ := s.GetMediaItem(items[0].ID)
	err := w.migrateEpisode(context.Background(), live, eps[0], opts, "My Show")
	if err == nil {
		t.Fatal("expected the state write to fail")
	}
	if _, err := os.Stat(eps[0].NFOPath); !os.IsNotExist(err) {
		t.Errorf("the NFO was left at the new location: %v", err)
	}
	if _, err := os.Stat(live.FilePath); err != nil {
		t.Errorf("the video was not moved back: %v", err)
	}
	_ = summary
}

// mustStatePath returns the path of the store's state file.
func mustStatePath(t *testing.T, s *store.Store) string {
	t.Helper()
	return s.StatePath()
}

func hasPrefix(s, p string) bool {
	return len(s) >= len(p) && s[:len(p)] == p
}

// TestRelocateNFOLeavesAnotherEpisodesNFO: when one episode's old NFO path
// is another episode's new NFO path — which happens when a season is
// renumbered — the file at that path belongs to the other episode and must
// not be moved or removed (Issue #21).
func TestRelocateNFOLeavesAnotherEpisodesNFO(t *testing.T) {
	downloadDir := t.TempDir()
	season := filepath.Join(downloadDir, "Series", "My Show", "Season 2026")
	writeFileW(t, filepath.Join(season, "S2026E1.nfo"),
		"<episodedetails><title>Other</title><season>2026</season><episode>1</episode><uniqueid>otherid</uniqueid></episodedetails>")

	w := New(nil, downloadDir)
	// This item's old NFO path is the file above; its own video ID differs.
	before := models.MediaItem{
		ID: "media_1", VideoID: "myid", NFOPath: filepath.Join(season, "S2026E1.nfo"),
		SeasonNumber: 2026, EpisodeNumber: 1,
	}
	target := mediaserver.Episode{
		SeasonNumber: 2026, EpisodeNumber: 3,
		NFOPath: filepath.Join(season, "S2026E3.nfo"),
	}
	w.relocateNFO(before, target, testSeriesOpts())

	data, err := os.ReadFile(filepath.Join(season, "S2026E1.nfo"))
	if err != nil {
		t.Fatalf("the other episode's nfo was removed: %v", err)
	}
	if !strings.Contains(string(data), "otherid") {
		t.Errorf("the other episode's nfo was changed: %q", data)
	}
	if _, err := os.Stat(filepath.Join(season, "S2026E3.nfo")); err == nil {
		t.Error("the other episode's nfo was moved to this episode's name")
	}
}

// TestRelocateNFOMovesItsOwnNFO: the ordinary case — the file at the old
// path is this item's own NFO and still names its number — moves along.
func TestRelocateNFOMovesItsOwnNFO(t *testing.T) {
	downloadDir := t.TempDir()
	season := filepath.Join(downloadDir, "Series", "My Show", "Season 2026")
	writeFileW(t, filepath.Join(season, "old.nfo"),
		"<episodedetails><title>Mine</title><season>2026</season><episode>1</episode><uniqueid>myid</uniqueid></episodedetails>")

	w := New(nil, downloadDir)
	before := models.MediaItem{
		ID: "media_1", VideoID: "myid", NFOPath: filepath.Join(season, "old.nfo"),
		SeasonNumber: 2026, EpisodeNumber: 1,
	}
	target := mediaserver.Episode{
		SeasonNumber: 2026, EpisodeNumber: 1,
		NFOPath: filepath.Join(season, "new.nfo"),
	}
	w.relocateNFO(before, target, testSeriesOpts())

	if _, err := os.Stat(filepath.Join(season, "new.nfo")); err != nil {
		t.Errorf("the nfo was not moved along: %v", err)
	}
	if _, err := os.Stat(filepath.Join(season, "old.nfo")); err == nil {
		t.Error("the nfo was left at the old name")
	}
}

// TestRemoveStaleFileWithSymlinkedParent: a season directory that is a
// symbolic link to somewhere else must not let the deletion reach outside
// the download directory. The path check has to resolve links, not just
// compare strings (Issue #21).
func TestRemoveStaleFileWithSymlinkedParent(t *testing.T) {
	downloadDir := t.TempDir()
	outside := t.TempDir()
	victim := filepath.Join(outside, "victim.nfo")
	writeFileW(t, victim, "important")

	linked := filepath.Join(downloadDir, "Season 2026")
	if err := os.Symlink(outside, linked); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	w := New(nil, downloadDir)
	w.removeStaleFile(filepath.Join(linked, "victim.nfo"), filepath.Join(downloadDir, "elsewhere.nfo"), ".nfo")

	if _, err := os.Stat(victim); err != nil {
		t.Errorf("file outside the download dir was deleted: %v", err)
	}
}

// TestWithinDownloadDirWhenRootIsSymlink: the download directory is often a
// mounted volume reached through a symlink. The check must still recognise
// a file inside it as inside.
func TestWithinDownloadDirWhenRootIsSymlink(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "dl")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	inside := filepath.Join(link, "Season 2026", "ep.nfo")
	writeFileW(t, inside, "x")
	outside := filepath.Join(t.TempDir(), "other.nfo")
	writeFileW(t, outside, "x")

	w := New(nil, link)
	if !w.withinDownloadDir(inside) {
		t.Error("a file inside the download dir was treated as outside it")
	}
	if w.withinDownloadDir(outside) {
		t.Error("a file outside the download dir was treated as inside it")
	}
}

// TestRemoveStaleFileKeepsFilesInsideDownloadDir: the ordinary case still
// removes the stale sidecar.
func TestRemoveStaleFileKeepsFilesInsideDownloadDir(t *testing.T) {
	downloadDir := t.TempDir()
	stale := filepath.Join(downloadDir, "Season 2026", "old.nfo")
	writeFileW(t, stale, "stale")
	video := filepath.Join(downloadDir, "Season 2026", "old.mp4")
	writeFileW(t, video, "video")

	w := New(nil, downloadDir)
	w.removeStaleFile(stale, filepath.Join(downloadDir, "Season 2026", "new.nfo"), ".nfo")

	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("stale sidecar not removed: %v", err)
	}
	if _, err := os.Stat(video); err != nil {
		t.Errorf("the video was removed: %v", err)
	}
	// A video is never a sidecar, whatever the state says.
	other := filepath.Join(downloadDir, "Season 2026", "other.mp4")
	writeFileW(t, other, "video")
	w.removeStaleFile(other, filepath.Join(downloadDir, "Season 2026", "new.nfo"), ".nfo")
	if _, err := os.Stat(other); err != nil {
		t.Errorf("a file without the sidecar suffix was removed: %v", err)
	}
}

func jsonUnmarshal(data []byte, v any) error {
	return json.Unmarshal(data, v)
}
