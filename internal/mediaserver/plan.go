package mediaserver

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Item is the planning-relevant view of a media item.
type Item struct {
	ID            string
	VideoID       string
	Title         string
	UploadDate    *time.Time
	PlaylistIndex int
}

// EpisodeMeta carries the NFO payload for one episode.
type EpisodeMeta struct {
	Title       string // falls back to the item title
	Description string
	DurationMin int
}

// Episode is the planned on-disk layout for one media item.
type Episode struct {
	ItemID        string
	VideoID       string
	SeriesDir     string
	SeasonDirName string // "Season 2026" / "Season 202612" / "Season 202649" / "Season 1" / "Specials"
	SeasonKey     string // "2026" / "202612" / "202649" / "1" / "Specials"
	SeasonNumber  int    // 0 = Specials
	EpisodeNumber int
	BaseName      string // sanitized, unique within the season dir, no extension
	Aired         string // "2006-01-02" or "" when unknown
	Dir           string
	VideoPath     string
	NFOPath       string
	ThumbPath     string
}

// SeasonLabel is the single source of truth for season naming: the directory
// label and the NFO <season> number are produced together so the trailing
// number of the directory always equals the season number.
func SeasonLabel(granularity string, t time.Time) (dir string, num int) {
	switch granularity {
	case GranularityMonth:
		n := t.Year()*100 + int(t.Month())
		return fmt.Sprintf("Season %d", n), n
	case GranularityWeek:
		y, w := t.ISOWeek()
		n := y*100 + w
		return fmt.Sprintf("Season %d", n), n
	case GranularitySingle:
		return "Season 1", 1
	default: // GranularityYear
		return fmt.Sprintf("Season %d", t.Year()), t.Year()
	}
}

// dateCode renders a time as YYYYMMDD (the sortable date code).
func dateCode(t time.Time) int {
	return t.Year()*10000 + int(t.Month())*100 + t.Day()
}

// DateEpisodeNumber implements the "date" numbering mode (decision D1):
// YYYYMMDD*100 + seq-within-day (1..99). For days with more than 99 items
// the code switches to YYYYMMDD*1000 + (seq-99); ordering may interleave
// with neighbouring days but episode numbers never collide.
func DateEpisodeNumber(t time.Time, seq int) int {
	base := dateCode(t)
	if seq <= 99 {
		return base*100 + seq
	}
	return base*1000 + (seq - 99)
}

// EpisodeBaseName renders the file base name of an episode. It is exported
// so a caller that changes an episode's number can render the name that goes
// with it.
func EpisodeBaseName(opts Options, rawTitle string, ep Episode) string {
	return episodeFileBase(opts.EpisodeFileFormat, rawTitle, ep)
}

// episodeFileBase renders the naming template into a file base (no extension).
func episodeFileBase(format, rawTitle string, ep Episode) string {
	titleBudget := maxNameRunes
	title := SanitizeTitle(rawTitle)

	// Reserve room for everything except the title token.
	fixed := episodeFileBaseWith(format, "", ep)
	if n := utf8Len(fixed); n < titleBudget {
		titleBudget -= n
	}
	if utf8Len(title) > titleBudget {
		title = truncateRunes(title, titleBudget)
		title = strings.Trim(title, " .")
	}

	base := episodeFileBaseWith(format, title, ep)
	// Clean up artifacts of an empty {{date}} ("Specials" episodes).
	base = strings.TrimSpace(base)
	base = strings.TrimPrefix(base, "- ")
	base = strings.ReplaceAll(base, "  ", " ")
	base = strings.Trim(base, " .")
	if base == "" {
		base = ep.VideoID
	}
	return SanitizeName(base, maxNameRunes)
}

func episodeFileBaseWith(format, title string, ep Episode) string {
	r := strings.NewReplacer(
		"{{title}}", title,
		"{{season}}", fmt.Sprintf("%d", ep.SeasonNumber),
		"{{episode}}", fmt.Sprintf("%d", ep.EpisodeNumber),
		"{{date}}", ep.Aired,
		"{{id}}", ep.VideoID,
	)
	return r.Replace(format)
}

func utf8Len(s string) int { return len([]rune(s)) }

