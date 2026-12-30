package duomu

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"

	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The hub looks up the latest release now and then, so the devices page can
// say which computers run an older Duomu. The release page's redirect
// (…/releases/latest → …/tag/vX.Y.Z) needs no API token or rate limit.

const repo = "TaoSama/duomu"

var (
	selfUpdateMu   sync.Mutex
	releaseRepoURL = "https://github.com/" + repo
	executablePath = func() (string, error) {
		exe, err := os.Executable()
		if err == nil {
			exe, err = filepath.EvalSymlinks(exe)
		}
		return exe, err
	}
	execUpdated = func(exe string) {
		time.Sleep(800 * time.Millisecond)
		err := syscall.Exec(exe, os.Args, append(os.Environ(), updatedEnv+"=1"))
		log.Printf("restart after update: %v", err) // only reached if exec failed
		os.Exit(1)
	}
)

// updatedEnv marks a duomu an update exec'd into its old process.
const updatedEnv = "DUOMU_UPDATED"

// reapInherited waits for the children the duomu before an update left this
// process (sampling programs, herdr): nothing here knows them, so each would
// stay a zombie once it ends. Run first, while no child is this duomu's.
func reapInherited() {
	if duomuEnv("UPDATED") == "" {
		return
	}
	unsetDuomuEnv("UPDATED")
	ps, err := listProcs()
	if err != nil {
		log.Printf("children before update: %v", err)
		return
	}
	for pid, p := range ps {
		if p.ppid == os.Getpid() {
			go func() {
				// ECHILD: ps itself, already waited for
				if _, err := syscall.Wait4(pid, nil, 0, nil); err != nil && err != syscall.ECHILD {
					log.Printf("child %d before update: %v", pid, err)
				}
			}()
		}
	}
}

var latestRel struct {
	sync.Mutex
	once    sync.Once
	tag     string
	checked time.Time
	busy    bool
}

// latestVersion returns the newest release tag seen so far ("" until known).
// It checks every hour; soon asks for another check in the background when the
// last one is more than a few minutes old (the devices page, where updates are
// looked at).
func latestVersion(soon bool) string {
	latestRel.once.Do(func() {
		go func() {
			for {
				refreshLatest()
				time.Sleep(time.Hour)
			}
		}()
	})
	latestRel.Lock()
	defer latestRel.Unlock()
	if soon && !latestRel.busy && !latestRel.checked.IsZero() && time.Since(latestRel.checked) > 10*time.Minute {
		go refreshLatest()
	}
	return latestRel.tag
}

func cachedLatestVersion() string {
	latestRel.Lock()
	defer latestRel.Unlock()
	return strings.TrimSpace(latestRel.tag)
}

func refreshLatest() {
	latestRel.Lock()
	if latestRel.busy {
		latestRel.Unlock()
		return
	}
	latestRel.busy = true
	latestRel.Unlock()
	t := fetchLatestTag()
	latestRel.Lock()
	defer latestRel.Unlock()
	latestRel.busy, latestRel.checked = false, time.Now()
	if t != "" {
		latestRel.tag = t
	}
}

func fetchLatestTag() string {
	tag := ""
	c := &http.Client{
		Timeout: 20 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if i := strings.LastIndex(req.URL.Path, "/tag/"); i >= 0 {
				if t := req.URL.Path[i+5:]; parseVersion(t) != nil {
					tag = t
					return http.ErrUseLastResponse
				}
			}
			if len(via) >= 5 {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
	resp, err := c.Head(releaseRepoURL + "/releases/latest")
	if err != nil {
		return tag
	}
	resp.Body.Close()
	if tag != "" {
		return tag
	}
	loc := resp.Header.Get("Location")
	if i := strings.LastIndex(loc, "/tag/"); i >= 0 {
		if t := loc[i+5:]; parseVersion(t) != nil {
			return t
		}
	}
	return ""
}

// parseVersion reads "v1.2.3" (nil for "dev" and anything else).
func parseVersion(v string) []int {
	v, ok := strings.CutPrefix(v, "v")
	if !ok {
		return nil
	}
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return nil
	}
	out := make([]int, 3)
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil
		}
		out[i] = n
	}
	return out
}

