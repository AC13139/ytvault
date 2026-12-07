package mediaserver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeAuditFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestAuditDoesNotReportASidecarWithAVideoBelow: a sidecar whose video is in
// a subdirectory still belongs to an episode. The sidecar sweep keeps it, so
// the audit must not report it as an orphan: the report is read as a list of
// files to delete (Issue #21).
func TestAuditDoesNotReportASidecarWithAVideoBelow(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "Season 2026")
	writeAuditFile(t, filepath.Join(nested, "ep.mp4"), "video")
	writeAuditFile(t, filepath.Join(root, "ep.nfo"),
		"<episodedetails><title>Ep</title><season>2026</season><episode>1</episode></episodedetails>")

	report, err := AuditSeriesDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Orphans) != 0 {
		t.Fatalf("the sidecar of a video below was reported as an orphan: %v", report.Orphans)
	}
}

// TestAuditReportsASidecarWithoutAVideo: a sidecar with no video anywhere
// below it is an orphan and must be reported.
func TestAuditReportsASidecarWithoutAVideo(t *testing.T) {
	root := t.TempDir()
	writeAuditFile(t, filepath.Join(root, "ep.nfo"),
		"<episodedetails><title>Ep</title><season>2026</season><episode>1</episode></episodedetails>")

	report, err := AuditSeriesDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Orphans) != 1 {
		t.Fatalf("the orphan was not reported: %+v", report)
	}
}

// TestAuditKeepsSeasonAndShowNFOsOutOfTheFindings: they are not episode
// metadata, so they are neither orphans nor duplicates.
func TestAuditKeepsSeasonAndShowNFOsOutOfTheFindings(t *testing.T) {
	root := t.TempDir()
	writeAuditFile(t, filepath.Join(root, "tvshow.nfo"), "<tvshow><title>Show</title></tvshow>")
	writeAuditFile(t, filepath.Join(root, "season.nfo"), "<season><title>Season</title></season>")

	report, err := AuditSeriesDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Orphans) != 0 || len(report.Duplicates) != 0 {
		t.Fatalf("series metadata was reported: %+v", report)
	}
}

// TestAuditReportsDuplicateNumbers: two NFOs that claim the same (season,
// episode) are what a media server merges into one entry with two versions.
func TestAuditReportsDuplicateNumbers(t *testing.T) {
	root := t.TempDir()
	writeAuditFile(t, filepath.Join(root, "a.nfo"),
		"<episodedetails><title>A</title><season>2026</season><episode>1</episode></episodedetails>")
	writeAuditFile(t, filepath.Join(root, "b.nfo"),
		"<episodedetails><title>B</title><season>2026</season><episode>1</episode></episodedetails>")

	report, err := AuditSeriesDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Duplicates) != 1 || !strings.Contains(report.Duplicates[0], "S2026E1") {
		t.Fatalf("the duplicate was not reported: %+v", report)
	}
}
