package duomu

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMemSnapshotTriggerCooldownAndRetention(t *testing.T) {
	t.Setenv("COLLIE_MEM_SNAP_THRESHOLD_PCT", "")
	home := t.TempDir()
	ms := newMemSnapshotter(home, "hub")
	ms.cooldown = 10 * time.Minute
	ms.extSummary = func() []extProcMemSummary {
		return []extProcMemSummary{{ID: "larkx", State: extRunning, PID: 1234, LastRSSBytes: 96 << 20, PeakRSSBytes: 120 << 20}}
	}

	t0 := time.Date(2026, 12, 8, 20, 0, 0, 0, time.UTC)

	// Below 75% threshold: no snapshot.
	if p, ok, err := ms.maybeCapture(t0, sysSample{MemUsed: 74 << 30, MemTotal: 100 << 30}); err != nil || ok || p != "" {
		t.Fatalf("below threshold captured: p=%q ok=%v err=%v", p, ok, err)
	}

	// At 76%: writes snapshot with heap + goroutine profiles + active extensions.
	p1, ok, err := ms.maybeCapture(t0, sysSample{MemUsed: 76 << 30, MemTotal: 100 << 30})
	if err != nil || !ok || p1 == "" {
		t.Fatalf("above threshold failed: p=%q ok=%v err=%v", p1, ok, err)
	}
	info, err := os.Stat(p1)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("snapshot perm = %o, want 0600", perm)
	}
	body, err := os.ReadFile(p1)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	for _, want := range []string{
		"# Collie High-Memory Snapshot",
		"role: hub",
		"host_memory: 76.0%",
		"go_goroutines:",
		"go_heap_alloc:",
		"larkx: state=running pid=1234",
		"## Heap Profile (debug=1)",
		"## Goroutine Profile (debug=1)",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("snapshot missing %q", want)
		}
	}

	// Within cooldown: skipped.
	if p, ok, err := ms.maybeCapture(t0.Add(5*time.Minute), sysSample{MemUsed: 80 << 30, MemTotal: 100 << 30}); err != nil || ok || p != "" {
		t.Fatalf("within cooldown should skip: p=%q ok=%v err=%v", p, ok, err)
	}

	// Capture 6 more times past cooldown -> total 7 captures, rolling keep=5.
	var paths []string
	paths = append(paths, p1)
	for i := 1; i <= 6; i++ {
		at := t0.Add(time.Duration(i*15) * time.Minute)
		p, ok, err := ms.maybeCapture(at, sysSample{MemUsed: 80 << 30, MemTotal: 100 << 30})
		if err != nil || !ok {
			t.Fatalf("capture %d failed: ok=%v err=%v", i, ok, err)
		}
		paths = append(paths, p)
	}
	entries, err := os.ReadDir(memSnapDir(home))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != memSnapKeep {
		t.Fatalf("kept snapshots = %d, want %d", len(entries), memSnapKeep)
	}
	for i, p := range paths {
		_, err := os.Stat(p)
		if i < 2 && !os.IsNotExist(err) {
			t.Errorf("expected oldest snapshot %d (%s) pruned", i, p)
		}
		if i >= 2 && err != nil {
			t.Errorf("expected recent snapshot %d (%s) kept: %v", i, p, err)
		}
	}

	// Env "off" disables snapshots.
	t.Setenv("COLLIE_MEM_SNAP_THRESHOLD_PCT", "off")
	disabled := newMemSnapshotter(home, "node")
	if p, ok, err := disabled.maybeCapture(t0, sysSample{MemUsed: 95 << 30, MemTotal: 100 << 30}); err != nil || ok || p != "" {
		t.Fatalf("disabled snapshotter triggered: p=%q ok=%v err=%v", p, ok, err)
	}
}

func TestMemSnapshotFailureStillEntersCooldown(t *testing.T) {
	home := t.TempDir()
	ms := newMemSnapshotter(home, "hub")
	ms.cooldown = 10 * time.Minute

	var profileCalls atomic.Int32
	ms.writeProfile = func(w io.Writer, profile string, debug int) error {
		profileCalls.Add(1)
		_, err := w.Write([]byte("profile:" + profile + "\n"))
		return err
	}
	ms.writeFile = func(dir, name string, data []byte) (string, error) {
		return "", errors.New("simulated disk full")
	}

	t0 := time.Date(2026, 12, 8, 20, 0, 0, 0, time.UTC)
	sample := sysSample{MemUsed: 80 << 30, MemTotal: 100 << 30}

	// First attempt fails after profiling (2 profile sections: heap + goroutine).
	if _, _, err := ms.maybeCapture(t0, sample); err == nil {
		t.Fatal("expected write failure")
	}
	if got := profileCalls.Load(); got != 2 {
		t.Fatalf("first attempt profileCalls = %d, want 2", got)
	}

	// P1-3: Next 10s tick MUST be blocked by cooldown (no re-profiling).
	if p, ok, err := ms.maybeCapture(t0.Add(10*time.Second), sample); err != nil || ok || p != "" {
		t.Fatalf("failed attempt should enter cooldown: p=%q ok=%v err=%v", p, ok, err)
	}
	if got := profileCalls.Load(); got != 2 {
		t.Fatalf("cooldown violation: profileCalls rose to %d on next tick", got)
	}

	// After cooldown elapses, retry is allowed again.
	if _, _, err := ms.maybeCapture(t0.Add(11*time.Minute), sample); err == nil {
		t.Fatal("expected write failure on post-cooldown retry")
	}
	if got := profileCalls.Load(); got != 4 {
		t.Fatalf("post-cooldown profileCalls = %d, want 4", got)
	}
}

