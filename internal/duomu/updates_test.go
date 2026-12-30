package duomu

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/fstest"
	"time"
)

func TestOutdated(t *testing.T) {
	for _, c := range []struct {
		have, latest string
		want         bool
	}{
		{"v0.2.4", "v0.2.5", true},
		{"v0.2.10", "v0.2.9", false},
		{"v0.3.0", "v0.2.9", false},
		{"v1.0.0", "v1.0.0", false},
		{"dev", "v0.2.5", false},
		{"", "v0.2.5", false},
		{"v0.2.4", "", false},
	} {
		if got := outdated(c.have, c.latest); got != c.want {
			t.Errorf("outdated(%q, %q) = %v", c.have, c.latest, got)
		}
	}
}

func TestSelfUpdateConcurrencyMutexAndTempCleanup(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "collie")
	oldScript := "#!/bin/sh\necho collie v0.2.41\n"
	if err := os.WriteFile(exe, []byte(oldScript), 0o755); err != nil {
		t.Fatal(err)
	}

	newTag := "v0.2.42"
	newScript := "#!/bin/sh\necho collie " + newTag + "\n"
	sum := sha256.Sum256([]byte(newScript))
	goodSum := hex.EncodeToString(sum[:])
	asset := "collie-" + runtime.GOOS + "-" + runtime.GOARCH

	var serveBadChecksum atomic.Bool
	inDownload := make(chan struct{})
	var signalOnce sync.Once
	releaseDownload := make(chan struct{})

	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			w.Header().Set("Location", ts.URL+"/releases/tag/"+newTag)
			w.WriteHeader(http.StatusFound)
		case "/releases/download/" + newTag + "/checksums.txt":
			cs := goodSum
			if serveBadChecksum.Load() {
				cs = strings.Repeat("0", 64)
			}
			fmt.Fprintf(w, "%s  %s\n", cs, asset)
		case "/releases/download/" + newTag + "/" + asset:
			signalOnce.Do(func() { close(inDownload) })
			<-releaseDownload
			w.Write([]byte(newScript))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)

	origVer, origURL, origExe, origExec := version, releaseRepoURL, executablePath, execUpdated
	restarted := make(chan string, 1)
	version = "v0.2.41"
	releaseRepoURL = ts.URL
	executablePath = func() (string, error) { return exe, nil }
	execUpdated = func(p string) {
		restarted <- p
	}
	t.Cleanup(func() {
		version, releaseRepoURL, executablePath, execUpdated = origVer, origURL, origExe, origExec
		// Ensure the package-level lock is clean after test completion.
		if !selfUpdateMu.TryLock() {
			selfUpdateMu.Unlock()
		} else {
			selfUpdateMu.Unlock()
		}
	})

	srv := &Server{}

	// 1) Failed update (bad checksum) cleans up .collie.new.* and unlocks selfUpdateMu.
	serveBadChecksum.Store(true)
	close(releaseDownload)
	recFail := httptest.NewRecorder()
	srv.selfUpdate(recFail, httptest.NewRequest("POST", "/api/update", nil))
	if recFail.Code != 502 {
		t.Fatalf("bad checksum status = %d, want 502: %s", recFail.Code, recFail.Body.String())
	}
	if leftovers, _ := filepath.Glob(filepath.Join(dir, ".collie.new.*")); len(leftovers) != 0 {
		t.Fatalf("temp files left after failed update: %v", leftovers)
	}
	gotOld, _ := os.ReadFile(exe)
	if string(gotOld) != oldScript {
		t.Fatalf("exe modified on failed update: %q", string(gotOld))
	}

	// 2) Concurrent calls: first blocks mid-download; parallel callers get 409 "升级已在进行中"
	// without racing or deleting the first caller's temp file.
	serveBadChecksum.Store(false)
	inDownload = make(chan struct{})
	signalOnce = sync.Once{}
	releaseDownload = make(chan struct{})

	var wg sync.WaitGroup
	recPrimary := httptest.NewRecorder()
	wg.Add(1)
	go func() {
		defer wg.Done()
		srv.selfUpdate(recPrimary, httptest.NewRequest("POST", "/api/update", nil))
	}()

	<-inDownload

	const contenders = 4
	contenderCodes := make([]int, contenders)
	contenderBodies := make([]string, contenders)
	var cwg sync.WaitGroup
	for i := range contenders {
		cwg.Add(1)
		go func(idx int) {
			defer cwg.Done()
			rec := httptest.NewRecorder()
			srv.selfUpdate(rec, httptest.NewRequest("POST", "/api/update", nil))
			contenderCodes[idx] = rec.Code
			contenderBodies[idx] = rec.Body.String()
		}(i)
	}
	cwg.Wait()

	for i := range contenders {
		if contenderCodes[i] != 409 || !strings.Contains(contenderBodies[i], "升级已在进行中") {
			t.Fatalf("contender %d: status=%d body=%s, want 409 with 升级已在进行中", i, contenderCodes[i], contenderBodies[i])
		}
	}

	// Release primary download; it must finish cleanly, atomically replace exe, and leave 0 temp files.
	close(releaseDownload)
	wg.Wait()

	if recPrimary.Code != 200 {
		t.Fatalf("primary update status = %d: %s", recPrimary.Code, recPrimary.Body.String())
	}
	var res map[string]any
	if err := json.Unmarshal(recPrimary.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res["ok"] != true || res["from"] != "v0.2.41" || res["version"] != newTag {
		t.Fatalf("unexpected update response: %+v", res)
	}
	if gotExe := <-restarted; gotExe != exe {
		t.Fatalf("execUpdated path = %q, want %q", gotExe, exe)
	}
	// While restarting is held (before syscall.Exec replaces process), duplicate calls still get 409.
	recDuringRestart := httptest.NewRecorder()
	srv.selfUpdate(recDuringRestart, httptest.NewRequest("POST", "/api/update", nil))
	if recDuringRestart.Code != 409 {
		t.Fatalf("call during restart window = %d, want 409", recDuringRestart.Code)
	}
	selfUpdateMu.Unlock()

	if leftovers, _ := filepath.Glob(filepath.Join(dir, ".collie.new.*")); len(leftovers) != 0 {
		t.Fatalf("temp files left after successful update: %v", leftovers)
	}
	if _, err := os.Stat(exe + ".new"); !os.IsNotExist(err) {
		t.Fatalf("legacy fixed exe+.new should never be created: %v", err)
	}
	gotNew, err := os.ReadFile(exe)
	if err != nil || string(gotNew) != newScript {
		t.Fatalf("updated binary content = %q, err = %v", string(gotNew), err)
	}
	fi, err := os.Stat(exe)
	if err != nil || fi.Mode().Perm()&0o111 == 0 {
		t.Fatalf("updated binary mode = %v, want executable", fi.Mode())
	}
}

