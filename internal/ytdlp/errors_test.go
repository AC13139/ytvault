package ytdlp

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestClassify: the stderr of a failed yt-dlp run says what kind of failure
// it was. The order matters: a message can carry more than one of them.
func TestClassify(t *testing.T) {
	cases := []struct {
		name   string
		stderr string
		want   Kind
	}{
		{"rate limit", "ERROR: [youtube] X: Video unavailable. This content isn't available, try again later. The current session has been rate-limited by YouTube for up to an hour.", KindRateLimit},
		{"http 429", "ERROR: unable to download: HTTP Error 429: Too Many Requests", KindRateLimit},
		{"bot check", "ERROR: [youtube] X: Sign in to confirm you’re not a bot. This helps protect our community.", KindBotCheck},
		{"bot check ascii apostrophe", "ERROR: [youtube] X: Sign in to confirm you're not a bot.", KindBotCheck},
		{"age gate", "ERROR: [youtube] X: Sign in to confirm your age. This video may be inappropriate for some users.", KindAgeGate},
		{"age restricted", "ERROR: [youtube] X: This video is age-restricted.", KindAgeGate},
		{"captcha", "ERROR: [youtube] X: This video is protected by a captcha.", KindCaptcha},
		{"private", "ERROR: [youtube] X: Private video. Sign in if you've been granted access.", KindUnavail},
		{"unavailable", "ERROR: [youtube] X: Video unavailable. This video is no longer available.", KindUnavail},
		{"members only", "ERROR: [youtube] X: Join this channel to get access to members-only content.", KindUnavail},
		{"format not available", "ERROR: [youtube] X: Requested format is not available. Use --list-formats for a list of available formats", KindFormatUnavailable},
		{"format not available with a bot check", "ERROR: [youtube] X: Sign in to confirm you're not a bot. Requested format is not available.", KindBotCheck},
		{"login required", "ERROR: [youtube] X: Sign in to confirm you’re not a bot. Use --cookies for the authentication.", KindBotCheck},
		{"internal error", "ERROR: cannot access local variable 'new_player_ytcfg' where it is not associated with a value\nTraceback (most recent call last):", KindInternal},
		{"attribute error", "ERROR: UnboundLocalError: local variable referenced before assignment", KindInternal},
		{"network", "ERROR: unable to download video data: <urlopen error timed out>", KindNetwork},
		{"connection reset", "ERROR: unable to download: Connection reset by peer", KindNetwork},
		{"got error partial read", "[download] Got error: 512 bytes read, 1024 more expected", KindNetwork},
		{"zero bytes read", "[download] Got error: 0 bytes read. Giving up after 3 retries", KindNetwork},
		{"unknown", "ERROR: something else entirely", KindUnknown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Classify(c.stderr); got != c.want {
				t.Fatalf("Classify(%q) = %q, want %q", c.stderr, got, c.want)
			}
		})
	}
}

// TestClassifyPrefersTheRateLimitOverUnavailability: the production
// message carried both, and the rate limit is the one that clears by
// itself.
func TestClassifyPrefersTheRateLimitOverUnavailability(t *testing.T) {
	stderr := "ERROR: [youtube] X: Video unavailable. This content isn't available, try again later. The current session has been rate-limited by YouTube for up to an hour."
	if got := Classify(stderr); got != KindRateLimit {
		t.Fatalf("Classify = %q, want %q", got, KindRateLimit)
	}
}

// TestFallbackClient: only the failures where another player client helps
// get a second attempt. The web client is not among them: it needs the JS
// challenge solved and dies with an internal error when it is not.
func TestFallbackClient(t *testing.T) {
	cases := map[Kind]string{
		KindAgeGate:   "mweb",
		KindCaptcha:   "tv_embedded",
		KindBotCheck:  "",
		KindRateLimit: "",
		KindUnavail:   "",
		KindAuth:      "",
		KindInternal:  "",
		KindNetwork:   "",
		KindUnknown:   "",
	}
	for kind, want := range cases {
		if got := fallbackClient(kind); got != want {
			t.Errorf("fallbackClient(%q) = %q, want %q", kind, got, want)
		}
	}
}

