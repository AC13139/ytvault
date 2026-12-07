package mediaserver

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// VideoExtensions are the video files an episode NFO can belong to.
var VideoExtensions = map[string]bool{
	".mp4": true, ".mkv": true, ".webm": true, ".mov": true,
	".m4v": true, ".avi": true, ".ts": true, ".flv": true,
}

// maxNFOSize bounds how much of an NFO the audit reads. An episode NFO is a
// few kilobytes; anything larger is not one, and the audit walks the whole
// library, so it must not let one file exhaust memory.
const maxNFOSize = 1 << 20

// AuditReport lists the metadata problems found in an organized series
// directory. Every entry is a sentence naming a path relative to that
// directory.
type AuditReport struct {
	// (season, episode) pairs claimed by more than one episode NFO. A media
	// server merges such episodes into one entry with several "versions".
	Duplicates []string
	// Episode NFOs without a usable season and episode number.
	MissingNumbers []string
	// Episode NFOs with no video next to them.
	Orphans []string
	// NFO files that could not be read.
	Unreadable []string
}

// AuditSeriesDir inspects a series directory read-only and reports metadata
// that makes a media server merge distinct videos or list episodes that have
// no video (Issue #21). A directory below dir that carries its own tvshow.nfo
// belongs to a different series and is skipped.
func AuditSeriesDir(dir string) (AuditReport, error) {
	var rep AuditReport
	uses := map[[2]int]int{}
	// The same index the sidecar sweep uses: a sidecar whose video lives in
	// a subdirectory belongs to an episode, and the audit must not report
	// it as an orphan the sweep would keep (Issue #21).
	videos := VideoIndex(dir)
	if err := auditDir(dir, "", &rep, uses, videos); err != nil {
		return AuditReport{}, err
	}

	keys := make([][2]int, 0, len(uses))
	for key, n := range uses {
		if n > 1 {
			keys = append(keys, key)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i][0] != keys[j][0] {
			return keys[i][0] < keys[j][0]
		}
		return keys[i][1] < keys[j][1]
	})
	for _, key := range keys {
		rep.Duplicates = append(rep.Duplicates, fmt.Sprintf("S%dE%d is claimed by %d NFO files", key[0], key[1], uses[key]))
	}
	return rep, nil
}

// auditDir inspects dir and the series directories below it. rel is dir's
// path relative to the audited root. Only a failure to read the root itself
// is returned as an error; a directory that cannot be read is reported.
func auditDir(dir, rel string, rep *AuditReport, uses map[[2]int]int, videos map[string]map[string]bool) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}

	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(name), ".nfo") {
			continue
		}
		path := relPath(rel, name)
		data, err := readNFOSnippet(filepath.Join(dir, name))
		if err != nil {
			rep.Unreadable = append(rep.Unreadable, path+" could not be read")
			continue
		}
		// tvshow.nfo and season.nfo are not episode metadata. A file that
		// cannot be parsed at all is reported: a media server cannot read it
		// either, and it would otherwise be invisible here (Issue #21).
		switch root := xmlRoot(data); root {
		case "episodedetails":
		case "":
			rep.Unreadable = append(rep.Unreadable, path+" is not readable XML")
			continue
		default:
			continue
		}
		if !videos[dir][strings.TrimSuffix(name, filepath.Ext(name))] {
			rep.Orphans = append(rep.Orphans, path+" has no video")
		}
		season, episode, ok := decodeEpisodeNumbers(data)
		if !ok {
			rep.MissingNumbers = append(rep.MissingNumbers, path+" has no episode number")
			continue
		}
		uses[[2]int{season, episode}]++
	}

	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		sub, subRel := filepath.Join(dir, e.Name()), relPath(rel, e.Name())
		if _, err := os.Stat(filepath.Join(sub, "tvshow.nfo")); err == nil {
			continue // a different series
		}
		if err := auditDir(sub, subRel, rep, uses, videos); err != nil {
			rep.Unreadable = append(rep.Unreadable, subRel+" could not be read")
		}
	}
	return nil
}

// readNFOSnippet reads an NFO, refusing to read more than maxNFOSize bytes.
func readNFOSnippet(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > maxNFOSize {
		return nil, fmt.Errorf("nfo is larger than %d bytes", maxNFOSize)
	}
	return io.ReadAll(io.LimitReader(f, maxNFOSize))
}

// xmlRoot returns the name of the root element of data, or "" when data does
// not start an XML element at all.
func xmlRoot(data []byte) string {
	dec := xml.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.Token()
		if err != nil {
			return ""
		}
		if start, ok := tok.(xml.StartElement); ok {
			return start.Name.Local
		}
	}
}

// relPath joins a directory entry onto its parent's root-relative path.
func relPath(rel, name string) string {
	if rel == "" {
		return name
	}
	return filepath.Join(rel, name)
}
