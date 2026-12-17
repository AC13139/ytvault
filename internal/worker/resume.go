package worker

// Continuation of an interrupted download (Issue #64).
//
// A download that is cut off mid-transfer leaves its partial files behind:
// yt-dlp writes the payload next to the target as "<name>.part" and the
// resume information as "<name>.ytdl", and it continues from them on the
// next run. The download used to throw them away, so a failure that came
// after two hours of downloading threw two hours away as well.
//
// Two kinds of partial files exist:
//   - the staging dir of a series download (".staging/<task id>"), which is
//     private to the task and is emptied when the download succeeds;
//   - the ".part" files of a download that writes straight into the media
//     directory.

import (
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"

	"ytvault/internal/models"
	"ytvault/internal/store"
)

// maxAutoResumes is how often a task continues on its own after a transfer
// was cut off when the setting does not say otherwise. Three tries are
// enough for a flaky connection; more than that would keep hammering
// YouTube for a download that is not going to work (Issue #64, #68).
const maxAutoResumes = store.DefaultMaxResumeTimes

// resumableFailures are the failures a download continues from on its own.
//
// A network failure is the one that a second attempt gets past. A video
// that is gone, a session that is blocked and a missing login fail the
// same way again, and talking to YouTube again is what makes it worse. The
// partial files are kept in every case, so a person can still continue the
// download by hand.
var resumableFailures = map[string]bool{
	"network":          true,
	"execution_failed": true,
	// A download the watchdog cancelled because it stopped fetching
	// bytes continues from them like one that was cut off mid-transfer
	// (Issue #77).
	"stalled": true,
}

// stagingDir returns the private directory a task downloads into.
func stagingDir(downloadDir, taskID string) string {
	return filepath.Join(downloadDir, ".staging", taskID)
}

// stagingBytes returns the bytes of the download that are already on disk in
// the staging dir.
//
// The resume information (".ytdl") carries no payload, and the file of a
// previous version of the episode ("previous*") is not even part of this
// download: neither of them counts.
func stagingBytes(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil //nolint:nilerr // an unreadable dir holds no bytes
		}
		name := d.Name()
		if strings.HasPrefix(name, "previous") || strings.HasSuffix(name, ".ytdl") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil //nolint:nilerr // a file that cannot be read holds no bytes
		}
		total += info.Size()
		return nil
	})
	return total
}

// clearStaging empties the staging dir, so that a download starts from the
// top.
func clearStaging(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// isPartialName reports whether a file is one of the files an unfinished
// download leaves behind: the payload (".part" and its fragments) or the
// resume information (".ytdl").
func isPartialName(name string) bool {
	return strings.HasSuffix(name, ".part") ||
		strings.Contains(name, ".part-Frag") ||
		strings.HasSuffix(name, ".ytdl")
}

// isPayloadName reports whether a file carries the payload of an unfinished
// download. The resume information is not payload: it can exist while not a
// single byte of the video has arrived.
func isPayloadName(name string) bool {
	return strings.HasSuffix(name, ".part") || strings.Contains(name, ".part-Frag")
}

// partials are the files of the unfinished downloads in the media
// directory.
type partials struct {
	// payload holds the files that carry the bytes of a video.
	payload []string
	// info holds the files that carry the resume information.
	info []string
}

// scanPartials looks for the files of the unfinished downloads in the media
// directory.
//
// The file name of a download holds the id of the video, so the partials of
// one video are told apart from the partials of another one. Symbolic links
// are not followed: a link cannot smuggle a deletion out of the media
// directory.
//
// The whole tree is walked once, so a caller that looks at many videos does
// not walk it again for each of them.
func (w *Worker) scanPartials() partials {
	var found partials
	var firstErr error
	_ = filepath.WalkDir(w.downloadDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			return nil //nolint:nilerr // the rest of the tree is still worth reading
		}
		if d.IsDir() {
			if d.Name() == ".staging" || d.Name() == ".posters" {
				return fs.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		name := d.Name()
		switch {
		case isPayloadName(name):
			found.payload = append(found.payload, path)
		case strings.HasSuffix(name, ".ytdl"):
			found.info = append(found.info, path)
		}
		return nil
	})
	if firstErr != nil {
		log.Printf("worker: could not read every file of %s: %v", w.downloadDir, firstErr)
	}
	return found
}

// ofVideo returns the files of the partials that belong to a video.
//
// The file name of a download holds the id of the video in brackets
// ("…[abc123].mp4.part"), and the whole bracket is matched: the title of a
// video may well contain the id of another one, and that other video's
// bytes are not its own.
func (p partials) ofVideo(videoID string) (payload, info []string) {
	if videoID == "" {
		return nil, nil
	}
	marker := "[" + videoID + "]"
	for _, path := range p.payload {
		if strings.Contains(filepath.Base(path), marker) {
			payload = append(payload, path)
		}
	}
	for _, path := range p.info {
		if strings.Contains(filepath.Base(path), marker) {
			info = append(info, path)
		}
	}
	return payload, info
}

// legacyPartialBytes returns the bytes of the payload of a video that were
// already fetched into the media directory.
func legacyPartialBytes(payload []string) int64 {
	var total int64
	for _, path := range payload {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		total += info.Size()
	}
	return total
}

// removeVideoPartials deletes the partial files of a video from the media
// directory. A download that starts from the top must not pick up the
// payload of an earlier attempt (Issue #64).
func (w *Worker) removeVideoPartials(videoID string) {
	w.removePartials(w.scanPartials().ofVideo(videoID))
}

// removePartials deletes the given partial files. Each of them has to lie
// inside the media directory: a path that leads somewhere else is not ours
// to delete.
func (w *Worker) removePartials(payload, info []string) {
	for _, path := range append(payload, info...) {
		// The file is deleted by the path it really has inside the
		// media directory, so that a symbolic link cannot lead the
		// deletion somewhere else.
		target, ok := w.mediaFilePath(path)
		if !ok {
			continue
		}
		if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
			log.Printf("worker: could not remove the partial file %s: %v", target, err)
		}
	}
}

