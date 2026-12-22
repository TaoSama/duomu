package duomu

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeMarketGitFixture(t *testing.T, f string, b []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f, b, mode); err != nil {
		t.Fatal(err)
	}
}

func gitFixtureCommand(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestExtMarketGitInstallUpdateRollback(t *testing.T) {
	ctx := t.Context()
	hub := testTunnelHub(t)
	_, host, _ := newExtTestHubOn(t, hub)
	host.updateStartWait = 3 * time.Second
	host.updateStableWait = 20 * time.Millisecond
	host.updatePollWait = 10 * time.Millisecond
	dir := t.TempDir()
	work, repos := filepath.Join(dir, "work"), filepath.Join(dir, "repos")
	repo := filepath.Join(repos, "market.git")
	gitFixtureCommand(t, dir, "init", "--bare", "--initial-branch=main", repo)
	gitFixtureCommand(t, dir, "init", "--initial-branch=main", work)

	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	cgiGit := &cgi.Handler{
		Path: git, Args: []string{"http-backend"},
		Env: []string{"GIT_PROJECT_ROOT=" + repos, "GIT_HTTP_EXPORT_ALL=1"},
	}
	gitServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "reader" || p != "test-password" {
			w.Header().Set("WWW-Authenticate", `Basic realm="Git fixture"`)
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		cgiGit.ServeHTTP(w, r)
	}))
	defer gitServer.Close()
	certPath := filepath.Join(dir, "cert.pem")
	writeMarketGitFixture(t, certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: gitServer.Certificate().Raw}), 0o600)
	conf := filepath.Join(dir, "config")
	t.Setenv("XDG_CONFIG_HOME", conf)
	writeMarketGitFixture(t, filepath.Join(conf, "git", "config"), []byte(fmt.Sprintf(
		"[http]\n sslCAInfo = %s\n[credential]\n helper =\n helper = \"!f() { echo username=reader; echo password=test-password; }; f\"\n", certPath)), 0o600)

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	publish := func(ver string, archive, broken bool) {
		t.Helper()
		manifest := fmt.Sprintf(`{"manifest_version":1,"id":"tool","name":"Tool","version":%q,"description":"fixture",
		  "engines":{"collie_protocol":1},"runtime":{"command":"bin/run"},"defaults":{"machine":"ask"},
		  "contributes":{"connector":{"id":"tool","capabilities":["status","usage_provider"]}},
		  "configuration":{"type":"object","properties":{"mode":{"type":"string","default":"example"}}}}`, ver)
		script := fmt.Sprintf("#!/bin/sh\nexec %q ext-fake \"$@\"\n", self)
		if broken {
			script = "#!/bin/sh\nexit 1\n"
		}
		entry := MarketEntry{ID: "tool", Version: ver, Path: "extensions/tool"}
		if archive {
			archiveDir := t.TempDir()
			writeMarketGitFixture(t, filepath.Join(archiveDir, extManifestFile), []byte(manifest), 0o600)
			writeMarketGitFixture(t, filepath.Join(archiveDir, "bin/run"), []byte(script), 0o700)
			gitFixtureCommand(t, archiveDir, "init")
			gitFixtureCommand(t, archiveDir, "add", ".")
			gitFixtureCommand(t, archiveDir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "-m", "package")
			bundle := filepath.Join(work, "package.tar.gz")
			gitFixtureCommand(t, archiveDir, "archive", "--format=tar.gz", "--output", bundle, "HEAD")
			b, err := os.ReadFile(bundle)
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(b)
			entry.Path, entry.Package = "", &MarketPackage{URL: "git:package.tar.gz", Size: int64(len(b)), SHA256: hex.EncodeToString(sum[:])}
		} else {
			writeMarketGitFixture(t, filepath.Join(work, entry.Path, extManifestFile), []byte(manifest), 0o600)
			writeMarketGitFixture(t, filepath.Join(work, entry.Path, "bin/run"), []byte(script), 0o700)
		}
		index := fmt.Sprintf(`{"name":"Git fixture","extensions":[{"id":"tool","version":%q,"path":%q`, ver, entry.Path)
		if entry.Package != nil {
			index += fmt.Sprintf(`,"package":{"url":%q,"sha256":%q,"size":%d}`, entry.Package.URL, entry.Package.SHA256, entry.Package.Size)
		}
		writeMarketGitFixture(t, filepath.Join(work, legacyMarketIndexFile), []byte(index+"}]}"), 0o600)
		gitFixtureCommand(t, work, "add", ".")
		gitFixtureCommand(t, work, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "-m", ver)
		gitFixtureCommand(t, work, "push", repo, "main")
	}
	publish("1.0.0", false, false)
	repoURL := gitServer.URL + "/market.git"

	if m, err := host.addMarket(ctx, repoURL, "", "", ""); err != nil || len(m.Index) != 1 {
		t.Fatalf("hub Git market = %+v, %v", m, err)
	}
	endpoint := httptest.NewServer(http.HandlerFunc(hub.nodeConnect))
	defer endpoint.Close()
	nodeCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	nodeHome := t.TempDir()
	go func() {
		done <- nodeSession(nodeCtx, nodeConfig{Hub: endpoint.URL, Token: tunnelTestToken}, "Git node", nodeHome, "", "", http.NotFoundHandler())
	}()
	defer func() { cancel(); <-done }()
	waitFor(t, "Git node attached", func() bool {
		m, err := hub.herdr.machine("test-node")
		return err == nil && m.marketGit != nil
	})
	if m, err := host.addMarket(ctx, repoURL, "main", "", "test-node"); err != nil || m.FetchMachine != "test-node" {
		t.Fatalf("node Git market = %+v, %v", m, err)
	}
	m, err := host.installFromMarket(ctx, repoURL, "tool")
	if err != nil || m.Version != "1.0.0" || m.Defaults.Machine != machineAsk || m.Configuration == nil || len(m.Market.Files) != 2 {
		t.Fatalf("initial install = %+v, %v", m, err)
	}
	if _, err := host.configure("tool", func(x *ExtSetting) { x.Enabled = true }); err == nil {
		t.Fatal("market extension enabled before choosing its runtime computer")
	}
	if _, err := host.configure("tool", func(x *ExtSetting) {
		x.Chosen = true // hub runs the program while the node fetches the package
		x.Config = map[string]any{"mode": "custom"}
	}); err != nil {
		t.Fatal(err)
	}
	startExt(t, host, "tool")
	waitFor(t, "usage snapshot published over the extension connection", func() bool {
		providers := host.usageProviders(time.Now())
		return len(providers) == 1 && providers[0].id == "ext:tool"
	})
	if out, err := host.doUsageAction(ctx, "set_header_focus", map[string]any{"focus": "ext:tool"}); err != nil || !strings.Contains(out.Text, "Example Usage") {
		t.Fatalf("focus published provider: %+v, %v", out, err)
	}

	publish("1.1.0", true, false)
	if m, err := host.installFromMarket(ctx, repoURL, "tool"); err != nil || m.Version != "1.1.0" || m.Market.Package == "" {
		t.Fatalf("archive update = %+v, %v", m, err)
	}
	publish("1.2.0", false, true)
	if _, err := host.installFromMarket(ctx, repoURL, "tool"); err == nil {
		t.Fatal("unhealthy Git update was accepted")
	}
	if restored := host.manifest("tool"); restored == nil || restored.Version != "1.1.0" {
		t.Fatalf("rollback did not restore the previous version: %+v", restored)
	}
	if providers := host.usageProviders(time.Now()); len(providers) != 1 || providers[0].id != "ext:tool" {
		t.Fatalf("restored extension did not republish: %+v", providers)
	}
	if set := host.setting("tool"); !set.Enabled || !set.Chosen || set.Machine != "" || set.Config["mode"] != "custom" {
		t.Fatalf("settings changed during update and rollback: %+v", set)
	}

	if _, err := host.configure("tool", func(x *ExtSetting) { x.Enabled = false }); err != nil {
		t.Fatal(err)
	}
	if len(host.usageProviders(time.Now())) != 0 {
		t.Fatal("provider still visible after disabling through the normal settings path")
	}
	hub.herdr.detach("test-node", nil)
	if _, err := host.installFromMarket(ctx, repoURL, "tool"); err == nil || !strings.Contains(err.Error(), "not connected") {
		t.Fatalf("offline node fetch did not fail closed: %v", err)
	}
}