// outdated: have is a release older than latest. Builds from source ("dev")
// and unknown versions (nodes from before v0.2.5 don't say) aren't judged.
func outdated(have, latest string) bool {
	a, b := parseVersion(have), parseVersion(latest)
	if a == nil || b == nil {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// versionMachine: a computer's collie, as "update all" needs it.
type versionMachine struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Version    string `json:"version,omitempty"`
	Local      bool   `json:"local"`
	Online     bool   `json:"online"`
	ConnState  string `json:"conn_state,omitempty"`
	ConnReason string `json:"conn_reason,omitempty"`
	IsRouter   bool   `json:"is_router,omitempty"`
	Outdated   bool   `json:"outdated"`
}

// getVersion: the latest release and which computers run an older one.
// ?refresh=1 asks GitHub first, so a release out minutes ago counts.
func (s *Server) getVersion(w http.ResponseWriter, r *http.Request) {
	// Not through refreshLatest: it skips a check while one is under way, and
	// this answer must have the newest tag. A check moments ago will do.
	latestRel.Lock()
	fresh := time.Since(latestRel.checked) < 30*time.Second
	latestRel.Unlock()
	if r.URL.Query().Get("refresh") == "1" && !fresh {
		if t := fetchLatestTag(); t != "" {
			latestRel.Lock()
			changed := latestRel.tag != t
			latestRel.tag, latestRel.checked = t, time.Now()
			latestRel.Unlock()
			if changed {
				s.onMachineUpgradeReconcile("")
			}
		}
	}
	latest := latestVersion(false)
	now := s.restartNow()
	upgradeSnap := s.upgradeSnapshot()
	routerMachine := ""
	if s.sup != nil {
		routerMachine = s.sup.routerOn()
	}
	old := []string{}
	machines := []versionMachine{}
	for _, m := range s.stateMachines(now) {
		online := m.Local || m.Online
		vm := versionMachine{
			ID:         m.ID,
			Name:       m.Name,
			Version:    m.Version,
			Local:      m.Local,
			Online:     online,
			ConnState:  m.ConnState,
			ConnReason: m.ConnReason,
			IsRouter:   m.ID == routerMachine,
		}
		if m.Local {
			vm.Version = version
		}
		if vm.Online && outdated(vm.Version, latest) {
			vm.Outdated = true
			old = append(old, m.Name)
		}
		machines = append(machines, vm)
	}
	resp := map[string]any{"version": version, "latest": latest, "outdated": old, "machines": machines}
	if upgradeSnap != nil {
		resp["upgrade"] = upgradeSnap
	}
	if s.ha != nil {
		if role := s.ha.Role(); role != "" && role != "primary" {
			resp["ha_role"] = role
		}
	}
	writeJSON(w, 200, resp)
}

// verifiedRelease is a checked binary waiting next to the running one, so an
// update only has to rename it and restart.
type verifiedRelease struct{ tag, path, sum string }

var stagedRelease verifiedRelease // guarded by selfUpdateMu

// stageUpdatePath is separate from /api/update so that a version without it
// answers 404 instead of updating right away.
const stageUpdatePath = "/api/update/stage"

const stagedReleasePrefix = ".duomu.staged."

// stageUpdate downloads and verifies ?tag= without switching to it. Every
// computer can prepare at the same time while the old version keeps running.
func (s *Server) stageUpdate(w http.ResponseWriter, r *http.Request) {
	if !selfUpdateMu.TryLock() {
		writeJSON(w, 409, map[string]any{"error": "升级已在进行中，请稍候"})
		return
	}
	defer selfUpdateMu.Unlock()
	tag := strings.TrimSpace(r.URL.Query().Get("tag"))
	if parseVersion(version) == nil || parseVersion(tag) == nil {
		writeJSON(w, 400, map[string]any{"error": "只有发布版可以预下载，且要指明目标版本"})
		return
	}
	if !outdated(version, tag) {
		writeJSON(w, 200, map[string]any{"ok": true, "version": version, "latest": true})
		return
	}
	if stagedRelease.tag == tag && fileSHA256(stagedRelease.path) == stagedRelease.sum {
		writeJSON(w, 200, map[string]any{"ok": true, "staged": tag})
		return
	}
	exe, err := executablePath()
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": "找不到自己的程序文件：" + err.Error()})
		return
	}
	dir := filepath.Dir(exe)
	// An earlier target, or one a previous process did not live to install.
	stale, _ := filepath.Glob(filepath.Join(dir, stagedReleasePrefix+"*")) // the pattern is constant
	for _, path := range stale {
		if err := os.Remove(path); err != nil {
			log.Printf("remove staged release: %v", err)
		}
	}
	stagedRelease = verifiedRelease{}
	path, sum, err := fetchRelease(r.Context(), tag, dir, stagedReleasePrefix+"*")
	if err != nil {
		writeJSON(w, 502, map[string]any{"error": "预下载失败：" + err.Error()})
		return
	}
	stagedRelease = verifiedRelease{tag, path, sum}
	writeJSON(w, 200, map[string]any{"ok": true, "staged": tag})
}

