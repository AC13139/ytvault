package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ytvault/internal/mediaserver"
	"ytvault/internal/models"
	"ytvault/internal/ytdlp"
)

// reorganizeSummary is the compact JSON result attached to the task and
// rendered by the Tasks UI: migrated / skipped / failed counters plus capped
// detail lists.
type reorganizeSummary struct {
	DryRun         bool     `json:"dryRun"`
	Sources        int      `json:"sources"`
	Migrated       int      `json:"migrated"`
	Repaired       int      `json:"repaired,omitempty"`
	Renumbered     int      `json:"renumbered,omitempty"`
	Skipped        int      `json:"skipped"`
	Failed         int      `json:"failed"`
	SkippedDetails []string `json:"skippedDetails,omitempty"`
	// RenumberDetails says which episode had to take another number, and
	// which file already claimed the one it was given.
	RenumberDetails []string         `json:"renumberDetails,omitempty"`
	FailureDetails  []string         `json:"failureDetails,omitempty"`
	Audit           *reorganizeAudit `json:"audit,omitempty"`
}

// reorganizeAudit is the read-only check that closes a reorganize run
// (Issue #21). It is left out when the library shows no findings.
type reorganizeAudit struct {
	DuplicateEpisodeNumbers int      `json:"duplicateEpisodeNumbers"`
	MissingEpisodeNumbers   int      `json:"missingEpisodeNumbers"`
	OrphanNFOs              int      `json:"orphanNfos"`
	UnreadableNFOs          int      `json:"unreadableNfos"`
	Details                 []string `json:"details,omitempty"`
}

const maxSummaryDetails = 20

// addRenumber records an episode that had to take another number.
func (s *reorganizeSummary) addRenumber(detail string) {
	s.Renumbered++
	if len(s.RenumberDetails) < maxSummaryDetails {
		s.RenumberDetails = append(s.RenumberDetails, detail)
	}
}

func (s *reorganizeSummary) addSkip(detail string) {
	s.Skipped++
	if len(s.SkippedDetails) < maxSummaryDetails {
		s.SkippedDetails = append(s.SkippedDetails, detail)
	}
}

func (s *reorganizeSummary) addFail(detail string) {
	s.Failed++
	if len(s.FailureDetails) < maxSummaryDetails {
		s.FailureDetails = append(s.FailureDetails, detail)
	}
}

// runReorganize is the one-time migration of an existing library into the
// series layout (Issue #15). It is never scheduled: it runs from the API,
// the Web UI, or the CLI, as an async task with cancel support.
func (w *Worker) runReorganize(ctx context.Context, task models.Task) error {
	var sources []models.Source
	if task.EntityID != "" {
		src, ok := w.store.GetSource(task.EntityID)
		if !ok {
			return fmt.Errorf("source %s not found", task.EntityID)
		}
		sources = []models.Source{src}
	} else {
		sources = w.store.ListSources()
	}

	summary := &reorganizeSummary{DryRun: task.DryRun}
	enabledAny := false
	for _, src := range sources {
		if ctx.Err() != nil {
			break
		}
		opts := w.seriesOptions(src)
		if !opts.Enabled {
			summary.addSkip(fmt.Sprintf("source %s (%s): series organization disabled", src.ID, src.Title))
			continue
		}
		enabledAny = true
		summary.Sources++
		if err := w.reorganizeSource(ctx, task, src, opts, summary); err != nil {
			if ctx.Err() != nil {
				break
			}
			summary.addFail(fmt.Sprintf("source %s (%s): %v", src.ID, src.Title, err))
		}
	}
	if !enabledAny && summary.Skipped > 0 && task.EntityID != "" {
		return fmt.Errorf("series organization is disabled for this source; enable it in Settings or via the source series override")
	}

	data, err := json.Marshal(summary)
	if err != nil {
		return fmt.Errorf("marshal summary: %w", err)
	}
	if err := w.store.SetTaskResult(task.ID, string(data)); err != nil {
		log.Printf("worker: set reorganize result for %s: %v", task.ID, err)
	}
	// A cancelled run is not a success: report it as cancelled (execute()
	// maps ctx errors to the cancelled code).
	if err := ctx.Err(); err != nil {
		return err
	}
	log.Printf("worker: reorganize %s finished: migrated=%d skipped=%d failed=%d dryRun=%v",
		task.ID, summary.Migrated, summary.Skipped, summary.Failed, summary.DryRun)
	return nil
}

