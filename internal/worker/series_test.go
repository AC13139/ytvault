package worker

import (
	"os"
	"path/filepath"
	"testing"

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
