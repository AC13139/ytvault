package worker

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"ytvault/internal/mediaserver"
	"ytvault/internal/models"
)

// TestMoveOwnFileAside: a re-download puts the new file at the path the
// old one has. The old file is moved out of the way so the new one can take
// its place — the video is never silently replaced.
func TestMoveOwnFileAside(t *testing.T) {
	root := t.TempDir()
	staging := filepath.Join(root, ".staging", "task_1")
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	target := mediaserver.Episode{VideoPath: filepath.Join(root, "Show", "ep.mp4")}
	if err := os.MkdirAll(filepath.Dir(target.VideoPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target.VideoPath, []byte("THE OLD VIDEO"), 0o644); err != nil {
		t.Fatal(err)
	}

	item := models.MediaItem{ID: "m1", FilePath: target.VideoPath}
	aside, err := moveOwnFileAside(item, target, staging)
	if err != nil {
		t.Fatal(err)
	}
	if aside == "" {
		t.Fatal("the file at the planned path was not moved aside")
	}
	if _, err := os.Stat(target.VideoPath); !os.IsNotExist(err) {
		t.Fatalf("the planned path is still occupied: %v", err)
	}
	data, err := os.ReadFile(aside)
	if err != nil || string(data) != "THE OLD VIDEO" {
		t.Fatalf("the old video was lost: %v %q", err, data)
	}
}

// TestMoveOwnFileAsideLeavesOtherFiles: only the item's own file at the
// planned path is moved aside.
func TestMoveOwnFileAsideLeavesOtherFiles(t *testing.T) {
	root := t.TempDir()
	staging := filepath.Join(root, ".staging")
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	target := mediaserver.Episode{VideoPath: filepath.Join(root, "Show", "ep.mp4")}

	// An item that has no file yet.
	aside, err := moveOwnFileAside(models.MediaItem{ID: "m1"}, target, staging)
	if err != nil {
		t.Fatal(err)
	}
	if aside != "" {
		t.Fatalf("nothing should have been moved, got %q", aside)
	}

	// An item whose file is somewhere else.
	elsewhere := filepath.Join(root, "Show", "other.mp4")
	if err := os.MkdirAll(filepath.Dir(elsewhere), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(elsewhere, []byte("VIDEO"), 0o644); err != nil {
		t.Fatal(err)
	}
	aside, err = moveOwnFileAside(models.MediaItem{ID: "m1", FilePath: elsewhere}, target, staging)
	if err != nil {
		t.Fatal(err)
	}
	if aside != "" {
		t.Fatalf("a file that is not at the planned path was moved: %q", aside)
	}
	if _, err := os.Stat(elsewhere); err != nil {
		t.Fatalf("the file was moved: %v", err)
	}
}

// fakeCutOffYTDLP puts a yt-dlp at the front of PATH that writes a partial
// file into the output dir and then fails, the way a transfer that is cut
// off does (Issue #64).
func fakeCutOffYTDLP(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"out=''\n" +
		"prev=''\n" +
		"for a in \"$@\"; do\n" +
		"  if [ \"$prev\" = '-o' ]; then out=\"$a\"; fi\n" +
		"  prev=\"$a\"\n" +
		"done\n" +
		"if [ -n \"$out\" ]; then printf 'the bytes that arrived' > \"$out.part\"; fi\n" +
		"echo 'ERROR: unable to download video data: <urlopen error timed out>' >&2\n" +
		"exit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "yt-dlp"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// TestSeriesDownloadKeepsTheStagingDirWhenTheTransferIsCutOff: the bytes a
// cut off transfer fetched stay in the staging dir, so that the next
// attempt continues from them instead of fetching them again (Issue #64).
func TestSeriesDownloadKeepsTheStagingDirWhenTheTransferIsCutOff(t *testing.T) {
	fakeCutOffYTDLP(t)

	w, s := newTestWorker(t)
	if err := s.UpdateConfig(models.Config{
		MaxConcurrent:           1,
		DownloadIntervalSeconds: 1,
		Series: &models.SeriesSettings{
			Enabled:           true,
			RootFolder:        "Series",
			SeasonGranularity: "year",
			EpisodeNumbering:  "date",
			WriteNFO:          false,
			WriteThumbnails:   false,
			EpisodeFileFormat: models.DefaultEpisodeFileFormat,
		},
	}); err != nil {
		t.Fatal(err)
	}
	src, err := s.CreateCollection("Chan")
	if err != nil {
		t.Fatal(err)
	}
	item, _, err := s.AddVideoToCollection(src.ID, "vid1", "One", "https://www.youtube.com/watch?v=vid1", "Chan", 60, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateDownloadTask(item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.StartTask(task.ID); err != nil {
		t.Fatal(err)
	}

	// The task is queued again to continue from what it fetched.
	continued := false
	for i := 0; i < 300; i++ {
		got, ok := s.GetTask(task.ID)
		if ok && got.Status == models.TaskStatusQueued && got.ResumeAttempts >= 1 {
			continued = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !continued {
		got, _ := s.GetTask(task.ID)
		t.Fatalf("the task was not queued again to continue: %+v", got)
	}

	// The bytes are still there.
	staging := stagingDir(w.downloadDir, task.ID)
	if got := stagingBytes(staging); got == 0 {
		t.Fatal("the partial download was thrown away")
	}
	// And the task says so, so that the view can offer the resume
	// without walking the media directory.
	got, _ := s.GetTask(task.ID)
	if got.PartialBytes == 0 {
		t.Fatal("the task does not record the bytes it can be continued from")
	}

	waitForTaskStop(t, w, s, task.ID)
}
