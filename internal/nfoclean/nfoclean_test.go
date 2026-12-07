package nfoclean

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeFile creates a file with the given content, making its directory.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

const episodeNFO = `<?xml version="1.0" encoding="utf-8"?>
<episodedetails>
  <title>Some Episode</title>
  <showtitle>Some Show</showtitle>
  <season>1</season>
  <episode>7</episode>
  <plot>A plot the media server wrote.</plot>
  <uniqueid>vid123</uniqueid>
</episodedetails>
`

const episodeNFOWithoutNumbers = `<?xml version="1.0" encoding="utf-8"?>
<episodedetails>
  <title>Some Episode</title>
  <showtitle>Some Show</showtitle>
  <plot>A plot the media server wrote.</plot>
</episodedetails>
`

func TestRunQuarantinesOrphanNFO(t *testing.T) {
	root := t.TempDir()
	quarantine := filepath.Join(t.TempDir(), "q")
	orphan := filepath.Join(root, "Series", "Show", "Season 1", "gone.nfo")
	writeFile(t, orphan, episodeNFO)

	report, err := Run(Options{Root: root, QuarantineDir: quarantine, Apply: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Quarantined) != 1 {
		t.Fatalf("expected 1 quarantined file, got %d: %+v", len(report.Quarantined), report.Quarantined)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("orphan NFO still on disk: %v", err)
	}
	target := filepath.Join(quarantine, filepath.Join("Series", "Show", "Season 1", "gone.nfo"))
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("orphan NFO not in quarantine: %v", err)
	}
	if data, err := os.ReadFile(target); err != nil || !strings.Contains(string(data), "<episode>7</episode>") {
		t.Fatalf("quarantined file lost its content: %v", err)
	}
}