// partialBytes returns the bytes of the task's download that are already on
// disk.
//
// The staging dir is looked at first: it belongs to the task, so it is
// where a series download leaves its partial files, no matter what the
// series setting says now. A download that wrote into the media directory
// instead leaves its partials there, next to the video's name.
func (w *Worker) partialBytes(task models.Task) int64 {
	if task.Type != "download" {
		return 0
	}
	if n := stagingBytes(stagingDir(w.downloadDir, task.ID)); n > 0 {
		return n
	}
	item, ok := w.store.GetMediaItem(task.EntityID)
	if !ok {
		return 0
	}
	payload, _ := w.scanPartials().ofVideo(item.VideoID)
	return legacyPartialBytes(payload)
}

// ResumeAvailable reports whether the task has a partial download that a
// resume could continue from.
//
// The answer comes from the task itself: the worker records the bytes an
// interrupted transfer left behind, so the view does not have to walk the
// media directory for every task it shows.
func (w *Worker) ResumeAvailable(task models.Task) bool {
	return task.Type == "download" && task.PartialBytes > 0
}

// canAutoResume reports whether the task may continue on its own: it has
// partial files on disk, the failure is one that a second attempt gets
// past, and it has not used up its automatic resumes.
//
// The count is the one the task carries: it is one when the task became a
// candidate and one more for every attempt that started running. The task
// is given up on once the count is over the limit, so that it does not
// talk to YouTube again (Issue #68).
func (w *Worker) canAutoResume(task models.Task, code string, bytes int64) bool {
	if task.Type != "download" {
		return false
	}
	if task.ResumeAttempts > w.maxResumeTimes() {
		return false
	}
	if !resumableFailures[code] {
		return false
	}
	return bytes > 0
}

// maxResumeTimes is how often a task continues on its own, as the setting
// says (Issue #68).
func (w *Worker) maxResumeTimes() int {
	n := w.store.GetConfig().MaxResumeTimes
	if n < 1 {
		n = maxAutoResumes
	}
	return n
}

// DiscardTaskData drops the bytes a task left on disk.
//
// A task that is cancelled takes them with it: the user gave up on it, so
// the partial files are of no use to anyone. A task that is removed takes
// them with it too: nobody can continue them once it is gone (Issue #64).
func (w *Worker) DiscardTaskData(task models.Task) {
	w.DiscardTasksData([]models.Task{task})
}

// DiscardTasksData drops the bytes the tasks left on disk.
//
// The media directory is walked once for all of them: a library of many
// tasks must not be walked once per task.
func (w *Worker) DiscardTasksData(tasks []models.Task) {
	var videoIDs []string
	for _, task := range tasks {
		if task.Type != "download" {
			continue
		}
		// The staging dir belongs to the task, so it goes whatever the
		// series setting says now.
		dir := stagingDir(w.downloadDir, task.ID)
		if err := os.RemoveAll(dir); err != nil {
			log.Printf("worker: could not remove the staging dir of task %s: %v", task.ID, err)
		}
		// The partial files a download wrote straight into the media
		// directory are found by the video.
		if item, ok := w.store.GetMediaItem(task.EntityID); ok {
			videoIDs = append(videoIDs, item.VideoID)
		}
	}
	if len(videoIDs) == 0 {
		return
	}
	scanned := w.scanPartials()
	for _, videoID := range videoIDs {
		payload, info := scanned.ofVideo(videoID)
		w.removePartials(payload, info)
	}
}
