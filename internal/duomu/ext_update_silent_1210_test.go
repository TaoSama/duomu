package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// Regression coverage for silent-errors Top5 #4: platform-scoped package
// downloads and classification-gated update rollback blacklisting.

// TestSilent1210ExtEnsureInstalledLinuxSkipsDarwin proves the per-platform
// command map stops the linux node from downloading the darwin binary while
// keeping the current platform binary and common files.
func TestSilent1210ExtEnsureInstalledLinuxSkipsDarwin(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("explicit linux-amd64 platform selection")
	}
	linuxBin := "#!/bin/sh\necho linux\n"
	darwinBin := "#!/bin/sh\necho darwin\n"
	common := "shared-library-bytes"
	files := map[string]string{
		"bin/app-linux-amd64":  sha256Hex([]byte(linuxBin)),
		"bin/app-darwin-arm64": sha256Hex([]byte(darwinBin)),
		"lib/common.txt":       sha256Hex([]byte(common)),
	}
	var mu sync.Mutex
	requested := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rel := strings.TrimPrefix(r.URL.Path, "/pkg/")
		mu.Lock()
		requested[rel]++
		mu.Unlock()
		switch rel {
		case "bin/app-linux-amd64":
			fmt.Fprint(w, linuxBin)
		case "bin/app-darwin-arm64":
			fmt.Fprint(w, darwinBin)
		case "lib/common.txt":
			fmt.Fprint(w, common)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	m := &ExtManifest{ID: "plat", Version: "1.0.0"}
	m.Runtime.Command = json.RawMessage(`{"linux-amd64":"bin/app-linux-amd64","darwin-arm64":"bin/app-darwin-arm64"}`)
	m.Source = &struct {
		Base  string            `json:"base"`
		Files map[string]string `json:"files"`
	}{Base: srv.URL + "/pkg/", Files: files}
	home := t.TempDir()
	if err := ensureInstalled(context.Background(), home, m); err != nil {
		t.Fatalf("ensureInstalled: %v", err)
	}
	mu.Lock()
	darwinGets, linuxGets, commonGets := requested["bin/app-darwin-arm64"], requested["bin/app-linux-amd64"], requested["lib/common.txt"]
	mu.Unlock()
	if darwinGets != 0 {
		t.Fatalf("other-platform binary was downloaded %d time(s)", darwinGets)
	}
	if linuxGets != 1 || commonGets != 1 {
		t.Fatalf("current binary/common downloads: linux=%d common=%d", linuxGets, commonGets)
	}
	pkg := extPackageDir(home, m)
	if _, err := os.Stat(filepath.Join(pkg, "bin", "app-darwin-arm64")); !os.IsNotExist(err) {
		t.Fatalf("other-platform binary landed in the package: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(pkg, "lib", "common.txt")); err != nil || string(b) != common {
		t.Fatalf("common asset missing or wrong: %q %v", b, err)
	}
	if fi, err := os.Stat(filepath.Join(pkg, "bin", "app-linux-amd64")); err != nil || fi.Mode().Perm()&0o100 == 0 {
		t.Fatalf("current binary not executable: %v %v", fi, err)
	}
	// A second ensureInstalled is a no-op: the filtered source key matches.
	if err := ensureInstalled(context.Background(), home, m); err != nil {
		t.Fatalf("second ensureInstalled: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if requested["bin/app-linux-amd64"] != 1 || requested["lib/common.txt"] != 1 {
		t.Fatalf("filtered source key did not stay stable: %+v", requested)
	}
}

// TestSilent1210ExtRollbackTimeoutDoesNotBlock: a health timeout (slow
// download / offline node) after a rollback that restored the old version must
// never blacklist the new version.
func TestSilent1210ExtRollbackTimeoutDoesNotBlock(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	f := newExtUpdateFixture(t)
	f.installRunning(t)
	prev := f.h.manifest("tool")
	next := *prev
	next.Version = "1.1.0"
	job := ExtUpdateJob{ID: "tool", Name: "工具", Repo: "owner/repo", From: "1.0.0", To: "1.1.0", Trigger: extUpdateTriggerAuto}
	dir := t.TempDir()
	rec, _, err := f.h.rollbackExtension(context.Background(), job, prev, &next, dir, "", errExtStartTimeout)
	if err == nil {
		t.Fatal("rollbackExtension should report the failed update")
	}
	if rec.Status != extUpdateStatusRolledBack || !rec.RolledBack {
		t.Fatalf("healthy rollback should stay rolled_back: %+v", rec)
	}
	if f.h.updateBlocked("tool", "1.1.0") {
		t.Fatal("a health timeout must not block the new version")
	}
	if run := f.h.run("tool"); run == nil || !run.running() {
		t.Fatal("previous version was not restored to running state")
	}
}

// TestSilent1210ExtRollbackFailureDoesNotBlock: even a confirmed new-version
// fault must not blacklist the version when restoring the previous one fails.
func TestSilent1210ExtRollbackFailureDoesNotBlock(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	f := newExtUpdateFixture(t)
	f.installRunning(t)
	// A rollback manifest whose program cannot start makes the old version's
	// configure+health restore fail. The command change also changes the
	// process key, so the process side actually starts this manifest.
	prev := f.h.manifest("tool")
	prevBad := *prev
	prevBad.Runtime.Command = json.RawMessage(`"bin/does-not-exist"`)
	next := *prev
	next.Version = "1.1.0"
	job := ExtUpdateJob{ID: "tool", Name: "工具", Repo: "owner/repo", From: "1.0.0", To: "1.1.0", Trigger: extUpdateTriggerAuto}
	dir := t.TempDir()
	confirmedFault := extProcFailedHealthError(extProcState{State: extFailed, Error: "exit status 1", LastCrash: &extCrashRef{}})
	if !errors.Is(confirmedFault, errExtVersionFault) {
		t.Fatalf("fixture must represent a confirmed new-version fault: %v", confirmedFault)
	}
	rec, _, err := f.h.rollbackExtension(context.Background(), job, &prevBad, &next, dir, "", confirmedFault)
	if err == nil {
		t.Fatal("rollbackExtension should report the failed update")
	}
	if rec.Status != extUpdateStatusFailed || rec.RolledBack {
		t.Fatalf("unhealthy rollback should be recorded failed: %+v", rec)
	}
	if f.h.updateBlocked("tool", "1.1.0") {
		t.Fatal("a failed rollback must never block the new version")
	}
}

// TestSilent1210ExtConfirmedFaultBlocksAfterHealthyRollback guards the
// legitimate path: a real new-version crash with a healthy restore still
// isolates the bad version.
func TestSilent1210ExtConfirmedFaultBlocksAfterHealthyRollback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	f := newExtUpdateFixture(t)
	f.installRunning(t)
	f.set("1.1.0", true)
	result, _, err := f.h.updateExtension(context.Background(), "owner/repo", "tool", extUpdateOptions{trigger: extUpdateTriggerAuto, refresh: true})
	if err == nil || result.Status != extUpdateStatusRolledBack || !result.RolledBack {
		t.Fatalf("faulty upgrade rollback: %+v %v", result, err)
	}
	if !f.h.updateBlocked("tool", "1.1.0") {
		t.Fatal("confirmed version fault with healthy rollback must block")
	}
}

// TestSilent1210ExtPlatformPinnedFiles is the explicit linux-amd64 case:
// the darwin-arm64 (and other) command binaries are excluded, the current
// binary and every common asset are kept.
func TestSilent1210ExtPlatformPinnedFiles(t *testing.T) {
	files := map[string]string{
		"bin/app-linux-amd64":  "h-linux",
		"bin/app-darwin-arm64": "h-darwin-arm64",
		"bin/app-darwin-amd64": "h-darwin-amd64",
		"lib/common.txt":       "h-common",
		"share/data.json":      "h-data",
	}
	m := &ExtManifest{}
	m.Runtime.Command = json.RawMessage(`{"linux-amd64":"bin/app-linux-amd64","darwin-arm64":"bin/app-darwin-arm64","darwin-amd64":"bin/app-darwin-amd64"}`)
	got := platformPinnedFiles(m, files, "linux", "amd64")
	for _, keep := range []string{"bin/app-linux-amd64", "lib/common.txt", "share/data.json"} {
		if _, ok := got[keep]; !ok {
			t.Fatalf("linux-amd64 set must keep %s: %v", keep, got)
		}
	}
	for _, drop := range []string{"bin/app-darwin-arm64", "bin/app-darwin-amd64"} {
		if _, ok := got[drop]; ok {
			t.Fatalf("linux-amd64 set must drop %s: %v", drop, got)
		}
	}
	if len(got) != 3 {
		t.Fatalf("filtered set size = %d, want 3: %v", len(got), got)
	}

	// A map without the current platform cannot identify its binary: keep all.
	missing := &ExtManifest{}
	missing.Runtime.Command = json.RawMessage(`{"darwin-arm64":"bin/app-darwin-arm64"}`)
	if got := platformPinnedFiles(missing, files, "linux", "amd64"); len(got) != len(files) {
		t.Fatalf("missing current platform key must keep every file, got %d", len(got))
	}

	// A plain string command is not a platform map: keep all.
	single := &ExtManifest{}
	single.Runtime.Command = json.RawMessage(`"bin/app"`)
	if got := platformPinnedFiles(single, files, "linux", "amd64"); len(got) != len(files) {
		t.Fatalf("plain string command must keep every file, got %d", len(got))
	}

	// An empty command keeps all (declarative packages).
	empty := &ExtManifest{}
	if got := platformPinnedFiles(empty, files, "linux", "amd64"); len(got) != len(files) {
		t.Fatalf("empty command must keep every file, got %d", len(got))
	}

	// The current command path shared by another map key must not be dropped.
	shared := &ExtManifest{}
	shared.Runtime.Command = json.RawMessage(`{"linux-amd64":"bin/run","darwin-arm64":"bin/run"}`)
	sharedFiles := map[string]string{"bin/run": "h", "lib/x": "x"}
	got = platformPinnedFiles(shared, sharedFiles, "linux", "amd64")
	if _, ok := got["bin/run"]; !ok {
		t.Fatalf("shared current command was excluded: %v", got)
	}
}

// TestSilent1210ExtSourceKeyPlatformScoped locks sourceKey integrity: the key
// follows the same platform filter, so another platform's pin change cannot
// force a reinstall on this machine while this platform's pin can.
func TestSilent1210ExtSourceKeyPlatformScoped(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("sourceKey uses runtime platform")
	}
	manifest := func(linuxHash, darwinHash string) *ExtManifest {
		m := &ExtManifest{ID: "p", Version: "1.0.0"}
		m.Runtime.Command = json.RawMessage(`{"linux-amd64":"bin/app-linux-amd64","darwin-arm64":"bin/app-darwin-arm64"}`)
		m.Source = &struct {
			Base  string            `json:"base"`
			Files map[string]string `json:"files"`
		}{Base: "https://example.invalid/pkg/", Files: map[string]string{
			"bin/app-linux-amd64":  linuxHash,
			"bin/app-darwin-arm64": darwinHash,
			"lib/common.txt":       "common-hash",
		}}
		return m
	}
	k1 := sourceKey(manifest("linux-a", "darwin-a"), nil)
	k2 := sourceKey(manifest("linux-a", "darwin-b"), nil)
	if k1 != k2 {
		t.Fatal("a change to the other platform's pin changed this platform's source key")
	}
	k3 := sourceKey(manifest("linux-b", "darwin-a"), nil)
	if k1 == k3 {
		t.Fatal("a change to this platform's pin must change the source key")
	}
}

