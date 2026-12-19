package worker

import (
	"crypto/sha256"
	"io"
	"log"
	"os"
	"time"
)

// cookieFileSignature is what the worker remembers about the cookies file
// on disk.
//
// The content hash is what tells a new export apart from a touch: an
// atomic rename, an in-place rewrite and a copy that keeps the old
// timestamps all change the hash, and writing the same cookies again does
// not (Issue #98).
type cookieFileSignature struct {
	exists bool
	size   int64
	hash   [sha256.Size]byte
}

// maxCookieSignatureSize caps how much of the file is hashed. The API
// refuses uploads above 1 MB; a larger file is not a cookie export and is
// left alone.
const maxCookieSignatureSize = 1 << 20

// readCookieFileSignature reads the cookies file and returns its
// signature. ok is false when the file could not be read or changed while
// it was being read; the caller keeps the last signature and looks again
// on the next tick.
func readCookieFileSignature(path string) (sig cookieFileSignature, ok bool) {
	if path == "" {
		return cookieFileSignature{}, false
	}
	before, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cookieFileSignature{}, true
		}
		return cookieFileSignature{}, false
	}
	// Only a regular file is a cookies export: opening a FIFO or a
	// device could block the watcher for good.
	if !before.Mode().IsRegular() {
		return cookieFileSignature{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		return cookieFileSignature{}, false
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened) {
		return cookieFileSignature{}, false
	}

	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, maxCookieSignatureSize+1))
	if err != nil || n > maxCookieSignatureSize {
		return cookieFileSignature{}, false
	}
	after, err := f.Stat()
	if err != nil {
		return cookieFileSignature{}, false
	}
	pathAfter, err := os.Stat(path)
	if err != nil {
		return cookieFileSignature{}, false
	}
	// The file that was opened must still be the one at the path and
	// must not have changed while it was read: an in-place rewrite that
	// is halfway done is not a new export yet.
	if !os.SameFile(opened, pathAfter) || opened.Size() != after.Size() ||
		!opened.ModTime().Equal(after.ModTime()) || n != after.Size() {
		return cookieFileSignature{}, false
	}

	sig.exists = true
	sig.size = n
	sum := h.Sum(nil)
	copy(sig.hash[:], sum)
	return sig, true
}

// sameContent reports whether two signatures stand for the same cookies.
// The timestamps are left out on purpose: touching the file or exporting
// the same cookies again is not a new session.
func (s cookieFileSignature) sameContent(o cookieFileSignature) bool {
	return s.exists == o.exists && s.size == o.size && s.hash == o.hash
}

// detectCookieFileChange looks at the cookies file and reacts when its
// content is not the one the worker saw last time (Issue #98).
//
// The first look records a baseline. A new file releases the tasks that
// wait for new cookies and asks for a check right away; a file that
// disappeared is not new cookies and releases nothing.
func (w *Worker) detectCookieFileChange() {
	if w.cookiesPath == "" {
		return
	}
	// The read and the compare-and-store are serialized with
	// CookiesChanged, or one can commit a signature the other already
	// replaced (Issue #98).
	w.cookieFileMu.Lock()
	defer w.cookieFileMu.Unlock()
	sig, ok := readCookieFileSignature(w.cookiesPath)
	if !ok {
		return
	}
	// An empty file is a truncated file, not a new export: a writer that
	// truncates and then rewrites would otherwise release the tasks with
	// nothing to give them.
	if sig.exists && sig.size == 0 {
		return
	}
	now := time.Now()
	w.mu.Lock()
	if !w.cookieSigSet {
		w.cookieSig = sig
		w.cookieSigSet = true
		w.mu.Unlock()
		return
	}
	old := w.cookieSig
	if old.sameContent(sig) {
		w.mu.Unlock()
		return
	}
	w.cookieSig = sig
	if !sig.exists {
		w.cookieState = cookieUnknown
		w.cookieCheckMsg = ""
		w.cookieCheckErr = ""
		w.cookieOKAt = time.Time{}
		w.mu.Unlock()
		log.Printf("worker: the cookies file is gone")
		return
	}
	w.cookieChangedAt = now
	// The verdict of the last check is about the old file.
	w.cookieState = cookieUnknown
	w.cookieCheckMsg = ""
	w.cookieCheckErr = ""
	w.cookieOKAt = time.Time{}
	// The check runs now rather than after the regular interval: the
	// file is new (Issue #98).
	w.cookieCheckWanted = true
	w.mu.Unlock()
	log.Printf("worker: the cookies file changed; checking the new cookies")
}

// cookieCheckRequested reports whether a new cookies file has not been
// checked yet (Issue #98).
func (w *Worker) cookieCheckRequested() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cookieCheckWanted
}

// CookieFileChangedAt reports when the worker last saw the content of the
// cookies file change, if it has seen one (Issue #98).
func (w *Worker) CookieFileChangedAt() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cookieChangedAt
}
