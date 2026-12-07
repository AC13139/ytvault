// Package nfoclean finds and repairs the episode metadata in a media library
// that a media server misreads.
//
// Two kinds of damage matter (Issue #21):
//
//   - An NFO whose video is gone. The entry stays in the library as a ghost
//     episode, and when the number it claims is taken by another episode the
//     media server merges the two videos into one entry with two versions.
//   - An NFO whose episode number was lost, because a media server rewrote
//     the file. An entry without a number is grouped by name, so every video
//     of a day ends up as one episode.
//
// Nothing is ever deleted: a file the tool judges useless is moved into a
// quarantine directory that mirrors the library's layout, so it can be put
// back by hand. A file the tool cannot place is left where it is and
// reported.
package nfoclean

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"ytvault/internal/mediaserver"
)

// defaultMaxVideoDepth is how far below an NFO's directory a video may live
// and still belong to it. It matches the depth the sidecar sweep uses.
const defaultMaxVideoDepth = 4

// maxNFOSize bounds how much of an NFO the tool reads. An episode NFO is a
// few kilobytes; anything larger is not one.
const maxNFOSize = 1 << 20

// LiveItem is what the state knows about one media item.
type LiveItem struct {
	ID            string
	VideoID       string
	FilePath      string
	NFOPath       string
	ThumbPath     string
	SeasonNumber  int
	EpisodeNumber int
	// HasNumbers reports whether the state knows the item's episode number.
	// Without it the tool cannot repair an NFO and leaves it alone.
	HasNumbers bool
}

// Options controls one run.
type Options struct {
	// Root is the media library to scan.
	Root string
	// QuarantineDir is where a file the tool judges useless is moved when
	// Apply is set. It may be outside Root; the tool creates it.
	QuarantineDir string
	// Apply turns the report into a repair. Without it nothing on disk
	// changes.
	Apply bool
	// MaxVideoDepth is how far below an NFO's directory a video may live and
	// still belong to it. Zero means the default.
	MaxVideoDepth int
}

// Action is one thing the tool did or would do.
type Action struct {
	// Path is the file the action is about.
	Path string
	// Kind is "quarantine" or "repair".
	Kind string
	// Reason says why, in one line.
	Reason string
	// Target is where a quarantined file went.
	Target string
	// Season and Episode are the numbers a repaired NFO now carries.
	Season  int
	Episode int
}

// Report is what one run found.
type Report struct {
	Root    string
	Applied bool

	// Scanned is the number of .nfo files the run looked at.
	Scanned int
	// EpisodeNFOs is how many of them were episode metadata.
	EpisodeNFOs int
	// Kept is how many were left alone because they belong to a video.
	Kept int
	// NonEpisode is how many were series- or season-level metadata.
	NonEpisode int

	// Quarantined lists the files that were moved out of the library.
	Quarantined []Action
	// Repaired lists the NFOs that were given their episode number back.
	Repaired []Action
	// Unmanaged lists NFOs without an episode number that the state cannot
	// vouch for. They are left alone: only ytvault knows what number such a
	// file should carry.
	Unmanaged []string
	// Mismatched lists NFOs whose number differs from the state's.
	Mismatched []string
	// StateLive lists NFOs without a video that the state still points at.
	// The video may have been moved by a media server, so they are kept.
	StateLive []string
	// Unreadable lists files that could not be parsed.
	Unreadable []string
	// Errors lists the files the tool could not deal with. The run carries
	// on after one of them: a single unreadable file must not stop the
	// rest of the library from being checked.
	Errors []string
}

