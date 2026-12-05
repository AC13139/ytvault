package mediaserver

import (
	"strings"
	"unicode/utf8"
)

// windowsReserved are filenames Windows refuses regardless of extension.
var windowsReserved = func() map[string]bool {
	m := map[string]bool{}
	for _, n := range []string{"CON", "PRN", "AUX", "NUL"} {
		m[n] = true
	}
	for i := 0; i <= 9; i++ {
		m["COM"+string(rune('0'+i))] = true
		m["LPT"+string(rune('0'+i))] = true
	}
	return m
}()

// maxNameRunes bounds every sanitized name so full paths stay well below the
// Windows 260-character limit (season dirs ≤30, series dirs ≤60, files ≤120).
const maxNameRunes = 120

// maxNameBytes bounds a single path component under the POSIX 255-byte
// filename limit, leaving headroom for suffixes like ".mp4" and "-thumb.jpg".
// Rune budgets alone are not enough: a 120-rune CJK title is up to 360 bytes,
// which made files silently invisible inside Docker/Emby bind mounts
// (PathTooLongException on directory enumeration, 2026-12-05).
const maxNameBytes = 240

// SanitizeName makes a user- or YouTube-supplied string safe as a file or
// directory name on Linux, macOS, Windows, and SMB/NAS shares. Unicode and
// CJK are preserved; truncation never splits a UTF-8 rune.
func SanitizeName(name string, maxRunes int) string {
	name = strings.TrimSpace(name)

	var b strings.Builder
	for _, r := range name {
		switch {
		case r < 0x20 || r == 0x7f:
			b.WriteRune('_') // control characters
		case strings.ContainsRune(`<>:"/\|?*`, r):
			b.WriteRune('_') // illegal on Windows / breaks path structure
		default:
			b.WriteRune(r)
		}
	}
	name = b.String()

	// Windows: names must not end with a dot or a space.
	name = strings.Trim(name, " .")

	// Neutralize traversal patterns (store.SanitizeCollectionName convention).
	// Applied after the trim so "..." collapses to "" instead of leaving a
	// stray underscore.
	name = strings.ReplaceAll(name, "..", "_")

	// Windows: reserved device names (case-insensitive).
	if windowsReserved[strings.ToUpper(name)] {
		name = "_" + name
	}

	if maxRunes <= 0 || maxRunes > maxNameRunes {
		maxRunes = maxNameRunes
	}
	name = truncateRunes(name, maxRunes)
	name = truncateBytes(name, maxNameBytes)
	name = strings.Trim(name, " .")

	if name == "" {
		return "untitled"
	}
	return name
}

// truncateRunes cuts s to at most maxRunes runes without splitting a UTF-8
// sequence.
func truncateRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes])
}

// truncateBytes cuts s to at most maxBytes UTF-8 bytes without splitting a
// rune. Use for POSIX filename limits, which count bytes, not runes.
func truncateBytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := s[:maxBytes]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut
}

// SanitizeTitle is SanitizeName with the episode-filename length budget.
func SanitizeTitle(title string) string {
	return SanitizeName(title, maxNameRunes)
}

// SanitizeSeriesName is SanitizeName with the series-directory budget.
func SanitizeSeriesName(name string) string {
	return SanitizeName(name, 60)
}
