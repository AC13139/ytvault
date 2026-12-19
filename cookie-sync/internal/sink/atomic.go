// Package sink writes the export atomically: same-directory temp file with
// 0600, fsync, rename over the destination, and best-effort directory sync.
package sink

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Options tunes the write for unusual filesystems.
type Options struct {
	// SMBCompat tolerates chmod/fsync failures on SMB/CIFS mounts and retries
	// rename a few times. Temp-file cleanup and rename still apply.
	SMBCompat   bool
	LockTimeout time.Duration
	LockStale   time.Duration
}

// WriteAtomic writes data to path without ever exposing a partial file.
func WriteAtomic(path string, data []byte, opts Options) error {
	dir := filepath.Dir(path)
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("stat output directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("output directory is not a directory: %s", dir)
	}

	lock, err := acquireLock(path+".lock", opts.LockTimeout, opts.LockStale)
	if err != nil {
		return err
	}
	defer lock.unlock()

	tmpFile, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpName := tmpFile.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpName)
		}
	}()

	if err := tmpFile.Chmod(0o600); err != nil && !opts.SMBCompat {
		_ = tmpFile.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmpFile.Sync(); err != nil && !opts.SMBCompat {
		_ = tmpFile.Close()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	// If a stale-lock reclaim raced with us, fail before replacing the
	// destination rather than letting two writers interleave.
	if err := lock.verifyOwnership(); err != nil {
		return err
	}
	if err := renameWithRetry(tmpName, path); err != nil {
		return fmt.Errorf("replace output file: %w", err)
	}
	committed = true
	syncDir(dir)
	return nil
}

type fileLock struct {
	path  string
	token string
}

func acquireLock(lockPath string, timeout, stale time.Duration) (*fileLock, error) {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	if stale <= 0 {
		stale = 5 * time.Minute
	}
	token, err := newLockToken()
	if err != nil {
		return nil, fmt.Errorf("generate lock token: %w", err)
	}
	deadline := time.Now().Add(timeout)
	for {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			if _, writeErr := f.WriteString(token + "\n"); writeErr != nil {
				_ = f.Close()
				_ = os.Remove(lockPath)
				return nil, fmt.Errorf("write lock file: %w", writeErr)
			}
			if closeErr := f.Close(); closeErr != nil {
				_ = os.Remove(lockPath)
				return nil, fmt.Errorf("close lock file: %w", closeErr)
			}
			return &fileLock{path: lockPath, token: token}, nil
		}
		if !os.IsExist(err) {
			return nil, fmt.Errorf("create lock file: %w", err)
		}
		if info, statErr := os.Stat(lockPath); statErr == nil && time.Since(info.ModTime()) > stale {
			// Narrow the reclaim window by re-checking the age right before
			// removal; verifyOwnership still guards the actual rename.
			if info2, statErr2 := os.Stat(lockPath); statErr2 == nil && time.Since(info2.ModTime()) > stale {
				if removeErr := os.Remove(lockPath); removeErr != nil && !os.IsNotExist(removeErr) {
					return nil, fmt.Errorf("remove stale lock file: %w", removeErr)
				}
			}
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timed out waiting for lock file %s", lockPath)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (l *fileLock) verifyOwnership() error {
	data, err := os.ReadFile(l.path)
	if err != nil {
		return fmt.Errorf("lock ownership lost: %w", err)
	}
	if strings.TrimSpace(string(data)) != l.token {
		return fmt.Errorf("lock ownership lost: lock file was replaced")
	}
	return nil
}

func (l *fileLock) unlock() {
	data, err := os.ReadFile(l.path)
	if err != nil {
		return
	}
	if strings.TrimSpace(string(data)) == l.token {
		_ = os.Remove(l.path)
	}
}

func newLockToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func renameWithRetry(oldpath, newpath string) error {
	const attempts = 5
	var err error
	for i := 0; i < attempts; i++ {
		if err = os.Rename(oldpath, newpath); err == nil {
			return nil
		}
		if i < attempts-1 {
			time.Sleep(150 * time.Millisecond)
		}
	}
	return err
}

func syncDir(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	defer d.Close()
	_ = d.Sync()
}