// Run scans the library and, when Apply is set, repairs what it finds.
func Run(opts Options, live []LiveItem) (*Report, error) {
	root, err := filepath.Abs(opts.Root)
	if err != nil {
		return nil, fmt.Errorf("resolve media root: %w", err)
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("stat media root: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("media root %s is not a directory", root)
	}
	depth := opts.MaxVideoDepth
	if depth <= 0 {
		depth = defaultMaxVideoDepth
	}

	// The quarantine directory is never read back in, whatever it is called:
	// a second run must not move the same files again.
	quarantine := ""
	if opts.QuarantineDir != "" {
		quarantine, err = filepath.Abs(opts.QuarantineDir)
		if err != nil {
			return nil, fmt.Errorf("resolve quarantine directory: %w", err)
		}
	}

	ix, err := scanLibrary(root, quarantine, depth)
	if err != nil {
		return nil, err
	}
	liveByNFO, liveByThumb, liveByID := indexLive(live)

	rep := &Report{Root: root, Applied: opts.Apply}

	for _, nfo := range ix.nfos {
		rep.Scanned++
		classifyNFO(rep, opts, root, nfo, ix, liveByNFO, liveByID)
	}
	for _, thumb := range ix.thumbs {
		classifyThumb(rep, opts, root, thumb, ix, liveByThumb)
	}
	return rep, nil
}

// index holds what one walk of the library found.
type index struct {
	// videosNear maps a directory to the base names of the videos in it, in
	// the directories below it, and in its parent directory.
	videosNear map[string]map[string]bool
	nfos       []string
	thumbs     []string
}

// scanLibrary walks the library once and indexes its videos and sidecars.
//
// Hidden directories are skipped: they hold ytvault's own bookkeeping, and
// the quarantine directory must not be read back in.
func scanLibrary(root, quarantine string, depth int) (*index, error) {
	ix := &index{videosNear: map[string]map[string]bool{}}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			// An unreadable directory is not a reason to stop: the rest of
			// the library can still be checked.
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if path != root && strings.HasPrefix(name, ".") {
				return fs.SkipDir
			}
			if quarantine != "" && samePath(path, quarantine) {
				return fs.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			// A symlinked video still belongs to the NFO next to it, so it
			// is indexed. A symlinked NFO is never touched: it may point
			// outside the library.
			if ix.isVideoLink(path, name) {
				ix.addVideo(filepath.Dir(path), strings.TrimSuffix(name, filepath.Ext(name)), depth)
			}
			return nil
		}
		switch {
		case mediaserver.VideoExtensions[strings.ToLower(filepath.Ext(name))]:
			ix.addVideo(filepath.Dir(path), strings.TrimSuffix(name, filepath.Ext(name)), depth)
		case strings.HasSuffix(strings.ToLower(name), "-thumb.jpg"):
			ix.thumbs = append(ix.thumbs, path)
		case strings.HasSuffix(strings.ToLower(name), ".nfo"):
			ix.nfos = append(ix.nfos, path)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("scan media root: %w", err)
	}
	return ix, nil
}

// isVideoLink reports whether a symbolic link points at a video file.
func (ix *index) isVideoLink(path, name string) bool {
	target, err := os.Stat(path)
	if err != nil || target.IsDir() {
		return false
	}
	return mediaserver.VideoExtensions[strings.ToLower(filepath.Ext(name))]
}

// addVideo records a video's base names for its own directory and for the
// directories above it, so that an NFO finds the video that belongs to it
// whichever of the two sits deeper.
func (ix *index) addVideo(dir, base string, depth int) {
	for i := 0; i <= depth; i++ {
		ix.addVideoBase(dir, base)
		parent := filepath.Dir(dir)
		if parent == dir {
			return
		}
		dir = parent
	}
}

// addVideoBase records one base name for one directory. The name without its
// last extension is recorded as well: a media server writes "video.nfo" for
// "video.f251.mp4", and the two must be recognized as one episode.
//
// The names are compared without regard to case: the library usually lives
// on a case-insensitive volume, where the two spellings are the same file.
func (ix *index) addVideoBase(dir, base string) {
	set := ix.videosNear[dir]
	if set == nil {
		set = map[string]bool{}
		ix.videosNear[dir] = set
	}
	set[strings.ToLower(base)] = true
	if shorter := strings.TrimSuffix(base, filepath.Ext(base)); shorter != base && shorter != "" {
		set[strings.ToLower(shorter)] = true
	}
}

// indexLive maps the state's media items by the paths and the ID they carry.
func indexLive(live []LiveItem) (byNFO, byThumb, byID map[string]LiveItem) {
	byNFO = map[string]LiveItem{}
	byThumb = map[string]LiveItem{}
	byID = map[string]LiveItem{}
	for _, it := range live {
		if it.NFOPath != "" {
			byNFO[filepath.Clean(it.NFOPath)] = it
		}
		if it.ThumbPath != "" {
			byThumb[filepath.Clean(it.ThumbPath)] = it
		}
		if it.VideoID != "" {
			byID[it.VideoID] = it
		}
	}
	return byNFO, byThumb, byID
}

// classifyNFO decides what to do with one episode NFO.
func classifyNFO(rep *Report, opts Options, root, path string, ix *index, byNFO, byID map[string]LiveItem) {
	doc, err := readNFO(path)
	if err != nil {
		rep.Unreadable = append(rep.Unreadable, path)
		return
	}
	if doc.root != "episodedetails" {
		// tvshow.nfo, season.nfo and anything else that is not episode
		// metadata: not ours to touch.
		rep.NonEpisode++
		return
	}
	rep.EpisodeNFOs++

	if ix.hasVideo(filepath.Dir(path), videoBaseCandidates(path)) {
		if doc.hasNumbers {
			rep.Kept++
			if it, ok := ownerOf(doc, path, byNFO, byID); ok && it.HasNumbers {
				if it.SeasonNumber != doc.season || it.EpisodeNumber != doc.episode {
					rep.Mismatched = append(rep.Mismatched, path)
				}
			}
			return
		}
		// The NFO has a video but no episode number: a media server rewrote
		// it. Only the state knows what the number should be.
		it, ok := ownerOf(doc, path, byNFO, byID)
		if !ok || !it.HasNumbers {
			rep.Unmanaged = append(rep.Unmanaged, path)
			return
		}
		repairNFO(rep, opts, path, doc, it)
		return
	}

	// No video. The state still pointing at the file means the video may
	// have been moved by a media server: keep it and report it.
	if _, ok := ownerOf(doc, path, byNFO, byID); ok {
		rep.StateLive = append(rep.StateLive, path)
		return
	}
	quarantine(rep, opts, root, path, "no video for this NFO")
}

// classifyThumb decides what to do with one thumbnail.
func classifyThumb(rep *Report, opts Options, root, path string, ix *index, byThumb map[string]LiveItem) {
	base := strings.TrimSuffix(filepath.Base(path), "-thumb.jpg")
	if ix.hasVideo(filepath.Dir(path), []string{base}) {
		return
	}
	if _, ok := byThumb[filepath.Clean(path)]; ok {
		rep.StateLive = append(rep.StateLive, path)
		return
	}
	quarantine(rep, opts, root, path, "no video for this thumbnail")
}

// hasVideo reports whether one of the base names has a video next to the
// sidecar, below it, or in the directory above it.
func (ix *index) hasVideo(dir string, candidates []string) bool {
	for _, base := range candidates {
		key := strings.ToLower(base)
		if ix.videosNear[dir][key] {
			return true
		}
		if parent := filepath.Dir(dir); parent != dir && ix.videosNear[parent][key] {
			return true
		}
	}
	return false
}

// ownerOf finds the state entry that owns an NFO: the one whose path it is,
// or the one whose video ID it names.
func ownerOf(doc *nfo, path string, byNFO, byID map[string]LiveItem) (LiveItem, bool) {
	if it, ok := byNFO[filepath.Clean(path)]; ok {
		return it, true
	}
	if doc.uniqueID != "" {
		if it, ok := byID[doc.uniqueID]; ok {
			return it, true
		}
	}
	return LiveItem{}, false
}

// videoBaseCandidates returns the base names a video of this NFO may have.
// A media server can write the NFO with a format suffix ("video.f251.nfo"
// for "video.mp4"), so one extension more is stripped as well. A wrong
// candidate only keeps a file that could have been quarantined, which is
// the safe direction.
func videoBaseCandidates(path string) []string {
	name := filepath.Base(path)
	base := strings.TrimSuffix(name, filepath.Ext(name))
	candidates := []string{base}
	if shorter := strings.TrimSuffix(base, filepath.Ext(base)); shorter != base && shorter != "" {
		candidates = append(candidates, shorter)
	}
	return candidates
}

// repairNFO writes the state's episode number into an NFO that lost it. Only
// a missing number is written: a number that is already there is never
// changed, because the state may be older than the file.
func repairNFO(rep *Report, opts Options, path string, doc *nfo, it LiveItem) {
	data, err := doc.withMissingNumbers(it.SeasonNumber, it.EpisodeNumber)
	if err != nil {
		rep.Errors = append(rep.Errors, fmt.Sprintf("%s: %v", path, err))
		return
	}
	action := Action{
		Path:    path,
		Kind:    "repair",
		Reason:  fmt.Sprintf("missing episode number filled in with S%dE%d", it.SeasonNumber, it.EpisodeNumber),
		Season:  it.SeasonNumber,
		Episode: it.EpisodeNumber,
	}
	if opts.Apply {
		if err := writeFileAtomic(path, data); err != nil {
			rep.Errors = append(rep.Errors, fmt.Sprintf("%s: %v", path, err))
			return
		}
	}
	rep.Repaired = append(rep.Repaired, action)
}

// quarantine moves a file out of the library into the quarantine directory.
func quarantine(rep *Report, opts Options, root, path, reason string) {
	action := Action{Path: path, Kind: "quarantine", Reason: reason}
	if opts.Apply {
		target, err := quarantinePath(root, path, opts.QuarantineDir)
		if err != nil {
			rep.Errors = append(rep.Errors, fmt.Sprintf("%s: %v", path, err))
			return
		}
		if err := moveFile(path, target); err != nil {
			rep.Errors = append(rep.Errors, fmt.Sprintf("%s: %v", path, err))
			return
		}
		action.Target = target
	}
	rep.Quarantined = append(rep.Quarantined, action)
}

// quarantinePath is where a quarantined file goes: the same place under the
// quarantine directory, so the library's layout is mirrored and a file can
// be put back by hand.
func quarantinePath(root, path, quarantineDir string) (string, error) {
	if quarantineDir == "" {
		return "", errors.New("no quarantine directory given")
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("%s is outside the media root", path)
	}
	return filepath.Join(quarantineDir, rel), nil
}

// moveFile moves a file. It never replaces a file that is already there: the
// quarantine directory holds the only copy of what it holds.
func moveFile(src, dst string) error {
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("%s is already in the quarantine directory", dst)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	// The two paths may be on different filesystems. The copy is made under
	// a name of its own, so a file that appears in the meantime is not
	// overwritten either.
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(dst)
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(dst)
		return err
	}
	return os.Remove(src)
}

