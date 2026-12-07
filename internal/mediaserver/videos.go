package mediaserver

import (
	"io/fs"
	"path/filepath"
	"strings"
)

// MaxSidecarSearchDepth bounds how far below a directory the video of a
// sidecar may live and still belong to it.
const MaxSidecarSearchDepth = 4

// VideoIndex maps a directory to the base names of the videos that belong to
// it: the videos in the directory itself and the ones in the directories
// below it, up to MaxSidecarSearchDepth levels.
//
// A sidecar whose video lives in a subdirectory still belongs to an episode,
// so the sweep that removes sidecars and the audit that reports them must
// look the same far — and they must agree on what "a video next to it"
// means. One index, one rule.
func VideoIndex(root string) map[string]map[string]bool {
	index := map[string]map[string]bool{}
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			// An unreadable directory is not a reason to stop: the rest of
			// the tree can still be indexed.
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		ext := filepath.Ext(name)
		if !VideoExtensions[strings.ToLower(ext)] {
			return nil
		}
		base := strings.TrimSuffix(name, ext)
		// The video belongs to its own directory and to the directories
		// above it: a sidecar above it is its sidecar too.
		dir := filepath.Dir(path)
		for i := 0; i <= MaxSidecarSearchDepth; i++ {
			if !withinRoot(root, dir) {
				return nil
			}
			set := index[dir]
			if set == nil {
				set = map[string]bool{}
				index[dir] = set
			}
			set[base] = true
			parent := filepath.Dir(dir)
			if parent == dir {
				return nil
			}
			dir = parent
		}
		return nil
	})
	return index
}

// withinRoot reports whether dir is root or lies below it.
func withinRoot(root, dir string) bool {
	rel, err := filepath.Rel(root, dir)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
