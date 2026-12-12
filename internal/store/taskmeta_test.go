package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"ytvault/internal/models"
)

// TestTaskUpdatedAtFollowsTheStatus: the updated stamp is the moment the
// status last changed, so the task list can be sorted by it.
func TestTaskUpdatedAtFollowsTheStatus(t *testing.T) {
	s := newTestStore(t)
	_, task := createTestSource(t, s, "https://www.youtube.com/watch?v=abc123")

	if task.UpdatedAt.IsZero() {
		t.Fatal("a new task has no updated stamp")
	}
	if !task.UpdatedAt.Equal(task.CreatedAt) {
		t.Fatalf("updated %s, created %s", task.UpdatedAt, task.CreatedAt)
	}

	// The running transition moves the stamp.
	time.Sleep(2 * time.Millisecond)
	running, err := s.MarkTaskRunning(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !running.UpdatedAt.After(task.UpdatedAt) {
		t.Fatalf("the running stamp %s did not move past %s", running.UpdatedAt, task.UpdatedAt)
	}

	// And so does the completion.
	time.Sleep(2 * time.Millisecond)
	if err := s.SucceedTask(task.ID); err != nil {
		t.Fatal(err)
	}
	done, ok := s.GetTask(task.ID)
	if !ok {
		t.Fatal("the task is gone")
	}
	if !done.UpdatedAt.After(running.UpdatedAt) {
		t.Fatalf("the done stamp %s did not move past %s", done.UpdatedAt, running.UpdatedAt)
	}
	if done.CompletedAt == nil {
		t.Fatal("the completion time is missing")
	}
}

// TestRequeueTaskStampsTheUpdate: a retried task counts as changed.
func TestRequeueTaskStampsTheUpdate(t *testing.T) {
	s := newTestStore(t)
	_, task := createTestSource(t, s, "https://www.youtube.com/watch?v=abc123")

	if _, err := s.MarkTaskRunning(task.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.FailTask(task.ID, "network", "boom"); err != nil {
		t.Fatal(err)
	}
	failed, _ := s.GetTask(task.ID)

	time.Sleep(2 * time.Millisecond)
	requeued, err := s.RequeueTask(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if requeued.Status != models.TaskStatusQueued {
		t.Fatalf("status = %s, want queued", requeued.Status)
	}
	if !requeued.UpdatedAt.After(failed.UpdatedAt) {
		t.Fatalf("the requeued stamp %s did not move past %s", requeued.UpdatedAt, failed.UpdatedAt)
	}
}

// TestTaskUpdatedAtIsBackfilledOnLoad: tasks stored before the field
// existed fall back to their creation time, so the sort still works.
func TestTaskUpdatedAtIsBackfilledOnLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	s, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	_, task := createTestSource(t, s, "https://www.youtube.com/watch?v=abc123")

	// Rewrite the state file without the updated stamp.
	s.mu.RLock()
	raw := s.state
	s.mu.RUnlock()
	raw.Tasks = append([]models.Task(nil), raw.Tasks...)
	for i := range raw.Tasks {
		raw.Tasks[i].UpdatedAt = time.Time{}
	}
	data, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	reloaded, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := reloaded.GetTask(task.ID)
	if !ok {
		t.Fatal("the task is gone")
	}
	if got.UpdatedAt.IsZero() {
		t.Fatal("the loaded task has no updated stamp")
	}
	if !got.UpdatedAt.Equal(got.CreatedAt) {
		t.Fatalf("updated %s, created %s", got.UpdatedAt, got.CreatedAt)
	}
}

// TestDownloadIntervalDefaultsToTheOldPause: a config without the interval
// keeps the gap the app used before the setting existed.
func TestDownloadIntervalDefaultsToTheOldPause(t *testing.T) {
	s := newTestStore(t)
	if got := s.GetConfig().DownloadIntervalSeconds; got != DefaultDownloadIntervalSeconds {
		t.Fatalf("download interval = %d, want %d", got, DefaultDownloadIntervalSeconds)
	}

	if err := s.UpdateConfig(models.Config{MaxConcurrent: 1}); err != nil {
		t.Fatal(err)
	}
	if got := s.GetConfig().DownloadIntervalSeconds; got != DefaultDownloadIntervalSeconds {
		t.Fatalf("download interval = %d, want %d", got, DefaultDownloadIntervalSeconds)
	}
}

// TestDownloadIntervalIsKeptAndCapped: a configured interval is used as it
// is, and an absurd one is capped.
func TestDownloadIntervalIsKeptAndCapped(t *testing.T) {
	s := newTestStore(t)
	if err := s.UpdateConfig(models.Config{MaxConcurrent: 1, DownloadIntervalSeconds: 45}); err != nil {
		t.Fatal(err)
	}
	if got := s.GetConfig().DownloadIntervalSeconds; got != 45 {
		t.Fatalf("download interval = %d, want 45", got)
	}

	if err := s.UpdateConfig(models.Config{MaxConcurrent: 1, DownloadIntervalSeconds: 99999}); err != nil {
		t.Fatal(err)
	}
	if got := s.GetConfig().DownloadIntervalSeconds; got != MaxDownloadIntervalSeconds {
		t.Fatalf("download interval = %d, want %d", got, MaxDownloadIntervalSeconds)
	}
}
