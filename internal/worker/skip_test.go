package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ytvault/internal/models"
	"ytvault/internal/store"
	"ytvault/internal/ytdlp"
)

// fakeMembersOnlyYTDLP makes the metadata probe fail the way YouTube answers
// for a video the account cannot see, and records every call.
func fakeMembersOnlyYTDLP(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	script := "#!/bin/sh\n" +
		"{ printf 'CALL'; for a in \"$@\"; do printf '\\t%s' \"$a\"; done; printf '\\n'; } >> \"$FAKE_YTDLP_CALLS\"\n" +
		"case \"$*\" in\n" +
		"  *--print-json*) echo \"ERROR: [youtube] X: Join this channel to get access to members-only content like this video, and other exclusive perks.\" >&2; exit 1;;\n" +
		"esac\n" +
		"echo /downloads/Show/ep.mp4\n"
	if err := os.WriteFile(filepath.Join(dir, "yt-dlp"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_YTDLP_CALLS", calls)
	return calls
}

// TestDownloadSkipsAVideoTheAccountCannotSee: a members-only video will not
// download either, so the probe's answer is enough — yt-dlp must not spend
// minutes retrying it (Issue #28).
func TestDownloadSkipsAVideoTheAccountCannotSee(t *testing.T) {
	callsFile := fakeMembersOnlyYTDLP(t)

	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateConfig(models.Config{Series: &models.SeriesSettings{
		Enabled:           true,
		SeasonGranularity: "year",
		EpisodeNumbering:  "date",
		RootFolder:        "Series",
		WriteNFO:          true,
	}}); err != nil {
		t.Fatal(err)
	}
	w := New(s, t.TempDir())
	src, err := s.CreateCollection("Chan")
	if err != nil {
		t.Fatal(err)
	}
	item, _, err := s.AddVideoToCollection(src.ID, "vid1", "Members only", "https://www.youtube.com/watch?v=vid1", "Chan", 60, nil, false)
	if err != nil {
		t.Fatal(err)
	}

	err = w.runDownload(context.Background(), models.Task{ID: "task_1", EntityID: item.ID})
	if err == nil {
		t.Fatal("the download should have failed")
	}
	kind, ok := ytdlp.KindOf(err)
	if !ok || kind != ytdlp.KindUnavail {
		t.Fatalf("the failure is not \"unavailable\": %v", err)
	}

	// Only the probe ran: the video was never downloaded.
	calls, readErr := os.ReadFile(callsFile)
	if readErr != nil && !os.IsNotExist(readErr) {
		t.Fatal(readErr)
	}
	lines := strings.Count(strings.TrimSpace(string(calls)), "CALL")
	if lines != 1 {
		t.Fatalf("yt-dlp was called %d times, want 1 (the probe only): %s", lines, calls)
	}

	got, ok := s.GetMediaItem(item.ID)
	if !ok {
		t.Fatal("item lost")
	}
	if got.Status != models.MediaItemStatusFailed {
		t.Fatalf("the item is %s, want failed", got.Status)
	}
	if got.ErrorCode != "unavailable" {
		t.Fatalf("the error code is %q, want %q", got.ErrorCode, "unavailable")
	}
}
