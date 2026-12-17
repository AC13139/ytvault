package worker

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ytvault/internal/mediaserver"
	"ytvault/internal/models"
	"ytvault/internal/store"
	"ytvault/internal/ytdlp"
)

// seriesOptions resolves the effective series options for a source
// (global defaults overlaid with the per-source override).
func (w *Worker) seriesOptions(src models.Source) mediaserver.Options {
	cfg := w.store.GetConfig()
	return mediaserver.Resolve(cfg.Series, src.Series)
}

// Exported helpers reused by the API preview path (read-only, no side effects).

// DoneOnly filters items to successfully downloaded ones.
func DoneOnly(items []models.MediaItem) []models.MediaItem { return doneOnly(items) }

// PlanItems converts media items to engine plan items.
func PlanItems(items []models.MediaItem) []mediaserver.Item { return planItems(items) }

// ExtMap collects known file extensions per item.
func ExtMap(items []models.MediaItem) map[string]string { return extMap(items) }

// ResolveSeriesDir returns the series directory a source uses: the one
// frozen on its first layout, or the name it would get now.
func (w *Worker) ResolveSeriesDir(src models.Source, title string) string {
	if src.SeriesDir != "" {
		return src.SeriesDir
	}
	return w.resolveSeriesName(src, title)
}

// ensureSeriesDir freezes the series directory name of a source on its first
// layout and returns it.
//
// The name is frozen because it is derived from the sources that exist at
// the moment: a source that is deleted would otherwise let another source
// take over its directory, and the two sets of episodes would end up in one
// season with the same numbers (Issue #21).
func (w *Worker) ensureSeriesDir(src models.Source, title string) string {
	// One source at a time: two sources organized at the same moment must
	// not both be given the same name.
	w.seriesMu.Lock()
	defer w.seriesMu.Unlock()
	// The source is read again: another path may have frozen the name in
	// the meantime, and a frozen name never changes.
	if fresh, ok := w.store.GetSource(src.ID); ok && fresh.SeriesDir != "" {
		return fresh.SeriesDir
	}
	if src.SeriesDir != "" {
		return src.SeriesDir
	}
	name := w.resolveSeriesName(src, title)
	if err := w.store.UpdateSourceSeriesDir(src.ID, name); err != nil {
		log.Printf("worker: freeze series dir for %s: %v", src.ID, err)
	}
	return name
}

// ensureSeriesTitle freezes the series display name on first layout so later
// reindex renames of Source.Title cannot move the series directory (S1 rules:
// playlist sources use the playlist title, channel sources the channel name —
// which is what Source.Title already holds after indexing).
func (w *Worker) ensureSeriesTitle(src models.Source) string {
	if src.SeriesTitle != "" {
		return src.SeriesTitle
	}
	name := store.SanitizeCollectionName(src.Title)
	if name == "" {
		name = src.ID
	}
	if err := w.store.UpdateSourceSeriesTitle(src.ID, name); err != nil {
		log.Printf("worker: freeze series title for %s: %v", src.ID, err)
	}
	return name
}

// resolveSeriesName disambiguates the series directory when two sources share
// the same name: the later source gets a " [src_N]" suffix. It compares
// frozen series titles and — for sources never organized yet — their plain
// titles, so two same-named sources cannot map to one directory.
func (w *Worker) resolveSeriesName(src models.Source, title string) string {
	base := mediaserver.SanitizeSeriesName(title)
	for _, other := range w.store.ListSources() {
		if other.ID == src.ID {
			continue
		}
		name := other.SeriesTitle
		if name == "" {
			name = other.Title
		}
		if name != "" && mediaserver.SanitizeSeriesName(name) == base {
			return mediaserver.SanitizeSeriesName(base + " [" + src.ID + "]")
		}
	}
	return base
}

// buildSeriesPlanInput makes sure the freshly downloading item participates
// in the plan: runDownload marks it "downloading" before the series branch
// runs, so doneOnly() would otherwise drop it and the plan lookup would fail.
func buildSeriesPlanInput(siblings []models.MediaItem, current models.MediaItem) []models.MediaItem {
	for _, s := range siblings {
		if s.ID == current.ID {
			return siblings
		}
	}
	out := make([]models.MediaItem, 0, len(siblings)+1)
	out = append(out, siblings...)
	return append(out, current)
}

// doneOnly filters to successfully downloaded items.
func doneOnly(items []models.MediaItem) []models.MediaItem {
	out := make([]models.MediaItem, 0, len(items))
	for _, it := range items {
		if it.Status == models.MediaItemStatusDone {
			out = append(out, it)
		}
	}
	return out
}

