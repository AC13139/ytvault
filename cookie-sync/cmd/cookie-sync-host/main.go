// Command cookie-sync-host receives a cookie snapshot from the browser
// extension over Native Messaging (stdio), filters and validates it, and
// atomically replaces the configured Netscape cookies.txt on success.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ytvault/cookie-sync/internal/config"
	"ytvault/cookie-sync/internal/formatter"
	"ytvault/cookie-sync/internal/notify"
	"ytvault/cookie-sync/internal/protocol"
	"ytvault/cookie-sync/internal/provider"
	"ytvault/cookie-sync/internal/sink"
	"ytvault/cookie-sync/internal/validator"
)

type options struct {
	configPath    string
	inputFixture  string
	safariCookies string
	outputTmp     string
	dryRun        bool
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	opts, err := parseFlags(args, stderr)
	if err != nil {
		return 2
	}
	nativeMode := opts.inputFixture == "" && opts.safariCookies == ""

	ctx := context.Background()
	resp := protocol.Response{
		Status:             "failed",
		AuthCookiesMatched: []string{},
	}
	var cfg *config.Config
	var source, profileTag string

	emit := func(code int) int {
		// Reply before the optional webhook so a slow webhook cannot delay
		// the Native Messaging response.
		if err := emitResponse(nativeMode, stdout, resp); err != nil {
			fmt.Fprintf(stderr, "cookie-sync: write response: %v\n", err)
			return 1
		}
		if cfg != nil {
			notifyWebhook(ctx, cfg, resp, stderr)
		}
		if nativeMode {
			// In the Native Messaging path the structured response
			// (ok:false + error_code) is the failure signal. A non-zero exit
			// makes the browser report only "Native host has exited" and drop
			// the error details. CLI/fixture mode still exits non-zero.
			return 0
		}
		return code
	}

	fail := func(errorCode, message string, code int) int {
		resp.OK = false
		resp.Status = "failed"
		resp.ErrorCode = errorCode
		resp.Message = message
		return emit(code)
	}

	configPath, err := resolveConfigPath(opts.configPath)
	if err != nil {
		fmt.Fprintf(stderr, "cookie-sync: %v\n", err)
		return fail("config_error", "invalid configuration", 1)
	}
	cfg, warnings, err := config.Load(configPath)
	for _, w := range warnings {
		fmt.Fprintf(stderr, "cookie-sync: warning: %s\n", w)
	}
	if err != nil {
		fmt.Fprintf(stderr, "cookie-sync: load config: %v\n", err)
		cfg = nil
		return fail("config_error", "invalid configuration", 1)
	}

	var p provider.Provider
	switch {
	case opts.inputFixture != "" && opts.safariCookies != "":
		fmt.Fprintln(stderr, "cookie-sync: --input-fixture and --safari-cookies are mutually exclusive")
		return 2
	case opts.safariCookies != "":
		p = provider.Safari{Path: opts.safariCookies}
	case opts.inputFixture != "":
		p = provider.File{Path: opts.inputFixture}
	default:
		p = provider.Bridge{Reader: stdin}
	}
	result, err := p.Fetch(ctx)
	source = sanitizeLogValue(result.Source, 32)
	profileTag = sanitizeLogValue(result.ProfileTag, 64)
	if err != nil {
		fmt.Fprintf(stderr, "cookie-sync: read request: %v\n", err)
		errorCode := "input_error"
		if errors.Is(err, protocol.ErrMessageTooLarge) {
			errorCode = "payload_too_large"
		} else if opts.safariCookies != "" {
			errorCode = "safari_error"
		}
		return fail(errorCode, "could not read cookie snapshot", 1)
	}

	now := time.Now()
	kept, stats := validator.Filter(result.Cookies, cfg.AllowedDomains, now)
	resp.CookieCount = len(kept)
	logSummary := func(status string) {
		line := fmt.Sprintf("cookie-sync: source=%q cookies_in=%d kept=%d disallowed=%d expired=%d malformed=%d auth=%v status=%s",
			source, stats.Input, stats.Kept, stats.DisallowedDomain, stats.Expired, stats.Malformed,
			resp.AuthCookiesMatched, status)
		if profileTag != "" {
			line += fmt.Sprintf(" profile_tag=%q", profileTag)
		}
		fmt.Fprintln(stderr, line)
	}

	if len(kept) == 0 {
		logSummary(resp.Status)
		return fail("no_cookies", "no usable cookies in request", 1)
	}
	authMatched, err := validator.ValidateAuth(kept, cfg.RequiredAuthCookies, now)
	if err != nil {
		logSummary(resp.Status)
		return fail("no_auth_cookies", "no valid login cookies in export", 1)
	}
	resp.AuthCookiesMatched = authMatched

	formatted, err := formatter.Format(kept)
	if err != nil {
		fmt.Fprintf(stderr, "cookie-sync: format: %v\n", err)
		logSummary(resp.Status)
		return fail("format_failed", "could not format cookies", 1)
	}

	if opts.dryRun {
		resp.OK = true
		resp.Status = "dry_run"
		resp.Message = "validated; dry run, nothing written"
		logSummary(resp.Status)
		return emit(0)
	}

	dst := cfg.OutputPath
	if opts.outputTmp != "" {
		dst = opts.outputTmp
	}
	if err := sink.WriteAtomic(dst, formatted, sink.Options{SMBCompat: cfg.SMBCompatMode}); err != nil {
		fmt.Fprintf(stderr, "cookie-sync: write output: %v\n", err)
		logSummary(resp.Status)
		return fail("write_failed", "could not write output file", 1)
	}
	resp.OK = true
	resp.Status = "written"
	resp.Message = "cookies written"
	logSummary(resp.Status)
	return emit(0)
}

