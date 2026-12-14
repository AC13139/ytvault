package worker

import (
	"os"
	"path/filepath"
	"testing"

	"ytvault/internal/models"
	"ytvault/internal/store"
)

// TestRemoveMediaFilesRemovesTheSidecars: an NFO without its video is a
// ghost episode a media server still lists (Issue #21).
func TestRemoveMediaFilesRemovesTheSidecars(t *testing.T) {
	downloadDir := t.TempDir()
	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := New(s, downloadDir)

	video := filepath.Join(downloadDir, "Show", "ep.mp4")
	nfo := filepath.Join(downloadDir, "Show", "ep.nfo")
	thumb := filepath.Join(downloadDir, "Show", "ep-thumb.jpg")
	for _, p := range []string{video, nfo, thumb} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	w.RemoveMediaFiles(models.MediaItem{ID: "m1", FilePath: video, NFOPath: nfo, ThumbnailPath: thumb})

	for _, p := range []string{video, nfo, thumb} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s was not removed: %v", p, err)
		}
	}
}

// TestRemoveMediaFilesLeavesFilesOutsideTheLibrary: only the sidecars that
// lie inside the download directory are removed.
func TestRemoveMediaFilesLeavesFilesOutsideTheLibrary(t *testing.T) {
	downloadDir := t.TempDir()
	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := New(s, downloadDir)

	outside := filepath.Join(t.TempDir(), "ep.nfo")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	w.RemoveMediaFiles(models.MediaItem{ID: "m1", NFOPath: outside})

	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("a file outside the library was removed: %v", err)
	}
}

// TestRemoveMediaFilesKeepsAFileThatIsNotASidecar: a recorded path is only
// removed when it really is the sidecar it claims to be.
func TestRemoveMediaFilesKeepsAFileThatIsNotASidecar(t *testing.T) {
	downloadDir := t.TempDir()
	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := New(s, downloadDir)

	video := filepath.Join(downloadDir, "Show", "ep.mp4")
	if err := os.MkdirAll(filepath.Dir(video), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(video, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	// The state records the video as if it were an NFO. It is not one.
	w.RemoveMediaFiles(models.MediaItem{ID: "m1", NFOPath: video})

	if _, err := os.Stat(video); err != nil {
		t.Fatalf("a video was removed because a path claimed to be an NFO: %v", err)
	}
}

// TestEnsureSeriesDirIsFrozen: a source that is deleted must not let
// another source take over its directory. Two sets of episodes in one
// season directory would carry the same numbers, and a media server
// merges them into one entry with two versions (Issue #21).
func TestEnsureSeriesDirIsFrozen(t *testing.T) {
	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := New(s, t.TempDir())

	first, err := s.CreateCollection("My Show")
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.CreateCollection("My Show")
	if err != nil {
		t.Fatal(err)
	}

	firstDir := w.ensureSeriesDir(first, "My Show")
	secondDir := w.ensureSeriesDir(second, "My Show")
	if firstDir == secondDir {
		t.Fatalf("two sources of the same name got the same directory: %q", firstDir)
	}

	// The first source is deleted. The second one keeps its directory.
	if err := s.DeleteSource(first.ID); err != nil {
		t.Fatal(err)
	}
	refreshed, ok := s.GetSource(second.ID)
	if !ok {
		t.Fatal("the second source vanished")
	}
	if got := w.ensureSeriesDir(refreshed, "My Show"); got != secondDir {
		t.Fatalf("the frozen directory changed: %q became %q", secondDir, got)
	}
	if got := w.ResolveSeriesDir(refreshed, "My Show"); got != secondDir {
		t.Fatalf("the frozen directory is not used for the preview: %q", got)
	}
}

// TestEnsureSeriesDirKeepsANameFrozenElsewhere: a path that froze the name
// first owns it. A second path must not freeze it again under a name that
// the sources of the moment suggest.
func TestEnsureSeriesDirKeepsANameFrozenElsewhere(t *testing.T) {
	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := New(s, t.TempDir())

	src, err := s.CreateCollection("My Show")
	if err != nil {
		t.Fatal(err)
	}
	// The name is frozen by another path.
	if err := s.UpdateSourceSeriesDir(src.ID, "My Show [frozen]"); err != nil {
		t.Fatal(err)
	}
	// A caller that still holds the old source, without the frozen name.
	stale, _ := s.GetSource(src.ID)
	stale.SeriesDir = ""

	if got := w.ensureSeriesDir(stale, "My Show"); got != "My Show [frozen]" {
		t.Fatalf("the frozen name was replaced: %q", got)
	}
}

// TestVideoPartialsFindsOnlyTheFilesOfOneVideo: the partial files of a
// video are told apart from the files of another one, and the file of the
// finished download is not one of them (Issue #64).
func TestVideoPartialsFindsOnlyTheFilesOfOneVideo(t *testing.T) {
	w, _ := newTestWorker(t)
	dir := filepath.Join(w.downloadDir, "Chan")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]int{
		"One [vid1].mp4.part": 100,
		"One [vid1].mp4.ytdl": 10,
		"Two [vid2].mp4.part": 200,
		"One [vid1].mp4":      1000,
	}
	for name, size := range files {
		if err := os.WriteFile(filepath.Join(dir, name), make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	payload, _ := w.scanPartials().ofVideo("vid1")
	if got := legacyPartialBytes(payload); got != 100 {
		t.Fatalf("the payload of vid1 is %d bytes, want 100", got)
	}

	w.removeVideoPartials("vid1")

	for _, name := range []string{"One [vid1].mp4.part", "One [vid1].mp4.ytdl"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s was not removed: %v", name, err)
		}
	}
	for _, name := range []string{"Two [vid2].mp4.part", "One [vid1].mp4"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s was removed: %v", name, err)
		}
	}
}

// TestStagingBytesIgnoresWhatIsNotPayload: the resume information and the
// file of the previous version of an episode are not part of the download
// (Issue #64).
func TestStagingBytesIgnoresWhatIsNotPayload(t *testing.T) {
	dir := t.TempDir()
	for name, size := range map[string]int{
		"abc.mp4.part": 512,
		"abc.mp4.ytdl": 64,
		"previous.mp4": 4096,
		"abc.mp4":      2048,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := stagingBytes(dir); got != 512+2048 {
		t.Fatalf("the staging dir holds %d bytes, want %d", got, 512+2048)
	}

	// An empty staging dir holds nothing that can be continued.
	if got := stagingBytes(filepath.Join(dir, "missing")); got != 0 {
		t.Fatalf("a missing staging dir holds %d bytes, want 0", got)
	}
}