// The collie an update execs into reaps the children the old one left: here
// a sleep that ends after the exec.
func TestReapInherited(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestReapHelper$")
	cmd.Env = append(os.Environ(), "COLLIE_REAP_HELPER=exec")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if !strings.Contains(string(out), "reaped") {
		t.Fatalf("helper: %s", out)
	}
}

func TestReapHelper(t *testing.T) {
	switch os.Getenv("COLLIE_REAP_HELPER") {
	case "exec": // the old collie: a child, then the update's exec
		child := exec.Command("sleep", "0.3")
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		os.Setenv("COLLIE_REAP_HELPER", "updated")
		env := append(os.Environ(), "COLLIE_REAP_CHILD="+strconv.Itoa(child.Process.Pid), updatedEnv+"=1")
		t.Fatal(syscall.Exec(os.Args[0], os.Args, env))
	case "updated":
		if os.Getenv(updatedEnv) == "" {
			t.Fatal("no update mark")
		}
		reapInherited()
		if os.Getenv(updatedEnv) != "" {
			t.Fatal("the mark passes on to children")
		}
		time.Sleep(time.Second)
		stat, _ := exec.Command("ps", "-o", "stat=", "-p", os.Getenv("COLLIE_REAP_CHILD")).Output()
		if s := strings.TrimSpace(string(stat)); s != "" {
			t.Fatalf("the old child is %q", s)
		}
		fmt.Println("reaped")
	default:
		t.Skip("run by TestReapInherited")
	}
}