// TestSilent1210ExtFailedProcClassification ensures the structural failure
// signal decides classification: an extFailed state without a crash snapshot
// never reached a running program (package download/install, missing command
// or fork/exec failure) and must not be a version fault; a state carrying the
// existing crash classification is the confirmed version fault.
func TestSilent1210ExtFailedProcClassification(t *testing.T) {
	// A download/install failure ends before the program starts: no snapshot.
	download := extProcState{State: extFailed, Error: "install: bin/lark-bot-darwin-arm64: download: context deadline exceeded"}
	if download.LastCrash != nil {
		t.Fatal("fixture assumption: install failure has no crash snapshot")
	}
	if errors.Is(extProcFailedHealthError(download), errExtVersionFault) {
		t.Fatal("download/install failure must not be classified as a version fault")
	}
	missingBin := extProcState{State: extFailed, Error: "start: fork/exec bin/missing: no such file or directory"}
	if errors.Is(extProcFailedHealthError(missingBin), errExtVersionFault) {
		t.Fatal("fork/exec failure must not be classified as a version fault")
	}
	// A launched program that exits is recorded with a crash snapshot.
	crash := extProcState{State: extFailed, Error: "exit status 1", LastCrash: &extCrashRef{}}
	crashErr := extProcFailedHealthError(crash)
	if !errors.Is(crashErr, errExtVersionFault) {
		t.Fatal("a launched program crash must be classified as a version fault")
	}
	if want := "新版本启动失败：exit status 1"; crashErr.Error() != want {
		t.Fatalf("fault error text changed: got %q want %q", crashErr.Error(), want)
	}
	installErr := extProcFailedHealthError(download)
	if want := "新版本启动失败：install: bin/lark-bot-darwin-arm64: download: context deadline exceeded"; installErr.Error() != want {
		t.Fatalf("install error text changed: got %q want %q", installErr.Error(), want)
	}
}

