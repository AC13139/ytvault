package ytdlp

import (
	"errors"
	"strings"
	"unicode/utf8"
)

// Kind classifies a yt-dlp failure.
//
// The caller has to tell a video that is gone from a session that was
// rate-limited: the first is a fact and needs no action, the second clears
// by itself and the queue should simply wait (Issue #6).
type Kind string

const (
	// KindUnknown is a failure that matches nothing else.
	KindUnknown Kind = "unknown"
	// KindRateLimit is YouTube throttling the session.
	KindRateLimit Kind = "rate_limited"
	// KindBotCheck is the player API refusing the request.
	KindBotCheck Kind = "bot_check"
	// KindAgeGate is a video that needs an age-verified session.
	KindAgeGate Kind = "age_gate"
	// KindCaptcha is a captcha challenge.
	KindCaptcha Kind = "captcha"
	// KindAuth is a request that needs a login.
	KindAuth Kind = "auth_required"
	// KindUnavail is a video that is private, deleted or members-only.
	KindUnavail Kind = "unavailable"
	// KindInternal is yt-dlp breaking on its own.
	KindInternal Kind = "extractor_internal"
	// KindNetwork is a connection that failed.
	KindNetwork Kind = "network"
	// KindFormatUnavailable is a video that does not offer the format the
	// request asked for, although it does offer formats.
	KindFormatUnavailable Kind = "format_unavailable"
	// KindNoFormats is a video whose format list holds no usable stream
	// at all — the formats exist but are only storyboards, or the list
	// is empty. Unlike a video without the requested format, this is
	// usually the session: a degraded player response on an exit that is
	// being throttled lists nothing worth downloading (Issue #79).
	KindNoFormats Kind = "no_formats"
	// KindCookieInvalid is the account cookies no longer being accepted
	// (Issue #75).
	KindCookieInvalid Kind = "cookie_invalid"
)

// Error is a yt-dlp failure with a classification and a message for the user.
type Error struct {
	// Kind says what kind of failure this was.
	Kind Kind
	// Msg is the sentence the user is shown.
	Msg string
	// Stderr is what yt-dlp said, truncated.
	Stderr string
	// Err is the underlying failure.
	Err error
}

// Error returns the message for the user, with yt-dlp's own words after it.
func (e *Error) Error() string {
	if e.Stderr == "" {
		return e.Msg
	}
	return e.Msg + " | " + e.Stderr
}

// Unwrap gives the underlying failure.
func (e *Error) Unwrap() error { return e.Err }

// maxStderrInMessage bounds how much of yt-dlp's output goes into the
// message a user sees. The full text stays in the log.
const maxStderrInMessage = 800

