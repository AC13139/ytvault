package mediaserver

import (
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
)

// TVShowNFO renders the Kodi/Emby/Jellyfin library-level metadata file.
type TVShowNFO struct {
	XMLName   xml.Name `xml:"tvshow"`
	Title     string   `xml:"title"`
	Plot      string   `xml:"plot,omitempty"`
	Studio    string   `xml:"studio,omitempty"`
	Premiered string   `xml:"premiered,omitempty"`
	Poster    string   `xml:"poster,omitempty"`
	ID        string   `xml:"id,omitempty"`
}

// EpisodeNFO renders the per-episode metadata file.
type EpisodeNFO struct {
	XMLName   xml.Name `xml:"episodedetails"`
	Title     string   `xml:"title"`
	ShowTitle string   `xml:"showtitle"`
	Season    int      `xml:"season"`
	Episode   int      `xml:"episode"`
	Aired     string   `xml:"aired,omitempty"`
	Plot      string   `xml:"plot,omitempty"`
	Runtime   int      `xml:"runtime,omitempty"` // minutes
	Thumb     string   `xml:"thumb,omitempty"`   // relative file name
	ID        string   `xml:"uniqueid,omitempty"`
}

// WriteTVShowNFO atomically writes a tvshow.nfo (tmp + rename).
func WriteTVShowNFO(path string, show TVShowNFO) error {
	return writeXML(path, show)
}

// WriteEpisodeNFO atomically writes an episode .nfo (tmp + rename).
func WriteEpisodeNFO(path string, ep EpisodeNFO) error {
	return writeXML(path, ep)
}

// episodeNumbers is the part of an episode NFO that identifies the episode.
type episodeNumbers struct {
	XMLName xml.Name `xml:"episodedetails"`
	Season  *int     `xml:"season"`
	Episode *int     `xml:"episode"`
}

// ReadEpisodeNumbers returns the season and episode numbers an episode NFO
// carries. ok is false when the file is not an <episodedetails> document or
// has no usable episode number — the state a media server leaves behind when
// it rewrites the NFO of an entry that has no episode number (Issue #21).
// err is non-nil only when the file itself cannot be read.
func ReadEpisodeNumbers(path string) (season, episode int, ok bool, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, false, err
	}
	season, episode, ok = decodeEpisodeNumbers(data)
	return season, episode, ok, nil
}

func decodeEpisodeNumbers(data []byte) (season, episode int, ok bool) {
	var n episodeNumbers
	if err := xml.Unmarshal(data, &n); err != nil {
		return 0, 0, false
	}
	if n.Season == nil || n.Episode == nil || *n.Season < 0 || *n.Episode < 1 {
		return 0, 0, false
	}
	return *n.Season, *n.Episode, true
}

func writeXML(path string, v any) error {
	data, err := xml.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal nfo: %w", err)
	}
	body := append([]byte(xml.Header), data...)
	body = append(body, '\n')

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create nfo dir: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, body, 0o644); err != nil {
		return fmt.Errorf("write nfo tmp: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("rename nfo: %w", err)
	}
	return nil
}
