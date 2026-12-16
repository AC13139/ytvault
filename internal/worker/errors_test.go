package worker

import (
	"fmt"
	"testing"

	"ytvault/internal/ytdlp"
)

// TestFailureCode: a task says what kind of failure it was, so that a video
// that is gone can be told apart from a session that was rate-limited
// (Issue #6).
func TestFailureCode(t *testing.T) {
	cases := map[ytdlp.Kind]string{
		ytdlp.KindRateLimit:         "rate_limited",
		ytdlp.KindBotCheck:          "bot_check",
		ytdlp.KindAgeGate:           "age_gate",
		ytdlp.KindCaptcha:           "captcha",
		ytdlp.KindAuth:              "auth_required",
		ytdlp.KindUnavail:           "unavailable",
		ytdlp.KindInternal:          "extractor_internal",
		ytdlp.KindNetwork:           "network",
		ytdlp.KindFormatUnavailable: "format_unavailable",
		ytdlp.KindCookieInvalid:     "cookie_invalid",
		ytdlp.KindUnknown:           "execution_failed",
	}
	for kind, want := range cases {
		err := fmt.Errorf("download https://example.com: %w", &ytdlp.Error{Kind: kind, Msg: "m"})
		if got := failureCode(err); got != want {
			t.Errorf("failureCode(%q) = %q, want %q", kind, got, want)
		}
	}

	// A failure that did not come from yt-dlp keeps the generic code.
	if got := failureCode(fmt.Errorf("something else")); got != "execution_failed" {
		t.Errorf("failureCode(other) = %q, want %q", got, "execution_failed")
	}
}
