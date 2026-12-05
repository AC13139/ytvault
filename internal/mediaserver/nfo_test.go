package mediaserver

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"testing"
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

func strings_HasSuffix(s, suf string) bool {
	return len(s) >= len(suf) && s[len(s)-len(suf):] == suf
}
