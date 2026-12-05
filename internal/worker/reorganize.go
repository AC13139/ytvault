package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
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
	Skipped        int      `json:"skipped"`
	Failed         int      `json:"failed"`
	SkippedDetails []string `json:"skippedDetails,omitempty"`
	FailureDetails []string `json:"failureDetails,omitempty"`
}

const maxSummaryDetails = 20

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
// nfo → write back state → clean emptied legacy directories.
func (w *Worker) reorganizeSource(ctx context.Context, task models.Task, src models.Source, opts mediaserver.Options, summary *reorganizeSummary) error {
	all := w.store.ListMediaItemsBySource(src.ID)
	// Active items (pending/downloading/missing/failed) are never touched;
	// report them so the summary explains why the counts add up.
	active := 0
	for _, it := range all {
		if it.Status != models.MediaItemStatusDone {
			active++
		}
	}
	if active > 0 {
		summary.addSkip(fmt.Sprintf("source %s (%s): %d active item(s) skipped (not in done state)", src.ID, src.Title, active))
	}
	items := doneOnly(all)
	if len(items) == 0 {
		summary.addSkip(fmt.Sprintf("source %s (%s): no downloaded media", src.ID, src.Title))
		return nil
	}

	// Backfill missing upload dates / descriptions. Probes are network calls
	// performed without holding the store lock; results are persisted so the
	// same item is never probed twice.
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

	title := w.ensureSeriesTitle(src)
	seriesName := w.resolveSeriesName(src, title)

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

	for _, ep := range eps {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		it := byID[ep.ItemID]

		// Live re-check: the item may have started downloading after the
		// snapshot above. Active items are never touched.
		live, ok := w.store.GetMediaItem(it.ID)
		if !ok || live.Status != models.MediaItemStatusDone {
			summary.addSkip(fmt.Sprintf("%s (%s): item is %s", it.Title, it.ID, liveStatus(live, ok)))
			continue
		}
		// Idempotency: already at the planned path.
		if live.FilePath == ep.VideoPath {
			summary.addSkip(fmt.Sprintf("%s: already organized", it.Title))
			continue
		}
		if _, err := os.Stat(live.FilePath); err != nil {
			summary.addSkip(fmt.Sprintf("%s: source file missing (%s)", it.Title, live.FilePath))
			continue
		}

		if task.DryRun {
			summary.Migrated++
			continue
		}

		// Collision: a foreign file occupies the planned target.
		target := ep
		if _, err := os.Stat(target.VideoPath); err == nil && target.VideoPath != live.FilePath {
			ext := trimExt(target.VideoPath)
			target = mediaserver.LocalizeEpisode(target, ext, " ["+it.VideoID+"]")
			if _, err := os.Stat(target.VideoPath); err == nil {
				summary.addFail(fmt.Sprintf("%s: target %s already occupied", it.Title, target.VideoPath))
				continue
			}
		}

		nfo := episodeNFO(target, live, title)
		fetchThumb := func() error { return mediaserver.FetchVideoThumbnail(ctx, it.VideoID, target.ThumbPath) }
		if err := mediaserver.FinalizeEpisode(target, live.FilePath, nfo, opts, fetchThumb); err != nil {
			summary.addFail(fmt.Sprintf("%s (%s): %v", it.Title, it.ID, err))
			continue
		}

		// Clean up legacy directories that became empty. Only directories
		// below the download root are ever touched.
		if oldDir := filepath.Dir(live.FilePath); oldDir != filepath.Dir(target.VideoPath) {
			mediaserver.RemoveEmptyDirsUpTo(oldDir, w.downloadDir)
		}

		var fileSize int64
		if fi, err := os.Stat(target.VideoPath); err == nil {
			fileSize = fi.Size()
		}
		if err := w.store.UpdateMediaItemStatus(live.ID, models.MediaItemStatusDone, target.VideoPath, "", fileSize); err != nil {
			// State save failed — move the file back so disk and state agree;
			// otherwise a rerun would see the old path as "missing".
			if rbErr := mediaserver.MoveFile(target.VideoPath, live.FilePath); rbErr != nil {
				log.Printf("worker: reorganize rollback %s: %v", live.ID, rbErr)
			}
			summary.addFail(fmt.Sprintf("%s: %v", it.Title, err))
			continue
		}
		if err := w.store.UpdateMediaItemLayout(live.ID, layoutFromEpisode(target, live.Title, opts)); err != nil {
			if rbErr := mediaserver.MoveFile(target.VideoPath, live.FilePath); rbErr != nil {
				log.Printf("worker: reorganize rollback %s: %v", live.ID, rbErr)
			}
			// Restore the status row's path so state stays consistent.
			_ = w.store.UpdateMediaItemStatus(live.ID, models.MediaItemStatusDone, live.FilePath, "", fileSize)
			summary.addFail(fmt.Sprintf("%s: %v", it.Title, err))
			continue
		}
		summary.Migrated++
	}
	return nil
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
