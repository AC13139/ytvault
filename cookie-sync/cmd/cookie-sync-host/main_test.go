package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"ytvault/cookie-sync/internal/protocol"
)

const (
	validFixture = "../../testdata/cookies_valid.json"
	guestFixture = "../../testdata/cookies_guest.json"
	goldenFile   = "../../testdata/expected.cookies.txt"
)

func writeTestConfig(t *testing.T, dir, outputPath string) string {
	t.Helper()
	cfg := map[string]any{
		"output_path":     outputPath,
		"allowed_domains": []string{".youtube.com", ".google.com"},
		"required_auth_cookies": []string{
			"SID", "HSID", "SSID", "LOGIN_INFO", "__Secure-1PSID", "__Secure-3PSID",
		},
		"webhook_url":             "",
		"webhook_on_failure_only": true,
		"smb_compat_mode":         false,
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func TestValidFixtureWritesGoldenFile(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "cookies.txt")
	cfg := writeTestConfig(t, dir, out)

	var stdout, stderr bytes.Buffer
	code := run([]string{"--config", cfg, "--input-fixture", validFixture}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	var resp protocol.Response
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v; stdout=%s", err, stdout.String())
	}
	if !resp.OK || resp.Status != "written" || resp.CookieCount != 4 {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if len(resp.AuthCookiesMatched) == 0 {
		t.Fatalf("expected matched auth cookies, got none")
	}

	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	want, err := os.ReadFile(goldenFile)
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	if string(got) != string(want) {
		t.Fatalf("output differs from golden:\n%s\nwant:\n%s", got, want)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(out)
		if err != nil {
			t.Fatalf("stat output: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("output permissions = %04o, want 0600", perm)
		}
	}
	for _, secret := range []string{"fixture-sid-value", "fixture-pref-value"} {
		if strings.Contains(stderr.String(), secret) || strings.Contains(stdout.String(), secret) {
			t.Fatalf("cookie value %q leaked to logs/response", secret)
		}
	}
}

func TestGuestFixtureDoesNotOverwriteExistingFile(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "cookies.txt")
	original := "ORIGINAL VALID COOKIES\n"
	if err := os.WriteFile(out, []byte(original), 0o600); err != nil {
		t.Fatalf("seed output: %v", err)
	}
	cfg := writeTestConfig(t, dir, out)

	var stdout, stderr bytes.Buffer
	code := run([]string{"--config", cfg, "--input-fixture", guestFixture}, strings.NewReader(""), &stdout, &stderr)
	if code == 0 {
		t.Fatalf("exit code = 0, want non-zero; stdout=%s", stdout.String())
	}
	var resp protocol.Response
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v; stdout=%s", err, stdout.String())
	}
	if resp.OK || resp.ErrorCode != "no_auth_cookies" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	if string(got) != original {
		t.Fatalf("existing output was modified: %q", got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".cookies.txt.tmp-") || e.Name() == "cookies.txt.lock" {
			t.Fatalf("leftover temp/lock file: %s", e.Name())
		}
	}
}

func TestDryRunDoesNotWriteOutput(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "cookies.txt")
	cfg := writeTestConfig(t, dir, out)

	var stdout, stderr bytes.Buffer
	code := run([]string{"--config", cfg, "--input-fixture", validFixture, "--dry-run"}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%s", code, stderr.String())
	}
	var resp protocol.Response
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !resp.OK || resp.Status != "dry_run" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("output file should not exist after dry run, stat err=%v", err)
	}
}

func TestSafariFixtureDryRun(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "cookies.txt")
	cfg := writeTestConfig(t, dir, out)
	var stdout, stderr bytes.Buffer
	code := run([]string{
		"--config", cfg,
		"--safari-cookies", "../../testdata/synthetic.binarycookies",
		"--dry-run",
	}, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
	var resp protocol.Response
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !resp.OK || resp.Status != "dry_run" || resp.CookieCount != 2 || len(resp.AuthCookiesMatched) == 0 {
		t.Fatalf("unexpected response: %+v", resp)
	}
}

func TestNativeMessagingStdioRoundTrip(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "cookies.txt")
	cfg := writeTestConfig(t, dir, out)

	fixture, err := os.ReadFile(validFixture)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var req protocol.Request
	if err := json.Unmarshal(fixture, &req); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}
	var stdin bytes.Buffer
	if err := protocol.WriteMessage(&stdin, req); err != nil {
		t.Fatalf("frame request: %v", err)
	}

	var stdout, stderr bytes.Buffer
	code := run([]string{"--config", cfg}, &stdin, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%s", code, stderr.String())
	}
	payload, err := protocol.ReadMessage(&stdout)
	if err != nil {
		t.Fatalf("read framed response: %v", err)
	}
	var resp protocol.Response
	if err := json.Unmarshal(payload, &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !resp.OK || resp.Status != "written" {
		t.Fatalf("unexpected response: %+v", resp)
	}
}
