// Package mediaserver plans and writes Emby/Jellyfin/Kodi series layouts:
// season folders, episode numbering, sanitized filenames, NFO metadata, and
// thumbnails. Planning is pure; disk orchestration lives in internal/worker.
package mediaserver

import (
	"strings"

	"ytvault/internal/models"
)

// Season granularity values.
const (
	GranularityYear   = "year"   // Season 2026
	GranularityMonth  = "month"  // Season 202612
	GranularityWeek   = "week"   // Season 202649 (ISO week)
	GranularitySingle = "single" // Season 1
)

// Episode numbering modes.
const (
	NumberingDate       = "date"       // YYYYMMDD*100 + seq within day
	NumberingAscending  = "ascending"  // oldest = 1, newest appended last
	NumberingDescending = "descending" // newest = 1 on full re-plan
)

// SpecialsSeasonKey / number identify the Specials pseudo-season (season 0).
const (
	SpecialsSeasonKey    = "Specials"
	SpecialsSeasonNumber = 0
)

// Options is the effective series configuration for one source: the global
// defaults overlaid with the per-source override.
type Options struct {
	Enabled            bool
	SeasonGranularity  string
	EpisodeNumbering   string
	RootFolder         string
	WriteNFO           bool
	WriteThumbnails    bool
	EpisodeFileFormat  string
	RenumberOnDownload bool
}

func normalizeGranularity(s string) string {
	switch s {
	case GranularityYear, GranularityMonth, GranularityWeek, GranularitySingle:
		return s
	}
	return GranularityYear
}

func normalizeNumbering(s string) string {
	switch s {
	case NumberingDate, NumberingAscending, NumberingDescending:
		return s
	}
	return NumberingDate
}

// Resolve overlays a per-source override onto the global settings. An unset
// (nil) global settings block is treated as disabled with standard defaults.
func Resolve(settings *models.SeriesSettings, ov *models.SeriesOverride) Options {
	var s models.SeriesSettings
	if settings != nil {
		s = *settings
	}
	o := Options{
		Enabled:            s.Enabled,
		SeasonGranularity:  normalizeGranularity(s.SeasonGranularity),
		EpisodeNumbering:   normalizeNumbering(s.EpisodeNumbering),
		RootFolder:         s.RootFolder,
		WriteNFO:           s.WriteNFO,
		WriteThumbnails:    s.WriteThumbnails,
		EpisodeFileFormat:  s.EpisodeFileFormat,
		RenumberOnDownload: s.RenumberOnDownload,
	}
	if ov != nil {
		if ov.Enabled != nil {
			o.Enabled = *ov.Enabled
		}
		if ov.SeasonGranularity != nil {
			o.SeasonGranularity = normalizeGranularity(*ov.SeasonGranularity)
		}
		if ov.EpisodeNumbering != nil {
			o.EpisodeNumbering = normalizeNumbering(*ov.EpisodeNumbering)
		}
	}
	// Empty root falls back to "Series" *before* sanitizing: SanitizeName
	// renders empty input as "untitled", which would make a poor default.
	if root := strings.TrimSpace(o.RootFolder); root == "" {
		o.RootFolder = "Series"
	} else {
		o.RootFolder = SanitizeName(root, 60)
		if o.RootFolder == "" {
			o.RootFolder = "Series"
		}
	}
	if o.EpisodeFileFormat == "" {
		o.EpisodeFileFormat = models.DefaultEpisodeFileFormat
	}
	return o
}
