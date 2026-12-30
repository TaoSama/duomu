package duomu

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestUploadsGCR4P0HubLiveLockFailureFailsClosedOnInit reproduces R3's single
// remaining P0: when <dir>/.hub-live.lock cannot be opened/locked (e.g. 0400
// permissions), newSuper must fail closed and refuse to start instead of
// running unlocked and letting a later offline apply delete unflushed refs.
// After restoring 0600 permissions, newSuper succeeds, holds the live lock,
// and offline RunUploadsGC(DryRun=false) refuses with errUploadsGCHubActive.
func TestUploadsGCR4P0HubLiveLockFailureFailsClosedOnInit(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses 0400 file permission checks")
	}

	dir := t.TempDir()
	lockPath := filepath.Join(dir, hubLiveLockFile)
	if err := os.WriteFile(lockPath, nil, 0o400); err != nil {
		t.Fatalf("create 0400 lock file: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(lockPath, 0o600)
	})

	srv := &Server{home: dir, herdr: newHerdr("", "hub-test", dir)}
	spFail, err := openTestSuper(t, srv, dir)
	if err == nil {
		// Clean up if buggy pre-fix code allowed startup.
		spFail.releaseHubLiveLock()
		_ = spFail.db.Close()
		t.Fatalf("newSuper succeeded despite unwritable 0400 %s (hubLiveLockReady=%v); must fail closed", lockPath, spFail.hubLiveLockReady.Load())
	}

	// Restore normal permissions: newSuper must now succeed and hold the lock.
	if err := os.Chmod(lockPath, 0o600); err != nil {
		t.Fatalf("chmod 0600 lock file: %v", err)
	}
	sp, err := openTestSuper(t, srv, dir)
	if err != nil {
		t.Fatalf("newSuper after restoring 0600 lock permissions: %v", err)
	}
	defer func() {
		sp.releaseHubLiveLock()
		_ = sp.db.Close()
	}()
	if !sp.hubLiveLockReady.Load() {
		t.Fatalf("expected hubLiveLockReady=true after successful newSuper")
	}

	now := time.Now()
	old := now.Add(-48 * time.Hour)
	dirtyImg, _ := writeTimedUpload(t, dir, "20261201", "r40001-dirty.png", 100, old)

	sp.mu.Lock()
	sp.addEntryLocked("user", mainThread, "unflushed ref "+dirtyImg, "", "")
	sp.changed()
	sp.mu.Unlock()

	_, offErr := RunUploadsGC(context.Background(), UploadsGCOpts{
		DataDir:    dir,
		DryRun:     false,
		Grace:      24 * time.Hour,
		DisableCap: true,
		Now:        now,
	})
	if !errors.Is(offErr, errUploadsGCHubActive) {
		t.Fatalf("offline RunUploadsGC while restarted hub holds live lock: err=%v, want errUploadsGCHubActive", offErr)
	}
	assertFileExists(t, dirtyImg, true)
}
