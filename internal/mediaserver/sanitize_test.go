package mediaserver

import (
	"strings"
	"testing"

	"ytvault/internal/models"
)

// TestSanitizeName: SMB/NAS/Windows-safe names with CJK preserved.
func TestSanitizeName(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"clean-name", "clean-name"},
		{`bad<>:"/\|?*name`, "bad_________name"},
		{"trailing dots...", "trailing dots"},
		{"trailing space  ", "trailing space"},
		{"王志安 新闻空间", "王志安 新闻空间"}, // CJK preserved
		{"控制\x01字符", "控制_字符"},    // control chars
		{"CON", "_CON"},          // Windows reserved
		{"com1", "_com1"},        // case-insensitive
		{"", "untitled"},         // empty
		{"   ", "untitled"},      // whitespace only
		{"...", "untitled"},      // dots only
		{"a/b\\c", "a_b_c"},      // path separators
	}
	for _, c := range cases {
		got := SanitizeName(c.in, 120)
		if got != c.want {
			t.Errorf("SanitizeName(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestSanitizeNameTruncateUTF8: truncation never splits a rune and honors budget.
func TestSanitizeNameTruncateUTF8(t *testing.T) {
	long := strings.Repeat("汉", 200)
	got := SanitizeName(long, 30)
	if len([]rune(got)) != 30 {
		t.Fatalf("rune count = %d, want 30", len([]rune(got)))
	}
	// Result must still be valid UTF-8 (no split runes).
	if strings.Repeat("汉", 30) != got {
		t.Errorf("CJK truncation produced %q", got)
	}
}

// TestSanitizeNameTrailingDotAfterTruncation: trimming happens after cut.
func TestSanitizeNameTrailingDotAfterTruncation(t *testing.T) {
	in := strings.Repeat("a", 118) + ". "
	got := SanitizeName(in, 120)
	if strings.HasSuffix(got, ".") || strings.HasSuffix(got, " ") {
		t.Errorf("trailing dot/space survived: %q", got)
	}
}

func TestResolveOptions(t *testing.T) {
	// Defaults when settings nil.
	o := Resolve(nil, nil)
	if o.Enabled {
		t.Error("nil settings must be disabled")
	}
	if o.SeasonGranularity != GranularityYear || o.EpisodeNumbering != NumberingDate || o.RootFolder != "Series" {
		t.Errorf("unexpected defaults: %+v", o)
	}

	// Override forces enable and granularity even when global is disabled.
	force := true
	gran := GranularityWeek
	o = Resolve(nil, &models.SeriesOverride{Enabled: &force, SeasonGranularity: &gran})
	if !o.Enabled || o.SeasonGranularity != GranularityWeek {
		t.Errorf("override not applied: %+v", o)
	}

	// Invalid values fall back to defaults.
	o = Resolve(&models.SeriesSettings{SeasonGranularity: "bogus", EpisodeNumbering: "nope"}, nil)
	if o.SeasonGranularity != GranularityYear || o.EpisodeNumbering != NumberingDate {
		t.Errorf("invalid values not normalized: %+v", o)
	}

	// Root folder is sanitized.
	o = Resolve(&models.SeriesSettings{RootFolder: "../../etc"}, nil)
	if strings.ContainsAny(o.RootFolder, `/\.`) || o.RootFolder == "" {
		t.Errorf("root folder unsafe: %q", o.RootFolder)
	}
}