// planItems converts media items to plan items. Undated items without a
// playlist index fall back to the file mtime as their Specials ordering key
// (spec: mtime → PlaylistIndex fallback); the NFO <aired> stays empty.
func planItems(items []models.MediaItem) []mediaserver.Item {
	out := make([]mediaserver.Item, 0, len(items))
	for _, it := range items {
		pi := mediaserver.Item{
			ID:            it.ID,
			VideoID:       it.VideoID,
			Title:         it.Title,
			UploadDate:    it.UploadDate,
			PlaylistIndex: it.PlaylistIndex,
		}
		if it.UploadDate == nil && it.PlaylistIndex <= 0 && it.FilePath != "" {
			if fi, err := os.Stat(it.FilePath); err == nil {
				pi.PlaylistIndex = int(fi.ModTime().Unix())
			}
		}
		out = append(out, pi)
	}
	return out
}

// extMap collects known file extensions per item.
func extMap(items []models.MediaItem) map[string]string {
	m := map[string]string{}
	for _, it := range items {
		if it.FilePath != "" {
			m[it.ID] = strings.TrimPrefix(filepath.Ext(it.FilePath), ".")
		}
	}
	return m
}

// episodeNFO builds the NFO payload for one planned episode.
func episodeNFO(ep mediaserver.Episode, item models.MediaItem, showTitle string) mediaserver.EpisodeNFO {
	return mediaserver.EpisodeNFO{
		Title:     item.Title,
		ShowTitle: showTitle,
		Season:    ep.SeasonNumber,
		Episode:   ep.EpisodeNumber,
		Aired:     ep.Aired,
		Plot:      item.Description,
		Runtime:   (item.Duration + 59) / 60,
		Thumb:     filepath.Base(ep.ThumbPath),
		ID:        item.VideoID,
	}
}

// layoutFromEpisode maps a planned episode to the store writeback.
func layoutFromEpisode(ep mediaserver.Episode, itemTitle string, opts mediaserver.Options) models.MediaLayout {
	l := models.MediaLayout{
		FilePath:      ep.VideoPath,
		SeasonKey:     ep.SeasonKey,
		SeasonNumber:  ep.SeasonNumber,
		EpisodeNumber: ep.EpisodeNumber,
		EpisodeTitle:  itemTitle,
	}
	if opts.WriteThumbnails {
		l.ThumbnailPath = ep.ThumbPath
	}
	if opts.WriteNFO {
		l.NFOPath = ep.NFOPath
	}
	return l
}

// writeSeriesRoot writes tvshow.nfo and poster.jpg at the series root
// (idempotent overwrites; failures are logged, never fatal).
func (w *Worker) writeSeriesRoot(seriesDir string, src models.Source, title string, opts mediaserver.Options) {
	if !opts.WriteNFO {
		return
	}
	show := mediaserver.TVShowNFO{Title: title, ID: src.ID}
	if err := mediaserver.WriteTVShowNFO(filepath.Join(seriesDir, "tvshow.nfo"), show); err != nil {
		log.Printf("worker: tvshow.nfo for %s: %v", src.ID, err)
	}
	if src.PosterPath != "" {
		if _, err := os.Stat(src.PosterPath); err == nil {
			if err := mediaserver.CopyFile(src.PosterPath, filepath.Join(seriesDir, "poster.jpg")); err != nil {
				log.Printf("worker: series poster for %s: %v", src.ID, err)
			}
		}
	}
}

// moveOwnFileAside moves an item's own file out of the way when the plan
// puts the new download at the path the old file already has. It returns the
// path the old file was moved to, or an empty string when there was nothing
// to move.
func moveOwnFileAside(item models.MediaItem, target mediaserver.Episode, staging string) (string, error) {
	if item.FilePath == "" || !samePath(item.FilePath, target.VideoPath) {
		return "", nil
	}
	aside := filepath.Join(staging, "previous"+filepath.Ext(item.FilePath))
	if err := mediaserver.MoveFileNoReplace(item.FilePath, aside); err != nil {
		return "", fmt.Errorf("move the previous file aside: %w", err)
	}
	return aside, nil
}