// writeFileAtomic writes a file through a temporary file in the same
// directory, so a reader never sees a half-written NFO. The permissions of
// the file it replaces are kept.
func writeFileAtomic(path string, data []byte) error {
	mode := os.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".ytvault-*.nfo")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Chmod(name, mode); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

// nfo is a parsed episode NFO.
type nfo struct {
	tokens []xml.Token
	root   string
	// rootSpace is the namespace of the root element, so a number that is
	// inserted sits in the same namespace as the rest of the file.
	rootSpace string

	season  int
	episode int
	// hasNumbers reports whether the file carries a usable episode number.
	hasNumbers bool
	// hasSeason and hasEpisode report which of the two tags are there.
	hasSeason  bool
	hasEpisode bool
	// hasDeclaration reports whether the file starts with an XML
	// declaration of its own.
	hasDeclaration bool
	uniqueID       string
}

// readNFO parses an NFO. The file is not read whole: a media server can
// write one of any size.
func readNFO(path string) (*nfo, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxNFOSize))
	if err != nil {
		return nil, err
	}
	return parseNFO(data)
}

// parseNFO reads the tokens of an NFO and the episode numbers in it.
func parseNFO(data []byte) (*nfo, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	doc := &nfo{}
	depth := 0
	child := ""
	var seasonText, episodeText, idText string
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("parse nfo: %w", err)
		}
		switch t := tok.(type) {
		case xml.ProcInst:
			if t.Target == "xml" {
				doc.hasDeclaration = true
			}
		case xml.StartElement:
			depth++
			if depth == 1 {
				doc.root = t.Name.Local
				doc.rootSpace = t.Name.Space
			}
			if depth == 2 {
				child = t.Name.Local
			}
		case xml.EndElement:
			if depth == 2 {
				child = ""
			}
			depth--
		case xml.CharData:
			switch child {
			case "season":
				seasonText += string(t)
			case "episode":
				episodeText += string(t)
			case "uniqueid":
				idText += string(t)
			}
		}
		doc.tokens = append(doc.tokens, copyToken(tok))
	}
	doc.uniqueID = strings.TrimSpace(idText)
	season, err1 := strconv.Atoi(strings.TrimSpace(seasonText))
	episode, err2 := strconv.Atoi(strings.TrimSpace(episodeText))
	doc.hasSeason = err1 == nil
	doc.hasEpisode = err2 == nil
	if err1 == nil && err2 == nil && season >= 0 && episode >= 1 {
		doc.season, doc.episode, doc.hasNumbers = season, episode, true
	}
	return doc, nil
}