// fakeYTDLP puts a fake yt-dlp at the front of PATH. It records its
// arguments and fails with the given stderr.
func fakeYTDLP(t *testing.T, stderr string) string {
	t.Helper()
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args")
	script := "#!/bin/sh\n" +
		"{ printf 'CALL'; for a in \"$@\"; do printf '\\t%s' \"$a\"; done; printf '\\n'; } >> \"$FAKE_YTDLP_ARGS\"\n" +
		"if [ -n \"$FAKE_YTDLP_STDERR\" ]; then echo \"$FAKE_YTDLP_STDERR\" >&2; exit 1; fi\n" +
		"echo /downloads/Show/ep.mp4\n"
	path := filepath.Join(dir, "yt-dlp")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_YTDLP_ARGS", argsFile)
	t.Setenv("FAKE_YTDLP_STDERR", stderr)
	return argsFile
}

// recordedArgs reads the arguments the fake yt-dlp was called with.
func recordedArgs(t *testing.T, path string) [][]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var calls [][]string
	for _, line := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		calls = append(calls, fields[1:])
	}
	return calls
}

// TestDownloadDoesNotRetryABotCheck: every player client shares the same
// blocked session, so a second attempt only adds pressure.
func TestDownloadDoesNotRetryABotCheck(t *testing.T) {
	argsFile := fakeYTDLP(t, "ERROR: [youtube] X: Sign in to confirm you're not a bot.")

	_, err := Download(t.Context(), "https://www.youtube.com/watch?v=abc", t.TempDir(), "", "")
	if err == nil {
		t.Fatal("the download should have failed")
	}
	var yerr *Error
	if !errors.As(err, &yerr) {
		t.Fatalf("the failure is not a classified error: %v", err)
	}
	if yerr.Kind != KindBotCheck {
		t.Fatalf("kind = %q, want %q", yerr.Kind, KindBotCheck)
	}
	if calls := recordedArgs(t, argsFile); len(calls) != 1 {
		t.Fatalf("yt-dlp was called %d times, want 1", len(calls))
	}
	for _, call := range recordedArgs(t, argsFile) {
		if strings.Contains(strings.Join(call, " "), "player_client=web") {
			t.Fatalf("the web client was used: %v", call)
		}
	}
}

// TestDownloadRetriesAnAgeGateWithTheSameArguments: the second attempt
// must use the same template and the same file name rules, or it would
// leave a second file for the same video.
func TestDownloadRetriesAnAgeGateWithTheSameArguments(t *testing.T) {
	argsFile := fakeYTDLP(t, "ERROR: [youtube] X: Sign in to confirm your age.")

	_, err := Download(t.Context(), "https://www.youtube.com/watch?v=abc", t.TempDir(), "out/%(id)s.%(ext)s", "")
	if err == nil {
		t.Fatal("the download should have failed")
	}
	var yerr *Error
	if !errors.As(err, &yerr) {
		t.Fatalf("the failure is not a classified error: %v", err)
	}
	if yerr.Kind != KindAgeGate {
		t.Fatalf("kind = %q, want %q", yerr.Kind, KindAgeGate)
	}
	calls := recordedArgs(t, argsFile)
	if len(calls) != 2 {
		t.Fatalf("yt-dlp was called %d times, want 2", len(calls))
	}
	if !strings.Contains(strings.Join(calls[1], " "), "player_client=mweb") {
		t.Fatalf("the second attempt did not use the mweb client: %v", calls[1])
	}
	for i, call := range calls {
		joined := strings.Join(call, " ")
		if !strings.Contains(joined, "--trim-filenames") {
			t.Errorf("attempt %d lost --trim-filenames: %v", i, call)
		}
		if !strings.Contains(joined, "out/%(id)s.%(ext)s") {
			t.Errorf("attempt %d lost the output template: %v", i, call)
		}
	}
}