// TestSilent1210ExtRollbackBlockGate is the decision matrix for blocking.
func TestSilent1210ExtRollbackBlockGate(t *testing.T) {
	fault := extProcFailedHealthError(extProcState{State: extFailed, Error: "exit status 1", LastCrash: &extCrashRef{}})
	installTimeout := extProcFailedHealthError(extProcState{State: extFailed, Error: "install: bin/x: download: context deadline exceeded"})
	timeout := errExtStartTimeout
	disconnect := errors.New("新版本在稳定观察期内退出或断连")
	statusRPC := errors.New("新版本状态检查失败：dial tcp: i/o timeout")
	cfgErr := errors.New("configure failed")
	waitErr := errors.New("previous version unhealthy")
	cases := []struct {
		name                 string
		health, cfg, waitErr error
		wantBlock            bool
	}{
		{"confirmed fault and healthy rollback", fault, nil, nil, true},
		{"confirmed fault but configure failed", fault, cfgErr, nil, false},
		{"confirmed fault but health wait failed", fault, nil, waitErr, false},
		{"download timeout with healthy rollback", installTimeout, nil, nil, false},
		{"start timeout with healthy rollback", timeout, nil, nil, false},
		{"stable disconnect with healthy rollback", disconnect, nil, nil, false},
		{"status rpc failure with healthy rollback", statusRPC, nil, nil, false},
		{"deadline exceeded with healthy rollback", context.DeadlineExceeded, nil, nil, false},
		{"plain launch error with healthy rollback", errors.New("新版本启动失败：exit status 1"), nil, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := rollbackShouldBlockUpdate(tc.health, errors.Join(tc.cfg, tc.waitErr)); got != tc.wantBlock {
				t.Fatalf("rollbackShouldBlockUpdate = %v, want %v", got, tc.wantBlock)
			}
		})
	}
	t.Run("confirmed fault but package restore failed", func(t *testing.T) {
		if rollbackShouldBlockUpdate(fault, errors.New("restore failed")) {
			t.Fatal("a failed package restore must not block the new version")
		}
	})
}

// TestSilent1210ExtWaitHealthTimeoutReturnsSentinel exercises the real
// waitExtensionHealth timeout branch with a wanted manifest stuck in the
// starting state: it returns the shared errExtStartTimeout sentinel rather
// than a text-only error, so callers classify it structurally.
func TestSilent1210ExtWaitHealthTimeoutReturnsSentinel(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	h.updateStartWait = 80 * time.Millisecond
	h.updateStableWait = 20 * time.Millisecond
	h.updatePollWait = 5 * time.Millisecond
	want := fakeManifest("tool", "actions")
	h.mu.Lock()
	h.runs["tool"] = &extRun{h: h, man: want, proc: extProcState{State: extStarting}}
	h.mu.Unlock()
	err := h.waitExtensionHealth(context.Background(), "tool", want)
	if !errors.Is(err, errExtStartTimeout) {
		t.Fatalf("expected errExtStartTimeout, got %v", err)
	}
	if errors.Is(err, errExtVersionFault) {
		t.Fatal("a start timeout must not be a version fault")
	}
}