// Plan assigns seasons, episode numbers, and target paths to every item of a
// single source. It is a pure function: identical inputs yield identical
// outputs, so re-running a reorganize is idempotent.
//
// Undated items go to Specials (season 0). exts maps item ID → file extension
// (without dot); missing entries default to "mp4".
func Plan(opts Options, downloadDir, seriesName string, items []Item, exts map[string]string) []Episode {
	seriesDir := filepath.Join(downloadDir, opts.RootFolder, SanitizeSeriesName(seriesName))

	dated := make([]Item, 0, len(items))
	undated := make([]Item, 0)
	for _, it := range items {
		if it.UploadDate != nil {
			dated = append(dated, it)
		} else {
			undated = append(undated, it)
		}
	}
	sort.SliceStable(dated, func(i, j int) bool {
		a, b := dated[i], dated[j]
		if !a.UploadDate.Equal(*b.UploadDate) {
			return a.UploadDate.Before(*b.UploadDate)
		}
		if a.PlaylistIndex != b.PlaylistIndex {
			return a.PlaylistIndex < b.PlaylistIndex
		}
		return a.ID < b.ID
	})
	sort.SliceStable(undated, func(i, j int) bool {
		a, b := undated[i], undated[j]
		if a.PlaylistIndex != b.PlaylistIndex {
			return a.PlaylistIndex < b.PlaylistIndex
		}
		return a.ID < b.ID
	})

	type group struct {
		dir      string
		key      string
		num      int
		items    []Item
		specials bool
	}
	groups := map[string]*group{}
	var groupOrder []string
	addGroup := func(dir, key string, num int, specials bool) *group {
		if g, ok := groups[key]; ok {
			return g
		}
		g := &group{dir: dir, key: key, num: num, specials: specials}
		groups[key] = g
		groupOrder = append(groupOrder, key)
		return g
	}

	seqPerDay := map[int]int{}
	for _, it := range dated {
		seasonDir, seasonNum := SeasonLabel(opts.SeasonGranularity, *it.UploadDate)
		g := addGroup(seasonDir, fmt.Sprintf("%d", seasonNum), seasonNum, false)
		g.items = append(g.items, it)
	}
	if len(undated) > 0 {
		g := addGroup(SpecialsSeasonKey, SpecialsSeasonKey, SpecialsSeasonNumber, true)
		g.items = append(g.items, undated...)
	}

	var out []Episode
	usedBases := map[string]map[string]bool{}
	for _, key := range groupOrder {
		g := groups[key]
		dir := filepath.Join(seriesDir, g.dir)
		if usedBases[key] == nil {
			usedBases[key] = map[string]bool{}
		}

		for idx, it := range g.items {
			ep := Episode{
				ItemID:        it.ID,
				VideoID:       it.VideoID,
				SeriesDir:     seriesDir,
				SeasonDirName: g.dir,
				SeasonKey:     g.key,
				SeasonNumber:  g.num,
				Aired:         "",
				Dir:           dir,
			}
			if it.UploadDate != nil {
				ep.Aired = it.UploadDate.Format("2006-01-02")
			}

			switch {
			case g.specials:
				ep.EpisodeNumber = idx + 1
			case opts.EpisodeNumbering == NumberingDate:
				day := dateCode(*it.UploadDate)
				seq := seqPerDay[day] + 1
				seqPerDay[day] = seq
				ep.EpisodeNumber = DateEpisodeNumber(*it.UploadDate, seq)
			case opts.EpisodeNumbering == NumberingDescending:
				ep.EpisodeNumber = len(g.items) - idx // newest (last) = 1
			default: // NumberingAscending
				ep.EpisodeNumber = idx + 1
			}

			ep.BaseName = episodeFileBase(opts.EpisodeFileFormat, it.Title, ep)
			if usedBases[key][ep.BaseName] {
				// Append the video-ID tag after byte truncation so the tag
				// always survives (it is the collision disambiguator).
				tag := " [" + it.VideoID + "]"
				ep.BaseName = truncateBytes(SanitizeName(ep.BaseName, maxNameRunes), maxNameBytes-len(tag)) + tag
			}
			usedBases[key][ep.BaseName] = true

			ext := "mp4"
			if e := exts[it.ID]; e != "" {
				ext = strings.TrimPrefix(e, ".")
			}
			ep.VideoPath = filepath.Join(dir, ep.BaseName+"."+ext)
			ep.NFOPath = filepath.Join(dir, ep.BaseName+".nfo")
			ep.ThumbPath = filepath.Join(dir, ep.BaseName+"-thumb.jpg")
			out = append(out, ep)
		}
	}
	return out
}

// LocalizeEpisode re-renders an episode's derived file names with a concrete
// extension and an optional collision suffix appended to the base name. The
// base is re-trimmed to make room for the suffix so the suffix itself always
// survives.
func LocalizeEpisode(ep Episode, ext, suffix string) Episode {
	if suffix != "" {
		budget := maxNameRunes - utf8Len(suffix)
		ep.BaseName = truncateBytes(SanitizeName(ep.BaseName, budget), maxNameBytes-len(suffix)) + suffix
	}
	ext = strings.TrimPrefix(ext, ".")
	if ext == "" {
		ext = "mp4"
	}
	ep.VideoPath = filepath.Join(ep.Dir, ep.BaseName+"."+ext)
	ep.NFOPath = filepath.Join(ep.Dir, ep.BaseName+".nfo")
	ep.ThumbPath = filepath.Join(ep.Dir, ep.BaseName+"-thumb.jpg")
	return ep
}

// AppendEpisodeNumber computes the episode number for a newly downloaded item
// when the season must not be renumbered (descending + RenumberOnDownload
// false, decision D2): one past the highest *stored* number among
// already-organized siblings in the same season. organized maps item ID →
// stored EpisodeNumber; when the season has no organized siblings the
// full-plan rank for the target applies (first migration in that season).
func AppendEpisodeNumber(opts Options, downloadDir, seriesName string, items []Item, organized map[string]int, targetID string) int {
	eps := Plan(opts, downloadDir, seriesName, items, nil)
	targetIdx := -1
	for i := range eps {
		if eps[i].ItemID == targetID {
			targetIdx = i
			break
		}
	}
	if targetIdx < 0 {
		return 1
	}
	maxStored := 0
	for i := range eps {
		if i == targetIdx || eps[i].SeasonKey != eps[targetIdx].SeasonKey {
			continue
		}
		if n, ok := organized[eps[i].ItemID]; ok && n > maxStored {
			maxStored = n
		}
	}
	if maxStored > 0 {
		return maxStored + 1
	}
	return eps[targetIdx].EpisodeNumber
}