// copyToken detaches a token from the decoder's buffer. The decoder reuses
// the memory behind the character data, the comments and the processing
// instructions, so a token kept for later is overwritten by the next read.
func copyToken(tok xml.Token) xml.Token {
	switch t := tok.(type) {
	case xml.CharData:
		return t.Copy()
	case xml.Comment:
		return t.Copy()
	case xml.Directive:
		return t.Copy()
	case xml.ProcInst:
		return t.Copy()
	}
	return tok
}

// withMissingNumbers returns the NFO with a season and an episode number
// that it does not have yet. Everything else is kept: the plot, the actors
// and the numbers that are already there are the media server's, and a
// number that is present is never changed.
func (doc *nfo) withMissingNumbers(season, episode int) ([]byte, error) {
	if doc.hasSeason && doc.hasEpisode {
		return nil, errors.New("the file already has both numbers")
	}
	var out []xml.Token
	out = append(out, doc.tokens...)

	add := []xml.Token{}
	if !doc.hasSeason {
		add = append(add, element(doc.rootSpace, "season", strconv.Itoa(season))...)
	}
	if !doc.hasEpisode {
		add = append(add, element(doc.rootSpace, "episode", strconv.Itoa(episode))...)
	}
	idx := -1
	for i := len(out) - 1; i >= 0; i-- {
		if se, ok := out[i].(xml.EndElement); ok && se.Name.Local == doc.root {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, errors.New("no end tag to insert the numbers before")
	}
	merged := make([]xml.Token, 0, len(out)+len(add))
	merged = append(merged, out[:idx]...)
	merged = append(merged, add...)
	merged = append(merged, out[idx:]...)
	out = merged

	var buf bytes.Buffer
	enc := xml.NewEncoder(&buf)
	for _, tok := range out {
		if err := enc.EncodeToken(tok); err != nil {
			return nil, fmt.Errorf("encode nfo: %w", err)
		}
	}
	if err := enc.Flush(); err != nil {
		return nil, fmt.Errorf("encode nfo: %w", err)
	}
	body := buf.Bytes()
	if !doc.hasDeclaration {
		body = append([]byte(xml.Header), body...)
	}
	return append(body, '\n'), nil
}

// element builds the tokens of an element with a text.
func element(space, name, value string) []xml.Token {
	tag := xml.StartElement{Name: xml.Name{Space: space, Local: name}}
	end := xml.EndElement{Name: tag.Name}
	return []xml.Token{tag, xml.CharData(value), end}
}

// samePath reports whether two paths name the same file.
func samePath(a, b string) bool {
	if a == b {
		return true
	}
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	if err1 != nil || err2 != nil {
		return false
	}
	return ra == rb
}
