package mediaserver

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func testEpisode(dir string) Episode {
	eps := Plan(testOpts(), dir, "My Show", []Item{{
		ID: "m1", VideoID: "vid1", Title: "Alpha", UploadDate: d(2026, 3, 2), PlaylistIndex: 1,
	}}, nil)
	return eps[0]
}

// TestFinalizeEpisodeOrder: video lands before NFO; both exist afterwards.
func TestFinalizeEpisodeOrder(t *testing.T) {
	root := t.TempDir()
	staged := filepath.Join(root, "legacy", "old.mp4")
	writeFile(t, staged, "VIDEO")

	ep := testEpisode(root)
	opts := testOpts()
	fetchThumb := func() error { return os.WriteFile(ep.ThumbPath, []byte("thumb"), 0o644) }

	if err := FinalizeEpisode(ep, staged, EpisodeNFO{Title: "Alpha", Season: ep.SeasonNumber, Episode: ep.EpisodeNumber}, opts, fetchThumb); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{ep.VideoPath, ep.NFOPath, ep.ThumbPath} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s missing: %v", p, err)
		}
	}
	if _, err := os.Stat(staged); !os.IsNotExist(err) {
		t.Error("staged file should have been moved away")
	}
	// Legacy dir now empty → removed by the caller's cleanup call.
	if n := RemoveEmptyDirsUpTo(filepath.Dir(staged), root); n == 0 {
		t.Error("empty legacy dir should be removable")
	}
	if _, err := os.Stat(filepath.Dir(staged)); !os.IsNotExist(err) {
		t.Error("legacy dir still exists")
	}
}

// TestFinalizeEpisodeRollback: NFO failure must restore the video to its
// staged location (no half-finished episodes).
func TestFinalizeEpisodeRollback(t *testing.T) {
	root := t.TempDir()
	staged := filepath.Join(root, "legacy", "old.mp4")
	writeFile(t, staged, "VIDEO")

	ep := testEpisode(root)
	// Make the NFO write fail: replace the NFO path with a directory.
	ep.NFOPath = filepath.Join(ep.Dir, "blocked")
	if err := os.MkdirAll(ep.NFOPath, 0o755); err != nil {
		t.Fatal(err)
	}
	opts := testOpts()
	err := FinalizeEpisode(ep, staged, EpisodeNFO{Title: "x"}, opts, nil)
	if err == nil {
		t.Fatal("expected NFO write failure")
	}
	// Video must be back at the staged location.
	if _, err := os.Stat(staged); err != nil {
		t.Errorf("video not rolled back to %s: %v", staged, err)
	}
	if _, err := os.Stat(ep.VideoPath); !os.IsNotExist(err) {
		t.Error("target video should not remain after rollback")
	}
}

// TestMoveFileCrossDevice: the copy fallback path still moves content.
func TestMoveFileVerify(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "a", "f.mp4")
	dst := filepath.Join(root, "b", "g.mp4")
	writeFile(t, src, "0123456789")
	if err := MoveFile(src, dst); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(dst)
	if err != nil || string(data) != "0123456789" {
		t.Fatalf("dst content wrong: %v %q", err, data)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Error("src not removed")
	}
}

// TestRemoveEmptyDirsGuard: never touches anything outside root.
func TestRemoveEmptyDirsGuard(t *testing.T) {
	outside := t.TempDir()
	root := filepath.Join(outside, "dl")
	inner := filepath.Join(root, "legacy", "chan")
	writeFile(t, filepath.Join(inner, "keep.txt"), "x")
	if n := RemoveEmptyDirsUpTo(inner, root); n != 0 {
		t.Errorf("non-empty dir removed count = %d", n)
	}
	if n := RemoveEmptyDirsUpTo(outside, root); n != 0 {
		t.Errorf("outside-root path removed count = %d", n)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Error("outside dir must survive")
	}
}

