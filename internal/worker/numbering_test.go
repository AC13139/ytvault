package worker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ytvault/internal/mediaserver"
	"ytvault/internal/models"
)

// writeNFO writes an episode NFO that claims the given numbers.
func writeNFO(t *testing.T, path string, season, episode int, uniqueID string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	content := "<episodedetails><title>Ep</title>"
	content += "<season>" + itoa(season) + "</season>"
	content += "<episode>" + itoa(episode) + "</episode>"
	if uniqueID != "" {
		content += "<uniqueid>" + uniqueID + "</uniqueid>"
	}
	content += "</episodedetails>"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		return "-" + string(b)
	}
	return string(b)
}

// TestSeasonClaimsFindsTheNumbers: the numbers the NFOs of a season claim
// are read from the disk.
func TestSeasonClaimsFindsTheNumbers(t *testing.T) {
	dir := t.TempDir()
	writeNFO(t, filepath.Join(dir, "a.nfo"), 1, 5, "vidA")
	writeNFO(t, filepath.Join(dir, "b.nfo"), 1, 7, "vidB")
	writeFileW(t, filepath.Join(dir, "a.mp4"), "video")
	writeFileW(t, filepath.Join(dir, "b.mp4"), "video")
	// A file that is not episode metadata claims nothing.
	if err := os.WriteFile(filepath.Join(dir, "tvshow.nfo"), []byte("<tvshow><title>Show</title></tvshow>"), 0o644); err != nil {
		t.Fatal(err)
	}

	claims := newSeasonClaims()
	got := claims.claims(dir, models.MediaItem{ID: "m1", VideoID: "vidC"}, 1)
	if len(got) != 2 {
		t.Fatalf("expected 2 claims, got %v", got)
	}
	if _, ok := got[5]; !ok {
		t.Fatalf("E5 was not claimed: %v", got)
	}
	if _, ok := got[7]; !ok {
		t.Fatalf("E7 was not claimed: %v", got)
	}
}

// TestSeasonClaimsLeavesTheItemItsOwn: the NFO of the item itself is the
// one it is allowed to write.
func TestSeasonClaimsLeavesTheItemItsOwn(t *testing.T) {
	dir := t.TempDir()
	own := filepath.Join(dir, "a.nfo")
	writeNFO(t, own, 1, 5, "vidA")
	writeNFO(t, filepath.Join(dir, "b.nfo"), 1, 7, "vidB")
	writeFileW(t, filepath.Join(dir, "a.mp4"), "video")
	writeFileW(t, filepath.Join(dir, "b.mp4"), "video")

	claims := newSeasonClaims()
	got := claims.claims(dir, models.MediaItem{ID: "m1", VideoID: "vidA", NFOPath: own}, 1)
	if _, ok := got[5]; ok {
		t.Fatalf("the item's own NFO was counted as a conflict: %v", got)
	}
	if _, ok := got[7]; !ok {
		t.Fatalf("another file's NFO was not counted: %v", got)
	}
}

// TestFreeEpisodeNumberKeepsThePlannedNumber: a free number is not changed.
func TestFreeEpisodeNumberKeepsThePlannedNumber(t *testing.T) {
	opts := mediaserver.Options{EpisodeNumbering: mediaserver.NumberingAscending}
	got := freeEpisodeNumber(opts, 5, nil, map[int]string{}, map[int]bool{})
	if got != 5 {
		t.Fatalf("the planned number was changed: %d", got)
	}
}

// TestFreeEpisodeNumberTakesAnotherNumber: a number another file claims is
// not used again.
func TestFreeEpisodeNumberTakesAnotherNumber(t *testing.T) {
	opts := mediaserver.Options{EpisodeNumbering: mediaserver.NumberingAscending}
	claims := map[int]string{5: "/library/Show/other.nfo"}
	got := freeEpisodeNumber(opts, 5, nil, claims, map[int]bool{})
	if got == 5 {
		t.Fatal("the claimed number was used again")
	}
	if got != 6 {
		t.Fatalf("expected the next free number, got %d", got)
	}
}