// reorganizeSource migrates one source's downloaded library into its series
// layout: probe missing metadata → plan at full rank → move video → thumb →
// nfo → write back state → remove the sidecars left behind → clean emptied
// legacy directories → audit the result.
func (w *Worker) reorganizeSource(ctx context.Context, task models.Task, src models.Source, opts mediaserver.Options, summary *reorganizeSummary) error {
	items := doneOnly(w.store.ListMediaItemsBySource(src.ID))
	active := len(w.store.ListMediaItemsBySource(src.ID)) - len(items)
	// Active items (pending/downloading/missing/failed) are never touched;
	// report them so the summary explains why the counts add up.
	if active > 0 {
		summary.addSkip(fmt.Sprintf("source %s (%s): %d active item(s) skipped (not in done state)", src.ID, src.Title, active))
	}
	if len(items) == 0 {
		summary.addSkip(fmt.Sprintf("source %s (%s): no downloaded media", src.ID, src.Title))
		return nil
	}

	// Probes are network calls, so they run before the source lock is taken:
	// holding the lock for their duration would stall the source's downloads.
	if err := w.backfillMetadata(ctx, items); err != nil {
		return err
	}

	title := w.ensureSeriesTitle(src)
	seriesName := w.ensureSeriesDir(src, title)
	seriesDir := filepath.Join(w.downloadDir, opts.RootFolder, seriesName)

	// The download pipeline holds this lock from planning until its new
	// episode is on disk. A reorganize waits for it, so the two never lay out
	// the same season at once.
	if err := w.withSourceLock(ctx, src.ID, func() error {
		return w.reorganizeLocked(ctx, task, src, opts, title, seriesName, summary)
	}); err != nil {
		return err
	}

	// Read-only, and outside the lock: the audit walks the whole series
	// directory and must not keep a download waiting.
	w.auditSeries(seriesDir, title, summary)
	return nil
}

// withSourceLock runs fn while holding the source's lock, waiting for it if a
// download of that source holds it.
func (w *Worker) withSourceLock(ctx context.Context, sourceID string, fn func() error) error {
	unlock, err := w.lockSourceCtx(ctx, sourceID)
	if err != nil {
		return err
	}
	defer unlock()
	return fn()
}

