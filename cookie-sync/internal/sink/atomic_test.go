package sink

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestWriteAtomicWritesAndCleansUp(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "cookies.txt")
	if err := WriteAtomic(out, []byte("data\n"), Options{}); err != nil {
		t.Fatalf("WriteAtomic() error = %v", err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	if string(got) != "data\n" {
		t.Fatalf("output = %q", got)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(out)
		if err != nil {
			t.Fatalf("stat output: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("output permissions = %04o, want 0600", perm)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "cookies.txt" {
		t.Fatalf("unexpected leftover files: %v", entries)
	}
}

func TestWriteAtomicReclaimsStaleLock(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "cookies.txt")
	lockPath := out + ".lock"
	if err := os.WriteFile(lockPath, []byte("stale-token\n"), 0o600); err != nil {
		t.Fatalf("seed lock: %v", err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(lockPath, old, old); err != nil {
		t.Fatalf("age lock: %v", err)
	}
	if err := WriteAtomic(out, []byte("new\n"), Options{LockTimeout: time.Second}); err != nil {
		t.Fatalf("WriteAtomic() error = %v", err)
	}
	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Fatalf("stale lock should be removed, stat err=%v", err)
	}
}

func TestWriteAtomicWaitsForFreshLock(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "cookies.txt")
	lockPath := out + ".lock"
	if err := os.WriteFile(lockPath, []byte("other-token\n"), 0o600); err != nil {
		t.Fatalf("seed lock: %v", err)
	}
	err := WriteAtomic(out, []byte("new\n"), Options{LockTimeout: 150 * time.Millisecond})
	if err == nil {
		t.Fatalf("WriteAtomic() error = nil, want lock timeout")
	}
	got, readErr := os.ReadFile(lockPath)
	if readErr != nil || string(got) != "other-token\n" {
		t.Fatalf("fresh lock was modified: %q err=%v", got, readErr)
	}
}

func TestLockOwnershipVerification(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "cookies.txt.lock")
	lock, err := acquireLock(lockPath, time.Second, time.Minute)
	if err != nil {
		t.Fatalf("acquireLock() error = %v", err)
	}
	// Simulate another host reclaiming the path.
	if err := os.WriteFile(lockPath, []byte("replacement-token\n"), 0o600); err != nil {
		t.Fatalf("replace lock: %v", err)
	}
	if err := lock.verifyOwnership(); err == nil {
		t.Fatalf("verifyOwnership() error = nil, want ownership lost")
	}
	lock.unlock()
	got, err := os.ReadFile(lockPath)
	if err != nil || string(got) != "replacement-token\n" {
		t.Fatalf("unlock removed someone else's lock: %q err=%v", got, err)
	}
}
