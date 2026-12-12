package store

import (
	"fmt"
	"time"

	"ytvault/internal/models"
)

// UpdateMediaItemLayout writes the series layout fields of a media item in a
// single locked save. It never touches Status, so it cannot clobber the
// worker's UpdateMediaItemStatus writes (and vice versa — no FilePath-only
// write here goes through the status path).
func (s *Store) UpdateMediaItemLayout(id string, l models.MediaLayout) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.MediaItems {
		item := &s.state.MediaItems[i]
		if item.ID != id {
			continue
		}
		before := *item
		item.FilePath = l.FilePath
		item.ThumbnailPath = l.ThumbnailPath
		item.NFOPath = l.NFOPath
		item.SeasonKey = l.SeasonKey
		item.SeasonNumber = l.SeasonNumber
		item.EpisodeNumber = l.EpisodeNumber
		item.EpisodeTitle = l.EpisodeTitle
		item.UpdatedAt = time.Now().UTC()
		if err := s.saveLocked(); err != nil {
			// The save failed: the in-memory row must not keep the new
			// layout, or the next successful save would persist a path that
			// is not on disk (Issue #21).
			*item = before
			return err
		}
		return nil
	}
	return fmt.Errorf("media item %s not found", id)
}

// UpdateMediaItemMeta persists probe results (upload date / description) so
// the expensive yt-dlp probe is never repeated for the same item.
func (s *Store) UpdateMediaItemMeta(id string, uploadDate *time.Time, description string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.MediaItems {
		item := &s.state.MediaItems[i]
		if item.ID != id {
			continue
		}
		if uploadDate != nil {
			item.UploadDate = uploadDate
		}
		if description != "" {
			item.Description = description
		}
		item.UpdatedAt = time.Now().UTC()
		return s.saveLocked()
	}
	return fmt.Errorf("media item %s not found", id)
}

// UpdateSourceSeries sets or clears the per-source series override. A nil
// override clears it (the source inherits the global settings).
func (s *Store) UpdateSourceSeries(id string, ov *models.SeriesOverride) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Sources {
		src := &s.state.Sources[i]
		if src.ID != id {
			continue
		}
		src.Series = ov
		src.UpdatedAt = time.Now().UTC()
		return s.saveLocked()
	}
	return fmt.Errorf("source %s not found", id)
}

// UpdateSourceSeriesTitle sets the frozen series display name of a source.
func (s *Store) UpdateSourceSeriesTitle(id, title string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Sources {
		src := &s.state.Sources[i]
		if src.ID != id {
			continue
		}
		src.SeriesTitle = title
		src.UpdatedAt = time.Now().UTC()
		return s.saveLocked()
	}
	return fmt.Errorf("source %s not found", id)
}

// UpdateSourceSeriesDir freezes the series directory name of a source.
//
// The name is frozen on first layout and never changes: a directory that
// another source may claim later must not be reused, or the two sources'
// episodes would share one season and their numbers would collide
// (Issue #21).
func (s *Store) UpdateSourceSeriesDir(id, dir string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Sources {
		src := &s.state.Sources[i]
		if src.ID != id {
			continue
		}
		src.SeriesDir = dir
		src.UpdatedAt = time.Now().UTC()
		return s.saveLocked()
	}
	return fmt.Errorf("source %s not found", id)
}

// ListAllMediaItems returns every media item across all sources.
func (s *Store) ListAllMediaItems() []models.MediaItem {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]models.MediaItem, len(s.state.MediaItems))
	copy(out, s.state.MediaItems)
	return out
}

// CreateReorganizeTask creates a queued one-time reorganize task. sourceID
// may be empty to reorganize all sources. Rejects a second active
// (queued/running) reorganize task for the same scope.
func (s *Store) CreateReorganizeTask(sourceID string, dryRun bool) (models.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if sourceID != "" {
		found := false
		for _, src := range s.state.Sources {
			if src.ID == sourceID {
				found = true
				break
			}
		}
		if !found {
			return models.Task{}, fmt.Errorf("source %s not found", sourceID)
		}
	}
	for _, task := range s.state.Tasks {
		if task.Type == "reorganize" && task.EntityID == sourceID &&
			(task.Status == models.TaskStatusQueued || task.Status == models.TaskStatusRunning) {
			return models.Task{}, fmt.Errorf("an active reorganize task already exists for this scope")
		}
	}

	now := time.Now().UTC()
	task := models.Task{
		ID:         fmt.Sprintf("task_%d", s.nextTask),
		Type:       "reorganize",
		EntityType: "media",
		EntityID:   sourceID,
		Status:     models.TaskStatusQueued,
		DryRun:     dryRun,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	s.nextTask++
	s.state.Tasks = append([]models.Task{task}, s.state.Tasks...)
	if err := s.saveLocked(); err != nil {
		return models.Task{}, err
	}
	return task, nil
}

// SetTaskResult records a compact JSON summary on a completed task.
func (s *Store) SetTaskResult(id, result string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Tasks {
		task := &s.state.Tasks[i]
		if task.ID != id {
			continue
		}
		task.Result = result
		return s.saveLocked()
	}
	return fmt.Errorf("task %s not found", id)
}
