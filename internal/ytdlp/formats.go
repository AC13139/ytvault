package ytdlp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"ytvault/internal/yt"
)

// A video does not always offer the formats a request asked for. A video
// with only video-only streams and no audio-only stream defeats
// "bestvideo+bestaudio" and "best" alike, and yt-dlp answers such a request
// with "Requested format is not available" before it downloads anything.
//
// Listing what the video does have and picking the best of that list is
// the second chance such a video deserves: the download that failed on the
// format goes on with a format that exists.

// errNoFormats says that the format list holds nothing the download path
// can use (Issue #79).
var errNoFormats = errors.New("yt-dlp listed no formats")

// formatInfo is one entry of the "formats" array of yt-dlp's JSON output.
type formatInfo struct {
	FormatID string  `json:"format_id"`
	Ext      string  `json:"ext"`
	VCodec   string  `json:"vcodec"`
	ACodec   string  `json:"acodec"`
	Height   int     `json:"height"`
	FPS      float64 `json:"fps"`
	TBR      float64 `json:"tbr"`
	ABR      float64 `json:"abr"`
	Protocol string  `json:"protocol"`
}

// hasVideo reports whether the format carries a video stream.
func (f formatInfo) hasVideo() bool { return f.VCodec != "" && f.VCodec != "none" }

// hasAudio reports whether the format carries an audio stream.
func (f formatInfo) hasAudio() bool { return f.ACodec != "" && f.ACodec != "none" }

// listFormats returns the formats yt-dlp offers for a video.
//
// The same session and the same player client as the download are used, so
// the list is the list the download was refused from. The pacing of the
// download path is kept: this is one more request to YouTube, and a burst
// of them is what gets a session limited for an hour (Issue #28).
func listFormats(ctx context.Context, videoURL, client string, guest bool) ([]formatInfo, error) {
	if err := yt.ValidateYouTubeURL(videoURL); err != nil {
		return nil, fmt.Errorf("invalid video url: %w", err)
	}
	args := downloadArgs()
	if guest {
		// The list is asked for as a guest, like the download it belongs
		// to: a run that carries the account cookies would talk to
		// YouTube with the very session that was just refused
		// (Issue #90).
		args = withoutCookies(args)
	}
	if client != "" {
		args = append(args, "--extractor-args", "youtube:player_client="+client)
	}
	args = append(args,
		"--no-warnings",
		"--skip-download",
		"-J",
		"--socket-timeout", "30",
		videoURL,
	)
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	out, stderr, err := runYTDLP(ctx, args)
	if err != nil {
		return nil, NewError(Classify(stderr), stderr, err)
	}
	var entry struct {
		Formats []formatInfo `json:"formats"`
		Entries []struct {
			Formats []formatInfo `json:"formats"`
		} `json:"entries"`
	}
	if err := json.Unmarshal([]byte(out), &entry); err != nil {
		return nil, fmt.Errorf("parse format list: %w", err)
	}
	formats := entry.Formats
	// A playlist carries its formats in its entries, not in itself.
	if len(formats) == 0 {
		for _, e := range entry.Entries {
			if len(e.Formats) > 0 {
				formats = e.Formats
				break
			}
		}
	}
	if len(formats) == 0 {
		return nil, errNoFormats
	}
	return formats, nil
}

// formatSelector picks the -f value to retry a download with, from the
// formats a video actually offers.
//
// Separate streams come first: they carry the best quality. A video that
// offers no audio at all is downloaded as the video it has, and a video
// that offers no video is downloaded as the audio it has.
func formatSelector(formats []formatInfo) string {
	var videoOnly, audioOnly, muxed []formatInfo
	for _, f := range formats {
		if f.FormatID == "" || f.Protocol == "mhtml" {
			continue
		}
		switch {
		case f.hasVideo() && f.hasAudio():
			muxed = append(muxed, f)
		case f.hasVideo():
			videoOnly = append(videoOnly, f)
		case f.hasAudio():
			audioOnly = append(audioOnly, f)
		}
	}
	if v, a := bestVideo(videoOnly), bestAudio(audioOnly); v != nil && a != nil {
		return v.FormatID + "+" + a.FormatID
	}
	if m := bestVideo(muxed); m != nil {
		return m.FormatID
	}
	if v := bestVideo(videoOnly); v != nil {
		return v.FormatID
	}
	if a := bestAudio(audioOnly); a != nil {
		return a.FormatID
	}
	return ""
}

// bestVideo returns the best video format of a list.
func bestVideo(formats []formatInfo) *formatInfo {
	var best *formatInfo
	for i := range formats {
		f := &formats[i]
		if best == nil || betterVideo(*f, *best) {
			best = f
		}
	}
	return best
}

// bestAudio returns the best audio format of a list.
func bestAudio(formats []formatInfo) *formatInfo {
	var best *formatInfo
	for i := range formats {
		f := &formats[i]
		if best == nil || betterAudio(*f, *best) {
			best = f
		}
	}
	return best
}

// betterVideo reports whether a is the better video format: mp4 first,
// then the highest resolution, frame rate and bitrate.
//
// mp4 comes first because the download merges into an mp4, and a container
// the merge cannot produce is a file the media server has to make sense of
// later.
func betterVideo(a, b formatInfo) bool {
	if ra, rb := extRank(a.Ext), extRank(b.Ext); ra != rb {
		return ra < rb
	}
	if a.Height != b.Height {
		return a.Height > b.Height
	}
	if a.FPS != b.FPS {
		return a.FPS > b.FPS
	}
	return a.TBR > b.TBR
}

// betterAudio reports whether a is the better audio format: m4a first,
// then the highest bitrate.
func betterAudio(a, b formatInfo) bool {
	if ra, rb := extRank(a.Ext), extRank(b.Ext); ra != rb {
		return ra < rb
	}
	if a.ABR != b.ABR {
		return a.ABR > b.ABR
	}
	return a.TBR > b.TBR
}

// extRank orders the containers: the ones that fit the mp4 the download
// asks for come first, then the ones that are fine as they are.
func extRank(ext string) int {
	switch ext {
	case "mp4", "m4v", "m4a":
		return 0
	case "webm", "mkv":
		return 1
	}
	return 2
}
