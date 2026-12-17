// Package ytdlp wraps the yt-dlp CLI for indexing and downloading YouTube content.
package ytdlp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"ytvault/internal/yt"
)

// cookiesPath returns the cookies file path from YTVAULT_COOKIES_PATH if set
// and the file exists.
func cookiesPath() string {
	p := os.Getenv("YTVAULT_COOKIES_PATH")
	if p == "" {
		return ""
	}
	fi, err := os.Stat(p)
	if err != nil || fi.IsDir() {
		return ""
	}
	return p
}

// cookiesCopy returns the path of a scratch copy of the user's cookie file
// for yt-dlp to work on, together with a function that removes it.
//
// yt-dlp writes the cookie jar back to the file it was given. When YouTube
// rejects the session — which is what a bot check means — the response
// carries no login cookies, so the jar it saves is a plain visitor jar.
// Writing that back over the uploaded file destroys the login session: the
// next download has no cookies left to fail with, and the user has to
// export them again. Working on a copy keeps the file the user uploaded
// intact, so a failed download costs a retry and not the session.
func cookiesCopy() (string, func(), error) {
	src := cookiesPath()
	if src == "" {
		return "", func() {}, nil
	}
	return copyCookieFile(src)
}

// copyCookieFile copies the cookie file at src into a scratch directory and
// returns the path of the copy, with a function that removes it.
//
// The copy is what yt-dlp works on, so that a run it refuses cannot write a
// visitor jar over the login session the user exported (Issue #75).
func copyCookieFile(src string) (string, func(), error) {
	data, err := os.ReadFile(src)
	if err != nil {
		return "", func() {}, err
	}
	dir, err := os.MkdirTemp("", "ytvault-cookies-")
	if err != nil {
		return "", func() {}, err
	}
	cleanup := func() { os.RemoveAll(dir) }
	dst := filepath.Join(dir, "cookies.txt")
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		cleanup()
		return "", func() {}, err
	}
	return dst, cleanup, nil
}

// carriesCookies tells whether the arguments hand the cookie file of the
// user to yt-dlp.
func carriesCookies(args []string, cp string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--cookies" && args[i+1] == cp {
			return true
		}
	}
	return false
}

// withoutCookies returns the arguments without the --cookies pair, so that
// a caller can hand yt-dlp the file it wants it to work on.
func withoutCookies(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] == "--cookies" && i+1 < len(args) {
			i++
			continue
		}
		out = append(out, args[i])
	}
	return out
}

// withCookieCopy replaces the --cookies argument in args with a scratch
// copy of the cookie file, so that yt-dlp writes its jar back to the copy
// and leaves the user's file alone. It returns the rewritten args and a
// function that removes the copy.
//
// The copy is what yt-dlp reads, so a session that YouTube rejects costs
// a retry instead of the login cookies the user exported.
func withCookieCopy(args []string) ([]string, func()) {
	cp := cookiesPath()
	if cp == "" {
		return args, func() {}
	}
	if !carriesCookies(args, cp) {
		// The run does not use the cookies of the user — a run as a
		// guest, or a check that works on a copy of its own. There is
		// nothing to protect, and the jar of the user is not copied
		// around for nothing.
		return args, func() {}
	}
	dst, cleanup, err := cookiesCopy()
	if err != nil {
		// Without a copy, yt-dlp would still work — it just also writes
		// back to the user's file. Keep the run going rather than failing
		// the download over it.
		log.Printf("ytdlp: cannot copy the cookie file, yt-dlp may rewrite it: %v", err)
		return args, func() {}
	}
	out := make([]string, len(args))
	copy(out, args)
	for i := 0; i+1 < len(out); i++ {
		if out[i] == "--cookies" && out[i+1] == cp {
			out[i+1] = dst
		}
	}
	return out, cleanup
}

// ytdlpCmd builds a yt-dlp command. Every run goes through it, so no call
// site can hand yt-dlp the user's cookie file by accident: yt-dlp writes its
// jar back to whatever path it is given, and a run that gets a bot check
// saves a visitor jar over the login session.
//
// The returned cleanup must run after the command has finished — the copy
// has to outlive the process that is writing to it.
func ytdlpCmd(ctx context.Context, args []string) (*exec.Cmd, func()) {
	args, cleanup := withCookieCopy(args)
	cmd := exec.CommandContext(ctx, "yt-dlp", args...)
	// yt-dlp starts helpers of its own (ffmpeg, ffprobe, the JavaScript
	// runtime). Killing it alone leaves them holding the pipes, and Run
	// keeps waiting for them: a cancelled download — the user stopped it,
	// or the watchdog did — would not return until they finish. The whole
	// process group goes, and WaitDelay bounds the wait for anything that
	// escapes it (Issue #77).
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			// The group is gone already: that is the end that was
			// wanted, not a failure to cancel.
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = 2 * time.Second
	return cmd, cleanup
}