// reorganizeLocked lays a source's items out in the series layout. The caller
// holds the source lock.
func (w *Worker) reorganizeLocked(ctx context.Context, task models.Task, src models.Source, opts mediaserver.Options, title, seriesName string, summary *reorganizeSummary) error {
	// Snapshot under the lock: a download may have finished while the
	// reorganize was waiting for it.
	items := doneOnly(w.store.ListMediaItemsBySource(src.ID))
	if len(items) == 0 {
		return nil
	}

	// Full-rank plan — identical inputs produce identical paths, which is
	// what makes repeated reorganize runs idempotent.
	eps := mediaserver.Plan(opts, w.downloadDir, seriesName, planItems(items), extMap(items))
	byID := map[string]models.MediaItem{}
	for _, it := range items {
		byID[it.ID] = it
	}

	if !task.DryRun {
		w.writeSeriesRoot(filepath.Join(w.downloadDir, opts.RootFolder, seriesName), src, title, opts)
	}

	// The directories the videos are leaving. Their sidecars have to be
	// dealt with once the moves are done.
	legacyDirs := map[string]bool{}

	// The episode numbers the NFOs on disk already claim, per directory.
	claims := newSeasonClaims()

	for _, ep := range eps {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		it, ok := byID[ep.ItemID]
		if !ok {
			continue
		}

		// Live re-check: the item may have started downloading after the
		// snapshot above. Active items are never touched.
		live, ok := w.store.GetMediaItem(it.ID)
		if !ok || live.Status != models.MediaItemStatusDone {
			summary.addSkip(fmt.Sprintf("%s (%s): item is %s", it.Title, it.ID, liveStatus(live, ok)))
			continue
		}
		if _, err := os.Stat(live.FilePath); err != nil {
			summary.addSkip(fmt.Sprintf("%s: source file missing (%s)", it.Title, live.FilePath))
			continue
		}
		// The number must not be one another file in this season already
		// claims: two files that claim the same (season, episode) are
		// merged by a media server into one entry with two versions
		// (Issue #21).
		//
		// The number is settled before the path is compared with the one
		// the item has: an episode that took another number is placed under
		// that number, and a second run must find it there.
		reserved := map[int]bool{}
		for _, other := range eps {
			if other.ItemID == ep.ItemID || other.SeasonKey != ep.SeasonKey {
				continue
			}
			reserved[other.EpisodeNumber] = true
		}
		claimed := claims.claims(ep.Dir, live, ep.SeasonNumber)
		if previous, changed := applyFreeNumber(opts, &ep, live, live.UploadDate, claimed, reserved); changed {
			summary.addRenumber(fmt.Sprintf("%s: episode %d → %d (%d is claimed by %s)",
				it.Title, previous, ep.EpisodeNumber, previous, filepath.Base(claimed[previous])))
		}

		// Idempotency: already at the planned path. Only its NFO can still
		// need attention.
		if live.FilePath == ep.VideoPath {
			w.repairEpisodeNFO(live, ep, opts, title, task.DryRun, summary)
			continue
		}
		if task.DryRun {
			summary.Migrated++
			continue
		}

		// Collision: a foreign file occupies the planned target.
		target := ep
		if _, err := os.Stat(target.VideoPath); err == nil {
			target = mediaserver.LocalizeEpisode(target, trimExt(target.VideoPath), " ["+it.VideoID+"]")
			if _, err := os.Stat(target.VideoPath); err == nil {
				summary.addFail(fmt.Sprintf("%s: target %s already occupied", it.Title, target.VideoPath))
				continue
			}
		}
		if err := w.migrateEpisode(ctx, live, target, opts, title); err != nil {
			summary.addFail(fmt.Sprintf("%s (%s): %v", it.Title, it.ID, err))
			continue
		}
		if oldDir := filepath.Dir(live.FilePath); oldDir != filepath.Dir(target.VideoPath) {
			legacyDirs[oldDir] = true
		}
		claims.add(target.Dir, target.SeasonNumber, target.EpisodeNumber, it.VideoID)
		summary.Migrated++
	}

	if !task.DryRun {
		w.removeOrphanSidecars(legacyDirs)
	}
	return nil
}

// removeOrphanSidecars deletes the sidecars left behind in the directories a
// source's videos have moved away from.
//
// A sidecar ytvault recorded is handled when the episode moves. But a sidecar
// a media server wrote — for an entry it had, before the video was moved —
// was never recorded, and it names the episode number the video had back
// then. Left behind, it is metadata without a video: a media server still
// lists it, and an NFO claiming an episode another video now has is what
// makes it merge two videos into one entry (Issue #21).
//
// Only a sidecar with no video next to it is removed, and never one that the
// state records as belonging to an item — of any source, since two sources
// can share a directory.
func (w *Worker) removeOrphanSidecars(legacyDirs map[string]bool) {
	if len(legacyDirs) == 0 {
		return
	}
	keep := w.liveSidecarPaths()
	for dir := range legacyDirs {
		removed := w.removeOrphanSidecarsIn(dir, keep)
		if removed > 0 {
			log.Printf("worker: removed %d orphan sidecar(s) from %s", removed, dir)
		}
		// The directory may be empty now that its videos and sidecars are gone.
		mediaserver.RemoveEmptyDirsUpTo(dir, w.downloadDir)
	}
}

// liveSidecarPaths collects the sidecar paths the state still points at. Those
// files belong to an episode and are never removed.
func (w *Worker) liveSidecarPaths() map[string]bool {
	keep := map[string]bool{}
	for _, it := range w.store.ListMediaItems() {
		if it.NFOPath != "" {
			keep[it.NFOPath] = true
		}
		if it.ThumbnailPath != "" {
			keep[it.ThumbnailPath] = true
		}
	}
	return keep
}

// removeOrphanSidecarsIn removes the sidecars in one directory that have no
// video next to them, and returns how many it removed.
func (w *Worker) removeOrphanSidecarsIn(dir string, keep map[string]bool) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	videos := videoNamesBelow(dir)

	removed := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			continue
		}
		base, ok := sidecarBase(name)
		if !ok || !isEpisodeSidecar(name) {
			continue
		}
		if videos[base] {
			continue // a video for it is still there
		}
		path := filepath.Join(dir, name)
		if keep[path] {
			continue // the state says this one belongs to an episode
		}
		removable, ok := w.staleSidecarPath(path, sidecarSuffix(name))
		if !ok {
			continue
		}
		if err := os.Remove(removable); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Printf("worker: could not remove orphan sidecar %s: %v", path, err)
			continue
		}
		removed++
	}
	return removed
}