// runDownloadSeries is the series-mode download pipeline: probe missing
// metadata → plan → download to staging → finalize (dir → video → thumb →
// nfo) → write back layout → optional season renumber.
func (w *Worker) runDownloadSeries(ctx context.Context, task models.Task, item models.MediaItem) error {
	src, ok := w.store.GetSource(item.SourceID)
	if !ok {
		return fmt.Errorf("source %s not found", item.SourceID)
	}
	opts := w.seriesOptions(src)
	cfg := w.store.GetConfig()
	title := w.ensureSeriesTitle(src)
	seriesName := w.ensureSeriesDir(src, title)

	// Backfill missing metadata before planning (network, no store lock held).
	if item.UploadDate == nil || item.Description == "" {
		if pi, err := ytdlp.ProbeVideo(item.URL); err != nil {
			log.Printf("worker: probe %s: %v", item.VideoID, err)
			// A video the account cannot see — members-only, private or
			// removed — will not download either. Skip it now: yt-dlp
			// would otherwise retry it for minutes before saying the
			// same thing, and it would hold a download slot the whole
			// time (Issue #28).
			if kind, ok := ytdlp.KindOf(err); ok && kind == ytdlp.KindUnavail {
				skipErr := fmt.Errorf("probe %s: %w", item.VideoID, err)
				_ = w.store.UpdateMediaItemFailure(item.ID, models.MediaItemStatusFailed, "", "unavailable", skipErr.Error())
				return skipErr
			}
		} else {
			var ud *time.Time
			if pi.UploadDate != "" {
				if t, err := time.Parse("20060102", pi.UploadDate); err == nil {
					ud = &t
				}
			}
			if ud != nil || pi.Description != "" {
				if err := w.store.UpdateMediaItemMeta(item.ID, ud, pi.Description); err != nil {
					log.Printf("worker: save probe result for %s: %v", item.ID, err)
				}
			}
		}
		refreshed, ok := w.store.GetMediaItem(item.ID)
		if !ok {
			return fmt.Errorf("media item %s vanished during metadata probe", item.ID)
		}
		item = refreshed
	}

	// Serialize per source: parallel downloads of one source would otherwise
	// race on planning and season renumbering. The lock is taken with the
	// context so a cancelled download does not sit in the queue.
	unlock, err := w.lockSourceCtx(ctx, src.ID)
	if err != nil {
		return err
	}
	defer unlock()

	// Plan across all done siblings of the source — plus the current item,
	// whose status is "downloading" right now and would otherwise be missing.
	siblings := doneOnly(w.store.ListMediaItemsBySource(src.ID))
	planInput := buildSeriesPlanInput(siblings, item)
	eps := mediaserver.Plan(opts, w.downloadDir, seriesName, planItems(planInput), extMap(planInput))
	var ep *mediaserver.Episode
	for i := range eps {
		if eps[i].ItemID == item.ID {
			ep = &eps[i]
			break
		}
	}
	if ep == nil {
		return fmt.Errorf("media item %s not found in series plan", item.ID)
	}

	// Decision D2: descending without renumber appends max+1, never shifting
	// existing episodes. The anchor is the stored number of organized
	// siblings, not the full-plan rank.
	if opts.EpisodeNumbering == mediaserver.NumberingDescending && !opts.RenumberOnDownload && item.UploadDate != nil {
		organized := map[string]int{}
		for _, s := range planInput {
			if s.SeasonKey != "" && s.EpisodeNumber > 0 {
				organized[s.ID] = s.EpisodeNumber
			}
		}
		ep.EpisodeNumber = mediaserver.AppendEpisodeNumber(opts, w.downloadDir, seriesName, planItems(planInput), organized, item.ID)
	}
	// The number must not be one another file in this season already
	// claims: two files that claim the same (season, episode) are merged by
	// a media server into one entry with two versions (Issue #21).
	reserved := map[int]bool{}
	for _, other := range eps {
		if other.ItemID == item.ID || other.SeasonKey != ep.SeasonKey {
			continue
		}
		reserved[other.EpisodeNumber] = true
	}
	claims := newSeasonClaims()
	if previous, changed := applyFreeNumber(opts, ep, item, item.UploadDate, claims.claims(ep.Dir, item, ep.SeasonNumber), reserved); changed {
		log.Printf("worker: %s takes episode number %d instead of %d: %d is claimed by another file",
			item.Title, ep.EpisodeNumber, previous, previous)
	}

	*ep = mediaserver.LocalizeEpisode(*ep, filepath.Ext(ep.VideoPath), "")

	// Download to a private staging dir, then finalize atomically.
	staging := stagingDir(w.downloadDir, task.ID)
	if err := os.MkdirAll(staging, 0o755); err != nil {
		return fmt.Errorf("create staging dir: %w", err)
	}
	// The staging dir holds what an earlier attempt already fetched. A task
	// that resumes keeps it, so yt-dlp continues where it stopped; every
	// other attempt starts from the top (Issue #64).
	if task.Resume {
		if stagingBytes(staging) == 0 {
			log.Printf("worker: task %s has nothing to resume from; it downloads from the start", task.ID)
			task.Resume = false
		}
	} else {
		if err := clearStaging(staging); err != nil {
			return fmt.Errorf("clear staging dir: %w", err)
		}
	}
	// The staging dir is emptied when the download is done with it. A
	// failure that leaves a partial download behind keeps it, so that the
	// next attempt can continue from there.
	keepStaging := false
	defer func() {
		if !keepStaging {
			os.RemoveAll(staging)
		}
	}()
	staged, err := w.downloadWatched(ctx, task, true, func(c context.Context) (string, error) {
		return ytdlp.Download(c, item.URL, staging, "%(id)s.%(ext)s", cfg.VideoFormat)
	})
	if err != nil && isCookieInvalid(err) {
		// The account cookies were refused. A video that anybody may
		// watch is still there for a guest, so the download is tried
		// once without them before the task waits for a new export
		// (Issue #90).
		w.noteCookieInvalid()
		staged, err = w.downloadStagedAsGuest(ctx, task, item, staging, cfg.VideoFormat)
	}
	if err != nil {
		// A transfer that was cut off leaves its payload behind: the next
		// attempt continues from it instead of fetching the same bytes
		// again (Issue #64).
		if stagingBytes(staging) > 0 {
			keepStaging = true
		}
		dlErr := fmt.Errorf("download %s: %w", item.URL, err)
		_ = w.store.UpdateMediaItemFailure(item.ID, models.MediaItemStatusFailed, "", failureCode(dlErr), dlErr.Error())
		return dlErr
	}

	// Re-render with the real extension; disambiguate if a foreign file
	// already occupies the target.
	ext := strings.TrimPrefix(filepath.Ext(staged), ".")
	target := mediaserver.LocalizeEpisode(*ep, ext, "")
	if _, err := os.Stat(target.VideoPath); err == nil && target.VideoPath != item.FilePath {
		target = mediaserver.LocalizeEpisode(target, ext, " ["+item.VideoID+"]")
	}

	// A re-download of an item that already has its file at the planned
	// path: the old file is moved aside so the new one can take its place.
	// It is put back when the new one cannot be placed.
	aside, err := moveOwnFileAside(item, target, staging)
	if err != nil {
		return err
	}

	fetchThumb := func() error { return mediaserver.FetchVideoThumbnail(ctx, item.VideoID, target.ThumbPath) }
	if err := mediaserver.FinalizeEpisode(target, staged, episodeNFO(target, item, title), opts, fetchThumb); err != nil {
		if aside != "" {
			if rbErr := mediaserver.MoveFile(aside, item.FilePath); rbErr != nil {
				log.Printf("worker: could not put the previous file back: %v", rbErr)
			}
		}
		// The downloaded file is worth keeping: the next attempt can put
		// it in place without fetching it again (Issue #64).
		if stagingBytes(staging) > 0 {
			keepStaging = true
		}
		// The item must not stay in "downloading": the task failed, and
		// the reason belongs to the item the user can retry.
		_ = w.store.UpdateMediaItemFailure(item.ID, models.MediaItemStatusFailed, item.FilePath, failureCode(err), err.Error())
		return err
	}

	var fileSize int64
	if fi, err := os.Stat(target.VideoPath); err == nil {
		fileSize = fi.Size()
	}
	if err := w.store.UpdateMediaItemStatus(item.ID, models.MediaItemStatusDone, target.VideoPath, "", fileSize); err != nil {
		return err
	}
	if err := w.store.UpdateMediaItemLayout(item.ID, layoutFromEpisode(target, item.Title, opts)); err != nil {
		return err
	}

	w.writeSeriesRoot(target.SeriesDir, src, title, opts)

	// Opt-in descending renumber: shift the whole season so newest = E1.
	if opts.EpisodeNumbering == mediaserver.NumberingDescending && opts.RenumberOnDownload {
		w.renumberSeason(opts, src, title, seriesName, target.SeasonKey)
	}
	return nil
}

// downloadStagedAsGuest downloads a video into the staging directory
// without the account cookies.
//
// The account cookies were refused. A video that anybody may watch is
// still there for a guest, so it is tried once without them: only a video
// that really needs the account — a members-only or a private one — waits
// for a new export of the cookies (Issue #90).
func (w *Worker) downloadStagedAsGuest(ctx context.Context, task models.Task, item models.MediaItem, staging, format string) (string, error) {
	path, err := w.downloadWatched(ctx, task, true, func(c context.Context) (string, error) {
		return ytdlp.DownloadGuest(c, item.URL, staging, "%(id)s.%(ext)s", format)
	})
	if err == nil {
		log.Printf("worker: the video was fetched as a guest; the account cookies were refused")
		return path, nil
	}
	if needsTheAccount(err) {
		// The video needs the account after all: the account is what is
		// missing, and the task waits for new cookies.
		log.Printf("worker: the video needs the account as well; the task waits for new cookies")
		return "", ytdlp.NewError(ytdlp.KindCookieInvalid, ytdlp.StderrOf(err), err)
	}
	return "", err
}
