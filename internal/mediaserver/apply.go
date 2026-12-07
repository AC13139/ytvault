package mediaserver

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
)

// FinalizeEpisode lays one episode on disk in a fixed order — directory →
// video → thumbnail → NFO — so a media server never observes a dangling NFO
// without its video. If the NFO step fails, the video move is rolled back
// best-effort (restored to stagedVideo). Thumbnail failures are non-fatal.
func FinalizeEpisode(ep Episode, stagedVideo string, nfo EpisodeNFO, opts Options, fetchThumb func() error) error {
	if err := os.MkdirAll(ep.Dir, 0o755); err != nil {
		return fmt.Errorf("create season dir: %w", err)
	}
	// The file at the planned path is never taken from another episode: it
	// is a video the library already has, and replacing it would lose it.
	if err := MoveFileNoReplace(stagedVideo, ep.VideoPath); err != nil {
		return fmt.Errorf("move video: %w", err)
	}

	if opts.WriteThumbnails && fetchThumb != nil {
		if err := fetchThumb(); err != nil {
			// Missing thumbnails must never block the layout.
			log.Printf("mediaserver: thumbnail skipped for %s: %v", ep.VideoID, err)
		}
	}

	if opts.WriteNFO {
		if err := WriteEpisodeNFO(ep.NFOPath, nfo); err != nil {
			// Roll the video back so no half-finished episode remains; drop a
			// thumbnail that was fetched for a layout that now failed.
			if opts.WriteThumbnails && fetchThumb != nil {
				_ = os.Remove(ep.ThumbPath)
			}
			if rbErr := MoveFile(ep.VideoPath, stagedVideo); rbErr != nil {
				log.Printf("mediaserver: rollback of %s failed: %v", ep.VideoPath, rbErr)
			}
			return fmt.Errorf("write episode nfo: %w", err)
		}
	}
	return nil
}

// MoveFile moves src to dst. Same filesystem uses os.Rename; cross-device
// moves fall back to copy + size-verify + remove-source.
func MoveFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	// Cross-device or unsupported rename: copy, verify, then drop the source.
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	// A unique temporary name, created exclusively: a fixed one could be a
	// symbolic link planted in the media directory, and writing through it
	// would overwrite an arbitrary file.
	out, err := os.CreateTemp(filepath.Dir(dst), ".ytvault-*.tmp")
	if err != nil {
		return err
	}
	tmp := out.Name()
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		os.Remove(tmp)
		return copyErr
	}
	if closeErr != nil {
		os.Remove(tmp)
		return closeErr
	}
	if err := verifySameSize(src, tmp); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Remove(src)
}

// MoveFileNoReplace is MoveFile that refuses to displace an existing file.
// os.Rename — and the copy fallback — silently replaces whatever sits at dst,
// so a video is only ever moved onto a planned path through here (Issue #21).
//
// The check and the move are one step: os.Link fails when the target exists,
// so there is no window in which something else can take the path between
// the two.
func MoveFileNoReplace(src, dst string) error {
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("target already exists: %s", dst)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Link(src, dst); err == nil {
		if rmErr := os.Remove(src); rmErr != nil {
			// The file is at the target; the old name is a leftover.
			log.Printf("mediaserver: could not remove %s after linking it to %s: %v", src, dst, rmErr)
		}
		return nil
	}
	// A filesystem without hard links, or a move across devices. The target
	// is checked again: it may have appeared in the meantime.
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("target already exists: %s", dst)
	}
	return MoveFile(src, dst)
}

func verifySameSize(src, dst string) error {
	si, err := os.Stat(src)
	if err != nil {
		return err
	}
	di, err := os.Stat(dst)
	if err != nil {
		return err
	}
	if si.Size() != di.Size() {
		return fmt.Errorf("size mismatch after copy: %d != %d", si.Size(), di.Size())
	}
	return nil
}

// RemoveEmptyDirsUpTo removes directories that became empty, walking from dir
// upwards. It stops at (and never removes) root, and refuses anything outside
// root. Returns the number of directories removed.
func RemoveEmptyDirsUpTo(dir, root string) int {
	root = filepath.Clean(root)
	removed := 0
	cur := filepath.Clean(dir)
	for cur != root && strings.HasPrefix(cur, root+string(filepath.Separator)) {
		if info, err := os.Lstat(cur); err != nil || !info.IsDir() {
			break // gone already, or not a real directory
		}
		if err := os.Remove(cur); err != nil {
			break // not empty (or not removable) — stop walking up
		}
		removed++
		cur = filepath.Dir(cur)
	}
	return removed
}
