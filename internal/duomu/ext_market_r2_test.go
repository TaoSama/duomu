package duomu

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func readMarketPackageMeta(t *testing.T, dir string) marketPackageMeta {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, ".market.json"))
	if err != nil {
		t.Fatal(err)
	}
	var meta marketPackageMeta
	if err := json.Unmarshal(b, &meta); err != nil {
		t.Fatal(err)
	}
	return meta
}

func TestExtMarketCommitKeepsManifestAndKeyStable(t *testing.T) {
	f := newExtUpdateFixture(t)
	f.set("2.0.0", false)
	mk, err := f.h.marketForUpdate(context.Background(), "owner/repo", true)
	if err != nil {
		t.Fatal(err)
	}
	m, dir, backup, err := f.h.stageMarketPackage(context.Background(), mk, *marketEntry(mk, "tool"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if meta := readMarketPackageMeta(t, dir); !meta.Pending {
		t.Fatal("staged package was not marked pending on disk")
	}
	before := extKey(extStartHeader{Manifest: m})
	f.h.completeUpdate(ExtUpdateJob{ID: m.ID}, m, nil, dir, backup)
	if after := extKey(extStartHeader{Manifest: m}); after != before {
		t.Fatalf("commit changed the running extension key: %s -> %s", before, after)
	}
	if meta := readMarketPackageMeta(t, dir); meta.Pending {
		t.Fatal("healthy package is still pending on disk")
	}
}

func TestExtMarketSameVersionRollbackRestoresHealthyPackage(t *testing.T) {
	f := newExtUpdateFixture(t)
	f.installRunning(t)
	f.set("1.0.0", true)
	result, _, err := f.h.updateExtension(context.Background(), "owner/repo", "tool", extUpdateOptions{trigger: extUpdateTriggerManual, refresh: true})
	if err == nil || result.Status != extUpdateStatusRolledBack || !result.RolledBack {
		t.Fatalf("same-version rollback: %+v %v", result, err)
	}
	body, err := os.ReadFile(filepath.Join(marketPackagesDir(f.dir), "tool", "1.0.0", "bin", "run"))
	if err != nil || !strings.Contains(string(body), "ext-fake") {
		t.Fatalf("healthy package was not restored: %q %v", body, err)
	}
	if run := f.h.run("tool"); run == nil || !run.running() {
		t.Fatal("healthy same-version process was not restored")
	}
}

func TestExtMarketStartupRestoresRollbackBeforeInstall(t *testing.T) {
	f := newExtUpdateFixture(t)
	if _, err := f.h.installFromMarket(context.Background(), "owner/repo", "tool"); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(marketPackagesDir(f.dir), "tool")
	canonical := filepath.Join(base, "1.0.0")
	rollback := filepath.Join(base, ".rollback-test")
	if err := os.Rename(canonical, rollback); err != nil {
		t.Fatal(err)
	}
	f.set("1.0.0", true)
	mk, err := f.h.marketForUpdate(context.Background(), "owner/repo", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := f.h.stageMarketPackage(context.Background(), mk, *marketEntry(mk, "tool"), f.h.manifest("tool")); err != nil {
		t.Fatal(err)
	}
	f.h.mu.Lock()
	delete(f.h.cat, "tool")
	f.h.mu.Unlock()
	f.h.loadMarketInstalled()

	body, err := os.ReadFile(filepath.Join(canonical, "bin", "run"))
	if err != nil || !strings.Contains(string(body), "ext-fake") {
		t.Fatalf("rollback was not moved into the canonical package: %q %v", body, err)
	}
	if _, err := os.Stat(rollback); !os.IsNotExist(err) {
		t.Fatalf("rollback directory still exists: %v", err)
	}
	startExt(t, f.h, "tool")
	if run := f.h.run("tool"); run == nil || !run.running() {
		t.Fatal("extension did not start from the restored package")
	}
}

func TestExtUpdateRetryTickSkipsNonDeferredFailure(t *testing.T) {
	f := newExtUpdateFixture(t)
	f.installRunning(t)
	f.set("1.1.0", false)
	f.failDownloads()
	f.h.autoUpdateSweep(context.Background(), true)
	requests := f.tarballRequests()
	f.h.autoUpdateSweep(context.Background(), false)
	f.h.autoUpdateSweep(context.Background(), false)
	if got := f.tarballRequests(); got != requests {
		t.Fatalf("retry ticks repeated a non-deferred download: %d -> %d", requests, got)
	}
	f.h.autoUpdateSweep(context.Background(), true)
	if got := f.tarballRequests(); got != requests+1 {
		t.Fatalf("full sweep did not reconsider the failure: %d -> %d", requests, got)
	}
}

func TestExtUpdateDeferralExpiresUntilFullSweep(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	now := time.Now()
	h.deferUpdate("tool", now)
	if !h.updateDue("tool", now.Add(extUpdateDeferRetry), false) {
		t.Fatal("due deferred update was not selected")
	}
	if h.updateDue("tool", now.Add(extUpdateDeferLimit+time.Minute), false) {
		t.Fatal("expired deferral was selected")
	}
	if h.updateDue("tool", now.Add(extUpdateDeferLimit+2*time.Minute), false) {
		t.Fatal("retry tick restarted an expired deferral")
	}
	if !h.updateDue("tool", now.Add(extUpdateDeferLimit+2*time.Minute), true) {
		t.Fatal("full sweep did not reconsider an expired deferral")
	}
}

func TestExtUpdateBlockedVersionsConcurrentWrites(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.blockUpdate(string(rune('a'+i)), "1.0.0", "bad")
		}()
	}
	wg.Wait()
	blocked := h.blockedUpdates()
	if len(blocked) != 16 {
		t.Fatalf("concurrent blocked updates lost writes: %d", len(blocked))
	}
}