// videoNamesBelow collects the names of the videos in a directory and in the
// directories below it. A sidecar whose video is in a subdirectory still
// belongs to an episode, so the sweep must not take it.
func videoNamesBelow(dir string) map[string]bool {
	names := map[string]bool{}
	collectVideoNames(dir, 0, names)
	return names
}

// maxSidecarSearchDepth bounds how far below a directory the sweep looks for
// the video a sidecar belongs to.
const maxSidecarSearchDepth = 4

func collectVideoNames(dir string, depth int, names map[string]bool) {
	if depth > maxSidecarSearchDepth {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			collectVideoNames(filepath.Join(dir, name), depth+1, names)
			continue
		}
		ext := filepath.Ext(name)
		if _, ok := mediaserver.VideoExtensions[strings.ToLower(ext)]; ok {
			names[strings.TrimSuffix(name, ext)] = true
		}
	}
}

// sidecarSuffix returns the suffix that marks a file as an episode sidecar.
func sidecarSuffix(name string) string {
	switch {
	case strings.HasSuffix(name, "-thumb.jpg"):
		return "-thumb.jpg"
	case strings.HasSuffix(name, ".nfo"):
		return ".nfo"
	}
	return ""
}

// sidecarBase returns the name of the video a sidecar belongs to.
func sidecarBase(name string) (string, bool) {
	switch suffix := sidecarSuffix(name); suffix {
	case "":
		return "", false
	case "-thumb.jpg":
		return strings.TrimSuffix(name, suffix), true
	default:
		// A media server can write the NFO with a format suffix, as in
		// "video.f251.nfo". Its video is "video.mp4", so the base is the
		// name without any extension chain.
		return strings.TrimSuffix(name, filepath.Ext(name)), true
	}
}

// isEpisodeSidecar reports whether a file is the sidecar of an episode. The
// series-level tvshow.nfo and the season.nfo are not: they describe the
// series and the season, not an episode, and they must survive the sweep.
func isEpisodeSidecar(name string) bool {
	return !strings.EqualFold(name, "tvshow.nfo") && !strings.EqualFold(name, "season.nfo")
}

// backfillMetadata probes items that lack an upload date or a description.
// Probes are network calls made without holding the source lock; results are
// persisted so the same item is never probed twice.
func (w *Worker) backfillMetadata(ctx context.Context, items []models.MediaItem) error {
	for i := range items {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		it := &items[i]
		if it.UploadDate != nil && it.Description != "" {
			continue
		}
		pi, err := ytdlp.ProbeVideo(it.URL)
		if err != nil {
			log.Printf("worker: reorganize probe %s (%s): %v", it.VideoID, it.ID, err)
			continue
		}
		var ud *time.Time
		if pi.UploadDate != "" {
			if t, err := time.Parse("20060102", pi.UploadDate); err == nil {
				ud = &t
			}
		}
		if ud != nil || pi.Description != "" {
			if err := w.store.UpdateMediaItemMeta(it.ID, ud, pi.Description); err != nil {
				return fmt.Errorf("save probe result for %s: %w", it.ID, err)
			}
			if ud != nil {
				it.UploadDate = ud
			}
			if pi.Description != "" {
				it.Description = pi.Description
			}
		}
	}
	return nil
}

