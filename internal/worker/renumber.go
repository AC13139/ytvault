package worker

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"ytvault/internal/mediaserver"
	"ytvault/internal/models"
)

// renumberMove is one episode whose file name has to change.
type renumberMove struct {
	cur models.MediaItem
	pe  mediaserver.Episode

	// Staging names, next to the target. Empty once the file has been used.
	tempVideo string
	tempNFO   string
	tempThumb string

	placed     bool // video is at pe.VideoPath
	wroteNFO   bool // an NFO was written at pe.NFOPath
	movedNFO   bool // the staged NFO was moved to pe.NFOPath
	movedThumb bool // the staged thumbnail was moved to pe.ThumbPath
	saved      bool // the state row points at the new layout
}

// renumberSeason re-plans one season at full rank and renames the episodes
// whose number changed. Used only when RenumberOnDownload is enabled
// (decision D2 opt-in).
//
// A renumber is a permutation: an episode's target is often another
// episode's current path, and os.Rename replaces whatever sits at the target.
// So every file first moves to a staging name, which frees all the old paths,
// and only then do the episodes take their final names. A target still held
// by a file that is not part of the renumber is declined, and a failure puts
// the season back exactly as it was (Issue #21).
func (w *Worker) renumberSeason(opts mediaserver.Options, src models.Source, title, seriesName, seasonKey string) {
	w.recoverStagedEpisodes(src, seasonKey)

	moves := w.planSeasonRenumber(opts, src, seriesName, seasonKey)
	if len(moves) == 0 {
		return
	}
	// Putting the season back needs state writes, so make sure they work
	// before the first file moves.
	if err := w.store.CheckWritable(); err != nil {
		log.Printf("worker: renumber season %s for source %s: state is not writable: %v", seasonKey, src.ID, err)
		return
	}

	staged, ok := stageRenumber(moves)
	if !ok {
		return
	}
	if err := w.placeRenumber(staged, opts, title); err != nil {
		log.Printf("worker: renumber season %s for source %s: %v; rolling back", seasonKey, src.ID, err)
		w.rollbackRenumber(staged)
		return
	}
	commitRenumber(staged)
	log.Printf("worker: renumbered %d episode(s) in season %s for source %s", len(staged), seasonKey, src.ID)
}

// planSeasonRenumber lists the episodes of one season that are not at their
// planned path yet. An episode whose video is gone is left out entirely:
// renaming a file that is not there would only leave an NFO behind.
func (w *Worker) planSeasonRenumber(opts mediaserver.Options, src models.Source, seriesName, seasonKey string) []renumberMove {
	items := doneOnly(w.store.ListMediaItemsBySource(src.ID))
	eps := mediaserver.Plan(opts, w.downloadDir, seriesName, planItems(items), extMap(items))
	byID := make(map[string]models.MediaItem, len(items))
	for _, it := range items {
		byID[it.ID] = it
	}

	var moves []renumberMove
	for _, pe := range eps {
		if pe.SeasonKey != seasonKey {
			continue
		}
		cur, ok := byID[pe.ItemID]
		if !ok || cur.FilePath == pe.VideoPath {
			continue
		}
		if _, err := os.Stat(cur.FilePath); err != nil {
			continue
		}
		moves = append(moves, renumberMove{cur: cur, pe: pe})
	}
	return moves
}

// stagePath is the staging name for one of an episode's files.
func stagePath(dir, itemID, original string) string {
	return filepath.Join(dir, ".renumber-"+safeFilePart(itemID)+filepath.Ext(original))
}

// safeFilePart keeps only the characters that are safe in a file name. The
// item ID comes from the state file, and a state file is a file on disk: an
// ID carrying a path separator must not move a video out of its season
// directory.
func safeFilePart(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	if b.Len() == 0 {
		return "item"
	}
	return b.String()
}

