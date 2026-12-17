package worker

// The watchdog of a download (Issue #77).
//
// A download can be connected and still fetch nothing: yt-dlp stays alive,
// the log is quiet, and the staging dir does not grow. It holds the only
// download slot and nothing in the app notices — only an outside monitor
// did. The watchdog looks at the bytes the task has on disk and cancels
// the attempt when they do not change for too long, so the failure path
// can queue the task to continue from what it already fetched (Issue #64).

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync/atomic"
	"time"

	"ytvault/internal/models"
	"ytvault/internal/store"
)

// errStalledDownload says that the watchdog ended the download because it
// stopped fetching bytes (Issue #77).
//
// The task's partial files stay where they are: a download that has bytes
// on disk continues from them on the next attempt (Issue #64).
var errStalledDownload = errors.New("下载长时间没有进展（看门狗已取消）")

// stallCheckInterval is the longest gap between two looks at the bytes of a
// download. A shorter stall timeout is looked at more often, so that the
// watchdog reacts near the moment the timeout passes.
const stallCheckInterval = 30 * time.Second

// downloadWatched runs one yt-dlp download while watching the bytes the
// task has on disk.
//
// A download whose bytes do not change for the stall timeout is cancelled
// and reported as errStalledDownload. A download that keeps fetching —
// quickly or slowly — is left alone: the predicate is "nothing changed",
// not "how fast it goes".
func (w *Worker) downloadWatched(ctx context.Context, task models.Task, staged bool, run func(context.Context) (string, error)) (string, error) {
	timeout := w.stallTimeout()
	if timeout <= 0 {
		return run(ctx)
	}
	// The bytes are looked for where this download writes them: the
	// staging dir of the task, or the media dir of a download that writes
	// straight into it. Looking in the staging dir of a legacy download
	// would see bytes that do not move while the real download grows
	// (Issue #77).
	bytesNow := func() int64 {
		if staged {
			return stagingBytes(stagingDir(w.downloadDir, task.ID))
		}
		return w.mediaPartialBytes(task)
	}
	check := timeout / 4
	if check > stallCheckInterval {
		check = stallCheckInterval
	}
	if check < 10*time.Millisecond {
		check = 10 * time.Millisecond
	}

	dlCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var stalled atomic.Bool
	stop := make(chan struct{})
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		ticker := time.NewTicker(check)
		defer ticker.Stop()
		last := bytesNow()
		lastChange := time.Now()
		for {
			select {
			case <-stop:
				return
			case <-dlCtx.Done():
				return
			case now := <-ticker.C:
				bytes := bytesNow()
				if bytes != last {
					last = bytes
					lastChange = now
					continue
				}
				if now.Sub(lastChange) >= timeout {
					log.Printf("worker: task %s has made no progress for %s (%d bytes downloaded); the watchdog cancels it",
						task.ID, now.Sub(lastChange).Round(time.Second), bytes)
					stalled.Store(true)
					cancel()
					return
				}
			}
		}
	}()

	path, err := run(dlCtx)
	close(stop)
	<-watcherDone
	if err != nil && stalled.Load() {
		return "", fmt.Errorf("%w: 已下载 %d 字节", errStalledDownload, bytesNow())
	}
	return path, err
}

// mediaPartialBytes returns the bytes of the task's download that are
// already on disk in the media directory.
func (w *Worker) mediaPartialBytes(task models.Task) int64 {
	if task.Type != "download" || w.store == nil {
		return 0
	}
	item, ok := w.store.GetMediaItem(task.EntityID)
	if !ok {
		return 0
	}
	payload, _ := w.scanPartials().ofVideo(item.VideoID)
	return legacyPartialBytes(payload)
}

// stallTimeout is how long a download may go without fetching any new
// bytes before the watchdog cancels it.
//
// w.stallTimeoutOverride is the test override; without one the setting says, and
// without a setting the default does.
func (w *Worker) stallTimeout() time.Duration {
	if w.stallTimeoutOverride > 0 {
		return w.stallTimeoutOverride
	}
	minutes := store.DefaultStallTimeoutMinutes
	if w.store != nil {
		if v := w.store.GetConfig().StallTimeoutMinutes; v > 0 {
			minutes = v
		}
	}
	return time.Duration(minutes) * time.Minute
}