func TestRunKeepsNFOWithVideoNextToIt(t *testing.T) {
	root := t.TempDir()
	quarantine := filepath.Join(t.TempDir(), "q")
	writeFile(t, filepath.Join(root, "Show", "ep.mp4"), "video")
	writeFile(t, filepath.Join(root, "Show", "ep.nfo"), episodeNFO)

	report, err := Run(Options{Root: root, QuarantineDir: quarantine, Apply: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Quarantined) != 0 {
		t.Fatalf("NFO with a video was quarantined: %+v", report.Quarantined)
	}
	if _, err := os.Stat(filepath.Join(root, "Show", "ep.nfo")); err != nil {
		t.Fatalf("NFO with a video was removed: %v", err)
	}
}

func TestRunKeepsNFOWhoseVideoIsInASubdirectory(t *testing.T) {
	root := t.TempDir()
	quarantine := filepath.Join(t.TempDir(), "q")
	writeFile(t, filepath.Join(root, "Show", "Season 1", "ep.mp4"), "video")
	writeFile(t, filepath.Join(root, "Show", "ep.nfo"), episodeNFO)

	report, err := Run(Options{Root: root, QuarantineDir: quarantine, Apply: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Quarantined) != 0 {
		t.Fatalf("NFO whose video is below was quarantined: %+v", report.Quarantined)
	}
}

func TestRunKeepsSeasonAndShowNFOs(t *testing.T) {
	root := t.TempDir()
	quarantine := filepath.Join(t.TempDir(), "q")
	writeFile(t, filepath.Join(root, "Show", "tvshow.nfo"), "<tvshow><title>Show</title></tvshow>")
	writeFile(t, filepath.Join(root, "Show", "season.nfo"), "<season><title>Season</title></season>")

	report, err := Run(Options{Root: root, QuarantineDir: quarantine, Apply: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Quarantined) != 0 {
		t.Fatalf("series-level metadata was quarantined: %+v", report.Quarantined)
	}
	if report.NonEpisode != 2 {
		t.Fatalf("expected 2 non-episode files, got %d", report.NonEpisode)
	}
}

func TestRunQuarantinesOrphanThumbnail(t *testing.T) {
	root := t.TempDir()
	quarantine := filepath.Join(t.TempDir(), "q")
	writeFile(t, filepath.Join(root, "Show", "ep-thumb.jpg"), "jpg")
	writeFile(t, filepath.Join(root, "Show", "ep.nfo"), episodeNFO)

	report, err := Run(Options{Root: root, QuarantineDir: quarantine, Apply: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Quarantined) != 2 {
		t.Fatalf("expected the NFO and its thumbnail quarantined, got %+v", report.Quarantined)
	}
}

func TestRunKeepsNFOTheStatePointsAt(t *testing.T) {
	root := t.TempDir()
	quarantine := filepath.Join(t.TempDir(), "q")
	nfo := filepath.Join(root, "Show", "ep.nfo")
	writeFile(t, nfo, episodeNFO)

	live := []LiveItem{{ID: "item1", VideoID: "vid123", NFOPath: nfo, HasNumbers: true, SeasonNumber: 1, EpisodeNumber: 7}}
	report, err := Run(Options{Root: root, QuarantineDir: quarantine, Apply: true}, live)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Quarantined) != 0 {
		t.Fatalf("NFO the state points at was quarantined: %+v", report.Quarantined)
	}
	if len(report.StateLive) != 1 {
		t.Fatalf("expected the NFO to be reported as state-owned, got %+v", report.StateLive)
	}
}

func TestRunRepairsMissingEpisodeNumber(t *testing.T) {
	root := t.TempDir()
	quarantine := filepath.Join(t.TempDir(), "q")
	nfo := filepath.Join(root, "Show", "ep.nfo")
	writeFile(t, nfo, episodeNFOWithoutNumbers)
	writeFile(t, filepath.Join(root, "Show", "ep.mp4"), "video")

	live := []LiveItem{{ID: "item1", VideoID: "vid123", NFOPath: nfo, HasNumbers: true, SeasonNumber: 2, EpisodeNumber: 33}}
	report, err := Run(Options{Root: root, QuarantineDir: quarantine, Apply: true}, live)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Repaired) != 1 {
		t.Fatalf("expected 1 repaired NFO, got %+v", report.Repaired)
	}
	data, err := os.ReadFile(nfo)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if !strings.Contains(content, "<episode>33</episode>") {
		t.Fatalf("episode number not written: %s", content)
	}
	if !strings.Contains(content, "<season>2</season>") {
		t.Fatalf("season number not written: %s", content)
	}
	// The rest of the media server's file must survive the repair.
	if !strings.Contains(content, "A plot the media server wrote.") {
		t.Fatalf("repair dropped the plot: %s", content)
	}
	if !strings.Contains(content, "<title>Some Episode</title>") {
		t.Fatalf("repair dropped the title: %s", content)
	}
}

func TestRunKeepsUnmanagedNFOWithoutEpisodeNumber(t *testing.T) {
	root := t.TempDir()
	quarantine := filepath.Join(t.TempDir(), "q")
	nfo := filepath.Join(root, "Show", "ep.nfo")
	writeFile(t, nfo, episodeNFOWithoutNumbers)
	writeFile(t, filepath.Join(root, "Show", "ep.mp4"), "video")

	report, err := Run(Options{Root: root, QuarantineDir: quarantine, Apply: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Repaired) != 0 {
		t.Fatalf("an NFO the state cannot vouch for was rewritten: %+v", report.Repaired)
	}
	if len(report.Unmanaged) != 1 {
		t.Fatalf("expected the NFO to be reported as unmanaged, got %+v", report.Unmanaged)
	}
	data, err := os.ReadFile(nfo)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "<episode>") {
		t.Fatalf("an unmanaged NFO was given a number: %s", data)
	}
}

func TestRunReportsWithoutChangingAnything(t *testing.T) {
	root := t.TempDir()
	quarantine := filepath.Join(t.TempDir(), "q")
	orphan := filepath.Join(root, "Show", "gone.nfo")
	writeFile(t, orphan, episodeNFO)

	report, err := Run(Options{Root: root, QuarantineDir: quarantine}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Quarantined) != 1 {
		t.Fatalf("expected the orphan to be reported, got %+v", report.Quarantined)
	}
	if report.Applied {
		t.Fatal("report must not claim to have applied anything")
	}
	if _, err := os.Stat(orphan); err != nil {
		t.Fatalf("report-only run changed the library: %v", err)
	}
	if _, err := os.Stat(quarantine); !os.IsNotExist(err) {
		t.Fatal("report-only run created the quarantine directory")
	}
}

func TestRunSkipsSymlinkedNFO(t *testing.T) {
	root := t.TempDir()
	quarantine := filepath.Join(t.TempDir(), "q")
	outside := filepath.Join(t.TempDir(), "outside.nfo")
	writeFile(t, outside, episodeNFO)
	if err := os.Symlink(outside, filepath.Join(root, "Show", "ep.nfo")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	report, err := Run(Options{Root: root, QuarantineDir: quarantine, Apply: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Quarantined) != 0 {
		t.Fatalf("a symlink was quarantined: %+v", report.Quarantined)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("the file behind the symlink was touched: %v", err)
	}
}

func TestRunIgnoresHiddenDirectories(t *testing.T) {
	root := t.TempDir()
	quarantine := filepath.Join(t.TempDir(), "q")
	writeFile(t, filepath.Join(root, ".ytvault-quarantine", "old.nfo"), episodeNFO)

	report, err := Run(Options{Root: root, QuarantineDir: quarantine, Apply: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Quarantined) != 0 {
		t.Fatalf("a hidden directory was scanned: %+v", report.Quarantined)
	}
}

// TestRunKeepsNFOOfASymlinkedVideo: a library on a merged or pooled volume
// holds its videos as symbolic links. Their NFOs belong to them and must not
// be taken out of the library.
func TestRunKeepsNFOOfASymlinkedVideo(t *testing.T) {
	root := t.TempDir()
	quarantine := filepath.Join(t.TempDir(), "q")
	elsewhere := filepath.Join(t.TempDir(), "ep.mp4")
	writeFile(t, elsewhere, "video")
	if err := os.MkdirAll(filepath.Join(root, "Show"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(root, "Show", "ep.mp4")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	writeFile(t, filepath.Join(root, "Show", "ep.nfo"), episodeNFO)

	report, err := Run(Options{Root: root, QuarantineDir: quarantine, Apply: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Quarantined) != 0 {
		t.Fatalf("the NFO of a symlinked video was quarantined: %+v", report.Quarantined)
	}
}

// TestRunKeepsNFOOfAVideoWithAFormatSuffix: a media server writes
// "video.nfo" for "video.f251.mp4".
func TestRunKeepsNFOOfAVideoWithAFormatSuffix(t *testing.T) {
	root := t.TempDir()
	quarantine := filepath.Join(t.TempDir(), "q")
	writeFile(t, filepath.Join(root, "Show", "video.f251.mp4"), "video")
	writeFile(t, filepath.Join(root, "Show", "video.nfo"), episodeNFO)

	report, err := Run(Options{Root: root, QuarantineDir: quarantine, Apply: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Quarantined) != 0 {
		t.Fatalf("the NFO of a video with a format suffix was quarantined: %+v", report.Quarantined)
	}
}

// TestRepairKeepsTheNumbersThatAreThere: a number the state does not know
// better must not be overwritten.
func TestRepairKeepsTheNumbersThatAreThere(t *testing.T) {
	root := t.TempDir()
	quarantine := filepath.Join(t.TempDir(), "q")
	nfo := filepath.Join(root, "Show", "ep.nfo")
	writeFile(t, nfo, `<?xml version="1.0" encoding="utf-8"?>
<episodedetails>
  <title>Some Episode</title>
  <episode>9</episode>
</episodedetails>
`)
	writeFile(t, filepath.Join(root, "Show", "ep.mp4"), "video")

	live := []LiveItem{{ID: "item1", VideoID: "vid123", NFOPath: nfo, HasNumbers: true, SeasonNumber: 2, EpisodeNumber: 33}}
	report, err := Run(Options{Root: root, QuarantineDir: quarantine, Apply: true}, live)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Repaired) != 1 {
		t.Fatalf("expected 1 repaired NFO, got %+v", report.Repaired)
	}
	data, err := os.ReadFile(nfo)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if !strings.Contains(content, "<episode>9</episode>") {
		t.Fatalf("the episode number that was there was changed: %s", content)
	}
	if !strings.Contains(content, "<season>2</season>") {
		t.Fatalf("the missing season number was not written: %s", content)
	}
}

// TestRepairKeepsOneXMLDeclaration: two declarations make the file invalid.
func TestRepairKeepsOneXMLDeclaration(t *testing.T) {
	root := t.TempDir()
	quarantine := filepath.Join(t.TempDir(), "q")
	nfo := filepath.Join(root, "Show", "ep.nfo")
	writeFile(t, nfo, episodeNFOWithoutNumbers)
	writeFile(t, filepath.Join(root, "Show", "ep.mp4"), "video")

	live := []LiveItem{{ID: "item1", VideoID: "vid123", NFOPath: nfo, HasNumbers: true, SeasonNumber: 2, EpisodeNumber: 33}}
	if _, err := Run(Options{Root: root, QuarantineDir: quarantine, Apply: true}, live); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(nfo)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "<?xml"); n != 1 {
		t.Fatalf("expected one XML declaration, got %d: %s", n, data)
	}
}

// TestRepairKeepsCommentsAndDirectives: the decoder reuses its buffer, so a
// comment that is kept for later can come back garbled.
func TestRepairKeepsCommentsAndDirectives(t *testing.T) {
	root := t.TempDir()
	quarantine := filepath.Join(t.TempDir(), "q")
	nfo := filepath.Join(root, "Show", "ep.nfo")
	writeFile(t, nfo, `<?xml version="1.0" encoding="utf-8"?>
<episodedetails>
  <!-- written by the media server -->
  <title>Some Episode</title>
</episodedetails>
`)
	writeFile(t, filepath.Join(root, "Show", "ep.mp4"), "video")

	live := []LiveItem{{ID: "item1", VideoID: "vid123", NFOPath: nfo, HasNumbers: true, SeasonNumber: 2, EpisodeNumber: 33}}
	if _, err := Run(Options{Root: root, QuarantineDir: quarantine, Apply: true}, live); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(nfo)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "written by the media server") {
		t.Fatalf("the comment was garbled: %s", data)
	}
}

// TestQuarantineNeverOverwrites: the quarantine directory holds the only
// copy of what is in it.
func TestQuarantineNeverOverwrites(t *testing.T) {
	root := t.TempDir()
	quarantine := filepath.Join(t.TempDir(), "q")
	orphan := filepath.Join(root, "Show", "gone.nfo")
	writeFile(t, orphan, episodeNFO)
	existing := filepath.Join(quarantine, "Show", "gone.nfo")
	writeFile(t, existing, "the copy that is already there")

	report, err := Run(Options{Root: root, QuarantineDir: quarantine, Apply: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Errors) != 1 {
		t.Fatalf("expected one error, got %+v", report.Errors)
	}
	if len(report.Quarantined) != 0 {
		t.Fatalf("a file was reported as quarantined although the move failed: %+v", report.Quarantined)
	}
	data, err := os.ReadFile(existing)
	if err != nil || string(data) != "the copy that is already there" {
		t.Fatalf("the copy in the quarantine directory was overwritten: %v %q", err, data)
	}
	if _, err := os.Stat(orphan); err != nil {
		t.Fatalf("the file was moved although the move failed: %v", err)
	}
}

// TestRunDoesNotReadTheQuarantineDirectoryBack: a second run must not move
// the same files again.
func TestRunDoesNotReadTheQuarantineDirectoryBack(t *testing.T) {
	root := t.TempDir()
	quarantine := filepath.Join(root, "quarantine")
	writeFile(t, filepath.Join(quarantine, "Show", "gone.nfo"), episodeNFO)

	report, err := Run(Options{Root: root, QuarantineDir: quarantine, Apply: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Quarantined) != 0 {
		t.Fatalf("the quarantine directory was scanned: %+v", report.Quarantined)
	}
}

// TestRunKeepsNFOWhoseVideoIsInTheParentDirectory: the video may sit above
// the NFO.
func TestRunKeepsNFOWhoseVideoIsInTheParentDirectory(t *testing.T) {
	root := t.TempDir()
	quarantine := filepath.Join(t.TempDir(), "q")
	writeFile(t, filepath.Join(root, "Show", "ep.mp4"), "video")
	writeFile(t, filepath.Join(root, "Show", "Season 1", "ep.nfo"), episodeNFO)

	report, err := Run(Options{Root: root, QuarantineDir: quarantine, Apply: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Quarantined) != 0 {
		t.Fatalf("an NFO whose video is above it was quarantined: %+v", report.Quarantined)
	}
}

// TestRunKeepsNFOWhoseNameDiffersInCase: the library usually lives on a
// case-insensitive volume.
func TestRunKeepsNFOWhoseNameDiffersInCase(t *testing.T) {
	root := t.TempDir()
	quarantine := filepath.Join(t.TempDir(), "q")
	writeFile(t, filepath.Join(root, "Show", "Ep.mp4"), "video")
	writeFile(t, filepath.Join(root, "Show", "ep.nfo"), episodeNFO)

	report, err := Run(Options{Root: root, QuarantineDir: quarantine, Apply: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Quarantined) != 0 {
		t.Fatalf("an NFO that differs only in case was quarantined: %+v", report.Quarantined)
	}
}
