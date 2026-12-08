package gitpub

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestPublishLockExclusiveAndReleases pins the §12 publication lock: it is held
// exclusively while a run publishes and is released afterward so the next run
// can publish.
func TestPublishLockExclusiveAndReleases(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	lockPath := filepath.Join(ws, ".aeon", "publish.lock")

	release, err := acquirePublishLock(ws)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	// While held, the lock dir exists and cannot be re-created (mutual exclusion)
	// without waiting on the spin loop.
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("lock dir should exist while held: %v", err)
	}
	if err := os.Mkdir(lockPath, 0o700); err == nil {
		t.Fatal("lock is not exclusive: re-created while held")
	}

	release()
	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Fatalf("release should remove the lock, stat err=%v", err)
	}

	// A freed lock can be re-acquired.
	release2, err := acquirePublishLock(ws)
	if err != nil {
		t.Fatalf("re-acquire after release: %v", err)
	}
	release2()
}

// TestPublishLockReclaimsStale pins the stale-lock reclaim: a lock older than
// the staleness window (a crashed prior run) is broken so publishing is not
// wedged forever.
func TestPublishLockReclaimsStale(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	dir := filepath.Join(ws, ".aeon")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(dir, "publish.lock")
	if err := os.Mkdir(lockPath, 0o700); err != nil {
		t.Fatal(err)
	}
	// Backdate the lock well past the 10-minute staleness window.
	old := time.Now().Add(-30 * time.Minute)
	if err := os.Chtimes(lockPath, old, old); err != nil {
		t.Fatal(err)
	}

	release, err := acquirePublishLock(ws)
	if err != nil {
		t.Fatalf("stale lock should be reclaimed, got: %v", err)
	}
	release()
}
