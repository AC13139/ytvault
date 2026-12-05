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