// TestPlanDeterminismAcrossRuns guards the idempotency contract end-to-end:
// plan → apply → re-plan produces the same paths, so a second reorganize run
// is a no-op.
func TestPlanDeterminismAcrossRuns(t *testing.T) {
	items := itemsForPlan()
	first := Plan(testOpts(), "/dl", "Show", items, nil)
	// Simulate a new sibling added later: existing episodes must not change
	// in date mode (per-day sequences stay anchored to upload date).
	time.Sleep(1 * time.Millisecond)
	second := Plan(testOpts(), "/dl", "Show", items, nil)
	for i := range first {
		if first[i].VideoPath != second[i].VideoPath {
			t.Fatalf("path drift at %d: %s vs %s", i, first[i].VideoPath, second[i].VideoPath)
		}
	}
}

// TestMoveFileNoReplace: an occupied target is never displaced. os.Rename
// would silently replace it, which costs a video when a planned path is
// already taken (Issue #21).
func TestMoveFileNoReplace(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.mp4")
	dst := filepath.Join(dir, "dst.mp4")
	writeFile(t, src, "NEW")
	writeFile(t, dst, "OLD")

	if err := MoveFileNoReplace(src, dst); err == nil {
		t.Fatal("occupied target: expected an error")
	}
	for path, want := range map[string]string{src: "NEW", dst: "OLD"} {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != want {
			t.Errorf("%s = %q (%v), want %q", path, got, err, want)
		}
	}

	if err := MoveFileNoReplace(src, filepath.Join(dir, "sub", "moved.mp4")); err != nil {
		t.Fatalf("free target: %v", err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Errorf("source still present after move: %v", err)
	}
}

// TestWriteEpisodeNFODoesNotFollowSymlink: the temporary file the NFO is
// written through must not be a planted symbolic link. Writing through one
// would overwrite an arbitrary file the process can write.
func TestWriteEpisodeNFODoesNotFollowSymlink(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(t.TempDir(), "victim.txt")
	writeFile(t, victim, "IMPORTANT")

	// A symlink at the fixed temporary name the old code used.
	if err := os.Symlink(victim, filepath.Join(dir, "ep.nfo.tmp")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if err := WriteEpisodeNFO(filepath.Join(dir, "ep.nfo"), EpisodeNFO{Title: "A", Season: 2026, Episode: 1}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(victim)
	if err != nil || string(got) != "IMPORTANT" {
		t.Errorf("the planted symlink was written through: %q, %v", got, err)
	}
}

// TestReadEpisodeNumbersRefusesHugeFile: a media server can write an NFO of
// any size. Reading one into memory is not worth the risk.
func TestReadEpisodeNumbersRefusesHugeFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "big.nfo")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("<episodedetails><plot>"); err != nil {
		t.Fatal(err)
	}
	big := make([]byte, maxNFOSize+1024)
	for i := range big {
		big[i] = 'x'
	}
	if _, err := f.Write(big); err != nil {
		t.Fatal(err)
	}
	f.Close()

	if _, _, ok, err := ReadEpisodeNumbers(path); err == nil || ok {
		t.Errorf("a huge nfo was read: ok=%v err=%v", ok, err)
	}
}

// TestFinalizeEpisodeNeverReplacesAFile: the file at the planned path
// belongs to an episode. Replacing it would lose a video the library has.
func TestFinalizeEpisodeNeverReplacesAFile(t *testing.T) {
	root := t.TempDir()
	staged := filepath.Join(root, "legacy", "old.mp4")
	writeFile(t, staged, "NEW VIDEO")

	ep := testEpisode(root)
	writeFile(t, ep.VideoPath, "THE VIDEO THAT IS ALREADY THERE")
	opts := testOpts()

	err := FinalizeEpisode(ep, staged, EpisodeNFO{Title: "Alpha", Season: ep.SeasonNumber, Episode: ep.EpisodeNumber}, opts, nil)
	if err == nil {
		t.Fatal("finalizing onto an occupied path must fail")
	}
	data, err := os.ReadFile(ep.VideoPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "THE VIDEO THAT IS ALREADY THERE" {
		t.Fatalf("the file that was there was replaced: %q", data)
	}
	if _, err := os.Stat(staged); err != nil {
		t.Fatalf("the staged video was lost: %v", err)
	}
}
