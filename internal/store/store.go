package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ytvault/internal/models"
	"ytvault/internal/yt"
)

type Store struct {
	mu        sync.RWMutex
	path      string
	state     models.State
	nextID    int
	nextTask  int
	nextMedia int
}

type TaskNotRunnableError struct {
	ID     string
	Status models.TaskStatus
}

func (e *TaskNotRunnableError) Error() string {
	return fmt.Sprintf("task %s is not runnable from status %s", e.ID, e.Status)
}

func IsTaskNotRunnable(err error) bool {
	var target *TaskNotRunnableError
	return errors.As(err, &target)
}

func New(path string) (*Store, error) {
	s := &Store{path: path, nextID: 1, nextTask: 1, nextMedia: 1}
	if err := s.load(); err != nil {
		return nil, err
	}
	// Recover orphaned running tasks/media from a prior crash or restart.
	s.recoverOrphans()
	return s, nil
}

// recoverOrphans marks any running tasks as failed and any downloading media
// as pending on startup — these were interrupted by a container restart.
func (s *Store) recoverOrphans() {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	now := time.Now().UTC()
	for i := range s.state.Tasks {
		if s.state.Tasks[i].Status == models.TaskStatusRunning {
			s.state.Tasks[i].Status = models.TaskStatusFailed
			s.state.Tasks[i].ErrorCode = "interrupted"
			s.state.Tasks[i].ErrorMessage = "task was interrupted by server restart"
			s.state.Tasks[i].UpdatedAt = now
			s.state.Tasks[i].CompletedAt = &now
			changed = true
		}
	}
	for i := range s.state.MediaItems {
		if s.state.MediaItems[i].Status == models.MediaItemStatusDownloading {
			s.state.MediaItems[i].Status = models.MediaItemStatusPending
			s.state.MediaItems[i].UpdatedAt = now
			changed = true
		}
	}
	if changed {
		_ = s.saveLocked()
	}
}

func (s *Store) load() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			s.state = models.State{}
			return nil
		}
		return err
	}
	if err := json.Unmarshal(data, &s.state); err != nil {
		return err
	}
	for _, src := range s.state.Sources {
		var n int
		fmt.Sscanf(src.ID, "src_%d", &n)
		if n >= s.nextID {
			s.nextID = n + 1
		}
	}
	for _, task := range s.state.Tasks {
		var n int
		fmt.Sscanf(task.ID, "task_%d", &n)
		if n >= s.nextTask {
			s.nextTask = n + 1
		}
	}
	// Tasks stored before the updated-at field existed fall back to their
	// creation time, so the task list can still be sorted by the last
	// change.
	for i := range s.state.Tasks {
		if s.state.Tasks[i].UpdatedAt.IsZero() {
			s.state.Tasks[i].UpdatedAt = s.state.Tasks[i].CreatedAt
		}
	}
	for _, item := range s.state.MediaItems {
		var n int
		fmt.Sscanf(item.ID, "media_%d", &n)
		if n >= s.nextMedia {
			s.nextMedia = n + 1
		}
	}
	return nil
}

func (s *Store) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	// 0600: the state file lists every source, media path and task, so it
	// is only readable by the user running YtVault.
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// CheckWritable verifies that the state file can be saved, without changing
// anything. A caller that is about to move files uses it to fail before the
// first move rather than halfway through, when putting things back would need
// the very writes that are failing.
func (s *Store) CheckWritable() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveLocked()
}

// StatePath returns the path of the state file.
func (s *Store) StatePath() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.path
}

// ── Sources ──────────────────────────────────────────────────────────────────

func (s *Store) ListSources() []models.Source {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]models.Source, len(s.state.Sources))
	copy(out, s.state.Sources)
	return out
}

func (s *Store) GetSource(id string) (models.Source, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, src := range s.state.Sources {
		if src.ID == id {
			return src, true
		}
	}
	return models.Source{}, false
}

func (s *Store) FindSourceByURL(normalizedURL string) (models.Source, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, src := range s.state.Sources {
		if src.URL == normalizedURL {
			return src, true
		}
	}
	return models.Source{}, false
}