// stageRenumber moves every episode's files to staging names next to their
// target, freeing the paths the other episodes still occupy.
//
// The sidecars are staged first and the video last: an episode is either
// staged as a whole or not at all. A video staged on its own would leave its
// old NFO behind, which would then be an orphan a media server still lists as
// an episode.
//
// It reports false when an episode could not be staged, or when a target is
// held by a file outside this renumber. Renumbering only part of a season
// would leave two episodes with the same (season, episode) — the very
// situation Issue #21 is about — so the whole season is left alone.
func stageRenumber(moves []renumberMove) ([]renumberMove, bool) {
	staged := make([]renumberMove, 0, len(moves))
	for _, m := range moves {
		m.tempNFO = stageSidecar(m, m.cur.NFOPath, "nfo")
		m.tempThumb = stageSidecar(m, m.cur.ThumbnailPath, "thumbnail")
		if m.cur.NFOPath != "" && m.tempNFO == "" {
			// The NFO could not be staged. Leave the episode alone: its video
			// keeps its name, so its old path stays occupied.
			if m.cur.ThumbnailPath != "" {
				moveBack(m.tempThumb, m.cur.ThumbnailPath, m.cur.ID, "thumbnail")
				m.tempThumb = ""
			}
			log.Printf("worker: renumber skipped %s: its nfo could not be staged", m.cur.ID)
			restoreStaged(m)
			return nil, false
		}
		m.tempVideo = stagePath(m.pe.Dir, m.cur.ID, m.cur.FilePath)
		if err := mediaserver.MoveFileNoReplace(m.cur.FilePath, m.tempVideo); err != nil {
			log.Printf("worker: renumber stage %s: %v", m.cur.ID, err)
			moveBack(m.tempNFO, m.cur.NFOPath, m.cur.ID, "nfo")
			moveBack(m.tempThumb, m.cur.ThumbnailPath, m.cur.ID, "thumbnail")
			m.tempNFO, m.tempThumb = "", ""
			for _, done := range staged {
				restoreStaged(done)
			}
			return nil, false
		}
		staged = append(staged, m)
	}
	if !targetsFree(staged) {
		for _, done := range staged {
			restoreStaged(done)
		}
		return nil, false
	}
	return staged, true
}

// targetsFree reports whether every staged episode's target is free. A target
// that is still held after staging is held by a file outside the renumber.
func targetsFree(staged []renumberMove) bool {
	freed := make(map[string]bool, len(staged))
	for _, m := range staged {
		freed[filepath.Clean(m.cur.FilePath)] = true
	}
	for _, m := range staged {
		if _, err := os.Lstat(m.pe.VideoPath); err == nil && !freed[filepath.Clean(m.pe.VideoPath)] {
			log.Printf("worker: renumber skipped season: target %s of %s is occupied", m.pe.VideoPath, m.cur.ID)
			return false
		}
	}
	return true
}

// stageSidecar moves one sidecar to its staging name and returns it, or ""
// when there is nothing to move or the move failed.
func stageSidecar(m renumberMove, path, what string) string {
	if path == "" {
		return ""
	}
	if _, err := os.Stat(path); err != nil {
		return ""
	}
	temp := stagePath(m.pe.Dir, m.cur.ID, path)
	if err := mediaserver.MoveFileNoReplace(path, temp); err != nil {
		log.Printf("worker: renumber stage %s %s: %v", what, m.cur.ID, err)
		return ""
	}
	return temp
}

// recoverStagedEpisodes puts back files left staged by a run that was
// interrupted. A staged video is a hidden file the library does not show, and
// nothing else would bring it back.
func (w *Worker) recoverStagedEpisodes(src models.Source, seasonKey string) {
	for _, it := range doneOnly(w.store.ListMediaItemsBySource(src.ID)) {
		if it.FilePath == "" {
			continue
		}
		dir, name := filepath.Split(it.FilePath)
		ext := filepath.Ext(name)
		staged := filepath.Join(dir, ".renumber-"+it.ID+ext)
		if _, err := os.Stat(staged); err != nil {
			continue
		}
		if _, err := os.Stat(it.FilePath); err == nil {
			// The episode is where the state says it is; the staged file is
			// a leftover and can go.
			discard(staged)
			continue
		}
		if err := mediaserver.MoveFileNoReplace(staged, it.FilePath); err != nil {
			log.Printf("worker: could not recover %s: %v", staged, err)
			continue
		}
		log.Printf("worker: recovered %s from an interrupted renumber", it.FilePath)
	}
}

// restoreStaged puts a staged episode's files back where they came from.
func restoreStaged(m renumberMove) {
	if m.tempThumb != "" {
		moveBack(m.tempThumb, m.cur.ThumbnailPath, m.cur.ID, "thumbnail")
	}
	if m.tempNFO != "" {
		moveBack(m.tempNFO, m.cur.NFOPath, m.cur.ID, "nfo")
	}
	moveBack(m.tempVideo, m.cur.FilePath, m.cur.ID, "video")
}

// placeRenumber gives every staged episode its final name, sidecars and state
// row. The first hard failure — a video that cannot be placed, or a state row
// that cannot be saved — is returned so the caller can undo the season.
func (w *Worker) placeRenumber(moves []renumberMove, opts mediaserver.Options, title string) error {
	for i := range moves {
		m := &moves[i]
		if err := mediaserver.MoveFileNoReplace(m.tempVideo, m.pe.VideoPath); err != nil {
			return fmt.Errorf("place %s: %w", m.cur.ID, err)
		}
		m.placed = true
		w.placeRenumberSidecars(m, opts, title)

		if err := w.store.UpdateMediaItemLayout(m.cur.ID, layoutFromEpisode(m.pe, m.cur.Title, opts)); err != nil {
			return fmt.Errorf("save layout %s: %w", m.cur.ID, err)
		}
		m.saved = true
	}
	return nil
}

