package mediaserver

import (
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestEpisodeNFOEscaping: XML special characters in titles must be escaped.
func TestEpisodeNFOEscaping(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ep.nfo")
	err := WriteEpisodeNFO(path, EpisodeNFO{
		Title:     `Weird <Title> & "Quotes" 'here'`,
		ShowTitle: "Show",
		Season:    2026,
		Episode:   2026030201,
		Aired:     "2026-03-02",
		Plot:      "Plot with <tags> & ampersands",
		Runtime:   42,
		Thumb:     "ep-thumb.jpg",
		ID:        "abc123",
	})
	if err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var back EpisodeNFO
	if err := xml.Unmarshal(data, &back); err != nil {
		t.Fatalf("output is not valid XML: %v\n%s", err, data)
	}
	if back.Title != `Weird <Title> & "Quotes" 'here'` {
		t.Errorf("title roundtrip mismatch: %q", back.Title)
	}
	if back.Season != 2026 || back.Episode != 2026030201 || back.Aired != "2026-03-02" {
		t.Errorf("fields mismatch: %+v", back)
	}
}

// TestTVShowNFO: written atomically, parseable, no tmp leftovers.
func TestTVShowNFO(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tvshow.nfo")
	if err := WriteTVShowNFO(path, TVShowNFO{Title: "我的频道 <2026>", ID: "src_1"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var back TVShowNFO
	if err := xml.Unmarshal(data, &back); err != nil {
		t.Fatalf("invalid XML: %v\n%s", err, data)
	}
	if back.Title != "我的频道 <2026>" {
		t.Errorf("title mismatch: %q", back.Title)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings_HasSuffix(e.Name(), ".tmp") {
			t.Errorf("tmp leftover: %s", e.Name())
		}
	}
}

// TestReadEpisodeNumbers: a ytvault episode NFO yields its numbers; the NFO a
// media server rewrites for an entry that has no episode number does not
// (Issue #21).
func TestReadEpisodeNumbers(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.nfo")
	if err := WriteEpisodeNFO(good, EpisodeNFO{Title: "A", ShowTitle: "S", Season: 2026, Episode: 3}); err != nil {
		t.Fatal(err)
	}
	if se, ep, ok, err := ReadEpisodeNumbers(good); err != nil || !ok || se != 2026 || ep != 3 {
		t.Errorf("ytvault nfo: season=%d episode=%d ok=%v err=%v", se, ep, ok, err)
	}

	unusable := map[string]string{
		"no episode tag": "<episodedetails><title>A</title><season>2026</season></episodedetails>",
		"episode zero":   "<episodedetails><season>2026</season><episode>0</episode></episodedetails>",
		"malformed xml":  "<episodedetails><title>A</title>",
	}
	for name, body := range unusable {
		path := filepath.Join(dir, "case.nfo")
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, ok, err := ReadEpisodeNumbers(path); err != nil || ok {
			t.Errorf("%s: ok=%v err=%v, want unusable without error", name, ok, err)
		}
	}
	if _, _, ok, err := ReadEpisodeNumbers(filepath.Join(dir, "missing.nfo")); err == nil || ok {
		t.Errorf("missing file: ok=%v err=%v, want error", ok, err)
	}
}

// TestAuditSeriesDir: the read-only audit reports duplicate (season, episode)
// pairs, NFOs without a usable episode number, and NFOs with no sibling
// video. A series root nested inside the audited directory is not ours and is
// skipped.
func TestAuditSeriesDir(t *testing.T) {
	root := t.TempDir()
	season := filepath.Join(root, "Season 2026")
	writeFile(t, filepath.Join(root, "tvshow.nfo"), "<tvshow><title>Show</title></tvshow>")
	// Healthy episode.
	writeFile(t, filepath.Join(season, "ok.mp4"), "v")
	writeFile(t, filepath.Join(season, "ok.nfo"), nfoBody(2026, 1))
	// Duplicate: two NFOs claim the same episode.
	for _, name := range []string{"dup-a", "dup-b"} {
		writeFile(t, filepath.Join(season, name+".mp4"), "v")
		writeFile(t, filepath.Join(season, name+".nfo"), nfoBody(2026, 2))
	}
	// Rewritten by a media server: no episode number.
	writeFile(t, filepath.Join(season, "bare.mp4"), "v")
	writeFile(t, filepath.Join(season, "bare.nfo"), "<episodedetails><title>Bare</title><year>2026</year></episodedetails>")
	// Truncated: an episode NFO whose number is missing.
	writeFile(t, filepath.Join(season, "cut.mp4"), "v")
	writeFile(t, filepath.Join(season, "cut.nfo"), "<episodedetails><title>Cut</title>")
	// Not XML at all: a media server cannot read it either.
	writeFile(t, filepath.Join(season, "garbled.mp4"), "v")
	writeFile(t, filepath.Join(season, "garbled.nfo"), "\xff\xfe<\x00e\x00p\x00")
	// Orphan: NFO without a video.
	writeFile(t, filepath.Join(season, "ghost.nfo"), nfoBody(2026, 3))
	// Not episode metadata: ignored.
	writeFile(t, filepath.Join(season, "season.nfo"), "<season><title>Season</title></season>")

	// A different series living below the audited root.
	writeFile(t, filepath.Join(root, "Other Show", "tvshow.nfo"), "<tvshow/>")
	writeFile(t, filepath.Join(root, "Other Show", "Season 1", "ghost.nfo"), nfoBody(1, 1))

	rep, err := AuditSeriesDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Duplicates) != 1 {
		t.Errorf("duplicates = %v, want one S2026E2 pair", rep.Duplicates)
	}
	wantMissing := []string{
		filepath.Join("Season 2026", "bare.nfo") + " has no episode number",
		filepath.Join("Season 2026", "cut.nfo") + " has no episode number",
	}
	if len(rep.MissingNumbers) != len(wantMissing) {
		t.Errorf("missing numbers = %v, want %v", rep.MissingNumbers, wantMissing)
	} else {
		for i := range wantMissing {
			if rep.MissingNumbers[i] != wantMissing[i] {
				t.Errorf("missing numbers[%d] = %q, want %q", i, rep.MissingNumbers[i], wantMissing[i])
			}
		}
	}
	// A file that is not readable XML at all is reported as unreadable, not
	// as an NFO without a number: a media server cannot read it either.
	wantUnreadable := filepath.Join("Season 2026", "garbled.nfo") + " is not readable XML"
	if len(rep.Unreadable) != 1 || rep.Unreadable[0] != wantUnreadable {
		t.Errorf("unreadable = %q, want only %q", rep.Unreadable, wantUnreadable)
	}
	wantOrphan := filepath.Join("Season 2026", "ghost.nfo") + " has no video"
	if len(rep.Orphans) != 1 || rep.Orphans[0] != wantOrphan {
		t.Errorf("orphans = %v, want only %q", rep.Orphans, wantOrphan)
	}

	if _, err := AuditSeriesDir(filepath.Join(root, "missing")); err == nil {
		t.Error("a missing series directory must report an error")
	}
}

// TestAuditSeriesDirSymlinkLoop: a symlink pointing at an ancestor must not
// make the audit recurse forever.
func TestAuditSeriesDirSymlinkLoop(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "tvshow.nfo"), "<tvshow/>")
	season := filepath.Join(root, "Season 2026")
	writeFile(t, filepath.Join(season, "a.mp4"), "v")
	writeFile(t, filepath.Join(season, "a.nfo"), nfoBody(2026, 1))
	if err := os.Symlink(root, filepath.Join(season, "loop")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := AuditSeriesDir(root); err != nil {
			t.Errorf("audit: %v", err)
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("audit did not finish: symlink loop")
	}
}

func nfoBody(season, episode int) string {
	return fmt.Sprintf("<episodedetails><title>T</title><season>%d</season><episode>%d</episode></episodedetails>", season, episode)
}

func strings_HasSuffix(s, suf string) bool {
	return len(s) >= len(suf) && s[len(s)-len(suf):] == suf
}