// migrateEpisode moves one item into the series layout and, only once the
// state points at the new location, removes the sidecars left behind.
func (w *Worker) migrateEpisode(ctx context.Context, live models.MediaItem, target mediaserver.Episode, opts mediaserver.Options, title string) error {
	fetchThumb := func() error { return mediaserver.FetchVideoThumbnail(ctx, live.VideoID, target.ThumbPath) }
	if err := mediaserver.FinalizeEpisode(target, live.FilePath, episodeNFO(target, live, title), opts, fetchThumb); err != nil {
		return err
	}

	var fileSize int64
	if fi, err := os.Stat(target.VideoPath); err == nil {
		fileSize = fi.Size()
	}
	// When the state cannot be saved, move the file back so disk and state
	// agree; otherwise a rerun would see the old path as "missing". The
	// sidecars written at the new location go back too: left there they
	// would be metadata without a video, which is what a media server lists
	// as an extra episode (Issue #21).
	if err := w.store.UpdateMediaItemStatus(live.ID, models.MediaItemStatusDone, target.VideoPath, "", fileSize); err != nil {
		w.rollbackEpisode(target, live, live.ID)
		return err
	}
	if err := w.store.UpdateMediaItemLayout(live.ID, layoutFromEpisode(target, live.Title, opts)); err != nil {
		w.rollbackEpisode(target, live, live.ID)
		// Restore the status row's path so state stays consistent.
		_ = w.store.UpdateMediaItemStatus(live.ID, models.MediaItemStatusDone, live.FilePath, "", fileSize)
		return err
	}

	w.dropStaleSidecars(live, target, opts)

	// Clean up legacy directories that became empty. Only directories below
	// the download root are ever touched.
	if oldDir := filepath.Dir(live.FilePath); oldDir != filepath.Dir(target.VideoPath) {
		mediaserver.RemoveEmptyDirsUpTo(oldDir, w.downloadDir)
	}
	return nil
}

// rollbackEpisode undoes a move whose state could not be saved: the video
// goes back to where it came from, and the sidecars written at the new
// location are removed so no metadata is left without a video.
func (w *Worker) rollbackEpisode(target mediaserver.Episode, live models.MediaItem, itemID string) {
	if err := mediaserver.MoveFile(target.VideoPath, live.FilePath); err != nil {
		log.Printf("worker: reorganize rollback %s: %v", itemID, err)
	}
	for _, path := range []string{target.NFOPath, target.ThumbPath} {
		if path == "" || samePath(path, live.NFOPath) || samePath(path, live.ThumbnailPath) {
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Printf("worker: reorganize rollback %s: %v", itemID, err)
		}
	}
}

// repairEpisodeNFO serves an item that already sits at its planned path. Its
// episode NFO may be missing, or may have been rewritten by a media server for
// an entry that had no episode number. Either leaves the episode unnumbered,
// and a media server merges it with others (Issue #21), so the NFO is written
// again. The video is never touched, and an NFO that still carries a usable
// number is left as it is.
func (w *Worker) repairEpisodeNFO(live models.MediaItem, ep mediaserver.Episode, opts mediaserver.Options, title string, dryRun bool, summary *reorganizeSummary) {
	usable := samePath(live.NFOPath, ep.NFOPath)
	if usable {
		// The numbers must be the planned ones: an NFO that carries another
		// number — written by a media server, or left over from an earlier
		// number the episode had — is rewritten.
		season, episode, ok, err := mediaserver.ReadEpisodeNumbers(ep.NFOPath)
		usable = err == nil && ok && season == ep.SeasonNumber && episode == ep.EpisodeNumber
	}
	if !opts.WriteNFO || dryRun || usable {
		summary.addSkip(fmt.Sprintf("%s: already organized", live.Title))
		return
	}
	if err := mediaserver.WriteEpisodeNFO(ep.NFOPath, episodeNFO(ep, live, title)); err != nil {
		summary.addFail(fmt.Sprintf("%s (%s): rewrite episode nfo: %v", live.Title, live.ID, err))
		return
	}
	// The NFO was written for the planned numbers, so the state must carry
	// the same ones: a file name without an episode number would otherwise
	// leave the state and the NFO disagreeing.
	layout := models.MediaLayout{
		FilePath: live.FilePath, ThumbnailPath: live.ThumbnailPath, NFOPath: ep.NFOPath,
		SeasonKey: ep.SeasonKey, SeasonNumber: ep.SeasonNumber,
		EpisodeNumber: ep.EpisodeNumber, EpisodeTitle: live.EpisodeTitle,
	}
	if err := w.store.UpdateMediaItemLayout(live.ID, layout); err != nil {
		summary.addFail(fmt.Sprintf("%s (%s): %v", live.Title, live.ID, err))
		return
	}
	w.dropStaleSidecars(live, ep, opts)
	summary.Repaired++
}

// dropStaleSidecars deals with the sidecars ytvault recorded for an item
// before it moved to target.
//
// The old NFO carries the old episode number. When the episode keeps that
// number the NFO is moved along, so the metadata is not lost. When the number
// changed it cannot stay: two NFOs claiming the same (season, episode) is
// what makes a media server merge two videos into one episode (Issue #21).
// A replacement written at the new path makes the old file redundant.
//
// A thumbnail carries no number, so it is moved along whenever no new one was
// written.
func (w *Worker) dropStaleSidecars(before models.MediaItem, target mediaserver.Episode, opts mediaserver.Options) {
	w.relocateNFO(before, target, opts)
	w.relocateThumbnail(before, target, opts)
}

