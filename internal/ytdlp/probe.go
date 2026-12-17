package ytdlp

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"ytvault/internal/yt"
)

// ProbeInfo carries the metadata needed for series layouts and NFO files.
type ProbeInfo struct {
	ID          string
	Title       string
	Description string
	Channel     string
	UploadDate  string // YYYYMMDD or empty
	Thumbnail   string
	Duration    int // seconds
}

// ProbeVideo fetches a single video's full metadata without downloading
// (--skip-download --print-json). Used to backfill upload_date and
// description for items indexed in flat mode, which carries no upload_date.
func ProbeVideo(videoURL string) (ProbeInfo, error) {
	if err := yt.ValidateYouTubeURL(videoURL); err != nil {
		return ProbeInfo{}, fmt.Errorf("invalid video url: %w", err)
	}
	args := append(baseArgs(),
		"--skip-download",
		"--print-json",
		"--socket-timeout", "30",
		videoURL,
	)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd, cleanup := ytdlpCmd(ctx, args)
	defer cleanup()
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			// The failure is classified like a download failure: a video the
			// account cannot see is not a video that can be downloaded
			// either, and the caller has to be able to tell the two apart
			// (Issue #28).
			//
			// The warnings are left in: the one that says the account
			// cookies are no longer valid is what tells a video the
			// session may not see from a video that is really gone
			// (Issue #84).
			stderr := strings.TrimSpace(string(exitErr.Stderr))
			return ProbeInfo{}, NewError(Classify(stderr), stderr, err)
		}
		return ProbeInfo{}, fmt.Errorf("yt-dlp exec: %w", err)
	}
	var entry probeResult
	if err := json.Unmarshal(out, &entry); err != nil {
		return ProbeInfo{}, fmt.Errorf("parse probe output: %w", err)
	}
	if entry.ID == "" {
		return ProbeInfo{}, fmt.Errorf("probe returned no video id")
	}
	return ProbeInfo{
		ID:          entry.ID,
		Title:       entry.Title,
		Description: entry.Description,
		Channel:     entry.channelName(),
		UploadDate:  entry.RawUploadDate,
		Thumbnail:   entry.Thumbnail,
		Duration:    entry.duration(),
	}, nil
}