// withoutWarnings drops the lines yt-dlp marked as a warning.
//
// A warning says what to look at, not why the run failed. One of them
// ("the provided YouTube account cookies are no longer valid") would
// otherwise be read as the reason of a failure that has nothing to do with
// the cookies (Issue #64).
func withoutWarnings(stderr string) string {
	lines := strings.Split(stderr, "\n")
	kept := lines[:0]
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "WARNING:") {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

// cookieInvalidNeedles are the words yt-dlp uses when the account cookies
// are no longer accepted. The browser rotates them, and the file the user
// exported keeps the old values (Issue #75).
var cookieInvalidNeedles = []string{
	"no longer valid",
	"have been rotated",
	"rotated in the browser",
}

// CookieInvalid reports whether the output of a yt-dlp run says that the
// account cookies are no longer valid (Issue #75).
//
// The warning is a warning: the run does not fail because of it, and it
// says nothing about why the run failed. It is still the fact that decides
// whether a bot check is the session's doing or the cookies' — and the
// cookies are the thing a person can fix.
//
// The wording of the warning differs between the yt-dlp versions ("The
// provided YouTube account cookies are no longer valid" and "The cookies
// provided are no longer valid"), so the line has to mention the cookies
// and the words of the warning together.
func CookieInvalid(stderr string) bool {
	for _, line := range strings.Split(strings.ToLower(stderr), "\n") {
		if !strings.Contains(line, "cookie") {
			continue
		}
		if contains(line, cookieInvalidNeedles...) {
			return true
		}
	}
	return false
}

// Classify maps the output of a failed yt-dlp run to a Kind.
//
// The order matters. "Video unavailable. ... The current session has been
// rate-limited by YouTube" carries both an unavailability and a rate limit,
// and the rate limit is the one that matters — it clears by itself. The
// same goes for "Sign in to confirm you're not a bot", which also contains
// "Sign in".
func Classify(stderr string) Kind {
	kind := classifyOutput(stderr)
	// The account cookies the browser rotated are the reason behind most
	// of the bot checks: without a login YouTube sees a guest, and a
	// guest is what the bot check refuses. The warning that says so is
	// gone from the text below, so it is read here (Issue #75).
	//
	// A failure that has a reason of its own keeps it: a video that is
	// gone is gone whatever the cookies say.
	//
	// A video this session may not see is the exception: "members-only"
	// and "private" are said to the session that asks, not to the video.
	// A dead session is told the same thing about a video it would have
	// been allowed to watch, and the video would be skipped for good
	// (Issue #84).
	switch kind {
	case KindBotCheck, KindAuth, KindUnknown:
		if CookieInvalid(stderr) {
			return KindCookieInvalid
		}
	case KindUnavail:
		if CookieInvalid(stderr) && !videoIsGone(stderr) {
			return KindCookieInvalid
		}
	}
	return kind
}

// videoIsGone reports whether the message says that the video itself is
// gone, rather than that this session may not see it.
//
// "This video is no longer available" is about the video. "Private video"
// and "members-only" are about the session that asks, and a session that
// works may well be allowed to watch it (Issue #84).
func videoIsGone(stderr string) bool {
	s := strings.ToLower(withoutWarnings(stderr))
	return contains(s, "no longer available", "has been removed", "was removed")
}

// VideoIsGone tells whether yt-dlp said that the video itself is gone.
//
// A video that is really gone is not a video that waits for new cookies:
// it is gone for everybody (Issue #90).
func VideoIsGone(stderr string) bool {
	return videoIsGone(stderr)
}

// classifyOutput maps the output of a failed yt-dlp run to a Kind, with
// the warnings left out.
func classifyOutput(stderr string) Kind {
	s := strings.ToLower(withoutWarnings(stderr))
	switch {
	case contains(s, "rate-limited by youtube", "http error 429"):
		return KindRateLimit
	case contains(s, "not a bot"):
		return KindBotCheck
	case contains(s, "confirm your age", "age-restricted", "age restricted"):
		return KindAgeGate
	case contains(s, "captcha"):
		return KindCaptcha
	case contains(s, "private video", "members-only", "video unavailable", "this video is unavailable"):
		return KindUnavail
	case contains(s, "login required", "sign in to confirm", "cookies"):
		return KindAuth
	case contains(s, "cannot access local variable", "unboundlocalerror",
		"attributeerror", "nameerror", "keyerror", "traceback (most recent call last)"):
		return KindInternal
	case contains(s, "timed out", "connection reset", "connection aborted",
		"connection refused", "http error 5", "temporary failure in name resolution",
		// A transfer that died mid-way: "[download] Got error: N bytes
		// read, M more expected" and "0 bytes read. Giving up after 3
		// retries". They are a network failure that a resume continues
		// from, not an unknown failure (Issue #79).
		"more expected", "bytes read. giving up"):
		return KindNetwork
	case contains(s, "requested format is not available", "requested format not available"):
		// The weakest signal comes last: a message can carry a bot check,
		// an age gate or a login requirement along with it, and those say
		// what the user has to do. A format that is not on offer only
		// says that this attempt cannot work.
		return KindFormatUnavailable
	}
	return KindUnknown
}

// contains reports whether s holds any of the needles.
func contains(s string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

// kindMessage is the sentence the user is shown for each kind.
var kindMessage = map[Kind]string{
	KindRateLimit:         "YouTube 对这次会话限流了，最多持续一小时。队列会先停下，等冷却结束再继续。",
	KindBotCheck:          "YouTube 拒绝了这次下载（机器人检测）。会话或出口 IP 被标记了：请重新导出 cookies，或等限流冷却后再试。",
	KindAgeGate:           "这个视频有年龄限制，当前 cookies 没有通过年龄验证。",
	KindCaptcha:           "YouTube 出了验证码：换一份 cookies 或稍后再试。",
	KindAuth:              "YouTube 要求登录，请检查 cookies。",
	KindUnavail:           "这个视频已经不可用（私有 / 已删除 / 会员专属）。",
	KindInternal:          "yt-dlp 自身报错，不是这个视频的问题。",
	KindNetwork:           "网络错误。",
	KindFormatUnavailable: "这个视频没有可用的下载格式（请求的格式它没有提供）。",
	KindNoFormats:         "这个视频在当前会话下没有拿到任何可用的音视频格式（格式列表里只有故事板或为空）。通常是会话或出口被降级了，稍后再试会恢复。",
	KindCookieInvalid:     "cookies 已失效（浏览器把它们轮转了）。请重新导出 cookies 后重试；这个任务会等新的 cookies。",
	KindUnknown:           "下载失败。",
}

// KindOf returns the kind of a failure, when it is one that yt-dlp
// classified.
func KindOf(err error) (Kind, bool) {
	var yerr *Error
	if !errors.As(err, &yerr) {
		return KindUnknown, false
	}
	return yerr.Kind, true
}

// Message returns the sentence for a kind.
func Message(kind Kind) string {
	if m, ok := kindMessage[kind]; ok {
		return m
	}
	return kindMessage[KindUnknown]
}

// NewError builds a classified error from what yt-dlp printed.
func NewError(kind Kind, stderr string, err error) *Error {
	return &Error{
		Kind:   kind,
		Msg:    Message(kind),
		Stderr: truncateStderr(stderr),
		Err:    err,
	}
}

// StderrOf returns what yt-dlp said about a failure, when the failure is
// a classified one.
//
// It is empty for a failure that yt-dlp did not make.
func StderrOf(err error) string {
	var yerr *Error
	if errors.As(err, &yerr) {
		return yerr.Stderr
	}
	return ""
}

// truncateStderr keeps the end of yt-dlp's output, short enough for a
// message a user reads.
//
// The end is what matters: the reason a download failed is in its last
// lines, and the beginning is the progress of the transfer that came before
// it (Issue #64).
func truncateStderr(stderr string) string {
	stderr = strings.TrimSpace(stderr)
	if len(stderr) <= maxStderrInMessage {
		return stderr
	}
	cut := len(stderr) - maxStderrInMessage
	// The cut must not split a character in half.
	for cut < len(stderr) && !utf8.RuneStart(stderr[cut]) {
		cut++
	}
	return "…" + stderr[cut:]
}

// fallbackClient returns the player client to try when the first attempt
// failed, or an empty string when a second attempt would not help.
//
// The web client is deliberately not among them: it needs YouTube's JS
// challenge to be solved first, and without a JavaScript runtime it dies
// with an internal error ("cannot access local variable 'new_player_ytcfg'")
// that hides the real reason (Issue #29).
func fallbackClient(kind Kind) string {
	switch kind {
	case KindAgeGate:
		// The age gate is a session property; the mweb client asks for the
		// page differently and often gets past it.
		return "mweb"
	case KindCaptcha:
		// The tv client does not go through the web player's challenge.
		return "tv_embedded"
	}
	return ""
}