// TestDownloadReturnsThePathOnSuccess: the fake succeeds when it has no
// stderr to print.
func TestDownloadReturnsThePathOnSuccess(t *testing.T) {
	fakeYTDLP(t, "")

	path, err := Download(t.Context(), "https://www.youtube.com/watch?v=abc", t.TempDir(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if path != "/downloads/Show/ep.mp4" {
		t.Fatalf("path = %q", path)
	}
}

// TestBaseArgsEnablesDeno: yt-dlp reports Debian's node v20 as
// unsupported, so Deno — the runtime the image ships — is enabled
// explicitly. Node stays enabled as a fallback for machines that have a
// version yt-dlp supports.
func TestBaseArgsEnablesDeno(t *testing.T) {
	joined := strings.Join(baseArgs(), " ")
	if !strings.Contains(joined, "--js-runtimes deno") {
		t.Fatalf("deno is not enabled as a JavaScript runtime: %s", joined)
	}
}

// TestDownloadArgsCarryTheSleepPreset: the pauses yt-dlp takes between the
// requests of one video and between its retries are what keeps a batch under
// YouTube's rate limit (Issue #28).
func TestDownloadArgsCarryTheSleepPreset(t *testing.T) {
	joined := strings.Join(downloadArgs(), " ")
	for _, want := range []string{
		"--sleep-requests 3",
		"--sleep-interval 10",
		"--max-sleep-interval 20",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("the download arguments lack %q: %s", want, joined)
		}
	}
}

// TestClassifyIgnoresTheWarnings: a warning says what to look at, not why
// the run failed. An expired cookie must not turn a network failure into a
// login problem (Issue #64).
func TestClassifyIgnoresTheWarnings(t *testing.T) {
	stderr := "WARNING: [youtube] The provided YouTube account cookies are no longer valid.\n" +
		"ERROR: unable to download video data: <urlopen error timed out>"
	if got := Classify(stderr); got != KindNetwork {
		t.Fatalf("Classify = %q, want %q", got, KindNetwork)
	}
}

// TestClassifyNamesTheStaleCookies: the account cookies the browser
// rotated are the reason behind most bot checks, and the warning that says
// so is the only thing that tells them apart (Issue #75).
func TestClassifyNamesTheStaleCookies(t *testing.T) {
	stderr := "WARNING: [youtube] The provided YouTube account cookies are no longer valid.\n" +
		"ERROR: [youtube] dq: Sign in to confirm you're not a bot."
	if got := Classify(stderr); got != KindCookieInvalid {
		t.Fatalf("Classify = %q, want %q", got, KindCookieInvalid)
	}
}

// TestClassifyKeepsTheOwnReasonOfTheFailure: a video that is gone is gone
// whatever the cookies say (Issue #75).
func TestClassifyKeepsTheOwnReasonOfTheFailure(t *testing.T) {
	stderr := "WARNING: [youtube] The provided YouTube account cookies are no longer valid.\n" +
		"ERROR: [youtube] dq: Video unavailable. This video is no longer available."
	if got := Classify(stderr); got != KindUnavail {
		t.Fatalf("Classify = %q, want %q", got, KindUnavail)
	}
}

// TestClassifyNamesTheStaleCookiesBehindAMembersOnlyVideo: a members-only
// video is said to the session that asks, not to the video. A dead session
// is told the same thing about a video it may watch, and the video would
// be skipped for good (Issue #84).
func TestClassifyNamesTheStaleCookiesBehindAMembersOnlyVideo(t *testing.T) {
	stderr := "WARNING: [youtube] The provided YouTube account cookies are no longer valid.\n" +
		"ERROR: [youtube] DMVhp8gMpGw: This video is available to this channel's members on level: 核心会员 (or any higher level). Join this channel to get access to members-only content and other exclusive perks."
	if got := Classify(stderr); got != KindCookieInvalid {
		t.Fatalf("Classify = %q, want %q", got, KindCookieInvalid)
	}
	// Without the warning the video is what it says it is.
	withoutWarning := "ERROR: [youtube] DMVhp8gMpGw: This video is available to this channel's members on level: 核心会员 (or any higher level). Join this channel to get access to members-only content and other exclusive perks."
	if got := Classify(withoutWarning); got != KindUnavail {
		t.Fatalf("Classify = %q, want %q", got, KindUnavail)
	}
}

// TestCookieInvalidReadsTheWarning: the warning is what says that the
// cookies are stale, warnings included (Issue #75).
func TestCookieInvalidReadsTheWarning(t *testing.T) {
	stderr := "WARNING: [youtube] The provided YouTube account cookies are no longer valid."
	if !CookieInvalid(stderr) {
		t.Fatal("the warning about the stale cookies was not seen")
	}
	if CookieInvalid("ERROR: the video is private") {
		t.Fatal("a failure without the warning was read as stale cookies")
	}
}

// TestTruncateStderrKeepsTheEnd: the reason a download failed is in the
// last lines of its output, and the beginning is the progress of the
// transfer that came before it (Issue #64).
func TestTruncateStderrKeepsTheEnd(t *testing.T) {
	stderr := strings.Repeat("x", maxStderrInMessage) + "ERROR: the reason"
	got := truncateStderr(stderr)
	if !strings.HasSuffix(got, "ERROR: the reason") {
		t.Fatalf("the reason was cut away: %q", got[len(got)-40:])
	}
	if len(got) > maxStderrInMessage+4 {
		t.Fatalf("the message is %d characters long, want about %d", len(got), maxStderrInMessage)
	}
}

// fakeFormatsYTDLP puts a yt-dlp at the front of PATH that answers a
// format listing (-J) with the given JSON and every other run with the
// requested-format error.
func fakeFormatsYTDLP(t *testing.T, formatsJSON string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"for a in \"$@\"; do\n" +
		"  if [ \"$a\" = \"-J\" ]; then echo '" + formatsJSON + "'; exit 0; fi\n" +
		"done\n" +
		"echo \"ERROR: [youtube] abc: Requested format is not available. Use --list-formats for a list of available formats\" >&2\n" +
		"exit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "yt-dlp"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// TestDownloadTellsNoFormatsFromARefusedFormat: a format list with only
// storyboards or nothing at all is not the same failure as a video that
// has formats but refuses the requested one. The first is the session
// being degraded, the second is a format negotiation (Issue #79).
func TestDownloadTellsNoFormatsFromARefusedFormat(t *testing.T) {
	t.Run("only storyboards in the list", func(t *testing.T) {
		fakeFormatsYTDLP(t, `{"id":"abc","formats":[{"format_id":"sb0","ext":"mhtml","vcodec":"none","acodec":"none","protocol":"mhtml"}]}`)
		_, err := Download(t.Context(), "https://www.youtube.com/watch?v=abc", t.TempDir(), "", "")
		kind, ok := KindOf(err)
		if !ok || kind != KindNoFormats {
			t.Fatalf("KindOf = %q (classified=%v), want %q (err=%v)", kind, ok, KindNoFormats, err)
		}
	})
	t.Run("no formats in the list", func(t *testing.T) {
		fakeFormatsYTDLP(t, `{"id":"abc","formats":[]}`)
		_, err := Download(t.Context(), "https://www.youtube.com/watch?v=abc", t.TempDir(), "", "")
		kind, ok := KindOf(err)
		if !ok || kind != KindNoFormats {
			t.Fatalf("KindOf = %q (classified=%v), want %q (err=%v)", kind, ok, KindNoFormats, err)
		}
	})
	t.Run("formats exist but the download is refused them", func(t *testing.T) {
		fakeFormatsYTDLP(t, `{"id":"abc","formats":[{"format_id":"137","ext":"mp4","vcodec":"avc1.640028","acodec":"none","height":1080}]}`)
		_, err := Download(t.Context(), "https://www.youtube.com/watch?v=abc", t.TempDir(), "", "")
		kind, ok := KindOf(err)
		if !ok || kind != KindFormatUnavailable {
			t.Fatalf("KindOf = %q (classified=%v), want %q (err=%v)", kind, ok, KindFormatUnavailable, err)
		}
	})
}