func TestMemSnapshotBoundedProfileAndSeverePressureSummaryOnly(t *testing.T) {
	home := t.TempDir()
	ms := newMemSnapshotter(home, "hub")
	ms.cooldown = time.Second
	ms.maxSection = 128

	// P1-4: Verify limitedSectionWriter aborts large profile writes at exact budget.
	var chunksWritten atomic.Int32
	ms.writeProfile = func(w io.Writer, profile string, debug int) error {
		chunk := []byte(strings.Repeat("x", 64))
		for i := 0; i < 1000; i++ {
			chunksWritten.Add(1)
			if _, err := w.Write(chunk); err != nil {
				return err
			}
		}
		return nil
	}

	t0 := time.Date(2026, 12, 8, 20, 0, 0, 0, time.UTC)
	p, ok, err := ms.maybeCapture(t0, sysSample{MemUsed: 80 << 30, MemTotal: 100 << 30})
	if err != nil || !ok {
		t.Fatalf("bounded capture failed: ok=%v err=%v", ok, err)
	}
	// Each section caps at 128 bytes (2 full chunks + 1 aborted chunk = 3 calls per section -> <= 6 total, never 2000!).
	if got := chunksWritten.Load(); got > 10 {
		t.Fatalf("bounded writer did not halt pprof early: chunksWritten=%d", got)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "truncated at 128 bytes") {
		t.Fatalf("expected truncation marker in bounded snapshot:\n%s", string(b))
	}

	// P1-4: Severe memory pressure (>=90%) skips profiles completely and writes lightweight summary only.
	chunksWritten.Store(0)
	pSevere, ok, err := ms.maybeCapture(t0.Add(5*time.Second), sysSample{MemUsed: 92 << 30, MemTotal: 100 << 30})
	if err != nil || !ok {
		t.Fatalf("severe pressure capture failed: ok=%v err=%v", ok, err)
	}
	if got := chunksWritten.Load(); got != 0 {
		t.Fatalf("severe pressure should skip profile dumps, got chunksWritten=%d", got)
	}
	bSevere, err := os.ReadFile(pSevere)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(bSevere), "profiles skipped under severe memory pressure") {
		t.Fatalf("expected severe-pressure summary note:\n%s", string(bSevere))
	}
}

func TestMemSnapshotConcurrencyPreservesUnrelatedFiles(t *testing.T) {
	home := t.TempDir()
	dir := memSnapDir(home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	unrelated := []string{"0000-unrelated.txt", "mem-snap-manual.txt", "README.md"}
	for _, name := range unrelated {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("keep-mem"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	ms := newMemSnapshotter(home, "hub")
	ms.writeProfile = func(w io.Writer, profile string, debug int) error {
		_, err := w.Write([]byte("ok\n"))
		return err
	}

	const total = 20
	var wg sync.WaitGroup
	errs := make(chan error, total)
	base := time.Date(2026, 12, 8, 20, 0, 0, 0, time.UTC)
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if _, err := ms.writeSnapshot(base, sysSample{MemUsed: 80 << 30, MemTotal: 100 << 30}, 80.0); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent mem snapshot failed: %v", err)
	}

	for _, name := range unrelated {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(b) != "keep-mem" {
			t.Fatalf("unrelated file %s damaged or deleted: %q (%v)", name, string(b), err)
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	managed := 0
	for _, e := range entries {
		if memSnapFileRe.MatchString(e.Name()) {
			managed++
		}
	}
	if managed != memSnapKeep {
		t.Fatalf("managed memory snapshots = %d, want %d", managed, memSnapKeep)
	}
}

type fakeMemSysProbe struct {
	used, total uint64
}

func (f fakeMemSysProbe) info() sysInfo { return sysInfo{OS: "test"} }
func (f fakeMemSysProbe) sample(s *sysSample) []sysDisk {
	s.MemUsed = f.used
	s.MemTotal = f.total
	return nil
}

func TestSysmonTriggersMemSnapshotAsync(t *testing.T) {
	t.Setenv("COLLIE_MEM_SNAP_THRESHOLD_PCT", "")
	home := t.TempDir()
	mon := &sysMonitor{
		home:  home,
		probe: fakeMemSysProbe{used: 82 << 30, total: 100 << 30},
		meter: newTokenMeter(home),
	}
	mon.enableMemSnapshots(home, "node")
	mon.tick(time.Now())

	dir := memSnapDir(home)
	waitFor(t, "async high-memory snapshot written", func() bool {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return false
		}
		for _, e := range entries {
			if memSnapFileRe.MatchString(e.Name()) {
				return true
			}
		}
		return false
	})
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries = %v (%v), want 1 snapshot", entries, err)
	}
	if _, err := os.Stat(filepath.Join(dir, entries[0].Name())); err != nil {
		t.Fatal(err)
	}
}