// relocateNFO moves or removes the NFO recorded for an item before it moved.
func (w *Worker) relocateNFO(before models.MediaItem, target mediaserver.Episode, opts mediaserver.Options) {
	if before.NFOPath == "" || samePath(before.NFOPath, target.NFOPath) {
		return
	}
	removable, ok := w.staleSidecarPath(before.NFOPath, ".nfo")
	if !ok {
		return
	}
	// The file at the old path may no longer be this episode's: when a season
	// is renumbered, one episode's old name is another's new name, and the
	// other episode's NFO is already there. Removing it would take away the
	// NFO of an episode that has it (Issue #21).
	meta, err := mediaserver.ReadEpisodeMeta(removable)
	if err != nil {
		return
	}
	if !w.sidecarBelongsTo(meta, before) {
		return
	}
	if _, err := os.Stat(target.NFOPath); err == nil {
		// A new NFO is already there; the old one is redundant.
		w.removeStaleFile(before.NFOPath, target.NFOPath, ".nfo")
		return
	}
	if !meta.HasNumbers || meta.Season != target.SeasonNumber || meta.Episode != target.EpisodeNumber {
		// The number changed: keeping the file would make two episodes claim
		// the same (season, episode).
		w.removeStaleFile(before.NFOPath, target.NFOPath, ".nfo")
		return
	}
	if err := mediaserver.MoveFileNoReplace(removable, target.NFOPath); err != nil {
		log.Printf("worker: could not move %s: %v", before.NFOPath, err)
	}
}

// sidecarBelongsTo reports whether an NFO still belongs to the given item. An
// NFO ytvault wrote names the video it describes; an NFO a media server
// rewrote may not, and is then only ours when it still names the episode
// number the item had.
func (w *Worker) sidecarBelongsTo(meta mediaserver.EpisodeInfo, item models.MediaItem) bool {
	if meta.UniqueID != "" {
		return meta.UniqueID == item.VideoID
	}
	return meta.HasNumbers && meta.Season == item.SeasonNumber && meta.Episode == item.EpisodeNumber
}

// relocateThumbnail moves or removes the thumbnail recorded for an item
// before it moved.
func (w *Worker) relocateThumbnail(before models.MediaItem, target mediaserver.Episode, opts mediaserver.Options) {
	if before.ThumbnailPath == "" || samePath(before.ThumbnailPath, target.ThumbPath) {
		return
	}
	if !w.withinDownloadDir(before.ThumbnailPath) {
		return
	}
	if _, err := os.Stat(before.ThumbnailPath); err != nil {
		return
	}
	if _, err := os.Stat(target.ThumbPath); err == nil {
		w.removeStaleFile(before.ThumbnailPath, target.ThumbPath, "-thumb.jpg")
		return
	}
	if err := mediaserver.MoveFileNoReplace(before.ThumbnailPath, target.ThumbPath); err != nil {
		log.Printf("worker: could not move %s: %v", before.ThumbnailPath, err)
	}
}

// removeStaleFile deletes old, a sidecar ytvault recorded before the item
// moved, once the item lives elsewhere. A recorded path is removed only when
// it has the sidecar's suffix and really lies inside the download directory,
// so a video, or a file ytvault never wrote, is never touched (Issue #21).
func (w *Worker) removeStaleFile(old, current, suffix string) {
	if old == "" || !strings.HasSuffix(old, suffix) || samePath(old, current) {
		return
	}
	removable, ok := w.staleSidecarPath(old, suffix)
	if !ok {
		return
	}
	if err := os.Remove(removable); err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("worker: could not remove stale sidecar %s: %v", old, err)
	}
}

// staleSidecarPath returns the path a sidecar may be removed at, and whether
// it may be removed at all.
//
// The directory of the sidecar is resolved first and the file is then named
// inside that resolved directory. Deleting the resolved path means a
// directory swapped for a symbolic link after the check cannot send the
// deletion outside the download directory.
func (w *Worker) staleSidecarPath(path, suffix string) (string, bool) {
	if !strings.HasSuffix(path, suffix) {
		return "", false
	}
	return w.mediaFilePath(path)
}

