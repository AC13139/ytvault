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
	ID      string   `xml:"uniqueid"`
}

// ReadEpisodeNumbers returns the season and episode numbers an episode NFO
// carries. ok is false when the file is not an <episodedetails> document or
// has no usable episode number — the state a media server leaves behind when
// it rewrites the NFO of an entry that has no episode number (Issue #21).
// err is non-nil only when the file itself cannot be read.
func ReadEpisodeNumbers(path string) (season, episode int, ok bool, err error) {
	meta, err := ReadEpisodeMeta(path)
	return meta.Season, meta.Episode, meta.HasNumbers, err
}

// EpisodeInfo is what an episode NFO says about its episode.
type EpisodeInfo struct {
	Season     int
	Episode    int
	HasNumbers bool
	// UniqueID is the video ID ytvault wrote. A media server that rewrites
	// the NFO may leave it alone, or drop it.
	UniqueID string
}

// ReadEpisodeMeta reads an episode NFO and returns what it says about its
// episode. The file is not read whole: a media server can write an NFO of
// any size, and reading it into memory is not worth the risk.
func ReadEpisodeMeta(path string) (EpisodeInfo, error) {
	var meta EpisodeInfo
	data, err := readNFOSnippet(path)
	if err != nil {
		return meta, err
	}
	meta = decodeEpisodeMeta(data)
	return meta, nil
}

func decodeEpisodeMeta(data []byte) EpisodeInfo {
	var meta EpisodeInfo
	var n episodeNumbers
	if err := xml.Unmarshal(data, &n); err != nil {
		return meta
	}
	if n.Season != nil && n.Episode != nil && *n.Season >= 0 && *n.Episode >= 1 {
		meta.Season, meta.Episode, meta.HasNumbers = *n.Season, *n.Episode, true
	}
	meta.UniqueID = n.ID
	return meta
}

func decodeEpisodeNumbers(data []byte) (season, episode int, ok bool) {
	meta := decodeEpisodeMeta(data)
	return meta.Season, meta.Episode, meta.HasNumbers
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
	// A unique temporary name, created exclusively. A fixed one could be a
	// symbolic link planted in the media directory, and writing through it
	// would overwrite an arbitrary file.
	tmp, err := os.CreateTemp(filepath.Dir(path), ".ytvault-*.nfo")
	if err != nil {
		return fmt.Errorf("create nfo tmp: %w", err)
	}
	name := tmp.Name()
	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		os.Remove(name)
		return fmt.Errorf("write nfo tmp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return fmt.Errorf("close nfo tmp: %w", err)
	}
	if err := os.Chmod(name, 0o644); err != nil {
		os.Remove(name)
		return fmt.Errorf("chmod nfo tmp: %w", err)
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return fmt.Errorf("rename nfo: %w", err)
	}
	return nil
}