func TestExtMarketGitCommandBoundaries(t *testing.T) {
	for _, ok := range []string{"git@example.com:org/repo.git", "ssh://git@example.com:2222/org/repo.git", "https://git.example.com/group/org/repo.git"} {
		if !validMarketGitURL(ok) {
			t.Errorf("rejected %q", ok)
		}
	}
	for _, bad := range []string{
		"--upload-pack=anything", "ext::command", "file:///tmp/repo", "/tmp/repo", "http://example.com/org/repo",
		"https://user:secret@example.com/org/repo", "https://example.com/org/repo?token=secret", "git@-proxy:org/repo", "git@example.com:org/repo\n",
	} {
		if validMarketGitURL(bad) {
			t.Errorf("allowed %q", bad)
		}
	}
	for _, bad := range []marketGitRequest{
		{Repo: "git@example.com:org/repo", Ref: "-bad"},
		{Repo: "git@example.com:org/repo", Ref: "main:refs/heads/other"},
		{Repo: "git@example.com:org/repo", Commit: strings.Repeat("a", 40), Tree: "../outside"},
		{Repo: "git@example.com:org/repo", Commit: "HEAD", Blob: "inside.tar.gz"},
	} {
		if err := bad.validate(); err == nil {
			t.Errorf("allowed %+v", bad)
		}
	}
}

func TestExtMarketGitRouteAuthorization(t *testing.T) {
	s := testTunnelHub(t)
	s.auths.master = "market-test"
	const browserToken = "browser-market-test"
	s.auths.devices[hashToken(browserToken)] = &Device{ID: "browser", Kind: "browser", LastSeen: time.Now()}
	_, h, _ := newExtTestHubOn(t, s)
	request := newTestMarketRoutes(t, h)
	request("POST", "", `{"repo":"file:///tmp/repo"}`, http.StatusBadRequest)
	request("POST", "", `{"repo":"https://git.example.com/repo.git","token":"test-secret"}`, http.StatusBadRequest)
	request("POST", "", `{"repo":"https://git.example.com/repo.git","fetch_machine":"offline"}`, http.StatusBadRequest)

	mux := http.NewServeMux()
	s.extRoutes(mux)
	for _, token := range []string{"", tunnelTestToken, browserToken} {
		r := httptest.NewRequest(http.MethodPost, "/api/ext-markets", strings.NewReader(`{"repo":"https://git.example.com/repo.git"}`))
		if token == browserToken {
			r.AddCookie(&http.Cookie{Name: cookieName, Value: token})
			r.Header.Set("Origin", "https://other.example.com")
		} else if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("unauthorized market change returned %d: %s", w.Code, w.Body)
		}
	}
}