func (s *Store) DeleteSource(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	found := false
	for i, src := range s.state.Sources {
		if src.ID == id {
			s.state.Sources = append(s.state.Sources[:i], s.state.Sources[i+1:]...)
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("source %s not found", id)
	}

	// Cascade: remove related media items
	var media []models.MediaItem
	for _, m := range s.state.MediaItems {
		if m.SourceID != id {
			media = append(media, m)
		}
	}
	s.state.MediaItems = media

	// Cascade: remove related tasks (only completed ones; keep running/queued)
	var tasks []models.Task
	for _, t := range s.state.Tasks {
		if t.EntityID == id && (t.Status == models.TaskStatusSucceeded || t.Status == models.TaskStatusFailed) {
			continue
		}
		tasks = append(tasks, t)
	}
	s.state.Tasks = tasks

	// Cascade: remove schedule
	var scheds []models.Schedule
	for _, sc := range s.state.Schedules {
		if sc.SourceID != id {
			scheds = append(scheds, sc)
		}
	}
	s.state.Schedules = scheds

	return s.saveLocked()
}

func (s *Store) CreateSource(kind models.SourceKind, profile yt.SourceProfile, dateAfter string, autoDownload bool) (models.Source, models.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Prevent duplicate sources with the same normalized URL
	for _, existing := range s.state.Sources {
		if existing.URL == profile.NormalizedURL {
			return models.Source{}, models.Task{}, fmt.Errorf("source already exists: %s (%s)", existing.Title, existing.URL)
		}
	}

	now := time.Now().UTC()
	src := models.Source{
		ID:                 fmt.Sprintf("src_%d", s.nextID),
		Kind:               kind,
		URL:                profile.NormalizedURL,
		InputURL:           profile.InputURL,
		Title:              profile.DisplayName,
		Locator:            profile.Locator,
		Host:               profile.Host,
		PathKind:           profile.PathKind,
		PathLabel:          profile.PathLabel,
		IntakeStage:        profile.IntakeStage,
		NextAction:         profile.NextAction,
		ValidationSummary:  profile.ValidationSummary,
		PrototypeReadiness: profile.PrototypeReadiness,
		Status:             models.SourceStatusActive,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	s.nextID++
	task := models.Task{
		ID:           fmt.Sprintf("task_%d", s.nextTask),
		Type:         "index",
		EntityType:   "source",
		EntityID:     src.ID,
		Status:       models.TaskStatusQueued,
		AutoDownload: autoDownload,
		DateAfter:    dateAfter,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	s.nextTask++
	s.state.Sources = append(s.state.Sources, src)
	s.state.Tasks = append([]models.Task{task}, s.state.Tasks...)
	if err := s.saveLocked(); err != nil {
		return models.Source{}, models.Task{}, err
	}
	return src, task, nil
}

// SanitizeCollectionName cleans user input for use as a collection title
// and download folder name. Strips path separators, traversal patterns,
// and control characters.
func SanitizeCollectionName(name string) string {
	name = strings.TrimSpace(name)
	name = strings.ReplaceAll(name, "/", "_")
	name = strings.ReplaceAll(name, "\\", "_")
	name = strings.ReplaceAll(name, "..", "_")
	// Strip control characters (< 0x20) except space
	var b strings.Builder
	for _, r := range name {
		if r >= 0x20 {
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

// CreateCollection creates a new empty collection source (user-curated playlist).
// No index task is created — videos are added individually via AddVideoToCollection.
func (s *Store) CreateCollection(name string) (models.Source, error) {
	name = SanitizeCollectionName(name)
	if name == "" {
		return models.Source{}, fmt.Errorf("collection name cannot be empty")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now().UTC()
	src := models.Source{
		ID:        fmt.Sprintf("src_%d", s.nextID),
		Kind:      models.SourceKindCollection,
		URL:       "",
		Title:     name,
		Locator:   fmt.Sprintf("local_%d", s.nextID),
		Status:    models.SourceStatusActive,
		CreatedAt: now,
		UpdatedAt: now,
	}
	s.nextID++
	s.state.Sources = append(s.state.Sources, src)
	if err := s.saveLocked(); err != nil {
		return models.Source{}, err
	}
	return src, nil
}

// ListCollections returns all collection sources, sorted by title.
func (s *Store) ListCollections() []models.Source {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var cols []models.Source
	for _, src := range s.state.Sources {
		if src.Kind == models.SourceKindCollection {
			cols = append(cols, src)
		}
	}
	return cols
}

// AddVideoToCollection adds a single video as a MediaItem under a collection source.
// Returns the created MediaItem and an optional download Task (if autoDownload is true).
// Rejects duplicates by VideoID within the same collection.
func (s *Store) AddVideoToCollection(collectionID, videoID, videoTitle, videoURL, channel string, duration int, uploadDate *time.Time, autoDownload bool) (models.MediaItem, *models.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Validate collection exists
	var col *models.Source
	for i := range s.state.Sources {
		if s.state.Sources[i].ID == collectionID && s.state.Sources[i].Kind == models.SourceKindCollection {
			col = &s.state.Sources[i]
			break
		}
	}
	if col == nil {
		return models.MediaItem{}, nil, fmt.Errorf("collection %s not found", collectionID)
	}

	// Duplicate check by VideoID within this collection
	maxIndex := 0
	for _, m := range s.state.MediaItems {
		if m.SourceID != collectionID {
			continue
		}
		if m.VideoID == videoID {
			return models.MediaItem{}, nil, fmt.Errorf("video %s already exists in this collection", videoID)
		}
		if m.PlaylistIndex > maxIndex {
			maxIndex = m.PlaylistIndex
		}
	}

	now := time.Now().UTC()
	item := models.MediaItem{
		ID:            fmt.Sprintf("media_%d", s.nextMedia),
		SourceID:      collectionID,
		VideoID:       videoID,
		Title:         videoTitle,
		Channel:       channel,
		URL:           videoURL,
		Duration:      duration,
		PlaylistIndex: maxIndex + 1,
		UploadDate:    uploadDate,
		Status:        models.MediaItemStatusPending,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	s.nextMedia++
	s.state.MediaItems = append(s.state.MediaItems, item)

	// Update collection timestamp
	col.UpdatedAt = now

	var taskPtr *models.Task
	if autoDownload {
		task := models.Task{
			ID:         fmt.Sprintf("task_%d", s.nextTask),
			Type:       "download",
			EntityType: "media",
			EntityID:   item.ID,
			Status:     models.TaskStatusQueued,
			CreatedAt:  now,
			UpdatedAt:  now,
		}
		s.nextTask++
		s.state.Tasks = append([]models.Task{task}, s.state.Tasks...)
		taskPtr = &task
	}

	if err := s.saveLocked(); err != nil {
		return models.MediaItem{}, nil, err
	}
	return item, taskPtr, nil
}

// UpdateSourceTitle updates a source's display title with the real name
// returned by yt-dlp after indexing (e.g. the actual channel or playlist name).
func (s *Store) UpdateSourceTitle(id, title string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	title = strings.TrimSpace(title)
	for i := range s.state.Sources {
		if s.state.Sources[i].ID == id {
			s.state.Sources[i].Title = title
			s.state.Sources[i].UpdatedAt = time.Now().UTC()
			return s.saveLocked()
		}
	}
	return fmt.Errorf("source %s not found", id)
}

// UpdateSourcePoster sets the poster image path and original URL for a source.
func (s *Store) UpdateSourcePoster(id, posterPath, posterURL string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Sources {
		if s.state.Sources[i].ID == id {
			s.state.Sources[i].PosterPath = posterPath
			s.state.Sources[i].PosterURL = posterURL
			s.state.Sources[i].UpdatedAt = time.Now().UTC()
			return s.saveLocked()
		}
	}
	return fmt.Errorf("source %s not found", id)
}

// ── Tasks ────────────────────────────────────────────────────────────────────

func (s *Store) ListTasks() []models.Task {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]models.Task, len(s.state.Tasks))
	copy(out, s.state.Tasks)
	return out
}

func (s *Store) GetTask(id string) (models.Task, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, task := range s.state.Tasks {
		if task.ID == id {
			return task, true
		}
	}
	return models.Task{}, false
}

// ListQueuedDownloadTasks returns the download tasks that are waiting for
// their turn.
//
// A restart stops the attempts that were waiting for a slot: their
// goroutines die with the process, and the tasks stay queued. Nobody else
// would run them, so the queue is rebuilt when the app starts (Issue #68).
func (s *Store) ListQueuedDownloadTasks() []models.Task {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []models.Task
	for _, t := range s.state.Tasks {
		if t.Type == "download" && t.Status == models.TaskStatusQueued {
			out = append(out, t)
		}
	}
	return out
}

// MarkTaskRunning atomically transitions a task from queued → running.
//
// A task that continues on its own counts the attempt here: the counter
// says how many automatic resumes it has used, and counting it when the
// attempt really starts means that the attempt is only spent when it runs
// (Issue #68).
func (s *Store) MarkTaskRunning(id string) (models.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Tasks {
		task := &s.state.Tasks[i]
		if task.ID != id {
			continue
		}
		if task.Status != models.TaskStatusQueued {
			return models.Task{}, &TaskNotRunnableError{ID: id, Status: task.Status}
		}
		task.Status = models.TaskStatusRunning
		if task.AutoResume {
			task.ResumeAttempts++
			task.AutoResume = false
		}
		task.UpdatedAt = time.Now().UTC()
		if err := s.saveLocked(); err != nil {
			return models.Task{}, err
		}
		return *task, nil
	}
	return models.Task{}, fmt.Errorf("task %s not found", id)
}

// SucceedTask transitions a task from running → succeeded.
func (s *Store) SucceedTask(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Tasks {
		task := &s.state.Tasks[i]
		if task.ID != id {
			continue
		}
		now := time.Now().UTC()
		task.Status = models.TaskStatusSucceeded
		task.UpdatedAt = now
		task.CompletedAt = &now
		// The download is done: there is nothing left to continue from
		// (Issue #64).
		task.PartialBytes = 0
		// The task waited for a session that had cooled down, and the
		// error it carried belongs to that wait, not to the download
		// (Issue #75, #76).
		task.DeferReason = ""
		task.RetryAfter = nil
		task.ErrorCode = ""
		task.ErrorMessage = ""
		return s.saveLocked()
	}
	return fmt.Errorf("task %s not found", id)
}

// FailTask transitions a task from running → failed.
func (s *Store) FailTask(id, code, message string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Tasks {
		task := &s.state.Tasks[i]
		if task.ID != id {
			continue
		}
		now := time.Now().UTC()
		task.Status = models.TaskStatusFailed
		task.UpdatedAt = now
		task.CompletedAt = &now
		task.ErrorCode = code
		task.ErrorMessage = message
		return s.saveLocked()
	}
	return fmt.Errorf("task %s not found", id)
}

// RunTask is a stub that immediately transitions queued → succeeded.
// Used by tests and the /run endpoint for backward compatibility.
func (s *Store) RunTask(id string) (models.Task, error) {
	return s.executeTask(id, false)
}

// FailTaskStub is a stub that immediately transitions queued → failed.
func (s *Store) FailTaskStub(id string, code string, message string) (models.Task, error) {
	return s.executeTask(id, true, code, message)
}

func (s *Store) executeTask(id string, fail bool, failMeta ...string) (models.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.state.Tasks {
		task := &s.state.Tasks[i]
		if task.ID != id {
			continue
		}
		if task.Status != models.TaskStatusQueued {
			return models.Task{}, &TaskNotRunnableError{ID: id, Status: task.Status}
		}

		task.Status = models.TaskStatusRunning
		task.ErrorCode = ""
		task.ErrorMessage = ""
		task.UpdatedAt = time.Now().UTC()
		if err := s.saveLocked(); err != nil {
			return models.Task{}, err
		}

		now := time.Now().UTC()
		task.UpdatedAt = now
		task.CompletedAt = &now
		if fail {
			task.Status = models.TaskStatusFailed
			if len(failMeta) > 0 {
				task.ErrorCode = failMeta[0]
			}
			if len(failMeta) > 1 {
				task.ErrorMessage = failMeta[1]
			}
		} else {
			task.Status = models.TaskStatusSucceeded
		}
		if err := s.saveLocked(); err != nil {
			return models.Task{}, err
		}
		return *task, nil
	}

	return models.Task{}, fmt.Errorf("task %s not found", id)
}

// ── Media Items ───────────────────────────────────────────────────────────────

func (s *Store) ListMediaItemsBySource(sourceID string) []models.MediaItem {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []models.MediaItem
	for _, item := range s.state.MediaItems {
		if item.SourceID == sourceID {
			out = append(out, item)
		}
	}
	return out
}

// ListMediaItems returns every media item.
func (s *Store) ListMediaItems() []models.MediaItem {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]models.MediaItem, 0, len(s.state.MediaItems))
	out = append(out, s.state.MediaItems...)
	return out
}

func (s *Store) GetMediaItem(id string) (models.MediaItem, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, item := range s.state.MediaItems {
		if item.ID == id {
			return item, true
		}
	}
	return models.MediaItem{}, false
}

// CreateMediaItems inserts new media items, skipping any (sourceID, videoID)
// pairs that already exist. Returns the number of newly created items.
// CreateMediaItems adds the items that are not in the state yet and returns
// them. The caller needs to know which ones were new: the scheduler queues
// only those for download, not the whole backlog of the source (Issue #28).
func (s *Store) CreateMediaItems(items []models.MediaItem) ([]models.MediaItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	type key struct{ source, video string }
	existing := make(map[key]bool, len(s.state.MediaItems))
	for _, m := range s.state.MediaItems {
		existing[key{m.SourceID, m.VideoID}] = true
	}

	now := time.Now().UTC()
	var created []models.MediaItem
	for _, item := range items {
		k := key{item.SourceID, item.VideoID}
		if existing[k] {
			continue
		}
		item.ID = fmt.Sprintf("media_%d", s.nextMedia)
		item.CreatedAt = now
		item.UpdatedAt = now
		s.nextMedia++
		s.state.MediaItems = append(s.state.MediaItems, item)
		existing[k] = true
		created = append(created, item)
	}
	if len(created) == 0 {
		return nil, nil
	}
	return created, s.saveLocked()
}

// UpdateMediaItemStatus updates the status, optional filePath, and optional
// errorMsg of a media item.
func (s *Store) UpdateMediaItemStatus(id string, status models.MediaItemStatus, filePath, errorMsg string, fileSize int64) error {
	return s.updateMediaItem(id, status, filePath, "", errorMsg, fileSize)
}

// UpdateMediaItemFailure marks a media item as failed and records what kind
// of failure it was. The code is what the UI switches on: a video that is
// gone needs no action, a rate-limited session does (Issue #6).
func (s *Store) UpdateMediaItemFailure(id string, status models.MediaItemStatus, filePath, errorCode, errorMsg string) error {
	return s.updateMediaItem(id, status, filePath, errorCode, errorMsg, 0)
}

// updateMediaItem writes the fields of a media item and saves the state.
func (s *Store) updateMediaItem(id string, status models.MediaItemStatus, filePath, errorCode, errorMsg string, fileSize int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.MediaItems {
		item := &s.state.MediaItems[i]
		if item.ID != id {
			continue
		}
		before := *item
		item.Status = status
		item.FilePath = filePath
		item.ErrorMsg = errorMsg
		item.ErrorCode = errorCode
		if fileSize > 0 {
			item.FileSize = fileSize
		}
		item.UpdatedAt = time.Now().UTC()
		if err := s.saveLocked(); err != nil {
			// The save failed: keep the old row in memory, so the next
			// successful save does not persist a state the disk never got.
			*item = before
			return err
		}
		return nil
	}
	return fmt.Errorf("media item %s not found", id)
}

// DeleteMediaItem removes a media item and its related completed tasks.
// DeleteMediaItem removes a media item and returns it (so the caller can delete the file).
func (s *Store) DeleteMediaItem(id string) (models.MediaItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var deleted models.MediaItem
	found := false
	for i, m := range s.state.MediaItems {
		if m.ID == id {
			deleted = m
			s.state.MediaItems = append(s.state.MediaItems[:i], s.state.MediaItems[i+1:]...)
			found = true
			break
		}
	}
	if !found {
		return models.MediaItem{}, fmt.Errorf("media item %s not found", id)
	}
	// Remove related completed tasks
	var tasks []models.Task
	for _, t := range s.state.Tasks {
		if t.EntityID == id && (t.Status == models.TaskStatusSucceeded || t.Status == models.TaskStatusFailed) {
			continue
		}
		tasks = append(tasks, t)
	}
	s.state.Tasks = tasks
	if err := s.saveLocked(); err != nil {
		return models.MediaItem{}, err
	}
	return deleted, nil
}

// VerifyMediaFiles checks all "done" media items and marks any with missing
// files as "missing". Returns the number of items marked.
func (s *Store) VerifyMediaFiles() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	count := 0
	for i := range s.state.MediaItems {
		item := &s.state.MediaItems[i]
		if item.Status != models.MediaItemStatusDone || item.FilePath == "" {
			continue
		}
		if _, err := os.Stat(item.FilePath); os.IsNotExist(err) {
			item.Status = models.MediaItemStatusMissing
			item.UpdatedAt = time.Now().UTC()
			count++
		}
	}
	if count > 0 {
		_ = s.saveLocked()
	}
	return count
}

// CleanupPreview returns the number of items eligible for cleanup and the number of pinned items preserved.
func (s *Store) CleanupPreview(sourceID string, retentionDays int) (eligible int, pinned int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if retentionDays <= 0 {
		return 0, 0
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -retentionDays)
	for _, m := range s.state.MediaItems {
		if m.SourceID != sourceID || m.Status != models.MediaItemStatusDone {
			continue
		}
		age := m.CreatedAt
		if m.UploadDate != nil {
			age = *m.UploadDate
		}
		if age.Before(cutoff) {
			if m.Pinned {
				pinned++
			} else {
				eligible++
			}
		}
	}
	return
}

// CleanupSource removes downloaded media older than retentionDays for a source.
// Skips pinned items. Returns removed file paths and count.
func (s *Store) CleanupSource(sourceID string, retentionDays int) ([]string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if retentionDays <= 0 {
		return nil, 0
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -retentionDays)
	var filePaths []string
	toRemove := map[string]bool{}

	for _, m := range s.state.MediaItems {
		if m.SourceID != sourceID || m.Status != models.MediaItemStatusDone {
			continue
		}
		if m.Pinned {
			continue
		}
		age := m.CreatedAt
		if m.UploadDate != nil {
			age = *m.UploadDate
		}
		if age.Before(cutoff) {
			toRemove[m.ID] = true
			if m.FilePath != "" {
				filePaths = append(filePaths, m.FilePath)
			}
		}
	}

	if len(toRemove) == 0 {
		return nil, 0
	}

	// Remove media items
	var kept []models.MediaItem
	for _, m := range s.state.MediaItems {
		if !toRemove[m.ID] {
			kept = append(kept, m)
		}
	}
	s.state.MediaItems = kept

	// Remove related completed tasks
	var keptTasks []models.Task
	for _, t := range s.state.Tasks {
		if toRemove[t.EntityID] && (t.Status == models.TaskStatusSucceeded || t.Status == models.TaskStatusFailed) {
			continue
		}
		keptTasks = append(keptTasks, t)
	}
	s.state.Tasks = keptTasks

	_ = s.saveLocked()
	return filePaths, len(toRemove)
}

// UpdateSourceRetention sets the retention policy for a source.
func (s *Store) UpdateSourceRetention(id string, days int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Sources {
		if s.state.Sources[i].ID == id {
			s.state.Sources[i].RetentionDays = days
			s.state.Sources[i].UpdatedAt = time.Now().UTC()
			return s.saveLocked()
		}
	}
	return fmt.Errorf("source %s not found", id)
}

// TogglePin toggles the Pinned flag on a media item.
// Pinning is a local flag, not a change to the file, so it must not touch
// UpdatedAt: that stamp is what the UI shows as the download date and sorts
// the Media Library by, and a pinned video has not been downloaded again.
func (s *Store) TogglePin(id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.MediaItems {
		if s.state.MediaItems[i].ID == id {
			s.state.MediaItems[i].Pinned = !s.state.MediaItems[i].Pinned
			if err := s.saveLocked(); err != nil {
				return false, err
			}
			return s.state.MediaItems[i].Pinned, nil
		}
	}
	return false, fmt.Errorf("media item %s not found", id)
}

// RetryMediaItem resets a failed or missing media item to pending status.
func (s *Store) RetryMediaItem(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.MediaItems {
		if s.state.MediaItems[i].ID == id {
			st := s.state.MediaItems[i].Status
			if st != models.MediaItemStatusFailed && st != models.MediaItemStatusMissing {
				return fmt.Errorf("can only retry failed or missing items, current status: %s", st)
			}
			s.state.MediaItems[i].Status = models.MediaItemStatusPending
			s.state.MediaItems[i].ErrorMsg = ""
			s.state.MediaItems[i].UpdatedAt = time.Now().UTC()
			return s.saveLocked()
		}
	}
	return fmt.Errorf("media item %s not found", id)
}

// CreateDownloadTask creates a queued download task for a single media item.
// Returns an error if the item does not exist or already has an active
// (queued or running) download task.
func (s *Store) CreateDownloadTask(mediaItemID string) (models.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	itemFound := false
	for _, item := range s.state.MediaItems {
		if item.ID == mediaItemID {
			itemFound = true
			break
		}
	}
	if !itemFound {
		return models.Task{}, fmt.Errorf("media item %s not found", mediaItemID)
	}
	for _, task := range s.state.Tasks {
		if task.Type == "download" && task.EntityID == mediaItemID &&
			(task.Status == models.TaskStatusQueued || task.Status == models.TaskStatusRunning) {
			return models.Task{}, fmt.Errorf("media item %s already has an active download task", mediaItemID)
		}
	}

	now := time.Now().UTC()
	task := models.Task{
		ID:         fmt.Sprintf("task_%d", s.nextTask),
		Type:       "download",
		EntityType: "media",
		EntityID:   mediaItemID,
		Status:     models.TaskStatusQueued,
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

// CreateDownloadTasksForSource creates queued download tasks for all pending
// media items belonging to the given source that do not already have an active
// (queued or running) download task. Returns an error if the source does not exist.
func (s *Store) CreateDownloadTasksForSource(sourceID string) ([]models.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	sourceFound := false
	for _, src := range s.state.Sources {
		if src.ID == sourceID {
			sourceFound = true
			break
		}
	}
	if !sourceFound {
		return nil, fmt.Errorf("source %s not found", sourceID)
	}

	// Collect media item IDs that already have an active download task.
	alreadyQueued := make(map[string]bool)
	for _, task := range s.state.Tasks {
		if task.Type == "download" &&
			(task.Status == models.TaskStatusQueued || task.Status == models.TaskStatusRunning) {
			alreadyQueued[task.EntityID] = true
		}
	}

	var wanted []models.MediaItem
	for _, item := range s.state.MediaItems {
		if item.SourceID == sourceID {
			wanted = append(wanted, item)
		}
	}
	return s.createDownloadTasks(wanted, alreadyQueued)
}

// CreateDownloadTasksForItems queues a download for each of the given media
// items that is pending and has no active download task.
//
// It is how the scheduler queues the videos an index has just found. Queuing
// the whole pending list of the source instead would put the backlog of the
// source into the queue as well, and a burst like that is what gets a
// session limited (Issue #28).
func (s *Store) CreateDownloadTasksForItems(ids []string) ([]models.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}

	alreadyQueued := make(map[string]bool)
	for _, task := range s.state.Tasks {
		if task.Type == "download" &&
			(task.Status == models.TaskStatusQueued || task.Status == models.TaskStatusRunning) {
			alreadyQueued[task.EntityID] = true
		}
	}

	var items []models.MediaItem
	for _, item := range s.state.MediaItems {
		if wanted[item.ID] {
			items = append(items, item)
		}
	}
	return s.createDownloadTasks(items, alreadyQueued)
}

// createDownloadTasks queues a download task for every pending item that has
// none. The store lock is held by the caller.
func (s *Store) createDownloadTasks(items []models.MediaItem, alreadyQueued map[string]bool) ([]models.Task, error) {
	now := time.Now().UTC()
	var tasks []models.Task
	for _, item := range items {
		if item.Status == models.MediaItemStatusPending && !alreadyQueued[item.ID] {
			task := models.Task{
				ID:         fmt.Sprintf("task_%d", s.nextTask),
				Type:       "download",
				EntityType: "media",
				EntityID:   item.ID,
				Status:     models.TaskStatusQueued,
				CreatedAt:  now,
				UpdatedAt:  now,
			}
			s.nextTask++
			tasks = append(tasks, task)
			alreadyQueued[item.ID] = true // prevent duplicate within this call
		}
	}
	if len(tasks) == 0 {
		return nil, nil
	}
	s.state.Tasks = append(tasks, s.state.Tasks...)
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	return tasks, nil
}

// CreateIndexTask creates a queued index task for a source. Returns an error
// if the source does not exist or already has a queued/running index task.
func (s *Store) CreateIndexTask(sourceID string, autoDownload bool, dateAfter string) (models.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	sourceFound := false
	for _, src := range s.state.Sources {
		if src.ID == sourceID {
			sourceFound = true
			break
		}
	}
	if !sourceFound {
		return models.Task{}, fmt.Errorf("source %s not found", sourceID)
	}
	for _, task := range s.state.Tasks {
		if task.Type == "index" && task.EntityID == sourceID &&
			(task.Status == models.TaskStatusQueued || task.Status == models.TaskStatusRunning) {
			return models.Task{}, fmt.Errorf("source %s already has an active index task", sourceID)
		}
	}

	now := time.Now().UTC()
	task := models.Task{
		ID:           fmt.Sprintf("task_%d", s.nextTask),
		Type:         "index",
		EntityType:   "source",
		EntityID:     sourceID,
		Status:       models.TaskStatusQueued,
		AutoDownload: autoDownload,
		DateAfter:    dateAfter,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	s.nextTask++
	s.state.Tasks = append([]models.Task{task}, s.state.Tasks...)
	if err := s.saveLocked(); err != nil {
		return models.Task{}, err
	}
	return task, nil
}

// DeferTask puts a task back into the queue after a failure that clears by
// itself (Issue #75, #76).
//
// The task keeps its error code and message, so the view can say why it
// waits, and it carries the moment it is tried again. A task that waits for
// a person — new cookies, say — has no such moment.
func (s *Store) DeferTask(id, code, message string, retryAt *time.Time, attempts int) (models.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Tasks {
		task := &s.state.Tasks[i]
		if task.ID != id {
			continue
		}
		if task.Status != models.TaskStatusFailed && task.Status != models.TaskStatusRunning &&
			task.Status != models.TaskStatusQueued {
			return models.Task{}, fmt.Errorf("cannot postpone a task that is %s", task.Status)
		}
		task.Status = models.TaskStatusQueued
		// A postponed task starts from the top: the bytes of an earlier
		// attempt are not continued (Issue #64).
		task.Resume = false
		task.AutoResume = false
		task.PartialBytes = 0
		task.DeferReason = code
		task.RetryAfter = retryAt
		task.DeferAttempts = attempts
		task.ErrorCode = code
		task.ErrorMessage = message
		task.DeferredAt = time.Now().UTC()
		task.UpdatedAt = task.DeferredAt
		task.CompletedAt = nil
		if err := s.saveLocked(); err != nil {
			return models.Task{}, err
		}
		return *task, nil
	}
	return models.Task{}, fmt.Errorf("task %s not found", id)
}

// RequeueTask resets a failed task back to queued status.
//
// The task starts from the top: whatever an earlier attempt had fetched is
// not resumed by a retry (Issue #64).
func (s *Store) RequeueTask(id string) (models.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Tasks {
		task := &s.state.Tasks[i]
		if task.ID != id {
			continue
		}
		if task.Status != models.TaskStatusFailed {
			return models.Task{}, fmt.Errorf("can only retry failed tasks, current: %s", task.Status)
		}
		task.Status = models.TaskStatusQueued
		task.Resume = false
		task.AutoResume = false
		task.ResumeAttempts = 0
		task.PartialBytes = 0
		task.DeferReason = ""
		task.RetryAfter = nil
		task.DeferAttempts = 0
		task.ErrorCode = ""
		task.ErrorMessage = ""
		task.UpdatedAt = time.Now().UTC()
		task.CompletedAt = nil
		if err := s.saveLocked(); err != nil {
			return models.Task{}, err
		}
		return *task, nil
	}
	return models.Task{}, fmt.Errorf("task %s not found", id)
}

// ResumeTask puts a failed task back into the queue to continue from the
// bytes its last attempt already fetched (Issue #64).
//
// The count of the automatic resumes is kept: a person may continue the
// download by hand as often as they like, but the task does not go on
// continuing itself.
func (s *Store) ResumeTask(id string) (models.Task, error) {
	return s.requeueWithResume(id, false)
}

// RequeueForResume puts a task back into the queue to continue from the
// bytes its last attempt already fetched, on its own (Issue #64, #68).
//
// The task is marked as an automatic resume: the attempt is counted when
// it starts running, so that a restart in between does not spend one.
func (s *Store) RequeueForResume(id string) (models.Task, error) {
	return s.requeueWithResume(id, true)
}

// requeueWithResume is the shared body of the two ways back into the queue.
//
// A task that is running is accepted as well: the attempt that has just
// failed requeues itself before it reports the failure. An automatic
// resume starts its count at one; a manual one keeps the count the task
// already has.
func (s *Store) requeueWithResume(id string, auto bool) (models.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Tasks {
		task := &s.state.Tasks[i]
		if task.ID != id {
			continue
		}
		if task.Status != models.TaskStatusFailed && task.Status != models.TaskStatusRunning {
			return models.Task{}, fmt.Errorf("can only requeue a failed task, current: %s", task.Status)
		}
		task.Status = models.TaskStatusQueued
		task.Resume = true
		task.AutoResume = auto
		if auto && task.ResumeAttempts < 1 {
			// The task becomes a candidate for an automatic resume: its
			// count starts at one, and the attempt that runs adds one
			// more (Issue #68).
			task.ResumeAttempts = 1
		}
		task.ErrorCode = ""
		task.ErrorMessage = ""
		task.UpdatedAt = time.Now().UTC()
		task.CompletedAt = nil
		if err := s.saveLocked(); err != nil {
			return models.Task{}, err
		}
		return *task, nil
	}
	return models.Task{}, fmt.Errorf("task %s not found", id)
}

// SetTaskPartialBytes records how many bytes the last attempt of a
// download left on disk. Those bytes are what a resume continues from
// (Issue #64).
func (s *Store) SetTaskPartialBytes(id string, n int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Tasks {
		task := &s.state.Tasks[i]
		if task.ID != id {
			continue
		}
		if task.PartialBytes == n {
			return nil
		}
		task.PartialBytes = n
		task.UpdatedAt = time.Now().UTC()
		return s.saveLocked()
	}
	return fmt.Errorf("task %s not found", id)
}

// DeleteTask removes a single completed task.
func (s *Store) DeleteTask(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, t := range s.state.Tasks {
		if t.ID == id {
			if t.Status == models.TaskStatusQueued || t.Status == models.TaskStatusRunning {
				return fmt.Errorf("cannot delete %s task %s", t.Status, id)
			}
			s.state.Tasks = append(s.state.Tasks[:i], s.state.Tasks[i+1:]...)
			return s.saveLocked()
		}
	}
	return fmt.Errorf("task %s not found", id)
}

// DeleteCompletedTasks removes all succeeded and failed tasks.
func (s *Store) DeleteCompletedTasks() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	var kept []models.Task
	removed := 0
	for _, t := range s.state.Tasks {
		if t.Status == models.TaskStatusSucceeded || t.Status == models.TaskStatusFailed {
			removed++
		} else {
			kept = append(kept, t)
		}
	}
	if removed > 0 {
		s.state.Tasks = kept
		_ = s.saveLocked()
	}
	return removed
}

// DeleteCompletedTasksByIDs removes the selected succeeded and failed tasks
// in one state write. It returns the removed tasks so the caller can clean
// up any partial files they own.
func (s *Store) DeleteCompletedTasksByIDs(ids map[string]bool) ([]models.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var kept, removed []models.Task
	for _, t := range s.state.Tasks {
		if ids[t.ID] && (t.Status == models.TaskStatusSucceeded || t.Status == models.TaskStatusFailed) {
			removed = append(removed, t)
			continue
		}
		kept = append(kept, t)
	}
	if len(removed) == 0 {
		return nil, nil
	}
	s.state.Tasks = kept
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	return removed, nil
}

// HealthSummary returns lightweight counts of media and task statuses.
func (s *Store) HealthSummary() map[string]map[string]int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	media := map[string]int{}
	for _, m := range s.state.MediaItems {
		media[string(m.Status)]++
	}
	tasks := map[string]int{}
	for _, t := range s.state.Tasks {
		tasks[string(t.Status)]++
	}
	return map[string]map[string]int{"media": media, "tasks": tasks}
}

// ── Config ────────────────────────────────────────────────────────────────────

const DefaultVideoFormat = "bestvideo[ext=mp4]+bestaudio[ext=m4a]/bestvideo+bestaudio/best"

// MaxConcurrentLimit caps how many yt-dlp processes may run at once. Each
// one buffers a whole video in memory before merging, so an unbounded
// value would exhaust the host.
const MaxConcurrentLimit = 8

// Download interval bounds. The interval is the minimum gap between two
// yt-dlp runs: YouTube counts the requests of a session, and a burst of
// them is what gets a session limited (Issue #28).
const (
	// DefaultDownloadIntervalSeconds is the gap the app used before the
	// interval became configurable: five seconds, plus up to five of
	// jitter.
	DefaultDownloadIntervalSeconds = 5
	// MaxDownloadIntervalSeconds is an hour, which is more than enough to
	// stay under any rate limit.
	MaxDownloadIntervalSeconds = 3600
)

// Bounds of the automatic resumes of a download that was cut off
// (Issue #68).
const (
	// DefaultMaxResumeTimes is how often a task continued on its own
	// before the setting existed.
	DefaultMaxResumeTimes = 3
	// MaxResumeTimesLimit caps the setting: a download that is cut off
	// over and over would keep talking to YouTube, which is the thing
	// that makes the session worse (Issue #28). The limit is the largest
	// value the settings page offers.
	MaxResumeTimesLimit = 10
)

// Bounds of the postponements of a task that YouTube refused (Issue #76).
const (
	// DefaultMaxBotCheckRetries is how often a task was put back into the
	// queue after a bot check before the setting existed.
	DefaultMaxBotCheckRetries = 3
	// MaxBotCheckRetriesLimit caps the setting: a session that is refused
	// over and over would keep talking to YouTube, which is the thing that
	// makes the session worse (Issue #28).
	MaxBotCheckRetriesLimit = 10
)

// Bounds of the watchdog of a stalled download (Issue #77).
const (
	// DefaultStallTimeoutMinutes is how long the watchdog waited before
	// the setting existed.
	DefaultStallTimeoutMinutes = 10
	// MinStallTimeoutMinutes is the shortest wait the settings page
	// offers: yt-dlp may spend a minute and a half on the player
	// response and the format listing before the first byte arrives, so
	// a shorter wait would cancel a download that is merely starting.
	MinStallTimeoutMinutes = 3
	// MaxStallTimeoutMinutes is the longest wait: a download that holds
	// the slot for two hours without a byte is not going to finish.
	MaxStallTimeoutMinutes = 120
)

// Bounds of the adaptive download interval (Issue #78).
const (
	// DefaultAdaptiveWindowSize is how many recent attempts the failure
	// rate is measured over when the setting does not say otherwise.
	DefaultAdaptiveWindowSize = 20
	// MinAdaptiveWindowSize is the shortest window the settings page
	// offers: a shorter one reacts to every single failure.
	MinAdaptiveWindowSize = 5
	// MaxAdaptiveWindowSize is the longest window: a longer one takes too
	// long to notice that the failures stopped.
	MaxAdaptiveWindowSize = 100
)

// Folder naming presets (yt-dlp output template fragments)
var FolderPresets = map[string]string{
	"channel":       "%(uploader,channel,id)s",
	"date":          "%(upload_date>%Y-%m-%d)s",
	"channel_year":  "%(uploader,channel,id)s/%(upload_date>%Y)s",
	"channel_month": "%(uploader,channel,id)s/%(upload_date>%Y-%m)s",
	"channel_day":   "%(uploader,channel,id)s/%(upload_date>%Y-%m-%d)s",
	"playlist":      "%(playlist_title,uploader,channel,id)s",
}

// File naming presets
var FilePresets = map[string]string{
	"date_title":  "%(upload_date>%Y-%m-%d)s %(title)s [%(id)s].%(ext)s",
	"title":       "%(title)s [%(id)s].%(ext)s",
	"index_title": "%(playlist_index)03d %(title)s [%(id)s].%(ext)s",
}

// Playlist override presets — when source is a playlist, these can override the main config
var PlaylistFolderPreset = "%(playlist_title,uploader,channel,id)s"
var PlaylistFilePreset = "%(playlist_index)03d %(title)s [%(id)s].%(ext)s"

func resolveTemplate(folderKey, fileKey string) string {
	folder, ok := FolderPresets[folderKey]
	if !ok {
		folder = FolderPresets["channel"]
	}
	file, ok := FilePresets[fileKey]
	if !ok {
		file = FilePresets["date_title"]
	}
	return folder + "/" + file
}

func resolvePlaylistTemplate(folderOverride, fileOverride bool, folderKey, fileKey string) string {
	folder := FolderPresets[folderKey]
	if folderOverride {
		folder = PlaylistFolderPreset
	}
	file := FilePresets[fileKey]
	if fileOverride {
		file = PlaylistFilePreset
	}
	if folder == "" {
		folder = PlaylistFolderPreset
	}
	if file == "" {
		file = PlaylistFilePreset
	}
	return folder + "/" + file
}

func (s *Store) GetConfig() models.Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.state.Config == nil {
		c := models.Config{
			FolderFormat:            "channel",
			FileFormat:              "date_title",
			PlaylistFolderOverride:  true,
			PlaylistFileOverride:    true,
			FilenameTemplate:        resolveTemplate("channel", "date_title"),
			PlaylistTemplate:        resolvePlaylistTemplate(true, true, "channel", "date_title"),
			VideoFormat:             DefaultVideoFormat,
			MaxConcurrent:           1,
			DownloadIntervalSeconds: DefaultDownloadIntervalSeconds,
			MaxResumeTimes:          DefaultMaxResumeTimes,
			MaxBotCheckRetries:      DefaultMaxBotCheckRetries,
			StallTimeoutMinutes:     DefaultStallTimeoutMinutes,
			AdaptiveWindowSize:      DefaultAdaptiveWindowSize,
		}
		c.Series = defaultSeriesSettings()
		return c
	}
	c := *s.state.Config
	if c.FolderFormat == "" {
		c.FolderFormat = "channel"
	}
	if c.FileFormat == "" {
		c.FileFormat = "date_title"
	}
	c.FilenameTemplate = resolveTemplate(c.FolderFormat, c.FileFormat)
	c.PlaylistTemplate = resolvePlaylistTemplate(c.PlaylistFolderOverride, c.PlaylistFileOverride, c.FolderFormat, c.FileFormat)
	if c.VideoFormat == "" {
		c.VideoFormat = DefaultVideoFormat
	}
	if c.MaxConcurrent < 1 {
		c.MaxConcurrent = 1
	}
	if c.MaxConcurrent > MaxConcurrentLimit {
		c.MaxConcurrent = MaxConcurrentLimit
	}
	// A stored config without the interval keeps the gap the app used
	// before the setting existed.
	if c.DownloadIntervalSeconds <= 0 {
		c.DownloadIntervalSeconds = DefaultDownloadIntervalSeconds
	}
	if c.DownloadIntervalSeconds > MaxDownloadIntervalSeconds {
		c.DownloadIntervalSeconds = MaxDownloadIntervalSeconds
	}
	// A stored config without the setting keeps the number of automatic
	// resumes the app used before it existed.
	if c.MaxResumeTimes <= 0 {
		c.MaxResumeTimes = DefaultMaxResumeTimes
	}
	if c.MaxResumeTimes > MaxResumeTimesLimit {
		c.MaxResumeTimes = MaxResumeTimesLimit
	}
	// A stored config without the setting keeps the number of
	// postponements the app used before it existed (Issue #76).
	if c.MaxBotCheckRetries <= 0 {
		c.MaxBotCheckRetries = DefaultMaxBotCheckRetries
	}
	if c.MaxBotCheckRetries > MaxBotCheckRetriesLimit {
		c.MaxBotCheckRetries = MaxBotCheckRetriesLimit
	}
	// A stored config without the stall timeout keeps the wait the
	// watchdog used before the setting existed (Issue #77).
	if c.StallTimeoutMinutes <= 0 {
		c.StallTimeoutMinutes = DefaultStallTimeoutMinutes
	}
	if c.StallTimeoutMinutes > MaxStallTimeoutMinutes {
		c.StallTimeoutMinutes = MaxStallTimeoutMinutes
	}
	// A stored config without the window size keeps the window the
	// default uses (Issue #78).
	if c.AdaptiveWindowSize <= 0 {
		c.AdaptiveWindowSize = DefaultAdaptiveWindowSize
	}
	if c.AdaptiveWindowSize > MaxAdaptiveWindowSize {
		c.AdaptiveWindowSize = MaxAdaptiveWindowSize
	}
	c.Series = applySeriesDefaults(c.Series)
	return c
}

// defaultSeriesSettings returns the series defaults for a fresh config:
// disabled, but every field pre-filled so enabling needs a single toggle.
func defaultSeriesSettings() *models.SeriesSettings {
	return &models.SeriesSettings{
		Enabled:           false,
		SeasonGranularity: "year",
		EpisodeNumbering:  "date",
		RootFolder:        "Series",
		WriteNFO:          true,
		WriteThumbnails:   true,
		EpisodeFileFormat: models.DefaultEpisodeFileFormat,
	}
}

// applySeriesDefaults defensively fills empty fields of a saved series
// config. Saved booleans are preserved as-is (explicit user choices).
func applySeriesDefaults(s *models.SeriesSettings) *models.SeriesSettings {
	if s == nil {
		s = &models.SeriesSettings{}
	}
	cp := *s
	if cp.SeasonGranularity == "" {
		cp.SeasonGranularity = "year"
	}
	if cp.EpisodeNumbering == "" {
		cp.EpisodeNumbering = "date"
	}
	if cp.RootFolder == "" {
		cp.RootFolder = "Series"
	}
	if cp.EpisodeFileFormat == "" {
		cp.EpisodeFileFormat = models.DefaultEpisodeFileFormat
	}
	return &cp
}

func (s *Store) UpdateConfig(cfg models.Config) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg.FilenameTemplate = resolveTemplate(cfg.FolderFormat, cfg.FileFormat)
	cfg.PlaylistTemplate = resolvePlaylistTemplate(cfg.PlaylistFolderOverride, cfg.PlaylistFileOverride, cfg.FolderFormat, cfg.FileFormat)
	// The interval is clamped here as well as on read, so the file holds
	// the value the worker will actually use.
	if cfg.DownloadIntervalSeconds <= 0 {
		cfg.DownloadIntervalSeconds = DefaultDownloadIntervalSeconds
	}
	if cfg.DownloadIntervalSeconds > MaxDownloadIntervalSeconds {
		cfg.DownloadIntervalSeconds = MaxDownloadIntervalSeconds
	}
	// The number of automatic resumes is clamped here as well as on read,
	// so the file holds the value the worker will actually use.
	if cfg.MaxResumeTimes <= 0 {
		cfg.MaxResumeTimes = DefaultMaxResumeTimes
	}
	if cfg.MaxResumeTimes > MaxResumeTimesLimit {
		cfg.MaxResumeTimes = MaxResumeTimesLimit
	}
	// The number of postponements is clamped here as well as on read, so
	// the file holds the value the worker will actually use (Issue #76).
	if cfg.MaxBotCheckRetries <= 0 {
		cfg.MaxBotCheckRetries = DefaultMaxBotCheckRetries
	}
	if cfg.MaxBotCheckRetries > MaxBotCheckRetriesLimit {
		cfg.MaxBotCheckRetries = MaxBotCheckRetriesLimit
	}
	// The stall timeout is clamped here as well as on read, so the file
	// holds the value the watchdog will actually use (Issue #77).
	if cfg.StallTimeoutMinutes <= 0 {
		cfg.StallTimeoutMinutes = DefaultStallTimeoutMinutes
	}
	if cfg.StallTimeoutMinutes > MaxStallTimeoutMinutes {
		cfg.StallTimeoutMinutes = MaxStallTimeoutMinutes
	}
	// The window size is clamped here as well as on read, so the file
	// holds the value the worker will actually use (Issue #78).
	if cfg.AdaptiveWindowSize <= 0 {
		cfg.AdaptiveWindowSize = DefaultAdaptiveWindowSize
	}
	if cfg.AdaptiveWindowSize > MaxAdaptiveWindowSize {
		cfg.AdaptiveWindowSize = MaxAdaptiveWindowSize
	}
	s.state.Config = &cfg
	return s.saveLocked()
}

// ── Schedules ─────────────────────────────────────────────────────────────────

func (s *Store) ListSchedules() []models.Schedule {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]models.Schedule, len(s.state.Schedules))
	copy(out, s.state.Schedules)
	return out
}