// TestFreeEpisodeNumberKeepsTheDay: in the date numbering the number stays
// within the day it belongs to.
func TestFreeEpisodeNumberKeepsTheDay(t *testing.T) {
	opts := mediaserver.Options{EpisodeNumbering: mediaserver.NumberingDate}
	day := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)
	planned := mediaserver.DateEpisodeNumber(day, 2)
	claims := map[int]string{planned: "/library/Show/other.nfo"}

	got := freeEpisodeNumber(opts, planned, &day, claims, map[int]bool{})
	if got == planned {
		t.Fatal("the claimed number was used again")
	}
	if got < planned {
		t.Fatalf("the episode number went back: %d", got)
	}
	if got > mediaserver.DateEpisodeNumber(day, 99) {
		t.Fatalf("the number left its day: %d", got)
	}
}

// TestApplyFreeNumberRenamesTheFile: the file name carries the number, so
// it is rendered again.
func TestApplyFreeNumberRenamesTheFile(t *testing.T) {
	opts := mediaserver.Options{
		EpisodeNumbering:  mediaserver.NumberingAscending,
		EpisodeFileFormat: "{{episode}} - {{title}}",
	}
	dir := t.TempDir()
	ep := mediaserver.Episode{
		ItemID:        "m1",
		VideoID:       "vidA",
		Dir:           dir,
		SeasonNumber:  1,
		EpisodeNumber: 5,
		BaseName:      "5 - Alpha",
	}
	ep.VideoPath = filepath.Join(dir, "5 - Alpha.mp4")
	ep.NFOPath = filepath.Join(dir, "5 - Alpha.nfo")
	ep.ThumbPath = filepath.Join(dir, "5 - Alpha-thumb.jpg")

	item := models.MediaItem{ID: "m1", VideoID: "vidA", Title: "Alpha"}
	previous, changed := applyFreeNumber(opts, &ep, item, nil, map[int]string{5: "/other.nfo"}, map[int]bool{})
	if !changed {
		t.Fatal("the number was not changed")
	}
	if previous != 5 {
		t.Fatalf("the previous number is wrong: %d", previous)
	}
	if ep.EpisodeNumber == 5 {
		t.Fatal("the episode still claims the number another file has")
	}
	want := filepath.Join(dir, ep.BaseName+".mp4")
	if ep.VideoPath != want {
		t.Fatalf("the file name does not follow the number: %s", ep.VideoPath)
	}
	if filepath.Base(ep.NFOPath) != ep.BaseName+".nfo" {
		t.Fatalf("the NFO name does not follow the number: %s", ep.NFOPath)
	}
}

