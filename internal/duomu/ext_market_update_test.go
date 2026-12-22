package duomu

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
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

type extUpdateFixture struct {
	h             *extHost
	dir           string
	version       string
	bad           bool
	downloadError bool
	mu            sync.Mutex
	tarballs      int
}

func newExtUpdateFixture(t *testing.T) *extUpdateFixture {
	t.Helper()
	_, h, dir := newExtTestHub(t)
	f := &extUpdateFixture{h: h, dir: dir, version: "1.0.0"}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		version, bad, downloadError := f.version, f.bad, f.downloadError
		f.mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/commits/HEAD"):
			w.Header().Set("ETag", `"`+version+`"`)
			fmt.Fprint(w, "commit-"+version)
		case strings.HasSuffix(r.URL.Path, "/contents/collie-marketplace.json"):
			fmt.Fprintf(w, `{"name":"test market","extensions":[{"id":"tool","path":"exts/tool","version":%q}]}`, version)
		case strings.HasSuffix(r.URL.Path, "/tarball/commit-"+version):
			f.mu.Lock()
			f.tarballs++
			f.mu.Unlock()
			if downloadError {
				http.NotFound(w, r)
				return
			}
			manifest := fmt.Sprintf(`{"manifest_version":1,"id":"tool","name":"工具","version":%q,"description":"d",
			  "engines":{"collie_protocol":1},"runtime":{"command":"bin/run"},
			  "contributes":{"connector":{"id":"tool","capabilities":["status","actions"],"actions":[{"name":"echo","description":"e","readonly":true,"params":{"text":{"type":"string"}}}]},"channel":{"format":"markdown"}},
			  "configuration":{"type":"object","properties":{"mode":{"type":"string","default":"actions"}}}}`, version)
			script := "#!/bin/sh\nexec " + self + " ext-fake \"$@\"\n"
			if bad {
				script = "#!/bin/sh\nexit 1\n"
			}
			data := buildUpdateTarball(t, map[string]string{
				"exts/tool/collie-extension.json": manifest,
				"exts/tool/bin/run":               script,
			})
			w.Write(data)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	old := marketAPI
	marketAPI = server.URL
	t.Cleanup(func() { marketAPI = old })
	h.updateStartWait = 2 * time.Second
	h.updateStableWait = 20 * time.Millisecond
	h.updatePollWait = 5 * time.Millisecond
	if _, err := h.addMarket(context.Background(), "owner/repo", "", "tok", ""); err != nil {
		t.Fatal(err)
	}
	return f
}