// baseArgs returns common yt-dlp arguments (JS runtime, cookies).
//
// The JavaScript runtime is not hardcoded to node: yt-dlp needs a runtime it
// considers supported to solve YouTube's JS challenge, and Debian's node v20
// is reported as "unsupported" — every provider then shows up as unavailable
// and the web player client dies with an internal error (Issue #29). The
// image ships Deno, which yt-dlp finds on its own; node stays enabled as a
// fallback for machines that have a version it supports.
func baseArgs() []string {
	args := []string{"--js-runtimes", "deno", "--js-runtimes", "node"}
	if cp := cookiesPath(); cp != "" {
		args = append(args, "--cookies", cp)
	}
	// A PO token provider, when one is configured and answers. Without one
	// this adds nothing and yt-dlp behaves exactly as before (Issue #29).
	args = append(args, potProviderArgs()...)
	return args
}

// indexArgs returns baseArgs plus skip=authcheck for public content indexing.
// This prevents false "requires authentication" errors when cookies are
// visitor-only or expired. NOT used for ValidateCookies which needs authcheck.
func indexArgs() []string {
	args := baseArgs()
	args = append(args, "--extractor-args", "youtubetab:skip=authcheck")
	return args
}

// HasLoginCookies checks whether a cookie file contains YouTube login
// session cookies (SID, __Secure-1PSID, etc.) vs just visitor cookies.
func HasLoginCookies(cookiesFile string) bool {
	data, err := os.ReadFile(cookiesFile)
	if err != nil {
		return false
	}
	text := string(data)
	// These cookies are only set for logged-in YouTube sessions
	for _, name := range []string{"SID", "HSID", "SSID", "LOGIN_INFO", "__Secure-1PSID", "__Secure-3PSID"} {
		// Match tab-separated cookie name (Netscape format: domain\tTRUE\t...\tNAME\tVALUE)
		if strings.Contains(text, "\t"+name+"\t") {
			return true
		}
	}
	return false
}

// downloadRequestPause is the pause yt-dlp takes between two video
// requests. YouTube throttles a session by the number of requests it sees,
// and a burst of them is what gets it limited for an hour (Issue #28).
const downloadRequestPause = "3"

// The intervals yt-dlp uses between the extractions of one video and
// between its retries. They are the rest of yt-dlp's "-t sleep" preset, which
// is what the wiki points at for a download rate that stays under the limit.
const (
	downloadSleepInterval    = "10"
	downloadMaxSleepInterval = "20"
)

// downloadArgs returns baseArgs plus download-specific flags.
// Uses default player client (less likely to trigger captcha than web).
// Trims trailing whitespace from metadata fields to prevent filesystem issues.
func downloadArgs() []string {
	args := baseArgs()
	args = append(args,
		// Trim trailing spaces from uploader/channel names (e.g. "王志安 " → "王志安")
		"--replace-in-metadata", "uploader,channel", "\\s+$", "",
		// Clamp staged filenames below the POSIX 255-byte component limit
		// (yt-dlp counts characters; 80 chars ≈ 240 bytes for CJK). The
		// mediaserver reorganize step clamps final names precisely via
		// SanitizeName — this only protects the raw download directory.
		"--trim-filenames", "80",
		// Pause between video requests. YouTube counts the requests of a
		// session, and a burst of them is what gets the session limited for
		// an hour (Issue #28). The pause is inside one yt-dlp run; the
		// worker adds another one between runs.
		"--sleep-requests", downloadRequestPause,
		// The rest of yt-dlp's "-t sleep" preset: the pause between the
		// extractions of one video and between the retries.
		"--sleep-interval", downloadSleepInterval,
		"--max-sleep-interval", downloadMaxSleepInterval,
	)
	return args
}

// VideoInfo represents a single video returned by yt-dlp.
type VideoInfo struct {
	ID         string
	Title      string
	URL        string
	Channel    string // channel/uploader name
	Duration   int    // seconds
	UploadDate string // YYYYMMDD or empty
}

