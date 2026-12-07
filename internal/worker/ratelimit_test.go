package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ytvault/internal/models"
	"ytvault/internal/store"
)

// fakeRateLimitedYTDLP puts a yt-dlp at the front of PATH that always fails
// the way a rate-limited session does, and records how often it was called.
func fakeRateLimitedYTDLP(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "calls")
	script := "#!/bin/sh\n" +
		"printf 'CALL\\n' >> \"$FAKE_YTDLP_CALLS\"\n" +
		"echo \"ERROR: [youtube] X: Video unavailable. This content isn't available, try again later.\" >&2\n" +
		"echo \"The current session has been rate-limited by YouTube for up to an hour.\" >&2\n" +
		"exit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "yt-dlp"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_YTDLP_CALLS", argsFile)
	return argsFile
}

// ytDLPCalls counts how often the fake yt-dlp was called.
func ytDLPCalls(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	return strings.Count(string(data), "CALL")
}

// TestRateLimitStopsTheQueue: after YouTube limits the session, the next
// download must not talk to YouTube at all. Hammering a limited session only
// extends the block (Issue #28).
func TestRateLimitStopsTheQueue(t *testing.T) {
	callsFile := fakeRateLimitedYTDLP(t)

	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	downloadDir := t.TempDir()
	w := New(s, downloadDir)
	src, err := s.CreateCollection("Chan")
	if err != nil {
		t.Fatal(err)
	}
	first, _, err := s.AddVideoToCollection(src.ID, "vid1", "One", "https://www.youtube.com/watch?v=one", "Chan", 60, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := s.AddVideoToCollection(src.ID, "vid2", "Two", "https://www.youtube.com/watch?v=two", "Chan", 60, nil, false)
	if err != nil {
		t.Fatal(err)
	}

	// The first download hits the rate limit.
	err = w.runDownload(context.Background(), models.Task{ID: "task_1", EntityID: first.ID})
	if err == nil {
		t.Fatal("the download should have failed")
	}
	if !isRateLimited(err) {
		t.Fatalf("the failure is not a rate limit: %v", err)
	}
	if calls := ytDLPCalls(t, callsFile); calls != 1 {
		t.Fatalf("yt-dlp was called %d times, want 1", calls)
	}

	// The second one must not reach YouTube at all.
	err = w.runDownload(context.Background(), models.Task{ID: "task_2", EntityID: second.ID})
	if err == nil {
		t.Fatal("the download should have failed")
	}
	if !isRateLimited(err) {
		t.Fatalf("the failure is not a rate limit: %v", err)
	}
	if calls := ytDLPCalls(t, callsFile); calls != 1 {
		t.Fatalf("yt-dlp was called %d times, want 1: the queue kept talking to a limited session", calls)
	}
	if !strings.Contains(err.Error(), "队列已暂停") {
		t.Fatalf("the failure does not say the queue is paused: %v", err)
	}
}

// TestRateLimitPauseEnds: the pause is over when the session has cooled
// down.
func TestRateLimitPauseEnds(t *testing.T) {
	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := New(s, t.TempDir())

	if _, paused := w.rateLimitPause(); paused {
		t.Fatal("a fresh worker is not paused")
	}
	w.noteRateLimit()
	until, paused := w.rateLimitPause()
	if !paused {
		t.Fatal("the worker should be paused after a rate limit")
	}
	if !until.After(time.Now()) {
		t.Fatalf("the pause is already over: %s", until)
	}
	// A pause that has passed does not hold the queue.
	w.mu.Lock()
	w.rateLimitUntil = time.Now().Add(-time.Second)
	w.mu.Unlock()
	if _, paused := w.rateLimitPause(); paused {
		t.Fatal("a pause that has passed still holds the queue")
	}
}

// TestRateLimitCooldownGrows: a session that is limited again waits longer.
func TestRateLimitCooldownGrows(t *testing.T) {
	s, err := store.New(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	w := New(s, t.TempDir())

	w.noteRateLimit()
	first, _ := w.rateLimitPause()
	w.noteRateLimit()
	second, _ := w.rateLimitPause()
	if !second.After(first) {
		t.Fatalf("the pause did not grow: %s then %s", first, second)
	}
}
