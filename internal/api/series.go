package api

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"ytvault/internal/mediaserver"
	"ytvault/internal/models"
	"ytvault/internal/worker"
)

func statFile(path string) (os.FileInfo, error) {
	if path == "" {
		return nil, os.ErrNotExist
	}
	return os.Stat(path)
}

// decodeLimited decodes a bounded (1 MB) JSON request body.
func decodeLimited(r *http.Request, v any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v)
}

// relSeriesPath renders a target path relative to the download root for
// compact preview display.
func relSeriesPath(downloadDir, path string) string {
	rel, err := filepath.Rel(downloadDir, path)
	if err != nil {
		return path
	}
	return rel
}

// planSourcePreview computes the series layout plan for a source from the
// currently stored metadata. It performs no probes and touches no files, so
// it is safe to call read-only from the API.
func (a *App) planSourcePreview(sourceID string) (models.Source, mediaserver.Options, []mediaserver.Episode, []models.MediaItem, bool) {
	src, ok := a.store.GetSource(sourceID)
	if !ok {
		return models.Source{}, mediaserver.Options{}, nil, nil, false
	}
	cfg := a.store.GetConfig()
	opts := mediaserver.Resolve(cfg.Series, src.Series)

	title := src.SeriesTitle
	if title == "" {
		title = src.Title
	}
	seriesName := a.worker.ResolveSeriesName(src, title)

	items := worker.DoneOnly(a.store.ListMediaItemsBySource(sourceID))
	eps := mediaserver.Plan(opts, a.downloadDir, seriesName, worker.PlanItems(items), worker.ExtMap(items))
	return src, opts, eps, items, true
}

// handlePutSourceSeries sets or clears a source's series override.
// Body: SeriesOverride JSON, or literal null to clear (inherit global).
func (a *App) handlePutSourceSeries(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, ok := a.store.GetSource(id); !ok {
		writeError(w, http.StatusNotFound, "source_not_found", "source not found")
		return
	}
	var ov *models.SeriesOverride
	if err := decodeLimited(r, &ov); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if err := a.store.UpdateSourceSeries(id, ov); err != nil {
		writeError(w, http.StatusInternalServerError, "update_failed", err.Error())
		return
	}
	src, _ := a.store.GetSource(id)
	writeJSON(w, http.StatusOK, map[string]any{"sourceId": id, "series": src.Series})
}

// handlePutSourceSeriesTitle renames a source's frozen series display name.
func (a *App) handlePutSourceSeriesTitle(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Title string `json:"title"`
	}
	if err := decodeLimited(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	req.Title = strings.TrimSpace(req.Title)
	if req.Title == "" {
		writeError(w, http.StatusBadRequest, "invalid_title", "title cannot be empty")
		return
	}
	if err := a.store.UpdateSourceSeriesTitle(id, req.Title); err != nil {
		writeError(w, http.StatusNotFound, "update_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sourceId": id, "seriesTitle": req.Title})
}

// handleGetSourceSeriesPlan returns the planned layout for a source without
// writing anything to disk. Items missing upload dates are flagged.
func (a *App) handleGetSourceSeriesPlan(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	src, opts, eps, items, ok := a.planSourcePreview(id)
	if !ok {
		writeError(w, http.StatusNotFound, "source_not_found", "source not found")
		return
	}
	missingDates := 0
	for _, it := range items {
		if it.UploadDate == nil {
			missingDates++
		}
	}
	type epJSON struct {
		MediaID       string `json:"mediaId"`
		VideoID       string `json:"videoId"`
		Title         string `json:"title"`
		SeasonDir     string `json:"seasonDir"`
		SeasonNumber  int    `json:"seasonNumber"`
		EpisodeNumber int    `json:"episodeNumber"`
		VideoPath     string `json:"videoPath"`
		NFOPath       string `json:"nfoPath,omitempty"`
		ThumbPath     string `json:"thumbPath,omitempty"`
	}
	byID := map[string]models.MediaItem{}
	for _, it := range items {
		byID[it.ID] = it
	}
	out := make([]epJSON, 0, len(eps))
	for _, ep := range eps {
		t := byID[ep.ItemID].Title
		e := epJSON{
			MediaID: ep.ItemID, VideoID: ep.VideoID, Title: t,
			SeasonDir: ep.SeasonDirName, SeasonNumber: ep.SeasonNumber, EpisodeNumber: ep.EpisodeNumber,
			VideoPath: ep.VideoPath,
		}
		if opts.WriteNFO {
			e.NFOPath = ep.NFOPath
		}
		if opts.WriteThumbnails {
			e.ThumbPath = ep.ThumbPath
		}
		out = append(out, e)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sourceId": id,
		"seriesTitle": func() string {
			if src.SeriesTitle != "" {
				return src.SeriesTitle
			}
			return src.Title
		}(),
		"enabled":      opts.Enabled,
		"writeNfo":     opts.WriteNFO,
		"writeThumbs":  opts.WriteThumbnails,
		"missingDates": missingDates,
		"episodes":     out,
	})
}