// "Update all" asks which computers to update: each one's id and whether it
// is behind, with a release out moments ago counted (?refresh=1).
func TestGetVersionListsMachines(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/releases/latest" {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, "/releases/tag/v0.2.42", http.StatusFound)
	}))
	defer ts.Close()
	origVer, origURL := version, releaseRepoURL
	latestRel.Lock()
	origTag, origChecked := latestRel.tag, latestRel.checked
	latestRel.checked = time.Time{}
	latestRel.Unlock()
	version, releaseRepoURL = "v0.2.41", ts.URL
	t.Cleanup(func() {
		version, releaseRepoURL = origVer, origURL
		latestRel.Lock()
		latestRel.tag, latestRel.checked = origTag, origChecked
		latestRel.Unlock()
	})
	t.Setenv("COLLIE_NO_AUTO_HERDR", "1")
	home := t.TempDir()
	s := &Server{home: home, herdr: newHerdr(filepath.Join(home, "missing.sock"), "hub", home)}
	s.herdr.mu.Lock()
	s.herdr.remote["a"] = &Machine{ID: "a", Name: "mac", Version: "v0.2.41", Online: true}
	s.herdr.remote["b"] = &Machine{ID: "b", Name: "box", Version: "v0.2.42", Online: true}
	s.herdr.remote["c"] = &Machine{ID: "c", Name: "off", Version: "v0.2.40"}
	s.herdr.mu.Unlock()

	w := httptest.NewRecorder()
	s.getVersion(w, httptest.NewRequest("GET", "/api/version?refresh=1", nil))
	var v struct {
		Latest   string           `json:"latest"`
		Outdated []string         `json:"outdated"`
		Machines []versionMachine `json:"machines"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.Latest != "v0.2.42" {
		t.Fatalf("latest %q: %s", v.Latest, w.Body)
	}
	got := map[string]versionMachine{}
	for _, m := range v.Machines {
		got[m.ID] = m
	}
	hub := got[""]
	if !hub.Local || !hub.Online || hub.Version != "v0.2.41" || !hub.Outdated {
		t.Errorf("hub: %+v", hub)
	}
	if !got["a"].Outdated || got["b"].Outdated || got["c"].Outdated || got["c"].Online {
		t.Errorf("machines: %+v", v.Machines)
	}
	if len(v.Outdated) != 2 {
		t.Errorf("outdated: %v", v.Outdated)
	}
}

func TestDefaultReleaseRepo(t *testing.T) {
	if repo != "TaoSama/duomu" {
		t.Fatalf("repo = %q, want TaoSama/duomu", repo)
	}
	if releaseRepoURL != "https://github.com/TaoSama/duomu" {
		t.Fatalf("releaseRepoURL = %q, want https://github.com/TaoSama/duomu", releaseRepoURL)
	}
}

func TestFetchLatestTagFollowsRepoRenameRedirect(t *testing.T) {
	hits := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		switch r.URL.Path {
		case "/TaoSama/collie/releases/latest":
			http.Redirect(w, r, "/TaoSama/duomu/releases/latest", http.StatusMovedPermanently)
		case "/TaoSama/duomu/releases/latest":
			http.Redirect(w, r, "/TaoSama/duomu/releases/tag/v2026.1208.14", http.StatusFound)
		default:
			t.Errorf("unexpected request to %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	origURL := releaseRepoURL
	releaseRepoURL = ts.URL + "/TaoSama/collie"
	t.Cleanup(func() { releaseRepoURL = origURL })

	if got := fetchLatestTag(); got != "v2026.1208.14" {
		t.Fatalf("fetchLatestTag() = %q, want v2026.1208.14", got)
	}
	if hits != 2 {
		t.Fatalf("expected 2 HEAD requests (repo redirect + latest redirect), got %d", hits)
	}
}

func TestRoutedSelfUpdatePreservesExplicitTagOverStaleCache(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "collie")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\necho collie v2026.1208.15\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	newTag := "v2026.1208.16"
	newScript := "#!/bin/sh\necho collie " + newTag + "\n"
	sum := sha256.Sum256([]byte(newScript))
	goodSum := hex.EncodeToString(sum[:])
	asset := "collie-" + runtime.GOOS + "-" + runtime.GOARCH

	var latestHits atomic.Int32
	var checksumRedirects, assetRedirects atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/TaoSama/collie/releases/latest":
			latestHits.Add(1)
			http.Error(w, "should not query latest when explicit tag is newer", http.StatusBadGateway)
		case "/TaoSama/collie/releases/download/" + newTag + "/checksums.txt":
			checksumRedirects.Add(1)
			http.Redirect(w, r, "/TaoSama/duomu/releases/download/"+newTag+"/checksums.txt", http.StatusMovedPermanently)
		case "/TaoSama/duomu/releases/download/" + newTag + "/checksums.txt":
			fmt.Fprintf(w, "%s  %s\n", goodSum, asset)
		case "/TaoSama/collie/releases/download/" + newTag + "/" + asset:
			assetRedirects.Add(1)
			http.Redirect(w, r, "/TaoSama/duomu/releases/download/"+newTag+"/"+asset, http.StatusMovedPermanently)
		case "/TaoSama/duomu/releases/download/" + newTag + "/" + asset:
			w.Write([]byte(newScript))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)

	origVer, origURL, origExe, origExec := version, releaseRepoURL, executablePath, execUpdated
	latestRel.Lock()
	origTag, origChecked, origBusy := latestRel.tag, latestRel.checked, latestRel.busy
	latestRel.tag, latestRel.checked, latestRel.busy = "v2026.1208.15", time.Now(), true
	latestRel.Unlock()
	restarted := make(chan string, 1)
	version = "v2026.1208.15"
	releaseRepoURL = ts.URL + "/TaoSama/collie"
	executablePath = func() (string, error) { return exe, nil }
	execUpdated = func(p string) { restarted <- p }
	t.Cleanup(func() {
		version, releaseRepoURL, executablePath, execUpdated = origVer, origURL, origExe, origExec
		latestRel.Lock()
		latestRel.tag, latestRel.checked, latestRel.busy = origTag, origChecked, origBusy
		latestRel.Unlock()
		if !selfUpdateMu.TryLock() {
			selfUpdateMu.Unlock()
		} else {
			selfUpdateMu.Unlock()
		}
	})

	h := (&Server{
		token: "test-tok",
		auths: &Auth{master: "test-tok"},
		web:   fstest.MapFS{"index.html": {Data: []byte("ok")}},
	}).Routes()
	req := httptest.NewRequest(http.MethodPost, "/api/update?tag="+newTag, nil)
	req.Header.Set("Authorization", "Bearer test-tok")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/update?tag=%s status = %d, want 200: %s", newTag, rec.Code, rec.Body.String())
	}
	var res map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res["ok"] != true || res["from"] != "v2026.1208.15" || res["version"] != newTag {
		t.Fatalf("unexpected response: %+v", res)
	}
	if latestHits.Load() != 0 {
		t.Fatalf("explicit tag fell back to /releases/latest (%d hits)", latestHits.Load())
	}
	if checksumRedirects.Load() != 1 || assetRedirects.Load() != 1 {
		t.Fatalf("expected 301 redirect downloads for checksums (%d) and asset (%d)", checksumRedirects.Load(), assetRedirects.Load())
	}
	if gotExe := <-restarted; gotExe != exe {
		t.Fatalf("execUpdated path = %q, want %q", gotExe, exe)
	}
	gotNew, err := os.ReadFile(exe)
	if err != nil || string(gotNew) != newScript {
		t.Fatalf("updated binary = %q, err = %v", gotNew, err)
	}
}

func TestRoutedUpdateTagInjection(t *testing.T) {
	latestRel.Lock()
	origTag, origChecked, origBusy := latestRel.tag, latestRel.checked, latestRel.busy
	latestRel.tag, latestRel.checked, latestRel.busy = "v2026.1208.15", time.Now(), true
	latestRel.Unlock()
	t.Cleanup(func() {
		latestRel.Lock()
		latestRel.tag, latestRel.checked, latestRel.busy = origTag, origChecked, origBusy
		latestRel.Unlock()
	})

	for _, tc := range []struct {
		name  string
		query string
		want  string
	}{
		{name: "explicit tag preserved", query: "?tag=v2026.1208.16", want: "v2026.1208.16"},
		{name: "missing tag uses cache", query: "", want: "v2026.1208.15"},
		{name: "blank tag uses cache", query: "?tag=%20", want: "v2026.1208.15"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			h := (&Server{}).routed(func(w http.ResponseWriter, r *http.Request) {
				got = r.URL.Query().Get("tag")
				w.WriteHeader(http.StatusOK)
			})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/update"+tc.query, nil))
			if got != tc.want {
				t.Fatalf("tag = %q, want %q", got, tc.want)
			}
		})
	}
}

// Staging downloads and verifies a release while the old version keeps
// running; the update that follows only renames it and restarts.
func TestStagedUpdateSwitchesWithoutDownloadingAgain(t *testing.T) {
	const oldTag, newTag = "v2026.1208.15", "v2026.1208.16"
	t.Setenv("DUOMU_HOME", t.TempDir())
	dir := t.TempDir()
	exe := filepath.Join(dir, "duomu")
	script := func(tag string) string { return "#!/bin/sh\necho duomu " + tag + "\n" }
	if err := os.WriteFile(exe, []byte(script(oldTag)), 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(script(newTag)))
	asset := "duomu-" + runtime.GOOS + "-" + runtime.GOARCH
	var downloads atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/download/" + newTag + "/checksums.txt":
			fmt.Fprintf(w, "%s  %s\n", hex.EncodeToString(sum[:]), asset)
		case "/releases/download/" + newTag + "/" + asset:
			downloads.Add(1)
			w.Write([]byte(script(newTag)))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)

	origVer, origURL, origExe, origExec := version, releaseRepoURL, executablePath, execUpdated
	restarted := make(chan string, 1)
	version, releaseRepoURL = oldTag, ts.URL
	executablePath = func() (string, error) { return exe, nil }
	execUpdated = func(p string) { restarted <- p }
	t.Cleanup(func() {
		version, releaseRepoURL, executablePath, execUpdated = origVer, origURL, origExe, origExec
		stagedRelease = verifiedRelease{}
	})
	srv := &Server{}
	stage := func(tag string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		srv.stageUpdate(rec, httptest.NewRequest("POST", stageUpdatePath+"?tag="+tag, nil))
		return rec
	}
	update := func() {
		t.Helper()
		rec := httptest.NewRecorder()
		srv.selfUpdate(rec, httptest.NewRequest("POST", "/api/update?tag="+newTag, nil))
		if rec.Code != 200 {
			t.Fatalf("update = %d: %s", rec.Code, rec.Body)
		}
		if got := <-restarted; got != exe {
			t.Fatalf("restarted %q, want %q", got, exe)
		}
		selfUpdateMu.Unlock() // held until the process is replaced
		if got, err := os.ReadFile(exe); err != nil || string(got) != script(newTag) {
			t.Fatalf("installed %q, err = %v", got, err)
		}
	}

	leftover := filepath.Join(dir, stagedReleasePrefix+"1")
	if err := os.WriteFile(leftover, []byte("from a killed process"), 0o755); err != nil {
		t.Fatal(err)
	}
	for range 2 { // a repeated request reuses the file
		if rec := stage(newTag); rec.Code != 200 {
			t.Fatalf("stage = %d: %s", rec.Code, rec.Body)
		}
	}
	if got, err := os.ReadFile(exe); err != nil || string(got) != script(oldTag) || len(restarted) != 0 {
		t.Fatalf("staging touched the running version: %q, err = %v", got, err)
	}
	if staged, _ := filepath.Glob(filepath.Join(dir, stagedReleasePrefix+"*")); len(staged) != 1 || staged[0] == leftover {
		t.Fatalf("staged files = %v", staged)
	}
	update()
	if n := downloads.Load(); n != 1 {
		t.Fatalf("downloads = %d, want 1", n)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".duomu.*")); len(left) != 0 {
		t.Fatalf("files left behind: %v", left)
	}

	// A staged file that changed on disk is never installed.
	if err := os.WriteFile(exe, []byte(script(oldTag)), 0o755); err != nil {
		t.Fatal(err)
	}
	if rec := stage(newTag); rec.Code != 200 {
		t.Fatalf("stage = %d: %s", rec.Code, rec.Body)
	}
	if err := os.WriteFile(stagedRelease.path, []byte("tampered"), 0o755); err != nil {
		t.Fatal(err)
	}
	update()
	if n := downloads.Load(); n != 3 {
		t.Fatalf("downloads = %d, want 3", n)
	}

	for tag, want := range map[string]int{"": 400, "latest": 400, oldTag: 200, "v2026.1208.17": 502} {
		if rec := stage(tag); rec.Code != want {
			t.Fatalf("stage %q = %d, want %d: %s", tag, rec.Code, want, rec.Body)
		}
	}
}

// A standby hub refuses business writes but can update its own program. It must
// not reach for another computer, which belongs to the primary.
func TestStandbyUpdatesOnlyItself(t *testing.T) {
	reached := ""
	s := &Server{ha: &haManager{role: "standby"}}
	h := s.haLeaseGate(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { reached = r.URL.Path }))
	for target, want := range map[string]string{
		"/api/update?tag=v2026.1208.16":              "/api/update",
		stageUpdatePath + "?tag=v2026.1208.16":       stageUpdatePath,
		"/api/update?tag=v2026.1208.16&machine=node": "",
		"/api/super/say":                             "",
	} {
		reached = ""
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("POST", target, nil))
		if reached != want || (want == "" && rec.Code != http.StatusServiceUnavailable) {
			t.Fatalf("%s reached %q with %d, want %q", target, reached, rec.Code, want)
		}
	}
}

// R2 scope check: selfUpdate respects r.Context() just like main, so a client
// disconnect / 90s browser abort stops downloading promptly, unlocks selfUpdateMu,
// and releases haWriteMu without blocking planned failover or writes.
func TestSelfUpdateCancelsOnClientDisconnect(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "duomu")
	oldTag := "v2026.1230.1"
	newTag := "v2026.1230.2"
	oldScript := "#!/bin/sh\necho duomu " + oldTag + "\n"
	if err := os.WriteFile(exe, []byte(oldScript), 0o755); err != nil {
		t.Fatal(err)
	}
	newScript := "#!/bin/sh\necho duomu " + newTag + "\n"
	sum := sha256.Sum256([]byte(newScript))
	goodSum := hex.EncodeToString(sum[:])
	asset := "duomu-" + runtime.GOOS + "-" + runtime.GOARCH

	inDownload := make(chan struct{})
	releaseDownload := make(chan struct{})
	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/download/" + newTag + "/checksums.txt":
			fmt.Fprintf(w, "%s  %s\n", goodSum, asset)
		case "/releases/download/" + newTag + "/" + asset:
			close(inDownload)
			select {
			case <-releaseDownload:
			case <-r.Context().Done():
				return
			}
			w.Write([]byte(newScript))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)

	srv, _, _, _ := newUpgradeProgressTestServer(t, oldTag)
	origURL, origExe, origExec := releaseRepoURL, executablePath, execUpdated
	restarted := make(chan string, 1)
	releaseRepoURL = ts.URL
	executablePath = func() (string, error) { return exe, nil }
	execUpdated = func(p string) { restarted <- p }
	t.Cleanup(func() {
		select {
		case <-releaseDownload:
		default:
			close(releaseDownload)
		}
		releaseRepoURL, executablePath, execUpdated = origURL, origExe, origExec
		if !selfUpdateMu.TryLock() {
			selfUpdateMu.Unlock()
		} else {
			selfUpdateMu.Unlock()
		}
	})

	reqCtx, cancelReq := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodPost, "/api/update?run=web-slow-1&tag="+newTag, nil).WithContext(reqCtx)
	rec := httptest.NewRecorder()
	gated := srv.haLeaseGate(http.HandlerFunc(srv.selfUpdate))

	done := make(chan struct{})
	go func() {
		defer close(done)
		gated.ServeHTTP(rec, req)
	}()

	<-inDownload
	cancelReq()

	// Must abort while the download is still held (not block haWriteMu / planned failover for 5-6m).
	waitClosed(t, done, "selfUpdate to end after the client disconnected, releasing haWriteMu and selfUpdateMu")

	// haWriteMu write lock (used by planned failover) must be immediately acquirable.
	locked := make(chan struct{})
	go func() {
		srv.haWriteMu.Lock()
		srv.haWriteMu.Unlock()
		close(locked)
	}()
	waitClosed(t, locked, "haWriteMu after the client disconnected")

	if rec.Code != 502 {
		t.Fatalf("aborted selfUpdate code = %d, want 502: %s", rec.Code, rec.Body.String())
	}
	select {
	case gotExe := <-restarted:
		t.Fatalf("aborted selfUpdate must not install or restart (got %q)", gotExe)
	default:
	}
	gotBin, err := os.ReadFile(exe)
	if err != nil || string(gotBin) != oldScript {
		t.Fatalf("binary modified after aborted download: %q (err=%v)", string(gotBin), err)
	}

	// Part B (P1-3): Hub forward to a remote node's selfUpdate; cancelling the
	// client request cancels the node's download too (no silent install/restart).
	inNodeDl := make(chan struct{})
	releaseNodeDl := make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseNodeDl) })
	var relTs *httptest.Server
	relTs = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/download/" + newTag + "/checksums.txt":
			fmt.Fprintf(w, "%s  %s\n", goodSum, asset)
		case "/releases/download/" + newTag + "/" + asset:
			close(inNodeDl)
			select {
			case <-releaseNodeDl:
			case <-r.Context().Done():
				return
			}
			w.Write([]byte(newScript))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(relTs.Close)
	releaseRepoURL = relTs.URL

	nodeSrvObj, nodeCanceled, nodeDone := &Server{node: true}, make(chan struct{}), make(chan struct{})
	nodeHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(nodeDone)
		context.AfterFunc(r.Context(), func() { close(nodeCanceled) })
		nodeSrvObj.selfUpdate(w, r)
	}))
	t.Cleanup(nodeHTTP.Close)
	t.Cleanup(release) // before both servers close: they wait for their handlers

	hubSrv, _, _, ms := newUpgradeProgressTestServer(t, oldTag)
	ms["node-a"].client = &http.Client{Transport: httpForwardTransport(nodeHTTP.URL)}

	fwdCtx, cancelFwd := context.WithCancel(context.Background())
	fwdDone := make(chan struct{})
	go func() {
		defer close(fwdDone)
		hubSrv.forward(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/update?machine=node-a&tag="+newTag, nil).WithContext(fwdCtx), "node-a", "/api/update", nil, nil)
	}()

	<-inNodeDl
	cancelFwd()
	waitClosed(t, fwdDone, "the forwarded update to end after the client canceled")
	// The cancel reaches the node over two connections. Until it does, a finished
	// download is installed. From then on it must not be, even if all of it arrives.
	waitClosed(t, nodeCanceled, "the cancel to reach the node")
	release()
	waitClosed(t, nodeDone, "the node's update to end")
	select {
	case gotExe := <-restarted:
		t.Fatalf("cancelled forwarded node selfUpdate still restarted (%q)", gotExe)
	default:
	}
	if gotBin2, err := os.ReadFile(exe); err != nil || string(gotBin2) != oldScript {
		t.Fatalf("forwarded node modified binary after cancel: %q (err=%v)", string(gotBin2), err)
	}
}

// waitClosed waits for something that has to happen by itself. The limit only
// ends a test in which it never does.
func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("gave up waiting for %s", what)
	}
}
