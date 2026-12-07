package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestReadLiveItems: the state file is the only source of truth about which
// files belong to a live episode, so it must be read completely and without
// touching the file.
func TestReadLiveItems(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	content := `{
	  "sources": [{"id": "src_1"}],
	  "mediaItems": [
	    {
	      "id": "media_1",
	      "videoId": "vid1",
	      "filePath": "/downloads/Show/ep.mp4",
	      "nfoPath": "/downloads/Show/ep.nfo",
	      "thumbnailPath": "/downloads/Show/ep-thumb.jpg",
	      "seasonKey": "2026",
	      "seasonNumber": 2026,
	      "episodeNumber": 1201
	    },
	    {"id": "media_2", "videoId": "vid2"}
	  ]
	}`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	items, err := readLiveItems(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(items))
	}
	if items[0].NFOPath != "/downloads/Show/ep.nfo" {
		t.Fatalf("NFO path not read: %+v", items[0])
	}
	if items[0].EpisodeNumber != 1201 || items[0].SeasonNumber != 2026 {
		t.Fatalf("episode numbers not read: %+v", items[0])
	}
	if !items[0].HasNumbers {
		t.Fatal("an item with numbers must be marked as having them")
	}
	if items[1].HasNumbers {
		t.Fatal("an item without numbers must not be marked as having them")
	}
}

// TestReadLiveItemsMissingFile: a missing state file is an error, not an
// empty list. Running without the state would quarantine live metadata.
func TestReadLiveItemsMissingFile(t *testing.T) {
	if _, err := readLiveItems(filepath.Join(t.TempDir(), "nope.json")); err == nil {
		t.Fatal("a missing state file must be an error")
	}
}
