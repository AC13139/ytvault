package mediaserver

import (
	"path/filepath"
	"testing"
	"time"
)

func d(y, m, day int) *time.Time {
	t := time.Date(y, time.Month(m), day, 12, 0, 0, 0, time.UTC)
	return &t
}

// TestSeasonLabelInvariant: the trailing number of the directory label must
// always equal the <season> number (S2 single mapping source).
func TestSeasonLabelInvariant(t *testing.T) {
	t2026 := *d(2026, 3, 15)
	cases := []struct {
		gran    string
		wantDir string
		wantNum int
	}{
		{GranularityYear, "Season 2026", 2026},
		{GranularityMonth, "Season 202603", 202603},
		{GranularityWeek, "Season 202611", 202611}, // ISO week of 2026-03-15
		{GranularitySingle, "Season 1", 1},
	}
	for _, c := range cases {
		dir, num := SeasonLabel(c.gran, t2026)
		if dir != c.wantDir || num != c.wantNum {
			t.Errorf("SeasonLabel(%q) = (%q,%d), want (%q,%d)", c.gran, dir, num, c.wantDir, c.wantNum)
		}
		// Invariant: the trailing number of the directory equals the season number.
		if dir != "Season 1" && dir[len("Season "):] != itoa(num) {
			t.Errorf("invariant broken: dir %q trailing != season %d", dir, num)
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func TestSeasonLabelSpecials(t *testing.T) {
	// Specials are handled by Plan (undated items); SeasonLabel itself always
	// receives a date. Zero-value date still yields a deterministic label.
	dir, num := SeasonLabel(GranularityYear, time.Time{})
	if dir == "" {
		t.Fatal("empty season dir")
	}
	if num != (time.Time{}).Year() {
		t.Errorf("unexpected season num %d", num)
	}
}

// TestDateEpisodeNumberOverflow: no collisions even beyond 99 same-day items.
func TestDateEpisodeNumberOverflow(t *testing.T) {
	day := *d(2024, 1, 2)
	seen := map[int]bool{}
	for seq := 1; seq <= 150; seq++ {
		n := DateEpisodeNumber(day, seq)
		if seen[n] {
			t.Fatalf("collision at seq %d: %d", seq, n)
		}
		seen[n] = true
	}
	// Monotone within the 1..99 range.
	if DateEpisodeNumber(day, 1) >= DateEpisodeNumber(day, 99) {
		t.Error("date episode numbers not ordered within a day")
	}
	// Different days never collide.
	next := *d(2024, 1, 3)
	if DateEpisodeNumber(next, 1) == DateEpisodeNumber(day, 1) {
		t.Error("different days collide")
	}
}

func testOpts() Options {
	return Options{
		Enabled:           true,
		SeasonGranularity: GranularityYear,
		EpisodeNumbering:  NumberingDate,
		RootFolder:        "Series",
		WriteNFO:          true,
		WriteThumbnails:   true,
		EpisodeFileFormat: "{{date}} - {{title}} S{{season}}E{{episode}}",
	}
}

func itemsForPlan() []Item {
	return []Item{
		{ID: "m1", VideoID: "v1", Title: "Alpha", UploadDate: d(2026, 3, 2), PlaylistIndex: 1},
		{ID: "m2", VideoID: "v2", Title: "Beta", UploadDate: d(2026, 3, 2), PlaylistIndex: 2},
		{ID: "m3", VideoID: "v3", Title: "Gamma", UploadDate: d(2026, 1, 15), PlaylistIndex: 3},
		{ID: "m4", VideoID: "v4", Title: "Delta", UploadDate: nil, PlaylistIndex: 4},
	}
}

func findEp(t *testing.T, eps []Episode, id string) Episode {
	t.Helper()
	for _, e := range eps {
		if e.ItemID == id {
			return e
		}
	}
	t.Fatalf("episode %s not found", id)
	return Episode{}
}

// TestPlanDateMode: same-day items get distinct sequence numbers (D1).
func TestPlanDateMode(t *testing.T) {
	eps := Plan(testOpts(), "/dl", "My Show", itemsForPlan(), nil)
	e1 := findEp(t, eps, "m1")
	e2 := findEp(t, eps, "m2")
	if e1.SeasonDirName != "Season 2026" || e2.SeasonDirName != "Season 2026" {
		t.Errorf("unexpected season dirs: %q / %q", e1.SeasonDirName, e2.SeasonDirName)
	}
	if e1.EpisodeNumber == e2.EpisodeNumber {
		t.Errorf("same-day episodes share number %d", e1.EpisodeNumber)
	}
	if e1.EpisodeNumber != 2026030201 || e2.EpisodeNumber != 2026030202 {
		t.Errorf("date mode numbers wrong: %d / %d", e1.EpisodeNumber, e2.EpisodeNumber)
	}
	// Undated → Specials, season 0.
	e4 := findEp(t, eps, "m4")
	if e4.SeasonKey != SpecialsSeasonKey || e4.SeasonNumber != 0 {
		t.Errorf("undated item not in Specials: %q / %d", e4.SeasonKey, e4.SeasonNumber)
	}
	if e4.Aired != "" {
		t.Errorf("Specials episode must have empty aired, got %q", e4.Aired)
	}
	if e4.EpisodeNumber != 1 {
		t.Errorf("Specials episode number should be 1, got %d", e4.EpisodeNumber)
	}
}

// TestPlanAscendingDescending: full-rank ordering per mode.
func TestPlanAscendingDescending(t *testing.T) {
	asc := testOpts()
	asc.EpisodeNumbering = NumberingAscending
	eps := Plan(asc, "/dl", "Show", itemsForPlan(), nil)
	oldest := findEp(t, eps, "m3") // 2025-12-30 → rank 1
	newest := findEp(t, eps, "m2") // latest of 2026-03-02
	if oldest.EpisodeNumber != 1 {
		t.Errorf("ascending: oldest should be E1, got %d", oldest.EpisodeNumber)
	}
	if newest.EpisodeNumber != 3 {
		t.Errorf("ascending: newest should be E3, got %d", newest.EpisodeNumber)
	}

	desc := testOpts()
	desc.EpisodeNumbering = NumberingDescending
	eps = Plan(desc, "/dl", "Show", itemsForPlan(), nil)
	if findEp(t, eps, "m2").EpisodeNumber != 1 {
		t.Error("descending: newest should be E1")
	}
	if findEp(t, eps, "m3").EpisodeNumber != 3 {
		t.Error("descending: oldest should be E3")
	}
}

// TestPlanIdempotent: identical inputs → identical outputs (reorganize
// re-runs must be no-ops).
func TestPlanIdempotent(t *testing.T) {
	first := Plan(testOpts(), "/dl", "My Show", itemsForPlan(), nil)
	for i := 0; i < 3; i++ {
		again := Plan(testOpts(), "/dl", "My Show", itemsForPlan(), nil)
		if len(again) != len(first) {
			t.Fatalf("plan length changed: %d vs %d", len(again), len(first))
		}
		for j := range first {
			if again[j] != first[j] {
				t.Errorf("run %d: episode %d differs:\n%+v\n%+v", i, j, first[j], again[j])
			}
		}
	}
}

// TestPlanExtensionAndLayout: exts respected, file triple laid out together.
func TestPlanExtensionAndLayout(t *testing.T) {
	eps := Plan(testOpts(), "/dl", "My Show", itemsForPlan(), map[string]string{"m1": "mkv"})
	e := findEp(t, eps, "m1")
	if filepath.Ext(e.VideoPath) != ".mkv" {
		t.Errorf("ext not honored: %s", e.VideoPath)
	}
	if e.NFOPath != e.VideoPath[:len(e.VideoPath)-4]+".nfo" {
		t.Errorf("nfo path mismatched: %s vs %s", e.NFOPath, e.VideoPath)
	}
	want := e.VideoPath[:len(e.VideoPath)-4] + "-thumb.jpg"
	if e.ThumbPath != want {
		t.Errorf("thumb path mismatched: %s vs %s", e.ThumbPath, want)
	}
}

// TestAppendEpisodeNumber: D2 append semantics for descending mode — the
// anchor is the stored number of organized siblings, never the full-plan rank.
func TestAppendEpisodeNumber(t *testing.T) {
	desc := testOpts()
	desc.EpisodeNumbering = NumberingDescending
	items := []Item{
		{ID: "old1", VideoID: "a", Title: "Old", UploadDate: d(2026, 1, 10), PlaylistIndex: 1},
		{ID: "old2", VideoID: "b", Title: "Newer", UploadDate: d(2026, 2, 10), PlaylistIndex: 2},
		{ID: "new1", VideoID: "c", Title: "Brand new", UploadDate: d(2026, 3, 10), PlaylistIndex: 3},
	}
	// Organized siblings hold stored numbers (from a previous full plan).
	organized := map[string]int{"old1": 3, "old2": 2}
	if got := AppendEpisodeNumber(desc, "/dl", "Show", items, organized, "new1"); got != 4 {
		t.Errorf("append number = %d, want 4 (max stored 3 + 1)", got)
	}
	// Fresh season with no organized siblings → full-plan rank of the target.
	if got := AppendEpisodeNumber(desc, "/dl", "Show", items[:1], map[string]int{}, "old1"); got != 1 {
		t.Errorf("fresh season append = %d, want 1", got)
	}
	// One organized sibling at 1 → append 2.
	if got := AppendEpisodeNumber(desc, "/dl", "Show", items[:2], map[string]int{"old1": 1}, "old2"); got != 2 {
		t.Errorf("append after single organized = %d, want 2", got)
	}
}

// TestPlanUniqueBases: identical over-long titles must still yield unique
// base names (episode numbers survive the length budget), and duplicate base
// names trigger the videoID collision suffix.
func TestPlanUniqueBases(t *testing.T) {
	long := strings_Repeat("同一段超长标题", 20) // > 120 runes, identical for all
	var items []Item
	for i := 0; i < 20; i++ {
		items = append(items, Item{
			ID: ids_("m", i), VideoID: ids_("v", i), Title: long,
			UploadDate: d(2026, 3, 2), PlaylistIndex: i + 1,
		})
	}
	eps := Plan(testOpts(), "/dl", "Show", items, nil)
	seen := map[string]bool{}
	for _, e := range eps {
		key := e.SeasonDirName + "/" + e.BaseName
		if seen[key] {
			t.Fatalf("duplicate base name across identical titles: %q", key)
		}
		seen[key] = true
		if len([]rune(e.BaseName)) > 120 {
			t.Errorf("base exceeds budget: %d runes", len([]rune(e.BaseName)))
		}
	}
	// The collision suffix mechanism itself: forced via LocalizeEpisode.
	eps2 := Plan(testOpts(), "/dl", "Show", items[:1], nil)
	withSuffix := LocalizeEpisode(eps2[0], "mp4", " [vXYZ]")
	if !contains(withSuffix.BaseName, "vXYZ") {
		t.Errorf("collision suffix not applied: %q", withSuffix.BaseName)
	}
}

func strings_Repeat(s string, n int) string {
	out := ""
	for i := 0; i < n; i++ {
		out += s
	}
	return out
}

func ids_(prefix string, i int) string {
	return prefix + itoa(i)
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}

func TestLocalizeEpisode(t *testing.T) {
	eps := Plan(testOpts(), "/dl", "Show", itemsForPlan(), nil)
	e := eps[0]
	loc := LocalizeEpisode(e, "webm", " [xyz]")
	if filepath.Ext(loc.VideoPath) != ".webm" {
		t.Errorf("ext not applied: %s", loc.VideoPath)
	}
	if !contains(loc.BaseName, "xyz") {
		t.Errorf("suffix not applied: %q", loc.BaseName)
	}
	if loc.SeasonNumber != e.SeasonNumber || loc.EpisodeNumber != e.EpisodeNumber {
		t.Error("localize must not change numbering")
	}
}