// installStaged moves the staged tag to exe. False means there is none, or it
// changed on disk since it was verified, and the release must be downloaded.
func installStaged(tag, exe string) bool {
	staged := stagedRelease
	if staged.tag != tag || filepath.Dir(staged.path) != filepath.Dir(exe) || fileSHA256(staged.path) != staged.sum {
		return false
	}
	if err := os.Rename(staged.path, exe); err != nil {
		log.Printf("install staged release: %v", err)
		return false
	}
	stagedRelease = verifiedRelease{}
	return true
}

// fileSHA256 is "" when the file can't be read, which never matches a digest.
func fileSHA256(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// updateFailedCode tells a caller that this computer kept its version, unlike a
// 502 from the hub, which may only mean that the answer was lost.
const updateFailedCode = "update_failed"

// selfUpdate replaces this computer's duomu with ?tag=, or the latest release, and
// restarts it in place (same process id, so launchd, systemd or nohup keep
// tracking it). herdr and the agents in it keep running meanwhile.
func (s *Server) selfUpdate(w http.ResponseWriter, r *http.Request) {
	if !selfUpdateMu.TryLock() {
		writeJSON(w, 409, map[string]any{"error": "升级已在进行中，请稍候"})
		return
	}
	restarting := false
	defer func() {
		if !restarting {
			selfUpdateMu.Unlock()
		}
	}()
	if parseVersion(version) == nil {
		writeJSON(w, 400, map[string]any{"error": "这台的 duomu 是从源码编译的（" + version + "），在源码里 git pull 后重新编译来更新"})
		return
	}
	// A named version is never replaced by another one.
	latest := strings.TrimSpace(r.URL.Query().Get("tag"))
	if latest == "" {
		latest = fetchLatestTag()
	} else if parseVersion(latest) == nil {
		writeJSON(w, 400, map[string]any{"error": "目标版本的写法不对：" + latest})
		return
	}
	if latest == "" {
		writeJSON(w, 502, map[string]any{"error": "查不到最新版本：这台电脑连不上 github.com？"})
		return
	}
	if !outdated(version, latest) {
		s.markMachineUpgradeAlreadyLatest("", version)
		writeJSON(w, 200, map[string]any{"ok": true, "version": version, "latest": true})
		return
	}
	s.beginMachineUpgradeForRun("", latest, strings.TrimSpace(r.URL.Query().Get("run")))
	exe, err := executablePath()
	if err != nil {
		msg := "找不到自己的程序文件：" + err.Error()
		s.failMachineUpgrade("", "", msg)
		writeJSON(w, 500, map[string]any{"error": msg})
		return
	}
	if !installStaged(latest, exe) {
		// Detach download from client disconnect / 90s browser abort / proxy 502 so
		// slow downloads finish and restart cleanly; still honor HA lease fencing.
		dlCtx, dlCancel := context.WithTimeout(context.WithoutCancel(r.Context()), upgradeDownloadTimeout)
		defer dlCancel()
		if s.ha != nil {
			if lease := s.ha.businessLease(); lease != nil {
				stop := context.AfterFunc(lease.ctx, dlCancel)
				defer stop()
			}
		}
		if err := downloadRelease(dlCtx, latest, exe); err != nil {
			msg := "更新失败：" + err.Error()
			s.failMachineUpgrade("", "", msg)
			writeJSON(w, 502, map[string]any{"error": msg, "code": updateFailedCode})
			return
		}
	}
	log.Printf("updated %s → %s; restarting", version, latest)
	s.markMachineUpgradeRestarting("", latest)
	writeJSON(w, 200, map[string]any{"ok": true, "from": version, "version": latest})
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	if s.node {
		s.notifyHubPlannedRestart(context.Background(), "upgrade")
	}
	s.beginRestart("upgrade")
	restarting = true
	go execUpdated(exe)
}

// downloadRelease puts release tag's binary for this platform at exe.
func downloadRelease(ctx context.Context, tag, exe string) error {
	path, _, err := fetchRelease(ctx, tag, filepath.Dir(exe), ".duomu.new.*")
	if err != nil {
		return err
	}
	if err := os.Rename(path, exe); err != nil {
		os.Remove(path)
		return err
	}
	return nil
}

// fetchRelease downloads release tag's binary for this platform into dir,
// checked against the release's checksums and by running it once. It returns
// the file and its SHA-256.
func fetchRelease(ctx context.Context, tag, dir, pattern string) (path, sum string, err error) {
	primary := "duomu-" + runtime.GOOS + "-" + runtime.GOARCH
	legacy := "collie-" + runtime.GOOS + "-" + runtime.GOARCH
	base := releaseRepoURL + "/releases/download/" + tag + "/"
	c := &http.Client{Timeout: 5 * time.Minute}
	get := func(name string) (*http.Response, error) {
		req, _ := http.NewRequestWithContext(ctx, "GET", base+name, nil)
		resp, err := c.Do(req)
		if err == nil && resp.StatusCode != 200 {
			resp.Body.Close()
			return nil, fmt.Errorf("下载 %s：%s", name, resp.Status)
		}
		return resp, err
	}
	resp, err := get("checksums.txt")
	if err != nil {
		return "", "", err
	}
	wantPrimary, wantLegacy := "", ""
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if f := strings.Fields(sc.Text()); len(f) == 2 {
			switch f[1] {
			case primary:
				wantPrimary = f[0]
			case legacy:
				wantLegacy = f[0]
			}
		}
	}
	resp.Body.Close()
	asset, want := primary, wantPrimary
	if want == "" && wantLegacy != "" {
		asset, want = legacy, wantLegacy
	}
	if want == "" {
		return "", "", fmt.Errorf("%s 没有 %s 的版本", tag, primary)
	}
	resp, err = get(asset)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", "", err
	}
	tmp := f.Name()
	defer func() {
		if tmp != "" {
			os.Remove(tmp)
		}
	}()
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), resp.Body)
	if cerr := f.Chmod(0o755); err == nil {
		err = cerr
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", "", err
	}
	if hex.EncodeToString(h.Sum(nil)) != want {
		return "", "", fmt.Errorf("下载的文件校验不对，再试一次")
	}
	out, rerr := exec.CommandContext(ctx, tmp, "version").Output()
	if rerr != nil || !strings.Contains(string(out), tag) {
		return "", "", fmt.Errorf("新版本在这台电脑上跑不起来：%v %s", rerr, strings.TrimSpace(string(out)))
	}
	path, tmp = tmp, ""
	return path, want, nil
}
