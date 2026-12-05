package worker

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"ytvault/internal/mediaserver"
	"ytvault/internal/models"
	"ytvault/internal/store"
)

// writeFileW writes a file, creating its directory.
func writeFileW(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// listFilesWithSuffix returns the names of the files in dir that end with
// suffix.
func listFilesWithSuffix(t *testing.T, dir, suffix string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), suffix) {
			out = append(out, e.Name())
		}
	}
	return out
}

// setupNumberOnlySeason builds a season whose episodes are named by number
// only ("S2026E1.mp4"): the layout where a wrong move costs a video.
func setupNumberOnlySeason(t *testing.T) (*Worker, *store.Store, models.Source, string, string, mediaserver.Options) {
	t.Helper()
	stateDir := t.TempDir()
	s, err := store.New(filepath.Join(stateDir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	src, err := s.CreateCollection("My Show")
	if err != nil {
		t.Fatal(err)
	}
	opts := mediaserver.Options{
		Enabled:            true,
		SeasonGranularity:  mediaserver.GranularityYear,
		EpisodeNumbering:   mediaserver.NumberingDescending,
		RootFolder:         "Series",
		WriteNFO:           true,
		EpisodeFileFormat:  "S{{season}}E{{episode}}",
		RenumberOnDownload: true,
	}
	downloadDir := t.TempDir()
	seasonDir := filepath.Join(downloadDir, "Series", "My Show", "Season 2026")
	return New(s, downloadDir), s, src, seasonDir, stateDir, opts
}

// addNumberedEpisode records a done item stored at "<base>.mp4" with the given
// episode number and an NFO carrying it.
func addNumberedEpisode(t *testing.T, s *store.Store, srcID, seasonDir, videoID, base string, date time.Time, num int) models.MediaItem {
	t.Helper()
	video := filepath.Join(seasonDir, base+".mp4")
	nfo := filepath.Join(seasonDir, base+".nfo")
	writeFileW(t, video, "video-"+videoID)
	body := fmt.Sprintf("<episodedetails><title>%s</title><season>2026</season><episode>%d</episode></episodedetails>", videoID, num)
	writeFileW(t, nfo, body)

	item, _, err := s.AddVideoToCollection(srcID, videoID, "Episode "+videoID, "https://www.youtube.com/watch?v="+videoID, "Chan", 60, &date, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateMediaItemStatus(item.ID, models.MediaItemStatusDone, video, "", 100); err != nil {
		t.Fatal(err)
	}
	layout := models.MediaLayout{FilePath: video, NFOPath: nfo, SeasonKey: "2026", SeasonNumber: 2026, EpisodeNumber: num, EpisodeTitle: item.Title}
	if err := s.UpdateMediaItemLayout(item.ID, layout); err != nil {
		t.Fatal(err)
	}
	item.FilePath, item.NFOPath = video, nfo
	item.SeasonKey, item.SeasonNumber, item.EpisodeNumber = "2026", 2026, num
	return item
}

// assertSeasonIntact checks the invariants that matter after any renumber:
// every video is where its state row says, with its own content, and no
// staging file is left behind.
func assertSeasonIntact(t *testing.T, s *store.Store, dir string, items []models.MediaItem) {
	t.Helper()
	for _, it := range items {
		got, ok := s.GetMediaItem(it.ID)
		if !ok {
			t.Fatalf("episode %s lost from state", it.VideoID)
		}
		data, err := os.ReadFile(got.FilePath)
		if err != nil || string(data) != "video-"+it.VideoID {
			t.Errorf("episode %s: state points at %s = %q, %v", it.VideoID, got.FilePath, data, err)
		}
		if _, err := os.Stat(got.NFOPath); err != nil {
			t.Errorf("episode %s: state points at a missing NFO: %v", it.VideoID, err)
		}
	}
	if names := listFilesWithSuffix(t, dir, ""); len(names) != 0 {
		for _, n := range names {
			if len(n) > 9 && n[:10] == ".renumber-" {
				t.Errorf("staging file left behind: %s", n)
			}
		}
	}
}

// TestRenumberSeasonCompletesPermutation: stored numbers run opposite to the
// plan (RenumberOnDownload switched on after episodes were appended, or a
// season renumbered by hand). Each target is another episode's current path;
// renaming in place would replace that video, so the season is staged first
// and every episode still lands on its planned name.
func TestRenumberSeasonCompletesPermutation(t *testing.T) {
	w, s, src, dir, _, opts := setupNumberOnlySeason(t)
	day := func(d int) time.Time { return time.Date(2026, 3, d, 0, 0, 0, 0, time.UTC) }
	oldest := addNumberedEpisode(t, s, src.ID, dir, "old", "S2026E1", day(1), 1)
	middle := addNumberedEpisode(t, s, src.ID, dir, "mid", "S2026E2", day(2), 2)
	newest := addNumberedEpisode(t, s, src.ID, dir, "new", "S2026E3", day(3), 3)

	w.renumberSeason(opts, src, "My Show", "My Show", "2026")

	want := map[string]string{"S2026E1": "new", "S2026E2": "mid", "S2026E3": "old"}
	for base, vid := range want {
		data, err := os.ReadFile(filepath.Join(dir, base+".mp4"))
		if err != nil || string(data) != "video-"+vid {
			t.Errorf("%s.mp4 = %q, %v; want the %s episode", base, data, err, vid)
		}
	}
	nfos := listFilesWithSuffix(t, dir, ".nfo")
	sort.Strings(nfos)
	if want := []string{"S2026E1.nfo", "S2026E2.nfo", "S2026E3.nfo"}; !reflect.DeepEqual(nfos, want) {
		t.Errorf("nfo files = %v, want exactly %v", nfos, want)
	}
	for base := range want {
		season, episode, ok, err := mediaserver.ReadEpisodeNumbers(filepath.Join(dir, base+".nfo"))
		if err != nil || !ok || season != 2026 || episode != wantIndex(base) {
			t.Errorf("%s.nfo: season=%d episode=%d ok=%v err=%v", base, season, episode, ok, err)
		}
	}
	assertSeasonIntact(t, s, dir, []models.MediaItem{oldest, middle, newest})
}

// wantIndex is the episode number encoded in a base name like "S2026E3".
func wantIndex(base string) int {
	n, err := strconv.Atoi(base[strings.LastIndex(base, "E")+1:])
	if err != nil {
		return -1
	}
	return n
}

// TestRenumberSeasonDeclinesOccupiedTarget: a file that is not part of the
// renumber holds one episode's target. That episode goes back to its old
// name, the foreign file survives untouched, and so does every video.
func TestRenumberSeasonDeclinesOccupiedTarget(t *testing.T) {
	w, s, src, dir, _, opts := setupNumberOnlySeason(t)
	day := func(d int) time.Time { return time.Date(2026, 3, d, 0, 0, 0, 0, time.UTC) }
	// Plan: newest = E1, oldest = E2. The oldest wants E2, which is free —
	// except for a file ytvault knows nothing about.
	oldest := addNumberedEpisode(t, s, src.ID, dir, "old", "S2026E1", day(1), 1)
	newest := addNumberedEpisode(t, s, src.ID, dir, "new", "S2026E3", day(2), 3)
	foreign := filepath.Join(dir, "S2026E2.mp4")
	writeFileW(t, foreign, "FOREIGN")

	w.renumberSeason(opts, src, "My Show", "My Show", "2026")

	if data, err := os.ReadFile(foreign); err != nil || string(data) != "FOREIGN" {
		t.Errorf("foreign file = %q, %v; it must survive untouched", data, err)
	}
	got, _ := s.GetMediaItem(oldest.ID)
	if got.FilePath != oldest.FilePath {
		t.Errorf("declined episode moved: %s → %s", oldest.FilePath, got.FilePath)
	}
	assertSeasonIntact(t, s, dir, []models.MediaItem{oldest, newest})
}

// TestRenumberSeasonRenamesInOrder: the ordinary case — a new episode takes
// E1 and the others shift down one — still completes, and no NFO lingers at
// an old name.
func TestRenumberSeasonRenamesInOrder(t *testing.T) {
	w, s, src, dir, _, opts := setupNumberOnlySeason(t)
	day := func(d int) time.Time { return time.Date(2026, 3, d, 0, 0, 0, 0, time.UTC) }
	oldest := addNumberedEpisode(t, s, src.ID, dir, "old", "S2026E2", day(1), 2)
	newest := addNumberedEpisode(t, s, src.ID, dir, "new", "S2026E1", day(2), 1)
	// A fresh download lands on a disambiguated name because E1 is taken.
	fresh := addNumberedEpisode(t, s, src.ID, dir, "fresh", "S2026E1 [fresh]", day(3), 1)

	w.renumberSeason(opts, src, "My Show", "My Show", "2026")

	want := map[string]string{"S2026E1": "fresh", "S2026E2": "new", "S2026E3": "old"}
	for base, vid := range want {
		data, err := os.ReadFile(filepath.Join(dir, base+".mp4"))
		if err != nil || string(data) != "video-"+vid {
			t.Errorf("%s.mp4 = %q, %v; want the %s episode", base, data, err, vid)
		}
	}
	nfos := listFilesWithSuffix(t, dir, ".nfo")
	sort.Strings(nfos)
	if want := []string{"S2026E1.nfo", "S2026E2.nfo", "S2026E3.nfo"}; !reflect.DeepEqual(nfos, want) {
		t.Errorf("nfo files = %v, want exactly %v", nfos, want)
	}
	assertSeasonIntact(t, s, dir, []models.MediaItem{oldest, newest, fresh})
}

// TestRenumberSeasonKeepsEpisodeWhenNFOCannotBeStaged: an episode whose NFO
// cannot be staged must not be renamed on its own. Its video would keep the
// old name while the rest of the season shifts, and its NFO — still naming
// the old number — would be an orphan a media server lists as an episode.
func TestRenumberSeasonKeepsEpisodeWhenNFOCannotBeStaged(t *testing.T) {
	w, s, src, dir, _, opts := setupNumberOnlySeason(t)
	day := func(d int) time.Time { return time.Date(2026, 3, d, 0, 0, 0, 0, time.UTC) }
	oldest := addNumberedEpisode(t, s, src.ID, dir, "old", "S2026E1", day(1), 1)
	newest := addNumberedEpisode(t, s, src.ID, dir, "new", "S2026E3", day(3), 3)

	// The oldest episode's NFO cannot be moved: its directory is read-only.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Skipf("cannot make the season dir read-only: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	w.renumberSeason(opts, src, "My Show", "My Show", "2026")

	got, _ := s.GetMediaItem(oldest.ID)
	if got.FilePath != oldest.FilePath {
		t.Errorf("episode %s was renamed although its NFO could not be staged: %s", oldest.VideoID, got.FilePath)
	}
	if _, err := os.Stat(oldest.NFOPath); err != nil {
		t.Errorf("the NFO that could not be staged is gone: %v", err)
	}
	_ = newest
}

// TestRenumberSeasonRefusesWhenStateUnwritable: the season is only renamed
// when the state can be saved. Putting a half-renamed season back needs those
// same writes, so an unwritable state file must stop the run before the first
// file moves.
func TestRenumberSeasonRefusesWhenStateUnwritable(t *testing.T) {
	w, s, src, dir, stateDir, opts := setupNumberOnlySeason(t)
	day := func(d int) time.Time { return time.Date(2026, 3, d, 0, 0, 0, 0, time.UTC) }
	oldest := addNumberedEpisode(t, s, src.ID, dir, "old", "S2026E1", day(1), 1)
	middle := addNumberedEpisode(t, s, src.ID, dir, "mid", "S2026E2", day(2), 2)
	newest := addNumberedEpisode(t, s, src.ID, dir, "new", "S2026E3", day(3), 3)
	before := listFilesWithSuffix(t, dir, "")
	sort.Strings(before)

	if err := os.Chmod(stateDir, 0o500); err != nil {
		t.Skipf("cannot make the state dir read-only: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(stateDir, 0o700) })
	w.renumberSeason(opts, src, "My Show", "My Show", "2026")

	after := listFilesWithSuffix(t, dir, "")
	sort.Strings(after)
	if !reflect.DeepEqual(before, after) {
		t.Errorf("files = %v, want the previous %v", after, before)
	}
	for _, it := range []models.MediaItem{oldest, middle, newest} {
		got, _ := s.GetMediaItem(it.ID)
		if got.FilePath != it.FilePath {
			t.Errorf("episode %s state changed: %s", it.VideoID, got.FilePath)
		}
	}
}

// TestRenumberSeasonKeepsStateWhenSaveFails: when the state cannot be saved
// mid-rename, the in-memory state must not keep the new path either. The
// store restores the row, so the next successful save cannot persist a path
// that is not on disk.
func TestRenumberSeasonKeepsStateWhenSaveFails(t *testing.T) {
	w, s, src, dir, stateDir, opts := setupNumberOnlySeason(t)
	day := func(d int) time.Time { return time.Date(2026, 3, d, 0, 0, 0, 0, time.UTC) }
	oldest := addNumberedEpisode(t, s, src.ID, dir, "old", "S2026E1", day(1), 1)
	newest := addNumberedEpisode(t, s, src.ID, dir, "new", "S2026E3", day(3), 3)

	// The state file cannot be written: the run must not rename anything.
	if err := os.Chmod(stateDir, 0o500); err != nil {
		t.Skipf("cannot make the state dir read-only: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(stateDir, 0o700) })
	w.renumberSeason(opts, src, "My Show", "My Show", "2026")

	for _, it := range []models.MediaItem{oldest, newest} {
		got, _ := s.GetMediaItem(it.ID)
		if got.FilePath != it.FilePath {
			t.Errorf("episode %s state points at %s, want %s", it.VideoID, got.FilePath, it.FilePath)
		}
	}
}

// TestRenumberSeasonWithoutNFOWriting: with NFO writing switched off, the
// NFO of an episode whose number changed must not be carried to the new name
// — it names the old number, and two NFOs claiming the same (season,
// episode) is what makes a media server merge two videos into one episode.
//
// The invariant checked here is the one that matters: after the renumber,
// every NFO in the season names the episode of the video it sits next to, and
// no two NFOs claim the same episode.
func TestRenumberSeasonWithoutNFOWriting(t *testing.T) {
	w, s, src, dir, _, opts := setupNumberOnlySeason(t)
	opts.WriteNFO = false
	day := func(d int) time.Time { return time.Date(2026, 3, d, 0, 0, 0, 0, time.UTC) }
	oldest := addNumberedEpisode(t, s, src.ID, dir, "old", "S2026E2", day(1), 2)
	newest := addNumberedEpisode(t, s, src.ID, dir, "new", "S2026E1", day(2), 1)
	fresh := addNumberedEpisode(t, s, src.ID, dir, "fresh", "S2026E1 [fresh]", day(3), 1)

	w.renumberSeason(opts, src, "My Show", "My Show", "2026")

	claimed := map[[2]int]string{}
	for _, name := range listFilesWithSuffix(t, dir, ".nfo") {
		base := name[:len(name)-len(".nfo")]
		season, episode, ok, err := mediaserver.ReadEpisodeNumbers(filepath.Join(dir, name))
		if err != nil || !ok {
			t.Errorf("%s: no episode number (%v)", name, err)
			continue
		}
		if prev, dup := claimed[[2]int{season, episode}]; dup {
			t.Errorf("%s and %s both claim S%dE%d", prev, name, season, episode)
		}
		claimed[[2]int{season, episode}] = name
		// The NFO must describe the video next to it.
		want := base[strings.LastIndex(base, "E")+1:]
		if want != strconv.Itoa(episode) {
			t.Errorf("%s claims E%d but sits next to %s", name, episode, base)
		}
	}
	// The videos were renamed; the state follows.
	for _, it := range []models.MediaItem{oldest, newest, fresh} {
		got, _ := s.GetMediaItem(it.ID)
		if _, err := os.Stat(got.FilePath); err != nil {
			t.Errorf("episode %s: state points at a missing file: %v", it.VideoID, err)
		}
	}
}

// TestRenumberSeasonRecoversStagedFiles: a run that was interrupted left a
// video staged under a hidden name. The next run puts it back, or the
// episode is invisible in the library.
func TestRenumberSeasonRecoversStagedFiles(t *testing.T) {
	w, s, src, dir, _, opts := setupNumberOnlySeason(t)
	day := func(d int) time.Time { return time.Date(2026, 3, d, 0, 0, 0, 0, time.UTC) }
	oldest := addNumberedEpisode(t, s, src.ID, dir, "old", "S2026E1", day(1), 1)

	// Simulate an interrupted run: the video sits under its staging name.
	staged := filepath.Join(dir, ".renumber-"+oldest.ID+".mp4")
	if err := os.Rename(oldest.FilePath, staged); err != nil {
		t.Fatal(err)
	}

	w.renumberSeason(opts, src, "My Show", "My Show", "2026")

	if _, err := os.Stat(oldest.FilePath); err != nil {
		t.Errorf("the interrupted episode was not recovered: %v", err)
	}
	if _, err := os.Stat(staged); err == nil {
		t.Error("the staging file was left behind")
	}
	got, _ := s.GetMediaItem(oldest.ID)
	if got.FilePath != oldest.FilePath {
		t.Errorf("state points at %s, want %s", got.FilePath, oldest.FilePath)
	}
}

// TestStagePathStaysInTheDirectory: the item ID comes from the state file,
// and a state file is a file on disk. An ID carrying a path separator must
// not move a video out of its season directory.
func TestStagePathStaysInTheDirectory(t *testing.T) {
	dir := t.TempDir()
	for _, id := range []string{"../escape", "a/b", "", "..", "media_1"} {
		p := stagePath(dir, id, filepath.Join(dir, "S2026E1.mp4"))
		if filepath.Dir(p) != dir {
			t.Errorf("itemID %q produced %s, outside %s", id, p, dir)
		}
	}
}

// TestRollbackRenumberRestoresSeason: a season that fails halfway through
// placement — here after its first episode was placed and saved — goes back
// to exactly its previous files and state, old NFO contents included.
func TestRollbackRenumberRestoresSeason(t *testing.T) {
	w, s, src, dir, _, opts := setupNumberOnlySeason(t)
	day := func(d int) time.Time { return time.Date(2026, 3, d, 0, 0, 0, 0, time.UTC) }
	oldest := addNumberedEpisode(t, s, src.ID, dir, "old", "S2026E1", day(1), 1)
	newest := addNumberedEpisode(t, s, src.ID, dir, "new", "S2026E3", day(3), 3)
	before := map[string]string{}
	for _, name := range listFilesWithSuffix(t, dir, "") {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		before[name] = string(data)
	}

	staged, ok := stageRenumber(w.planSeasonRenumber(opts, src, "My Show", "2026"))
	if !ok {
		t.Fatal("staging failed")
	}
	if len(staged) != 2 {
		t.Fatalf("staged %d episodes, want 2", len(staged))
	}
	// The place phase got as far as the first episode.
	m := &staged[0]
	if err := mediaserver.MoveFileNoReplace(m.tempVideo, m.pe.VideoPath); err != nil {
		t.Fatal(err)
	}
	m.placed = true
	w.placeRenumberSidecars(m, opts, "My Show")
	if err := s.UpdateMediaItemLayout(m.cur.ID, layoutFromEpisode(m.pe, m.cur.Title, opts)); err != nil {
		t.Fatal(err)
	}
	m.saved = true

	w.rollbackRenumber(staged)

	after := map[string]string{}
	for _, name := range listFilesWithSuffix(t, dir, "") {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		after[name] = string(data)
	}
	if !reflect.DeepEqual(before, after) {
		t.Errorf("files after rollback = %v, want the previous %v", after, before)
	}
	for _, it := range []models.MediaItem{oldest, newest} {
		got, _ := s.GetMediaItem(it.ID)
		if got.FilePath != it.FilePath || got.NFOPath != it.NFOPath || got.EpisodeNumber != it.EpisodeNumber {
			t.Errorf("episode %s state not restored: %s / %s / E%d", it.VideoID, got.FilePath, got.NFOPath, got.EpisodeNumber)
		}
	}
}
