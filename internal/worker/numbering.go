package worker

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"ytvault/internal/mediaserver"
	"ytvault/internal/models"
)

// nfoClaim is one episode number an NFO in a season directory claims.
type nfoClaim struct {
	path     string
	uniqueID string
	season   int
	// hasVideo tells whether the video this NFO describes is still there.
	// A claim without a video is a leftover, not a conflict: it must not
	// push a real episode to another number, and it is reported by the
	// audit instead.
	hasVideo bool
}

// seasonClaims reads the episode numbers the NFOs of a season directory
// claim. The numbers are read once per directory: a season with many
// episodes would otherwise be read over and over for every episode.
type seasonClaims struct {
	byDir map[string]map[int]nfoClaim
	// videos caches the video names of a directory and the ones below it.
	videos map[string]map[string]bool
}

func newSeasonClaims() *seasonClaims {
	return &seasonClaims{byDir: map[string]map[int]nfoClaim{}, videos: map[string]map[string]bool{}}
}

// claims returns the episode numbers of the season that another file
// claims. The sidecars of the item itself are left out: they are the ones
// this episode is allowed to write.
func (c *seasonClaims) claims(dir string, item models.MediaItem, season int) map[int]string {
	all := c.read(dir)
	claims := map[int]string{}
	for number, claim := range all {
		if claim.season != season {
			// A different season is a different episode: its number says
			// nothing about this one.
			continue
		}
		if !claim.hasVideo {
			// The video this NFO describes is gone. It is a leftover the
			// audit reports, not a conflict: moving a real episode to
			// another number because of a leftover would only make the
			// episode move back and forth.
			continue
		}
		if item.NFOPath != "" && samePath(claim.path, item.NFOPath) {
			continue
		}
		if item.VideoID != "" && claim.uniqueID != "" && claim.uniqueID == item.VideoID {
			continue
		}
		claims[number] = claim.path
	}
	return claims
}

// read returns every episode number the NFOs in a directory claim.
func (c *seasonClaims) read(dir string) map[int]nfoClaim {
	if claims, ok := c.byDir[dir]; ok {
		return claims
	}
	claims := map[int]nfoClaim{}
	videos := c.videoNames(dir)
	entries, err := os.ReadDir(dir)
	if err == nil {
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(name), ".nfo") {
				continue
			}
			path := filepath.Join(dir, name)
			meta, err := mediaserver.ReadEpisodeMeta(path)
			if err != nil || !meta.HasNumbers {
				continue
			}
			claims[meta.Episode] = nfoClaim{
				path:     path,
				uniqueID: meta.UniqueID,
				season:   meta.Season,
				hasVideo: videos[sidecarBaseName(name)],
			}
		}
	}
	c.byDir[dir] = claims
	return claims
}

// videoNames returns the names of the videos in a directory and in the
// directories below it.
func (c *seasonClaims) videoNames(dir string) map[string]bool {
	if names, ok := c.videos[dir]; ok {
		return names
	}
	names := mediaserver.VideoIndex(dir)[dir]
	c.videos[dir] = names
	return names
}

// sidecarBaseName returns the name a video of this NFO may have, without
// the extension chain.
func sidecarBaseName(name string) string {
	base := strings.TrimSuffix(name, filepath.Ext(name))
	if shorter := strings.TrimSuffix(base, filepath.Ext(base)); shorter != base && shorter != "" {
		return shorter
	}
	return base
}

// add records that an episode now claims a number in a directory.
func (c *seasonClaims) add(dir string, season, number int, uniqueID string) {
	claims, ok := c.byDir[dir]
	if !ok {
		claims = map[int]nfoClaim{}
		c.byDir[dir] = claims
	}
	claims[number] = nfoClaim{path: "", uniqueID: uniqueID, season: season, hasVideo: true}
}

// freeEpisodeNumber returns an episode number that no other file in the
// season claims.
//
// The planned number is kept when it is free. When it is taken, the next
// free slot is used: in the "date" numbering the next sequence within the
// same day, otherwise a number after the highest one in use. The number of
// an episode never goes back, so an episode keeps its place in the season.
func freeEpisodeNumber(opts mediaserver.Options, planned int, uploadDate *time.Time, claims map[int]string, reserved map[int]bool) int {
	taken := func(n int) bool {
		if _, ok := claims[n]; ok {
			return true
		}
		return reserved[n]
	}
	if !taken(planned) {
		return planned
	}
	if opts.EpisodeNumbering == mediaserver.NumberingDate && uploadDate != nil {
		for seq := 1; seq <= 9999; seq++ {
			n := mediaserver.DateEpisodeNumber(*uploadDate, seq)
			if n < planned {
				continue
			}
			if !taken(n) {
				return n
			}
		}
	}
	highest := planned
	for n := range claims {
		if n > highest {
			highest = n
		}
	}
	for n := range reserved {
		if n > highest {
			highest = n
		}
	}
	for n := highest + 1; n <= highest+10000; n++ {
		if !taken(n) {
			return n
		}
	}
	return planned
}

// applyFreeNumber gives the episode a number that no other file in the
// season claims, and reports whether the number had to change.
//
// Two files that claim the same (season, episode) are merged by a media
// server into one entry with two versions, so the number is what matters
// most (Issue #21).
func applyFreeNumber(opts mediaserver.Options, ep *mediaserver.Episode, item models.MediaItem, uploadDate *time.Time, claims map[int]string, reserved map[int]bool) (int, bool) {
	number := freeEpisodeNumber(opts, ep.EpisodeNumber, uploadDate, claims, reserved)
	if number == ep.EpisodeNumber {
		return ep.EpisodeNumber, false
	}
	previous := ep.EpisodeNumber
	ep.EpisodeNumber = number
	// The file name carries the number in the default template, so it is
	// rendered again: a file named after one number must not hold another.
	ep.BaseName = mediaserver.EpisodeBaseName(opts, item.Title, *ep)
	ext := strings.TrimPrefix(filepath.Ext(ep.VideoPath), ".")
	*ep = mediaserver.LocalizeEpisode(*ep, ext, "")
	return previous, true
}