// handleReorganizePreview previews a one-time migration without executing it.
// GET /api/v1/media/reorganize/preview?sourceId=x (sourceId optional).
func (a *App) handleReorganizePreview(w http.ResponseWriter, r *http.Request) {
	sourceID := r.URL.Query().Get("sourceId")

	type preview struct {
		SourceID      string   `json:"sourceId"`
		SourceTitle   string   `json:"sourceTitle"`
		SeriesTitle   string   `json:"seriesTitle"`
		Enabled       bool     `json:"enabled"`
		MissingDates  int      `json:"missingDates"`
		AlreadyDone   int      `json:"alreadyOrganized"`
		WouldMove     int      `json:"wouldMove"`
		SkippedActive int      `json:"skippedActive"`
		Episodes      []string `json:"episodes,omitempty"` // "old → new" lines (capped)
	}
	previews := []preview{}
	sources := []models.Source{}
	if sourceID != "" {
		src, ok := a.store.GetSource(sourceID)
		if !ok {
			writeError(w, http.StatusNotFound, "source_not_found", "source not found")
			return
		}
		sources = []models.Source{src}
	} else {
		sources = a.store.ListSources()
	}
	for _, src := range sources {
		_, opts, eps, items, ok := a.planSourcePreview(src.ID)
		if !ok {
			continue
		}
		p := preview{
			SourceID:    src.ID,
			SourceTitle: src.Title,
			SeriesTitle: func() string {
				if src.SeriesTitle != "" {
					return src.SeriesTitle
				}
				return src.Title
			}(),
			Enabled: opts.Enabled,
		}
		if !opts.Enabled {
			previews = append(previews, p)
			continue
		}
		byID := map[string]models.MediaItem{}
		for _, it := range items {
			byID[it.ID] = it
		}
		const maxLines = 50
		for _, ep := range eps {
			it := byID[ep.ItemID]
			if it.UploadDate == nil {
				p.MissingDates++
			}
			if it.FilePath == ep.VideoPath {
				p.AlreadyDone++
			} else if _, err := statFile(it.FilePath); err == nil {
				p.WouldMove++
				if len(p.Episodes) < maxLines {
					p.Episodes = append(p.Episodes, filepath.Base(it.FilePath)+" → "+relSeriesPath(a.downloadDir, ep.VideoPath))
				}
			} else {
				p.SkippedActive++
			}
		}
		previews = append(previews, p)
	}
	writeJSON(w, http.StatusOK, map[string]any{"previews": previews})
}

// handleReorganizeMedia starts a one-time migration task.
// Body: {"sourceId":"src_1"|"", "dryRun":bool}.
func (a *App) handleReorganizeMedia(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SourceID string `json:"sourceId"`
		DryRun   bool   `json:"dryRun"`
	}
	if err := decodeLimited(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if req.SourceID != "" {
		if _, ok := a.store.GetSource(req.SourceID); !ok {
			writeError(w, http.StatusNotFound, "source_not_found", "source not found")
			return
		}
	}
	task, err := a.store.CreateReorganizeTask(req.SourceID, req.DryRun)
	if err != nil {
		writeError(w, http.StatusConflict, "reorganize_conflict", err.Error())
		return
	}
	started, err := a.worker.StartTask(task.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "start_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"task": started})
}

// handleGetSourceSeries returns the source's current series settings view.
func (a *App) handleGetSourceSeries(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	src, ok := a.store.GetSource(id)
	if !ok {
		writeError(w, http.StatusNotFound, "source_not_found", "source not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sourceId":    id,
		"series":      src.Series,
		"seriesTitle": src.SeriesTitle,
	})
}