func buildUpdateTarball(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		mode := int64(0o644)
		if strings.HasSuffix(name, "/run") {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{Name: "owner-repo-commit/" + name, Mode: mode, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func (f *extUpdateFixture) set(version string, bad bool) {
	f.mu.Lock()
	f.version, f.bad = version, bad
	f.mu.Unlock()
}

func (f *extUpdateFixture) failDownloads() {
	f.mu.Lock()
	f.downloadError = true
	f.mu.Unlock()
}

func (f *extUpdateFixture) tarballRequests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tarballs
}

func (f *extUpdateFixture) installRunning(t *testing.T) {
	t.Helper()
	if _, err := f.h.installFromMarket(context.Background(), "owner/repo", "tool"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.configure("tool", func(x *ExtSetting) { x.Config = map[string]any{"mode": "actions", "custom": "keep-me"} }); err != nil {
		t.Fatal(err)
	}
	startExt(t, f.h, "tool")
}

func TestExtMarketUpgradeSuccessPreservesState(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	f := newExtUpdateFixture(t)
	f.installRunning(t)
	dataFile := filepath.Join(f.dir, "ext", "tool", "data", "state.json")
	if err := os.WriteFile(dataFile, []byte(`{"login":"preserved"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(f.dir, "market", "pkgs", "tool", "0.9.0")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	before := f.h.setting("tool")
	f.set("1.1.0", false)
	result, manifest, err := f.h.updateExtension(context.Background(), "owner/repo", "tool", extUpdateOptions{trigger: extUpdateTriggerManual, refresh: true})
	if err != nil || result.Status != extUpdateStatusOK || manifest.Version != "1.1.0" {
		t.Fatalf("upgrade: %+v %+v %v", result, manifest, err)
	}
	if got := f.h.manifest("tool").Version; got != "1.1.0" {
		t.Fatalf("catalog version %s", got)
	}
	after := f.h.setting("tool")
	if !sameJSON(before.Config, after.Config) || before.BindingEpoch != after.BindingEpoch || !before.EnabledAt.Equal(after.EnabledAt) {
		t.Fatalf("settings changed: before %+v after %+v", before, after)
	}
	if b, err := os.ReadFile(dataFile); err != nil || string(b) != `{"login":"preserved"}` {
		t.Fatalf("data changed: %q %v", b, err)
	}
	for _, version := range []string{"1.0.0", "1.1.0"} {
		if _, err := os.Stat(filepath.Join(f.dir, "market", "pkgs", "tool", version)); err != nil {
			t.Fatalf("kept %s: %v", version, err)
		}
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale package survived: %v", err)
	}
	if run := f.h.run("tool"); run == nil || !run.running() {
		t.Fatal("updated extension is not running")
	}
	if records := f.h.recentUpdateRecords(); len(records) == 0 || records[0].Status != extUpdateStatusOK || records[0].To != "1.1.0" {
		t.Fatalf("update log: %+v", records)
	}
}

func TestExtMarketUpgradeFailureRollsBackAndBlocks(t *testing.T) {
	f := newExtUpdateFixture(t)
	f.installRunning(t)
	f.set("1.1.0", true)
	result, _, err := f.h.updateExtension(context.Background(), "owner/repo", "tool", extUpdateOptions{trigger: extUpdateTriggerAuto, refresh: true})
	if err == nil || result.Status != extUpdateStatusRolledBack || !result.RolledBack {
		t.Fatalf("rollback result: %+v %v", result, err)
	}
	if got := f.h.manifest("tool").Version; got != "1.0.0" {
		t.Fatalf("catalog did not roll back: %s", got)
	}
	if !f.h.updateBlocked("tool", "1.1.0") {
		t.Fatal("failed version was not isolated")
	}
	if _, err := os.Stat(filepath.Join(f.dir, "market", "pkgs", "tool", "1.1.0")); !os.IsNotExist(err) {
		t.Fatalf("failed package would be reloaded after restart: %v", err)
	}
	if run := f.h.run("tool"); run == nil || !run.running() {
		t.Fatal("previous version was not restored")
	}
	requests := f.tarballRequests()
	f.h.autoUpdateSweep(context.Background(), false)
	if got := f.tarballRequests(); got != requests {
		t.Fatalf("blocked version was retried: %d -> %d", requests, got)
	}

	f.set("1.1.0", false)
	retry, _, err := f.h.updateExtension(context.Background(), "owner/repo", "tool", extUpdateOptions{trigger: extUpdateTriggerManual, retry: true, refresh: true})
	if err != nil || retry.Status != extUpdateStatusOK || f.h.updateBlocked("tool", "1.1.0") {
		t.Fatalf("manual retry did not clear isolation: %+v %v", retry, err)
	}
}

func TestExtMarketStartupIgnoresPendingAndStagingPackages(t *testing.T) {
	f := newExtUpdateFixture(t)
	if _, err := f.h.installFromMarket(context.Background(), "owner/repo", "tool"); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(f.dir, "market", "pkgs", "tool")
	raw, err := os.ReadFile(filepath.Join(base, "1.0.0", "collie-extension.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	writePackage := func(name, version string, pending bool) {
		t.Helper()
		dir := filepath.Join(base, name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		manifest["version"] = version
		body, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "collie-extension.json"), body, 0o600); err != nil {
			t.Fatal(err)
		}
		ref := marketPackageMeta{ExtMarketRef: ExtMarketRef{Repo: "owner/repo", Commit: "commit-" + version, Files: map[string]string{}}, Pending: pending}
		if err := writePrivate(filepath.Join(dir, ".market.json"), &ref); err != nil {
			t.Fatal(err)
		}
	}
	writePackage("1.1.0", "1.1.0", true)
	writePackage(".install-interrupted", "9.0.0", false)
	f.h.loadMarketInstalled()
	if got := f.h.manifest("tool").Version; got != "1.0.0" {
		t.Fatalf("startup selected an unverified package: %s", got)
	}

	manifest["name"] = "pending-new"
	writePackage("1.0.0", "1.0.0", true)
	manifest["name"] = "healthy-old"
	writePackage(".rollback-old", "1.0.0", false)
	f.h.mu.Lock()
	delete(f.h.cat, "tool")
	f.h.mu.Unlock()
	f.h.loadMarketInstalled()
	if got := f.h.manifest("tool").Name; got != "healthy-old" {
		t.Fatalf("same-version rollback was not used as fallback: %s", got)
	}

	manifest["name"] = "committed-new"
	writePackage("1.0.0", "1.0.0", false)
	f.h.mu.Lock()
	delete(f.h.cat, "tool")
	f.h.mu.Unlock()
	f.h.loadMarketInstalled()
	if got := f.h.manifest("tool").Name; got != "committed-new" {
		t.Fatalf("rollback replaced a committed package: %s", got)
	}
}

func TestExtUpgradePreservesLarkBotBinding(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	m := fakeManifest(larkBotID, "actions")
	m.Version = "1.0.0"
	m.Runtime.Feature = "declarative-test"
	h.mu.Lock()
	h.cat[larkBotID] = m
	h.mu.Unlock()
	enabledAt := time.Now().Add(-time.Hour).Truncate(time.Second)
	h.mu.Lock()
	h.sets[larkBotID] = ExtSetting{ID: larkBotID, Enabled: true, Machine: "node-1", Chosen: true, BindingEpoch: 7, EnabledAt: enabledAt, Config: map[string]any{"custom": "same"}}
	h.mu.Unlock()
	next := fakeManifest(larkBotID, "actions")
	next.Version = "1.1.0"
	next.Runtime.Feature = "declarative-test"
	next.Contributes.Connector.Capabilities = append(next.Contributes.Connector.Capabilities, capInboxItems)
	got, err := h.configureForUpgrade(larkBotID, next)
	if err != nil {
		t.Fatal(err)
	}
	if got.BindingEpoch != 7 || !got.EnabledAt.Equal(enabledAt) || got.Machine != "node-1" || !got.Chosen || !sameJSON(got.Config, map[string]any{"custom": "same"}) {
		t.Fatalf("binding or config changed: %+v", got)
	}
}

func TestExtUpdateBusySignals(t *testing.T) {
	t.Run("sending", func(t *testing.T) {
		_, h, _ := newExtTestHub(t)
		out := &OutboxItem{Ref: "send-1", Conv: "tool:c1", State: outPending, At: time.Now()}
		if err := h.store.putOut(out); err != nil {
			t.Fatal(err)
		}
		h.sending.Store(out.Ref, struct{}{})
		if busy, reason := h.isExtensionBusy("tool"); !busy || !strings.Contains(reason, "发送") {
			t.Fatalf("sending was not avoided: %v %q", busy, reason)
		}
	})
	t.Run("archive", func(t *testing.T) {
		_, h, _ := newExtTestHub(t)
		r := &extRun{h: h, man: fakeManifest("tool", "archive")}
		r.pulling.Lock()
		h.mu.Lock()
		h.runs["tool"] = r
		h.mu.Unlock()
		if busy, reason := h.isExtensionBusy("tool"); !busy || !strings.Contains(reason, "同步") {
			t.Fatalf("archive was not avoided: %v %q", busy, reason)
		}
		r.pulling.Unlock()
	})
	t.Run("login", func(t *testing.T) {
		_, h, _ := newExtTestHub(t)
		h.logins.Store("tool/bot-1", struct{}{})
		if !h.extensionLoginBusy("tool") {
			t.Fatal("active login was not detected")
		}
	})
	t.Run("recent activity", func(t *testing.T) {
		_, h, _ := newExtTestHub(t)
		h.rememberActivity("tool")
		if busy, _ := h.isExtensionBusy("tool"); !busy {
			t.Fatal("recent activity was not detected")
		}
	})
}

func TestExtUpdateSettingsDefaultsAndPerExtensionPause(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	if got := h.autoUpdateSettings(); !got.Enabled || got.IntervalMinutes != 30 {
		t.Fatalf("defaults: %+v", got)
	}
	if err := h.setAutoUpdateEnabled(false); err != nil {
		t.Fatal(err)
	}
	if got := h.autoUpdateSettings(); got.Enabled {
		t.Fatal("global pause was not persisted")
	}
	if _, err := h.configure("fake", func(x *ExtSetting) { x.AutoUpdate = "off" }); err != nil {
		t.Fatal(err)
	}
	if got := h.setting("fake").AutoUpdate; got != "off" {
		t.Fatalf("per-extension pause: %q", got)
	}
}
