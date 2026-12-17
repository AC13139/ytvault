package ytdlp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// rewriteCookiesYTDLP is a yt-dlp that rewrites its --cookies file the way
// the real one does: it drops the login cookies and writes a visitor jar back.
const rewriteCookiesYTDLP = `#!/bin/sh
for a in "$@"; do
  case "$prev" in --cookies) jar="$a";; esac
  prev="$a"
done
if [ -n "$jar" ]; then
  printf '# Netscape HTTP Cookie File\n' > "$jar"
  printf '.youtube.com\tTRUE\t/\tTRUE\t1799999999\tVISITOR_INFO1_LIVE\tv\n' >> "$jar"
fi
echo "ERROR: [youtube] X: Sign in to confirm you're not a bot." >&2
exit 1
`

// TestDownloadDoesNotOverwriteTheUserCookies: a failed download must not
// destroy the login cookies the user uploaded.
//
// yt-dlp writes the cookie jar back to the file it was given. When YouTube
// rejects the session — which is what a bot check means — the jar it saves
// is a plain visitor jar, so writing it back over the uploaded file loses
// the login session for good. The download has to work on a copy.
func TestDownloadDoesNotOverwriteTheUserCookies(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "yt-dlp")
	if err := os.WriteFile(fake, []byte(rewriteCookiesYTDLP), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	cookies := filepath.Join(dir, "cookies.txt")
	original := "# Netscape HTTP Cookie File\n" +
		".youtube.com\tTRUE\t/\tTRUE\t1799999999\tSID\tlogin-value\n" +
		".youtube.com\tTRUE\t/\tTRUE\t1799999999\tSSID\tlogin-value\n"
	if err := os.WriteFile(cookies, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("YTVAULT_COOKIES_PATH", cookies)

	// A download that fails the way a bot check does.
	_, _, err := runYTDLP(t.Context(), downloadArgs())
	if err == nil {
		t.Fatal("the download should have failed")
	}

	after, err := os.ReadFile(cookies)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != original {
		t.Fatalf("the uploaded cookies were rewritten:\ngot:  %q\nwant: %q", after, original)
	}
	if !strings.Contains(string(after), "SID") {
		t.Fatal("the login cookie is gone")
	}
}

// TestEveryYtdlpRunWorksOnACopy: no yt-dlp invocation may be handed the
// user's cookie file.
//
// The download is not the only run that carries --cookies: indexing, search,
// poster lookup and probing all build their arguments from baseArgs too, and
// the scheduler runs them far more often than a download. Each one has to
// get a scratch copy, or a single bot check during a routine index destroys
// the login session.
func TestEveryYtdlpRunWorksOnACopy(t *testing.T) {
	ops := []struct {
		name string
		run  func() error
	}{
		{"download", func() error {
			_, _, err := runYTDLP(t.Context(), downloadArgs())
			return err
		}},
		{"index", func() error {
			_, _, _, err := Index("https://www.youtube.com/watch?v=dQw4w9WgXcQ", "")
			return err
		}},
		{"search", func() error {
			_, err := Search("test", 1)
			return err
		}},
		{"poster", func() error {
			_, err := FetchPosterURL("https://www.youtube.com/watch?v=dQw4w9WgXcQ")
			return err
		}},
		{"probe", func() error {
			_, err := ProbeVideo("https://www.youtube.com/watch?v=dQw4w9WgXcQ")
			return err
		}},
	}

	for _, op := range ops {
		t.Run(op.name, func(t *testing.T) {
			dir := t.TempDir()
			fake := filepath.Join(dir, "yt-dlp")
			if err := os.WriteFile(fake, []byte(rewriteCookiesYTDLP), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

			cookies := filepath.Join(dir, "cookies.txt")
			original := "# Netscape HTTP Cookie File\n" +
				".youtube.com\tTRUE\t/\tTRUE\t1799999999\tSID\tlogin-value\n"
			if err := os.WriteFile(cookies, []byte(original), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("YTVAULT_COOKIES_PATH", cookies)

			if err := op.run(); err == nil {
				t.Log("the operation succeeded, but the check is about the cookie file")
			}

			after, err := os.ReadFile(cookies)
			if err != nil {
				t.Fatal(err)
			}
			if string(after) != original {
				t.Fatalf("the uploaded cookies were rewritten: %q", after)
			}
		})
	}
}

// TestValidateCookiesDoesNotOverwriteTheUserCookies: validating the uploaded
// file must not hand it to yt-dlp either.
func TestValidateCookiesDoesNotOverwriteTheUserCookies(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "yt-dlp")
	if err := os.WriteFile(fake, []byte(rewriteCookiesYTDLP), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	cookies := filepath.Join(dir, "cookies.txt")
	original := "# Netscape HTTP Cookie File\n" +
		".youtube.com\tTRUE\t/\tTRUE\t1799999999\tSID\tlogin-value\n"
	if err := os.WriteFile(cookies, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("YTVAULT_COOKIES_PATH", cookies)

	if err := ValidateCookies(cookies); err == nil {
		t.Fatal("validation should have failed")
	}
	after, err := os.ReadFile(cookies)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != original {
		t.Fatalf("the uploaded cookies were rewritten: %q", after)
	}
}

// TestWithCookieCopyPointsAtACopy: the --cookies argument must name the
// scratch copy, not the user's file.
func TestWithCookieCopyPointsAtACopy(t *testing.T) {
	dir := t.TempDir()
	cookies := filepath.Join(dir, "cookies.txt")
	if err := os.WriteFile(cookies, []byte("# Netscape HTTP Cookie File\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("YTVAULT_COOKIES_PATH", cookies)

	args, cleanup := withCookieCopy([]string{"--cookies", cookies, "--skip-download"})
	defer cleanup()

	if args[0] != "--cookies" {
		t.Fatalf("the argument order changed: %v", args)
	}
	if args[1] == cookies {
		t.Fatal("yt-dlp still gets the user's cookie file")
	}
	data, err := os.ReadFile(args[1])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "Netscape") {
		t.Fatalf("the copy does not hold the cookies: %q", data)
	}
}

// fakeStderrYTDLP puts a yt-dlp at the front of PATH that always fails
// with the given text on stderr.
func fakeStderrYTDLP(t *testing.T, stderr string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"echo \"$FAKE_YTDLP_STDERR\" >&2\n" +
		"exit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "yt-dlp"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_YTDLP_STDERR", stderr)
}

// TestTheCheckThatFailedIsNotAVerdictAboutTheCookies: a route that is
// cut off makes the check fail, and that says nothing about the cookies.
// The verdict has to tell the two apart, or a queue waits for cookies
// that are fine (Issue #91).
func TestTheCheckThatFailedIsNotAVerdictAboutTheCookies(t *testing.T) {
	fakeStderrYTDLP(t, "WARNING: [youtube] [SSL: UNEXPECTED_EOF_WHILE_READING] EOF occurred in violation of protocol")

	cookies := filepath.Join(t.TempDir(), "cookies.txt")
	original := "# Netscape HTTP Cookie File\n" +
		".youtube.com\tTRUE\t/\tTRUE\t1799999999\tSID\tlogin-value\n"
	if err := os.WriteFile(cookies, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}

	verdict := CheckCookieFile(t.Context(), cookies)
	if verdict.Stale {
		t.Fatalf("the check failed, but the cookies were called stale: %+v", verdict)
	}
	if verdict.Valid {
		t.Fatalf("the check failed, but the cookies were called valid: %+v", verdict)
	}
	if !verdict.Failed {
		t.Fatalf("the failed check is not marked as failed: %+v", verdict)
	}
	// The reason belongs to the user: it is what tells them that their
	// cookies are not the problem.
	if !strings.Contains(verdict.Message, "SSL") {
		t.Fatalf("the message does not carry the reason: %q", verdict.Message)
	}
}

// TestTheCheckNamesTheRotatedCookies: a check that gets through and hears
// that the cookies are no longer valid is a verdict about the cookies.
func TestTheCheckNamesTheRotatedCookies(t *testing.T) {
	fakeStderrYTDLP(t, "WARNING: [youtube] The provided YouTube account cookies are no longer valid.")

	cookies := filepath.Join(t.TempDir(), "cookies.txt")
	original := "# Netscape HTTP Cookie File\n" +
		".youtube.com\tTRUE\t/\tTRUE\t1799999999\tSID\tlogin-value\n"
	if err := os.WriteFile(cookies, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}

	verdict := CheckCookieFile(t.Context(), cookies)
	if !verdict.Stale {
		t.Fatalf("the rotated cookies are not named: %+v", verdict)
	}
	if verdict.Failed {
		t.Fatalf("the check got through, so it did not fail: %+v", verdict)
	}
}