// TestReorganizeDoesNotDuplicateAnEpisodeNumber: an NFO in the season
// directory that already claims the number planned for an episode — from
// another source, or left over — must not end with two files claiming the
// same (season, episode). A media server merges those into one entry with
// two versions (Issue #21).
func TestReorganizeDoesNotDuplicateAnEpisodeNumber(t *testing.T) {
	w, _, downloadDir, items := setupSeriesWorker(t, 2)
	seasonDir := filepath.Join(downloadDir, "Series", "My Show", "Season 2026")
	if err := os.MkdirAll(seasonDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Another source has an episode in the same season directory, and it
	// claims the number the plan gives to the first episode.
	writeFileW(t, filepath.Join(seasonDir, "foreign.mp4"), "video")
	writeNFO(t, filepath.Join(seasonDir, "foreign.nfo"), 2026, 2026030201, "vidForeign")

	summary := runReorganizeNow(t, w, items[0].SourceID, false)
	if summary.Failed != 0 {
		t.Fatalf("the reorganize failed: %+v", summary)
	}
	if summary.Renumbered != 1 {
		t.Fatalf("expected one episode to take another number: %+v", summary)
	}

	// No two NFOs in the season directory may claim the same number.
	claims := map[int]int{}
	entries, err := os.ReadDir(seasonDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(strings.ToLower(e.Name()), ".nfo") {
			continue
		}
		meta, err := mediaserver.ReadEpisodeMeta(filepath.Join(seasonDir, e.Name()))
		if err != nil || !meta.HasNumbers {
			continue
		}
		claims[meta.Episode]++
	}
	for number, count := range claims {
		if count > 1 {
			t.Fatalf("%d NFOs claim episode %d", count, number)
		}
	}
}

// TestReorganizeKeepsTheNumberOfALeftover: an NFO whose video is gone is a
// leftover the audit reports. It must not push a real episode to another
// number: the episode would move back and forth as the leftover comes and
// goes.
func TestReorganizeKeepsTheNumberOfALeftover(t *testing.T) {
	w, s, downloadDir, items := setupSeriesWorker(t, 1)
	seasonDir := filepath.Join(downloadDir, "Series", "My Show", "Season 2026")
	if err := os.MkdirAll(seasonDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A leftover without a video, claiming the number of the episode.
	writeNFO(t, filepath.Join(seasonDir, "leftover.nfo"), 2026, 2026030201, "vidGone")

	summary := runReorganizeNow(t, w, items[0].SourceID, false)
	if summary.Renumbered != 0 {
		t.Fatalf("a leftover pushed the episode to another number: %+v", summary)
	}
	got, ok := s.GetMediaItem(items[0].ID)
	if !ok {
		t.Fatal("item lost")
	}
	if got.EpisodeNumber != 2026030201 {
		t.Fatalf("the episode number changed: %d", got.EpisodeNumber)
	}
}

// TestReorganizeIsIdempotentAfterARenumber: an episode that took another
// number is placed under that number. A second run must find it there and
// leave it alone, instead of moving it again.
func TestReorganizeIsIdempotentAfterARenumber(t *testing.T) {
	w, s, downloadDir, items := setupSeriesWorker(t, 1)
	seasonDir := filepath.Join(downloadDir, "Series", "My Show", "Season 2026")
	if err := os.MkdirAll(seasonDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFileW(t, filepath.Join(seasonDir, "foreign.mp4"), "video")
	writeNFO(t, filepath.Join(seasonDir, "foreign.nfo"), 2026, 2026030201, "vidForeign")

	first := runReorganizeNow(t, w, items[0].SourceID, false)
	if first.Failed != 0 || first.Renumbered != 1 {
		t.Fatalf("first run: %+v", first)
	}
	got, _ := s.GetMediaItem(items[0].ID)
	path := got.FilePath

	second := runReorganizeNow(t, w, items[0].SourceID, false)
	if second.Failed != 0 {
		t.Fatalf("second run failed: %+v", second)
	}
	after, _ := s.GetMediaItem(items[0].ID)
	if after.FilePath != path {
		t.Fatalf("the episode moved again: %s became %s", path, after.FilePath)
	}
	if after.EpisodeNumber != got.EpisodeNumber {
		t.Fatalf("the episode number changed again: %d became %d", got.EpisodeNumber, after.EpisodeNumber)
	}
}

// TestReorganizeRewritesAnNFOWithAnotherNumber: an NFO that carries
// another number — written by a media server, or left over from an earlier
// number — is rewritten with the planned one.
func TestReorganizeRewritesAnNFOWithAnotherNumber(t *testing.T) {
	w, s, _, items := setupSeriesWorker(t, 1)
	if summary := runReorganizeNow(t, w, items[0].SourceID, false); summary.Failed != 0 {
		t.Fatalf("first run: %+v", summary)
	}
	got, _ := s.GetMediaItem(items[0].ID)

	// A media server rewrites the NFO with a number of its own.
	writeNFO(t, got.NFOPath, got.SeasonNumber, got.EpisodeNumber+7, "")

	summary := runReorganizeNow(t, w, items[0].SourceID, false)
	if summary.Failed != 0 {
		t.Fatalf("second run: %+v", summary)
	}
	if summary.Repaired != 1 {
		t.Fatalf("the NFO was not rewritten: %+v", summary)
	}
	meta, err := mediaserver.ReadEpisodeMeta(got.NFOPath)
	if err != nil {
		t.Fatal(err)
	}
	if !meta.HasNumbers || meta.Episode != got.EpisodeNumber {
		t.Fatalf("the NFO carries another number: %+v", meta)
	}
}