func (s *Store) GetSchedule(sourceID string) (models.Schedule, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, sched := range s.state.Schedules {
		if sched.SourceID == sourceID {
			return sched, true
		}
	}
	return models.Schedule{}, false
}

// UpsertSchedule creates or replaces the schedule for a source.
func (s *Store) UpsertSchedule(sourceID string, intervalHours int, enabled, autoDownload bool, dateAfter string) (models.Schedule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	sourceFound := false
	for _, src := range s.state.Sources {
		if src.ID == sourceID {
			sourceFound = true
			break
		}
	}
	if !sourceFound {
		return models.Schedule{}, fmt.Errorf("source %s not found", sourceID)
	}
	if intervalHours < 1 {
		return models.Schedule{}, fmt.Errorf("intervalHours must be >= 1")
	}

	now := time.Now().UTC()
	for i := range s.state.Schedules {
		sched := &s.state.Schedules[i]
		if sched.SourceID != sourceID {
			continue
		}
		sched.IntervalHours = intervalHours
		sched.Enabled = enabled
		sched.AutoDownload = autoDownload
		sched.DateAfter = dateAfter
		sched.NextRunAt = now.Add(time.Duration(intervalHours) * time.Hour)
		sched.UpdatedAt = now
		if err := s.saveLocked(); err != nil {
			return models.Schedule{}, err
		}
		return *sched, nil
	}

	sched := models.Schedule{
		SourceID:      sourceID,
		IntervalHours: intervalHours,
		Enabled:       enabled,
		AutoDownload:  autoDownload,
		DateAfter:     dateAfter,
		NextRunAt:     now.Add(time.Duration(intervalHours) * time.Hour),
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	s.state.Schedules = append(s.state.Schedules, sched)
	if err := s.saveLocked(); err != nil {
		return models.Schedule{}, err
	}
	return sched, nil
}

// DeleteSchedule removes the schedule for a source.
func (s *Store) DeleteSchedule(sourceID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, sched := range s.state.Schedules {
		if sched.SourceID == sourceID {
			s.state.Schedules = append(s.state.Schedules[:i], s.state.Schedules[i+1:]...)
			return s.saveLocked()
		}
	}
	return fmt.Errorf("schedule for source %s not found", sourceID)
}

// ListDueSchedules returns enabled schedules whose NextRunAt is on or before now.
func (s *Store) ListDueSchedules(now time.Time) []models.Schedule {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []models.Schedule
	for _, sched := range s.state.Schedules {
		if sched.Enabled && !sched.NextRunAt.After(now) {
			out = append(out, sched)
		}
	}
	return out
}

// TouchSchedule records that a schedule fired: sets LastRunAt and advances NextRunAt.
func (s *Store) TouchSchedule(sourceID string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Schedules {
		sched := &s.state.Schedules[i]
		if sched.SourceID != sourceID {
			continue
		}
		// Re-check Enabled inside the lock: if the user disabled the schedule
		// between ListDueSchedules (snapshot) and here, treat as a no-op so we
		// don't advance NextRunAt for a disabled schedule.
		if !sched.Enabled {
			return nil
		}
		sched.LastRunAt = &now
		sched.NextRunAt = now.Add(time.Duration(sched.IntervalHours) * time.Hour)
		sched.UpdatedAt = now
		return s.saveLocked()
	}
	return fmt.Errorf("schedule for source %s not found", sourceID)
}
