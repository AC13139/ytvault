// Package validator filters exported cookies down to the configured domains,
// removes expired and malformed entries, and enforces the login-cookie check
// aligned with internal/ytdlp/ytdlp.go:206.
package validator

import (
	"errors"
	"strings"
	"time"

	"ytvault/cookie-sync/internal/model"
)

// ErrNoAuthCookies is returned when no valid login cookie is present.
var ErrNoAuthCookies = errors.New("no valid login cookies found")

// FilterStats reports how Filter narrowed the snapshot. Counts only; no
// cookie values.
type FilterStats struct {
	Input            int
	Kept             int
	DisallowedDomain int
	Expired          int
	Malformed        int
}

// HasUnsafeChars reports whether s contains characters that would break the
// tab-separated Netscape columns or inject a new record.
func HasUnsafeChars(s string) bool {
	return strings.ContainsAny(s, "\t\r\n\x00")
}

// Filter applies the domain allowlist, drops expired cookies and rejects
// malformed records (empty name/domain, unsafe control characters).
func Filter(cookies []model.Cookie, allowedDomains []string, now time.Time) ([]model.Cookie, FilterStats) {
	stats := FilterStats{Input: len(cookies)}
	kept := make([]model.Cookie, 0, len(cookies))
	nowUnix := now.Unix()
	for _, c := range cookies {
		if c.Name == "" ||
			HasUnsafeChars(c.Domain) || HasUnsafeChars(c.Path) ||
			HasUnsafeChars(c.Name) || HasUnsafeChars(c.Value) {
			stats.Malformed++
			continue
		}
		domain := strings.ToLower(strings.TrimSpace(c.Domain))
		if domain == "" {
			stats.Malformed++
			continue
		}
		if !domainAllowed(domain, allowedDomains) {
			stats.DisallowedDomain++
			continue
		}
		if c.ExpiresUTC != 0 && c.ExpiresUTC <= nowUnix {
			stats.Expired++
			continue
		}
		c.Domain = domain
		if c.Path == "" {
			c.Path = "/"
		}
		kept = append(kept, c)
	}
	stats.Kept = len(kept)
	return kept, stats
}

// ValidateAuth checks that at least one required login cookie is present with
// a non-empty value and (for persistent cookies) a future expiry. It returns
// the matched names only, never values.
func ValidateAuth(cookies []model.Cookie, required []string, now time.Time) ([]string, error) {
	nowUnix := now.Unix()
	present := make(map[string]bool, len(cookies))
	for _, c := range cookies {
		if c.Value == "" {
			continue
		}
		if c.ExpiresUTC != 0 && c.ExpiresUTC <= nowUnix {
			continue
		}
		present[c.Name] = true
	}
	matched := make([]string, 0, len(required))
	seen := make(map[string]bool, len(required))
	for _, name := range required {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		if present[name] {
			matched = append(matched, name)
		}
	}
	if len(matched) == 0 {
		return nil, ErrNoAuthCookies
	}
	return matched, nil
}

func domainAllowed(domain string, allowedDomains []string) bool {
	d := strings.TrimPrefix(domain, ".")
	if d == "" {
		return false
	}
	for _, a := range allowedDomains {
		a = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(a)), ".")
		if a == "" {
			continue
		}
		if d == a || strings.HasSuffix(d, "."+a) {
			return true
		}
	}
	return false
}