// mediaFilePath returns the path a file in the media library may be removed
// at, and whether it may be removed at all.
//
// The directory of the file is resolved first and the file is then named
// inside that resolved directory. Removing the resolved path means a
// directory swapped for a symbolic link after the check cannot send the
// removal outside the download directory.
func (w *Worker) mediaFilePath(path string) (string, bool) {
	base := filepath.Base(path)
	if base == "." || base == string(filepath.Separator) || base == ".." {
		return "", false
	}
	root, err := filepath.EvalSymlinks(w.downloadDir)
	if err != nil {
		return "", false
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		// The directory is gone or unreadable: there is nothing to delete.
		return "", false
	}
	rel, err := filepath.Rel(root, dir)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return "", false
	}
	return filepath.Join(dir, base), true
}

// RemoveMediaFiles removes the files of a media item: its video and the
// sidecars that belong to it.
//
// The sidecars go with the video. An NFO without its video is a ghost
// episode a media server still lists, and one that claims an episode number
// another episode now has is what makes it merge two videos into one entry
// with two versions (Issue #21).
func (w *Worker) RemoveMediaFiles(item models.MediaItem) {
	// The video is the file the item is: it was downloaded by ytvault, and
	// deleting the item means deleting it.
	if item.FilePath != "" {
		if err := os.Remove(item.FilePath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Printf("worker: could not remove %s: %v", item.FilePath, err)
		}
	}
	// The sidecars are only removed when they really are the ones the state
	// records, and when they lie inside the download directory.
	if item.NFOPath != "" {
		w.removeMediaFile(item.NFOPath, ".nfo")
	}
	if item.ThumbnailPath != "" {
		w.removeMediaFile(item.ThumbnailPath, "-thumb.jpg")
	}
}

// removeMediaFile removes one sidecar of a media item. suffix is the ending
// the file must have: a recorded path is only removed when it really is the
// sidecar it claims to be.
func (w *Worker) removeMediaFile(path, suffix string) {
	if !strings.HasSuffix(path, suffix) {
		return
	}
	removable, ok := w.mediaFilePath(path)
	if !ok {
		return
	}
	if err := os.Remove(removable); err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("worker: could not remove %s: %v", path, err)
	}
}

// withinDownloadDir reports whether path really lies inside the download
// directory. Both sides are resolved first, so a symbolic link cannot lead
// the check somewhere else than the deletion.
func (w *Worker) withinDownloadDir(path string) bool {
	root, err := filepath.EvalSymlinks(w.downloadDir)
	if err != nil {
		return false
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		// The file itself is gone or unreadable: there is nothing to delete.
		return false
	}
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return false
	}
	return true
}

// auditSeries adds the read-only audit of one series directory to the summary.
// It reports metadata a media server would misread; nothing on disk changes.
func (w *Worker) auditSeries(dir, name string, summary *reorganizeSummary) {
	report, err := mediaserver.AuditSeriesDir(dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("worker: reorganize audit %s: %v", dir, err)
		}
		return
	}
	a := summary.Audit
	if a == nil {
		a = &reorganizeAudit{}
	}
	a.DuplicateEpisodeNumbers += len(report.Duplicates)
	a.MissingEpisodeNumbers += len(report.MissingNumbers)
	a.OrphanNFOs += len(report.Orphans)
	a.UnreadableNFOs += len(report.Unreadable)
	if a.DuplicateEpisodeNumbers+a.MissingEpisodeNumbers+a.OrphanNFOs+a.UnreadableNFOs == 0 {
		return
	}
	for _, group := range [][]string{report.Duplicates, report.MissingNumbers, report.Orphans, report.Unreadable} {
		for _, finding := range group {
			if len(a.Details) < maxSummaryDetails {
				a.Details = append(a.Details, name+": "+finding)
			}
		}
	}
	summary.Audit = a
}

// samePath reports whether two paths name the same file. Two empty paths are
// not "the same": there is no file.
func samePath(a, b string) bool {
	return a != "" && filepath.Clean(a) == filepath.Clean(b)
}

func liveStatus(item models.MediaItem, ok bool) string {
	if !ok {
		return "deleted"
	}
	return string(item.Status)
}

func trimExt(path string) string {
	ext := filepath.Ext(path)
	if len(ext) > 0 {
		return ext[1:]
	}
	return ""
}