// placeRenumberSidecars brings an episode's NFO and thumbnail to its new
// name. Neither may fail the renumber: a missing NFO is rewritten by the next
// reorganize, and a thumbnail is cosmetic.
//
// The old NFO carries the old episode number. It is only moved to the new
// name when that number is still the episode's number; otherwise it would
// make two episodes claim the same (season, episode) (Issue #21).
func (w *Worker) placeRenumberSidecars(m *renumberMove, opts mediaserver.Options, title string) {
	switch {
	case opts.WriteNFO:
		if err := mediaserver.WriteEpisodeNFO(m.pe.NFOPath, episodeNFO(m.pe, m.cur, title)); err != nil {
			log.Printf("worker: renumber nfo %s: %v", m.cur.ID, err)
		} else {
			m.wroteNFO = true
		}
		// The staged NFO described the old number. It stays staged until the
		// whole season is placed, so a rollback can put it back.
	case m.tempNFO != "":
		season, episode, ok, err := mediaserver.ReadEpisodeNumbers(m.tempNFO)
		if err != nil || !ok {
			log.Printf("worker: renumber nfo %s: the staged nfo has no episode number", m.cur.ID)
			break
		}
		if season != m.pe.SeasonNumber || episode != m.pe.EpisodeNumber {
			log.Printf("worker: renumber nfo %s: the nfo describes S%dE%d, not S%dE%d; not moved",
				m.cur.ID, season, episode, m.pe.SeasonNumber, m.pe.EpisodeNumber)
			break
		}
		if err := mediaserver.MoveFileNoReplace(m.tempNFO, m.pe.NFOPath); err != nil {
			log.Printf("worker: renumber nfo %s: %v", m.cur.ID, err)
		} else {
			m.movedNFO, m.tempNFO = true, ""
		}
	}

	if m.tempThumb == "" {
		return
	}
	if err := mediaserver.MoveFileNoReplace(m.tempThumb, m.pe.ThumbPath); err != nil {
		log.Printf("worker: renumber thumbnail %s: %v", m.cur.ID, err)
		return
	}
	m.movedThumb, m.tempThumb = true, ""
}

// commitRenumber drops the staging files the finished season no longer needs:
// the old NFOs that were replaced by freshly written ones, and any sidecar
// that could not be placed. A stray staging file would show up in the media
// server as an unknown file.
func commitRenumber(moves []renumberMove) {
	for _, m := range moves {
		for what, temp := range map[string]string{"nfo": m.tempNFO, "thumbnail": m.tempThumb} {
			if temp == "" {
				continue
			}
			log.Printf("worker: renumber %s %s: discarded %s", what, m.cur.ID, temp)
			discard(temp)
		}
	}
}

// rollbackRenumber puts the season back the way it was before staging. Videos
// first step aside to their staging names, so no original path is still
// occupied when the files return. Nothing is ever replaced here: a file that
// cannot go home is left where it is and logged, which is recoverable;
// overwriting another episode's file is not.
func (w *Worker) rollbackRenumber(moves []renumberMove) {
	for i := range moves {
		m := &moves[i]
		if m.wroteNFO {
			discard(m.pe.NFOPath)
		}
		if m.movedNFO {
			moveBack(m.pe.NFOPath, m.cur.NFOPath, m.cur.ID, "nfo")
		}
		if m.movedThumb {
			moveBack(m.pe.ThumbPath, m.cur.ThumbnailPath, m.cur.ID, "thumbnail")
		}
		if m.placed {
			moveBack(m.pe.VideoPath, m.tempVideo, m.cur.ID, "video")
		}
	}
	for _, m := range moves {
		restoreStaged(m)
	}
	for _, m := range moves {
		if !m.saved {
			continue
		}
		layout := models.MediaLayout{
			FilePath: m.cur.FilePath, ThumbnailPath: m.cur.ThumbnailPath, NFOPath: m.cur.NFOPath,
			SeasonKey: m.cur.SeasonKey, SeasonNumber: m.cur.SeasonNumber,
			EpisodeNumber: m.cur.EpisodeNumber, EpisodeTitle: m.cur.EpisodeTitle,
		}
		if err := w.store.UpdateMediaItemLayout(m.cur.ID, layout); err != nil {
			log.Printf("worker: renumber rollback state %s: %v", m.cur.ID, err)
		}
	}
}

// moveBack returns a file to where it came from, and logs when it cannot.
func moveBack(from, to, itemID, what string) {
	if from == "" || to == "" {
		return
	}
	if _, err := os.Stat(from); err != nil {
		return
	}
	if err := mediaserver.MoveFileNoReplace(from, to); err != nil {
		log.Printf("worker: renumber rollback %s %s: %v", what, itemID, err)
	}
}

// discard removes a file ytvault wrote for a layout that is being undone.
func discard(path string) {
	if path == "" {
		return
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		log.Printf("worker: renumber rollback could not remove %s: %v", path, err)
	}
}
