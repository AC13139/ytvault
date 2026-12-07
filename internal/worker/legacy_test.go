package worker

import (
	"os"
	"path/filepath"
	"testing"

	"ytvault/internal/models"
)

// legacySetup builds a store with one source whose videos live in a legacy
// directory, the way a library looks before it was organized.
func legacySetup(t *testing.T) (*Worker, models.Source, string, string) {
	t.Helper()
	w, s, downloadDir, items := setupSeriesWorker(t, 2)
	src, ok := s.GetSource(items[0].SourceID)
	if !ok {
		t.Fatal("source lost")
	}
	legacy := filepath.Join(downloadDir, "legacy-chan")
	return w, src, legacy, downloadDir
}

// TestReorganizeRemovesOrphanSidecarsInLegacyDir: a media server wrote the
// NFO and the thumbnail of a video before ytvault organized the library.
// ytvault never recorded them, so they are not the ones the move cleans up.
// Left behind they are metadata without a video, and the NFO still names the
// episode number the video had back then — which is what makes a media
// server merge two videos into one entry (Issue #21).
func TestReorganizeRemovesOrphanSidecarsInLegacyDir(t *testing.T) {
	w, src, legacy, _ := legacySetup(t)

	// The sidecars a media server wrote: the NFO is named like the video, and
	// there is one with a format suffix, which yt-dlp and media servers write.
	writeFileW(t, filepath.Join(legacy, "old0.nfo"), "<episodedetails><title>T</title><episode>1</episode><season>0</season></episodedetails>")
	writeFileW(t, filepath.Join(legacy, "old0-thumb.jpg"), "thumb")
	writeFileW(t, filepath.Join(legacy, "old1.f251.nfo"), "<episodedetails><title>T</title><episode>2</episode><season>0</season></episodedetails>")
	// A file of the user's own is not a sidecar.
	writeFileW(t, filepath.Join(legacy, "notes.txt"), "keep me")

	runReorganizeNow(t, w, src.ID, false)

	for _, name := range []string{"old0.nfo", "old0-thumb.jpg", "old1.f251.nfo"} {
		if _, err := os.Stat(filepath.Join(legacy, name)); !os.IsNotExist(err) {
			t.Errorf("orphan sidecar %s was left behind: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(legacy, "notes.txt")); err != nil {
		t.Errorf("a file that is not a sidecar was removed: %v", err)
	}
}

// TestReorganizeKeepsSidecarNextToAVideo: a sidecar whose video is still
// there belongs to that video, and is left alone.
func TestReorganizeKeepsSidecarNextToAVideo(t *testing.T) {
	w, s, downloadDir, items := setupSeriesWorker(t, 1)
	src, _ := s.GetSource(items[0].SourceID)
	legacy := filepath.Join(downloadDir, "legacy-chan")

	// A video that stays where it is, with its NFO.
	staying := filepath.Join(legacy, "staying.mp4")
	writeFileW(t, staying, "video")
	writeFileW(t, filepath.Join(legacy, "staying.nfo"), "<episodedetails><title>T</title><episode>9</episode><season>0</season></episodedetails>")

	runReorganizeNow(t, w, src.ID, false)

	if _, err := os.Stat(filepath.Join(legacy, "staying.nfo")); err != nil {
		t.Errorf("the nfo of a video that stayed was removed: %v", err)
	}
	if _, err := os.Stat(staying); err != nil {
		t.Errorf("the video was removed: %v", err)
	}
}

// TestRemoveOrphanSidecarsKeepsLiveMetadata: a sidecar the state records is
// never removed, even when it has no video next to it.
func TestRemoveOrphanSidecarsKeepsLiveMetadata(t *testing.T) {
	w, s, downloadDir, items := setupSeriesWorker(t, 1)
	legacy := filepath.Join(downloadDir, "legacy-chan")
	live := filepath.Join(legacy, "live.nfo")
	writeFileW(t, live, "<episodedetails><title>T</title></episodedetails>")
	orphan := filepath.Join(legacy, "orphan.nfo")
	writeFileW(t, orphan, "<episodedetails><title>T</title></episodedetails>")

	// The state says the first one belongs to an item.
	layout := models.MediaLayout{
		FilePath: filepath.Join(downloadDir, "legacy-chan", "old0.mp4"),
		NFOPath:  live,
	}
	if err := s.UpdateMediaItemLayout(items[0].ID, layout); err != nil {
		t.Fatal(err)
	}

	removed := w.removeOrphanSidecarsIn(legacy, w.liveSidecarPaths())
	if removed != 1 {
		t.Errorf("removed %d, want 1", removed)
	}
	if _, err := os.Stat(live); err != nil {
		t.Errorf("a recorded sidecar was removed: %v", err)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Errorf("the orphan sidecar was not removed: %v", err)
	}
}

// TestRemoveOrphanSidecarsOutsideDownloadDir: nothing outside the download
// directory is ever removed.
func TestRemoveOrphanSidecarsOutsideDownloadDir(t *testing.T) {
	w, _, downloadDir, _ := legacySetup(t)
	outside := filepath.Join(t.TempDir(), "outside.nfo")
	writeFileW(t, outside, "<episodedetails/>")

	removed := w.removeOrphanSidecarsIn(filepath.Dir(outside), nil)
	if removed != 0 {
		t.Errorf("removed %d file(s) outside the download dir", removed)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Errorf("a file outside the download dir was removed: %v", err)
	}
	_ = downloadDir
}

// TestRemoveOrphanSidecarsKeepsTvshowNFO: the series-level tvshow.nfo is not
// an episode sidecar. It must survive the sweep.
func TestRemoveOrphanSidecarsKeepsTvshowNFO(t *testing.T) {
	w, _, downloadDir, _ := legacySetup(t)
	legacy := filepath.Join(downloadDir, "legacy-chan")
	show := filepath.Join(legacy, "tvshow.nfo")
	writeFileW(t, show, "<tvshow><title>Show</title></tvshow>")

	w.removeOrphanSidecarsIn(legacy, nil)

	if _, err := os.Stat(show); err != nil {
		t.Errorf("tvshow.nfo was removed: %v", err)
	}
}

// TestRemoveOrphanSidecarsKeepsSeasonNFO: the season.nfo describes the
// season, not an episode. It has no video next to it, so the sweep would
// have taken it.
func TestRemoveOrphanSidecarsKeepsSeasonNFO(t *testing.T) {
	w, _, downloadDir, _ := legacySetup(t)
	legacy := filepath.Join(downloadDir, "legacy-chan")
	season := filepath.Join(legacy, "season.nfo")
	writeFileW(t, season, "<season><title>Season 2026</title></season>")

	w.removeOrphanSidecarsIn(legacy, nil)

	if _, err := os.Stat(season); err != nil {
		t.Errorf("season.nfo was removed: %v", err)
	}
}

// TestRemoveOrphanSidecarsKeepsSidecarOfAVideoInASubdirectory: a sidecar
// whose video is in a subdirectory still belongs to an episode. The sweep
// must not take it.
func TestRemoveOrphanSidecarsKeepsSidecarOfAVideoInASubdirectory(t *testing.T) {
	w, _, downloadDir, _ := legacySetup(t)
	legacy := filepath.Join(downloadDir, "legacy-chan")
	nested := filepath.Join(legacy, "Season 2026")
	writeFileW(t, filepath.Join(nested, "ep.mp4"), "video")
	nfo := filepath.Join(legacy, "ep.nfo")
	writeFileW(t, nfo, "<episodedetails><title>T</title></episodedetails>")

	w.removeOrphanSidecarsIn(legacy, nil)

	if _, err := os.Stat(nfo); err != nil {
		t.Errorf("the nfo of a video in a subdirectory was removed: %v", err)
	}
}

// TestSidecarBase: the name of the video a sidecar belongs to.
func TestSidecarBase(t *testing.T) {
	cases := map[string]string{
		"ep.nfo":          "ep",
		"ep-thumb.jpg":    "ep",
		"ep.f251.nfo":     "ep.f251",
		"poster.jpg":      "",
		"tvshow.nfo":      "tvshow",
		"notes.txt":       "",
		"ep-thumb.webp":   "",
		"Season 1/ep.nfo": "Season 1/ep",
	}
	for name, want := range cases {
		base, ok := sidecarBase(name)
		if want == "" {
			if ok {
				t.Errorf("%q was taken for a sidecar", name)
			}
			continue
		}
		if !ok || base != want {
			t.Errorf("sidecarBase(%q) = %q, %v; want %q", name, base, ok, want)
		}
	}
}