func parseFlags(args []string, stderr io.Writer) (options, error) {
	var opts options
	// Browsers append their own arguments when launching a Native Messaging
	// host: Chrome/Edge pass the caller origin (and --parent-window=<handle>
	// on Windows); Firefox passes the extension ID or manifest path. Strip
	// those before flag parsing so they do not look like positional errors.
	filtered := make([]string, 0, len(args))
	expectValue := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if expectValue {
			filtered = append(filtered, arg)
			expectValue = false
			continue
		}
		if arg == "--" {
			filtered = append(filtered, args[i:]...)
			break
		}
		if name, value, isFlag := splitFlag(arg); isFlag {
			if name == "parent-window" {
				// Chrome's --parent-window=<handle> (or a split value).
				if value == "" && i+1 < len(args) {
					i++
				}
				continue
			}
			filtered = append(filtered, arg)
			if value == "" && flagTakesValue(name) {
				expectValue = true
			}
			continue
		}
		if isBrowserInjectedPositionalArg(arg) {
			continue
		}
		filtered = append(filtered, arg)
	}
	fs := flag.NewFlagSet("cookie-sync-host", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&opts.configPath, "config", "", "path to config.json (default: $COOKIE_SYNC_CONFIG or next to the binary)")
	fs.BoolVar(&opts.dryRun, "dry-run", false, "validate and format without writing the output file")
	fs.StringVar(&opts.inputFixture, "input-fixture", "", "read a plain JSON request from this file instead of Native Messaging stdin")
	fs.StringVar(&opts.safariCookies, "safari-cookies", "", "read macOS Safari Cookies.binarycookies from this path instead of Native Messaging stdin")
	fs.StringVar(&opts.outputTmp, "output-tmp", "", "write to this path instead of config output_path (testing)")
	if err := fs.Parse(filtered); err != nil {
		return options{}, err
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(stderr, "cookie-sync-host: unexpected positional arguments")
		return options{}, fmt.Errorf("unexpected positional arguments")
	}
	return opts, nil
}

func splitFlag(arg string) (name, value string, ok bool) {
	if !strings.HasPrefix(arg, "-") || arg == "-" {
		return "", "", false
	}
	trimmed := strings.TrimLeft(arg, "-")
	if trimmed == "" {
		return "", "", false
	}
	name, value, _ = strings.Cut(trimmed, "=")
	return name, value, true
}

func flagTakesValue(name string) bool {
	switch name {
	case "config", "input-fixture", "safari-cookies", "output-tmp":
		return true
	default:
		return false
	}
}

func isBrowserInjectedPositionalArg(arg string) bool {
	switch {
	case strings.HasPrefix(arg, "chrome-extension://"),
		strings.HasPrefix(arg, "moz-extension://"),
		strings.HasPrefix(arg, "safari-web-extension://"):
		return true
	case arg == "cookiesync@ytvault.local":
		return true
	case filepath.IsAbs(arg) && filepath.Base(arg) == "manifest.json":
		return true
	default:
		return false
	}
}

func resolveConfigPath(flagPath string) (string, error) {
	if flagPath != "" {
		return flagPath, nil
	}
	if envPath := os.Getenv("COOKIE_SYNC_CONFIG"); envPath != "" {
		return envPath, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate executable for config.json: %w; use --config or COOKIE_SYNC_CONFIG", err)
	}
	p := filepath.Join(filepath.Dir(exe), "config.json")
	if _, err := os.Stat(p); err != nil {
		return "", fmt.Errorf("config.json not found next to executable %s; set COOKIE_SYNC_CONFIG or --config", p)
	}
	return p, nil
}

func sanitizeLogValue(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) > maxRunes {
		runes = runes[:maxRunes]
	}
	var b strings.Builder
	for _, r := range runes {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func emitResponse(nativeMode bool, stdout io.Writer, resp protocol.Response) error {
	if nativeMode {
		return protocol.WriteMessage(stdout, resp)
	}
	data, err := json.MarshalIndent(resp, "", "  ")
	if err != nil {
		return err
	}
	_, err = stdout.Write(append(data, '\n'))
	return err
}

func notifyWebhook(ctx context.Context, cfg *config.Config, resp protocol.Response, stderr io.Writer) {
	if cfg.WebhookURL == "" {
		return
	}
	if cfg.WebhookOnFailureOnly && resp.OK {
		return
	}
	status := "failure"
	if resp.OK {
		status = "success"
	}
	payload := notify.Payload{
		Status:             status,
		CookieCount:        resp.CookieCount,
		AuthCookiesMatched: resp.AuthCookiesMatched,
		ErrorCode:          resp.ErrorCode,
	}
	notifyCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := notify.Send(notifyCtx, cfg.WebhookURL, payload); err != nil {
		fmt.Fprintf(stderr, "cookie-sync: webhook delivery failed: %v\n", err)
	}
}