// probeResult matches the JSON output of `yt-dlp --flat-playlist -J`.
type thumbnailEntry struct {
	URL    string `json:"url"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
	ID     string `json:"id,omitempty"`
}

type probeResult struct {
	ID            string           `json:"id"`
	Title         string           `json:"title"`
	Channel       string           `json:"channel"`
	Uploader      string           `json:"uploader"`
	WebpageURL    string           `json:"webpage_url"`
	URL           string           `json:"url"`
	Description   string           `json:"description"`
	Duration      *float64         `json:"duration"`    // null or number
	RawUploadDate string           `json:"upload_date"` // YYYYMMDD or empty
	Thumbnail     string           `json:"thumbnail"`   // best thumbnail URL
	Thumbnails    []thumbnailEntry `json:"thumbnails"`  // all available thumbnails
	Entries       []probeResult    `json:"entries"`
}

// bestPosterURL selects the best image for a source poster.
// For channels: avatar (square, ~900px). For playlists: playlist thumbnail.
// Falls back to the top-level thumbnail field.
func (p probeResult) bestPosterURL() string {
	// Look for avatar in thumbnails array (channels have "avatar_uncropped")
	for _, t := range p.Thumbnails {
		if strings.Contains(t.ID, "avatar") && t.URL != "" {
			return t.URL
		}
	}
	// Look for a square thumbnail (likely avatar, not banner)
	for _, t := range p.Thumbnails {
		if t.Width > 0 && t.Height > 0 && t.Width == t.Height && t.URL != "" {
			return t.URL
		}
	}
	// Fallback to top-level thumbnail
	if p.Thumbnail != "" {
		return p.Thumbnail
	}
	return ""
}

func (p probeResult) channelName() string {
	if p.Channel != "" {
		return strings.TrimSpace(p.Channel)
	}
	return strings.TrimSpace(p.Uploader)
}

func (p probeResult) videoURL() string {
	if p.WebpageURL != "" {
		return p.WebpageURL
	}
	if p.URL != "" && strings.HasPrefix(p.URL, "http") {
		return p.URL
	}
	return fmt.Sprintf("https://www.youtube.com/watch?v=%s", p.ID)
}

func (p probeResult) duration() int {
	if p.Duration != nil {
		return int(*p.Duration)
	}
	return 0
}

// Index fetches the list of videos for a YouTube URL (channel, playlist, or
// single video) using `yt-dlp --flat-playlist -J`.
//
// dateAfter is an optional yt-dlp date filter (e.g. "now-30days", "now-365days",
// or "YYYYMMDD"). Pass an empty string to index all available videos.
//
// Returns the channel/playlist title, best poster URL, and the list of videos found.
// FlatIndexLimit caps how many videos a single flat index pass enumerates.
const FlatIndexLimit = 500

func Index(url, dateAfter string) (string, string, []VideoInfo, error) {
	// Defense in depth: the URL is handed to yt-dlp as a positional
	// argument, so it must be a YouTube URL and must not be read as an
	// option (yt-dlp accepts --config-location and --plugin-dirs there).
	if err := yt.ValidateYouTubeURL(url); err != nil {
		return "", "", nil, fmt.Errorf("invalid source url: %w", err)
	}
	// For channel URLs, target the /videos tab to avoid Shorts/Live
	indexURL := url
	if strings.Contains(url, "/@") || strings.Contains(url, "/channel/") || strings.Contains(url, "/c/") || strings.Contains(url, "/user/") {
		indexURL = strings.TrimRight(url, "/") + "/videos"
	}

	if dateAfter != "" {
		title, posterURL, videos, err := indexWithDateFilter(indexURL, dateAfter)
		if err == nil && len(videos) > 0 {
			return title, posterURL, videos, nil
		}
		if err != nil {
			log.Printf("ytdlp: full extraction failed (%v), falling back to flat mode", err)
		} else {
			log.Printf("ytdlp: full extraction returned 0 videos, falling back to flat mode")
		}
		return indexFlatWithLimit(indexURL, dateAfter)
	}
	return indexFlat(indexURL)
}

// indexFlat uses --flat-playlist -J (fast, no upload_date).
func indexFlat(url string) (string, string, []VideoInfo, error) {
	args := append(indexArgs(),
		"--flat-playlist", "-J", "--no-warnings",
		// Bound the enumeration. YouTube lists newest first and the
		// scheduler re-indexes regularly, so anything older than this
		// window was already picked up by an earlier run.
		"--playlist-items", fmt.Sprintf("1:%d", FlatIndexLimit),
		url,
	)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd, cleanup := ytdlpCmd(ctx, args)
	defer cleanup()
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return "", "", nil, fmt.Errorf("yt-dlp: %s", strings.TrimSpace(string(exitErr.Stderr)))
		}
		return "", "", nil, fmt.Errorf("yt-dlp exec: %w", err)
	}

	var root probeResult
	if err := json.Unmarshal(out, &root); err != nil {
		return "", "", nil, fmt.Errorf("parse yt-dlp output: %w", err)
	}

	posterURL := root.bestPosterURL()

	if len(root.Entries) == 0 {
		return root.Title, posterURL, []VideoInfo{{
			ID: root.ID, Title: root.Title, URL: root.videoURL(), Channel: root.channelName(), Duration: root.duration(), UploadDate: root.RawUploadDate,
		}}, nil
	}

	// Use channel/uploader name (clean) instead of root.Title which may have
	// suffixes like " - Videos" for channel tabs
	// For playlists, root.Title is the playlist name (what we want).
	// For channels, root.channelName() is cleaner (no " - Videos" suffix).
	// Detect playlists by checking if Title doesn't end with " - Videos"/etc.
	name := strings.TrimSpace(root.Title)
	if ch := root.channelName(); ch != "" && (name == "" || strings.HasSuffix(name, " - Videos") || strings.HasSuffix(name, " - Shorts") || strings.HasSuffix(name, " - Live")) {
		name = ch
	}

	videos := make([]VideoInfo, 0, len(root.Entries))
	var flatten func(entries []probeResult)
	flatten = func(entries []probeResult) {
		for _, e := range entries {
			if e.ID == "" {
				continue
			}
			if len(e.Entries) > 0 {
				flatten(e.Entries)
				continue
			}
			videos = append(videos, VideoInfo{
				ID: e.ID, Title: e.Title, URL: e.videoURL(), Channel: e.channelName(), Duration: e.duration(), UploadDate: e.RawUploadDate,
			})
		}
	}
	flatten(root.Entries)
	return name, posterURL, videos, nil
}

// SearchResult represents a single YouTube search result.
type SearchResult struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	URL      string `json:"url"`
	Channel  string `json:"channel"`
	Duration int    `json:"duration"`
}

// Search searches YouTube for the given query and returns up to limit results.
func Search(query string, limit int) ([]SearchResult, error) {
	if limit < 1 || limit > 20 {
		limit = 10
	}
	searchURL := fmt.Sprintf("ytsearch%d:%s", limit, query)
	args := append(baseArgs(), "--flat-playlist", "-J", "--no-warnings", searchURL)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cmd, cleanup := ytdlpCmd(ctx, args)
	defer cleanup()
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return nil, fmt.Errorf("yt-dlp: %s", strings.TrimSpace(string(exitErr.Stderr)))
		}
		return nil, fmt.Errorf("yt-dlp exec: %w", err)
	}

	var root probeResult
	if err := json.Unmarshal(out, &root); err != nil {
		return nil, fmt.Errorf("parse yt-dlp output: %w", err)
	}

	var results []SearchResult
	for _, e := range root.Entries {
		if e.ID == "" {
			continue
		}
		results = append(results, SearchResult{
			ID:       e.ID,
			Title:    e.Title,
			URL:      e.videoURL(),
			Channel:  e.channelName(),
			Duration: e.duration(),
		})
	}
	return results, nil
}

// dateFilterToLimit maps a yt-dlp dateAfter value to a max video count.
// YouTube lists newest first, so limiting to N videos approximates "last X days".
// dateFilterToLimit maps date ranges to video counts for flat mode fallback.
// Assumes ~1-2 videos per week for most channels.
func dateFilterToLimit(dateAfter string) int {
	switch dateAfter {
	case "now-1days":
		return 3
	case "now-3days":
		return 5
	case "now-7days":
		return 10
	case "now-14days":
		return 15
	case "now-30days":
		return 20
	case "now-90days":
		return 50
	case "now-365days":
		return 120
	case "now-730days":
		return 250
	default:
		return 50
	}
}

// indexFlatWithLimit uses --flat-playlist (fast, reliable) with --playlist-items
// to limit by recency. Since full extraction (--print-json) is unreliable in
// Docker environments, we use flat mode and approximate date filtering by
// video count (YouTube lists newest first).
func indexFlatWithLimit(url, dateAfter string) (string, string, []VideoInfo, error) {
	limit := dateFilterToLimit(dateAfter)
	args := append(indexArgs(),
		"--flat-playlist", "-J", "--no-warnings",
		"--playlist-items", fmt.Sprintf("1:%d", limit),
		url,
	)
	cmd, cleanup := ytdlpCmd(context.Background(), args)
	defer cleanup()
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return "", "", nil, fmt.Errorf("yt-dlp: %s", strings.TrimSpace(string(exitErr.Stderr)))
		}
		return "", "", nil, fmt.Errorf("yt-dlp exec: %w", err)
	}

	var root probeResult
	if err := json.Unmarshal(out, &root); err != nil {
		return "", "", nil, fmt.Errorf("parse yt-dlp output: %w", err)
	}

	// For playlists, root.Title is the playlist name (what we want).
	// For channels, root.channelName() is cleaner (no " - Videos" suffix).
	// Detect playlists by checking if Title doesn't end with " - Videos"/etc.
	name := strings.TrimSpace(root.Title)
	if ch := root.channelName(); ch != "" && (name == "" || strings.HasSuffix(name, " - Videos") || strings.HasSuffix(name, " - Shorts") || strings.HasSuffix(name, " - Live")) {
		name = ch
	}
	posterURL := root.bestPosterURL()

	if len(root.Entries) == 0 {
		return name, posterURL, []VideoInfo{{
			ID: root.ID, Title: root.Title, URL: root.videoURL(), Channel: root.channelName(), Duration: root.duration(), UploadDate: root.RawUploadDate,
		}}, nil
	}

	videos := make([]VideoInfo, 0, len(root.Entries))
	var flatten func(entries []probeResult)
	flatten = func(entries []probeResult) {
		for _, e := range entries {
			if e.ID == "" {
				continue
			}
			if len(e.Entries) > 0 {
				flatten(e.Entries)
				continue
			}
			videos = append(videos, VideoInfo{
				ID: e.ID, Title: e.Title, URL: e.videoURL(), Channel: e.channelName(), Duration: e.duration(), UploadDate: e.RawUploadDate,
			})
		}
	}
	flatten(root.Entries)
	return name, posterURL, videos, nil
}

// FetchPosterURL fetches only the poster/avatar URL for a source without
// indexing all videos. Much faster than Index() for poster-only fetches.
// FetchPosterURL fetches only the poster/avatar URL for a source without
// indexing all videos. Much faster than Index() for poster-only fetches.
func FetchPosterURL(url string) (string, error) {
	if err := yt.ValidateYouTubeURL(url); err != nil {
		return "", fmt.Errorf("invalid source url: %w", err)
	}
	// For channels, target the /videos tab to get channel-level metadata
	if strings.Contains(url, "/@") || strings.Contains(url, "/channel/") || strings.Contains(url, "/c/") || strings.Contains(url, "/user/") {
		url = strings.TrimRight(url, "/") + "/videos"
	}
	args := append(indexArgs(),
		"--flat-playlist", "-J", "--no-warnings",
		"--playlist-items", "1:1", // just 1 entry — fast, but still returns root metadata
		url,
	)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd, cleanup := ytdlpCmd(ctx, args)
	defer cleanup()
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("yt-dlp: %w", err)
	}
	var root probeResult
	if err := json.Unmarshal(out, &root); err != nil {
		return "", fmt.Errorf("parse: %w", err)
	}
	poster := root.bestPosterURL()
	// For playlists/channels without avatar, use the best available thumbnail
	if poster == "" && len(root.Thumbnails) > 0 {
		// Pick the largest thumbnail (last in the array, which is typically highest res)
		poster = root.Thumbnails[len(root.Thumbnails)-1].URL
	}
	return poster, nil
}

// indexWithDateFilter uses --dump-json (per-line JSON, full extraction) with
// --dateafter and --break-on-reject so yt-dlp stops at the first video older
// than the cutoff. This is slower but required because --flat-playlist doesn't
// provide upload_date for --dateafter to filter.
func indexWithDateFilter(url, dateAfter string) (string, string, []VideoInfo, error) {
	args := append(indexArgs(),
		"--no-warnings",
		"--skip-download",
		"--print-json",
		"--ignore-errors",
		"--dateafter", dateAfter,
		"--break-on-reject",
		"--playlist-items", "1:100", // cap at 100 videos to avoid 20+ min indexing
		url,
	)
	// 5 minute timeout — full extraction is slow but shouldn't take forever
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd, cleanup := ytdlpCmd(ctx, args)
	defer cleanup()
	out, err := cmd.CombinedOutput()
	// --break-on-reject causes a non-zero exit code; that's expected.
	// Only fail if there's no output at all.
	outStr := strings.TrimSpace(string(out))
	if outStr == "" && err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			stderr := strings.TrimSpace(string(exitErr.Stderr))
			if stderr != "" {
				return "", "", nil, fmt.Errorf("yt-dlp: %s", stderr)
			}
		}
		return "", "", nil, fmt.Errorf("yt-dlp exec: %w", err)
	}

	var videos []VideoInfo
	channelTitle := ""
	posterURL := ""
	for _, line := range strings.Split(outStr, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		var entry probeResult
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			continue
		}
		if entry.ID == "" {
			continue
		}
		if channelTitle == "" {
			channelTitle = entry.channelName()
			if channelTitle == "" {
				channelTitle = entry.Title
			}
			// Don't use per-video thumbnail as source poster — it's a video
			// frame, not the channel/playlist avatar. Poster URL stays empty
			// for the dateAfter path; the flat mode fallback will get it.
		}
		videos = append(videos, VideoInfo{
			ID: entry.ID, Title: entry.Title, URL: entry.videoURL(), Channel: entry.channelName(), Duration: entry.duration(), UploadDate: entry.RawUploadDate,
		})
	}
	return channelTitle, posterURL, videos, nil
}

// defaultVideoFormat is the -f value used when the settings leave the
// format empty.
const defaultVideoFormat = "bestvideo[ext=mp4]+bestaudio[ext=m4a]/bestvideo+bestaudio/best"

// Download downloads a single video to outputDir using yt-dlp.
// filenameTemplate and videoFormat can be empty to use defaults.
// Returns the path of the downloaded file.
//
// The output template is the same for every attempt, so the naming rules do
// not change under a retry. Only the player client and the format may
// differ, and a format that differs can bring a different container with it
// (%(ext)s follows the format).
//
// Which second attempt is made depends on what the first one said. A
// session that was rate-limited is not retried at once — the queue waits
// (Issue #28) — and neither is a video that is simply gone. A video that
// does not offer the requested format is retried with a format it does
// offer.
func Download(ctx context.Context, videoURL, outputDir, filenameTemplate, videoFormat string) (string, error) {
	return download(ctx, videoURL, outputDir, filenameTemplate, videoFormat, false)
}

// DownloadGuest downloads a single video without the account cookies.
//
// The account cookies are not needed for a video that anybody may watch:
// a session the browser rotated must not keep such a video from being
// fetched (Issue #90). Only a video that really needs the account — a
// members-only or a private one — is out of reach this way.
func DownloadGuest(ctx context.Context, videoURL, outputDir, filenameTemplate, videoFormat string) (string, error) {
	return download(ctx, videoURL, outputDir, filenameTemplate, videoFormat, true)
}

// download runs a download, either with the account cookies or as a
// guest.
func download(ctx context.Context, videoURL, outputDir, filenameTemplate, videoFormat string, guest bool) (string, error) {
	// The URL is a positional argument to yt-dlp. A value starting with
	// "-" would be parsed as an option instead of a URL.
	if strings.HasPrefix(strings.TrimSpace(videoURL), "-") {
		return "", fmt.Errorf("invalid video url")
	}
	if filenameTemplate == "" {
		filenameTemplate = "%(uploader,channel,id)s/%(title)s [%(id)s].%(ext)s"
	}
	if videoFormat == "" {
		videoFormat = defaultVideoFormat
	}
	template := filepath.Join(outputDir, filenameTemplate)

	out, stderr, err := runYTDLP(ctx, downloadArgsFor(videoURL, template, "", videoFormat, guest))
	if err == nil {
		return printedPath(out)
	}

	kind := Classify(stderr)
	client := fallbackClient(kind)
	if client != "" {
		log.Printf("ytdlp: %s, retrying with player client %s", kind, client)
		out, stderr, err = runYTDLP(ctx, downloadArgsFor(videoURL, template, client, videoFormat, guest))
		if err == nil {
			return printedPath(out)
		}
		kind = Classify(stderr)
	}

	// The video does not offer the format the request asked for. What it
	// does offer is worth a second attempt: the formats of a video are not
	// the same for every player client, and a selector that is right for
	// most videos is wrong for some.
	if kind == KindFormatUnavailable {
		path, ferr := retryWithAvailableFormat(ctx, videoURL, template, client, videoFormat, guest)
		if ferr == nil {
			return path, nil
		}
		log.Printf("ytdlp: the retry with an available format failed: %v", ferr)
		// The reason the retry gives is the one the user can act on. The
		// stderr of the attempt that reported the format error stays in
		// front: it is the root cause.
		retryKind := KindFormatUnavailable
		retryStderr := ferr.Error()
		var yerr *Error
		if errors.Is(ferr, errNoFormats) {
			// The video has no usable stream at all, not a format the
			// request asked for and the video lacks: the session could
			// not see the formats (Issue #79).
			retryKind = KindNoFormats
		} else if errors.As(ferr, &yerr) {
			if yerr.Kind != KindUnknown {
				retryKind = yerr.Kind
			}
			retryStderr = yerr.Stderr
		}
		msg := stderr
		if retryStderr != "" && retryStderr != stderr {
			msg = stderr + " | retry: " + retryStderr
		}
		return "", NewError(retryKind, msg, ferr)
	}

	return "", NewError(kind, stderr, err)
}

// downloadArgsFor builds the arguments of a download run. The template and
// the URL are the same for every attempt, so a retry cannot produce a
// second file for the same video: the format is refused before anything is
// downloaded.
func downloadArgsFor(videoURL, template, client, videoFormat string, guest bool) []string {
	args := downloadArgs()
	if guest {
		// The run is made as a guest: the account cookies are not handed
		// to yt-dlp at all, so a session the browser rotated cannot spoil
		// the run (Issue #90).
		args = withoutCookies(args)
	}
	if client != "" {
		args = append(args, "--extractor-args", "youtube:player_client="+client)
	}
	return append(args,
		"-f", videoFormat,
		"--merge-output-format", "mp4",
		// The warnings are not suppressed: they say what to look at
		// (an expired cookie, a missing format) and the failure message
		// of the task is the only place a user sees them (Issue #64).
		"--print", "after_move:filepath",
		"--socket-timeout", "30",
		"--retries", "3",
		"-o", template,
		videoURL,
	)
}

// retryWithAvailableFormat downloads a video again with a format the video
// actually offers. It returns the path of the downloaded file.
//
// The formats are listed with the same session and the same player client
// as the download that was refused, so the list is the list the download
// was refused from.
func retryWithAvailableFormat(ctx context.Context, videoURL, template, client, usedFormat string, guest bool) (string, error) {
	formats, err := listFormats(ctx, videoURL, client, guest)
	if err != nil {
		return "", err
	}
	selector := formatSelector(formats)
	if selector == "" {
		return "", fmt.Errorf("%w: the video offers no usable stream", errNoFormats)
	}
	log.Printf("ytdlp: format %q is not available for %q, retrying with %q", usedFormat, videoURL, selector)
	out, stderr, err := runYTDLP(ctx, downloadArgsFor(videoURL, template, client, selector, guest))
	if err != nil {
		return "", NewError(Classify(stderr), stderr, err)
	}
	return printedPath(out)
}

// runYTDLP runs yt-dlp and returns its output, its error output, and the
// failure when there was one.
func runYTDLP(ctx context.Context, args []string) (stdout, stderr string, err error) {
	cmd, cleanup := ytdlpCmd(ctx, args)
	defer cleanup()
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err = cmd.Run()
	return outBuf.String(), errBuf.String(), err
}

// printedPath returns the file path yt-dlp printed after the download.
func printedPath(out string) (string, error) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			return line, nil
		}
	}
	return "", fmt.Errorf("yt-dlp: no output filepath returned")
}

// ValidateCookies checks whether the cookies file at the given path allows
// authenticated YouTube access. Returns nil if valid, an error otherwise.
func ValidateCookies(cookiesFile string) error {
	_, _, err := validateCookies(context.Background(), cookiesFile)
	return err
}

// CookieVerdict is what one check of the account cookies found.
//
// It is the one answer for a cookie file: the button in the view and the
// queue must never disagree about the same file (Issue #83).
type CookieVerdict struct {
	// Valid says that the cookies still work.
	Valid bool
	// Stale says that the browser rotated them: yt-dlp says so in a
	// warning and carries on as a guest.
	Stale bool
	// Failed says that the check could not be made. It says nothing
	// about the cookies: a route that is cut off is not a cookie that
	// is bad (Issue #91).
	Failed bool
	// Message is the sentence for the view.
	Message string
	// Output is what yt-dlp said, so that a caller can classify it.
	Output string
	// At is when the check began. What it found holds from then on: a
	// check that began before a task was postponed says nothing about
	// the cookies after it (Issue #91).
	At time.Time
}

// CheckCookieFile checks the account cookies once and says what it found.
//
// The check is the same one the worker does before it hands a video to
// yt-dlp, so the two never contradict each other (Issue #83).
//
// A check that could not be made is a check that failed, not a check that
// found bad cookies: the two must never be the same answer, or a route
// that is cut off keeps the queue waiting for cookies that are fine
// (Issue #91).
func CheckCookieFile(ctx context.Context, cookiesFile string) CookieVerdict {
	started := time.Now()
	valid, out, err := validateCookies(ctx, cookiesFile)
	switch {
	case CookieInvalid(out):
		return CookieVerdict{
			Stale:   true,
			Message: "cookies 已失效（浏览器把它们轮转了），请重新导出 cookies。",
			Output:  out,
			At:      started,
		}
	case err == nil && valid:
		return CookieVerdict{
			Valid:   true,
			Message: "cookies 有效。",
			Output:  out,
			At:      started,
		}
	default:
		reason := checkFailureReason(out)
		if reason == "" && err != nil {
			reason = err.Error()
		}
		return CookieVerdict{
			Failed:  true,
			Message: "cookies 的检查没能完成（这不代表 cookies 失效）：" + reason,
			Output:  out,
			At:      started,
		}
	}
}

// checkFailureReason says what made the check fail, in the words of
// yt-dlp.
//
// The reason is what the user needs: "the check failed" says nothing
// about a route that is cut off, and the reason tells them whether their
// cookies are the problem at all (Issue #91).
//
// The error line says what went wrong and the warning around it often
// carries the cause — the SSL error of a cut-off route is a warning.
func checkFailureReason(out string) string {
	text := strings.TrimSpace(out)
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	errorLine := ""
	warningLine := ""
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		switch {
		case strings.HasPrefix(line, "ERROR:"):
			errorLine = line
		case strings.HasPrefix(line, "WARNING:") && warningLine == "":
			// The first warning is the one that names the cause; the
			// ones after it repeat it.
			warningLine = line
		}
	}
	switch {
	case errorLine != "" && warningLine != "":
		return clipLine(errorLine, 300) + " | " + clipLine(warningLine, 300)
	case errorLine != "":
		return clipLine(errorLine, 400)
	case warningLine != "":
		return clipLine(warningLine, 400)
	}
	// Nothing that yt-dlp marked: the last line is what it said.
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			return clipLine(line, 400)
		}
	}
	return ""
}

// clipLine shortens a line for a message a user reads, keeping its
// beginning and its end.
//
// The beginning says what happened and the end says where it happened:
// a line that is cut at the end alone loses the half that names the
// reason.
func clipLine(line string, max int) string {
	if len(line) <= max {
		return line
	}
	half := max / 2
	head := half
	for head > 0 && !utf8.RuneStart(line[head]) {
		head--
	}
	tail := len(line) - half
	for tail < len(line) && !utf8.RuneStart(line[tail]) {
		tail++
	}
	return line[:head] + " … " + line[tail:]
}

// cookieCheckVideo is the video the check of the account cookies looks at.
//
// It is a plain watch page and not an account page: the account pages go
// through the youtube:tab extractor, which needs a route that many exits
// do not have — the check then dies with an SSL error and says nothing
// about the cookies (Issue #91). "Me at the zoo" is the first video on
// YouTube and does not go away.
const cookieCheckVideo = "https://www.youtube.com/watch?v=jNQXAC9IVRw"

// cookieCheckTimeout is how long the check may take.
//
// A route that is cut off makes yt-dlp retry three times before it gives
// up, and that takes longer than the 15 seconds the check had: every
// check ended in "the check failed" instead of an answer about the
// cookies (Issue #91).
const cookieCheckTimeout = 60 * time.Second

// validateCookies runs the check and returns whether it worked, what
// yt-dlp said, and the failure when there was one.
func validateCookies(ctx context.Context, cookiesFile string) (bool, string, error) {
	if err := yt.ValidateYouTubeURL(cookieCheckVideo); err != nil {
		return false, "", fmt.Errorf("the url of the cookie check is not a youtube url: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, cookieCheckTimeout)
	defer cancel()

	// The check works on a copy of the cookie file. yt-dlp writes its jar
	// back to the file it is given, and a run that YouTube refuses saves a
	// visitor jar — which would destroy the login session the user
	// exported (Issue #75).
	scratch, cleanupCopy, err := copyCookieFile(cookiesFile)
	if err != nil {
		return false, "", fmt.Errorf("cannot copy the cookie file: %w", err)
	}
	defer cleanupCopy()

	// The warnings are not suppressed: the one that says the account
	// cookies are no longer valid is the answer the check is after
	// (Issue #84).
	args := append(withoutCookies(baseArgs()),
		"--cookies", scratch,
		"--skip-download",
		"--print", "%(id)s",
		cookieCheckVideo,
	)
	cmd, cleanup := ytdlpCmd(ctx, args)
	defer cleanup()
	out, err := cmd.CombinedOutput()
	text := string(out)
	if err != nil {
		reason := checkFailureReason(text)
		if reason == "" {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				reason = fmt.Sprintf("检查超时：yt-dlp 在 %s 内没有回答", cookieCheckTimeout)
			} else {
				reason = fmt.Sprintf("yt-dlp 没有回答：%v", err)
			}
		}
		return false, text, fmt.Errorf("%s: %w", reason, err)
	}
	return true, text, nil
}
