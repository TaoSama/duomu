package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func TestRehome(t *testing.T) {
	for _, c := range []struct{ p, home, want string }{
		{"/Users/alex/projects/sample", "/home/alex", "/home/alex/projects/sample"},
		{"/home/alex/projects/sample", "/Users/alex", "/Users/alex/projects/sample"},
		{"/data00/home/alex/x", "/Users/me", "/Users/me/x"},
		{"/root/x", "/home/me", "/home/me/x"},
		{"/Users/alex", "/home/alex", "/home/alex"},
		{"/home/me/x", "/home/me", ""}, // already this home
		{"/opt/x", "/home/me", ""},     // not under a home
		{"/Users", "/home/me", ""},
	} {
		if got := rehome(c.p, c.home); got != c.want {
			t.Errorf("rehome(%q, %q) = %q, want %q", c.p, c.home, got, c.want)
		}
	}
}

func TestResolveDir(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "projects", "sample")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"~/projects/sample", "projects/sample", repo,
		"/Users/collie-nobody/projects/sample", "/home/collie-nobody/projects/sample"} {
		if got, err := resolveDir(home, p); err != nil || got != repo {
			t.Errorf("resolveDir(%q) = %q, %v; want %s", p, got, err, repo)
		}
	}
	if got, err := resolveDir(home, "~"); err != nil || got != home {
		t.Errorf("resolveDir(~) = %q, %v", got, err)
	}
	// A path that is there stays, even under another home.
	if real, err := os.UserHomeDir(); err == nil && homePrefixRe.MatchString(real) && isDir(real) {
		if got, err := resolveDir(home, real); err != nil || got != real {
			t.Errorf("resolveDir(%q) = %q, %v; want it unchanged", real, got, err)
		}
	}
	// Missing either way: say both places, start nowhere.
	_, err := resolveDir(home, "/Users/collie-nobody/nope")
	if err == nil || !strings.Contains(err.Error(), "/Users/collie-nobody/nope") || !strings.Contains(err.Error(), filepath.Join(home, "nope")) {
		t.Errorf("missing dir: %v", err)
	}
	if _, err := resolveDir(home, "/opt/collie-nobody"); err == nil {
		t.Error("missing dir outside any home: no error")
	}
}

func TestResolveDirOnNode(t *testing.T) {
	nodeHome := t.TempDir()
	repo := filepath.Join(nodeHome, "projects", "sample")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	nodeHTTP := httptest.NewServer((&Server{home: nodeHome, node: true, web: fstest.MapFS{}}).NodeRoutes())
	defer nodeHTTP.Close()
	nodeURL, _ := url.Parse(nodeHTTP.URL)

	t.Setenv("COLLIE_NO_AUTO_HERDR", "1")
	h := newHerdr(filepath.Join(t.TempDir(), "missing.sock"), "hub", "/root")
	box := &Machine{ID: "box", Name: "devbox", Home: nodeHome, Online: true, client: &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			cp := req.Clone(req.Context())
			cp.URL.Scheme, cp.URL.Host, cp.RequestURI = nodeURL.Scheme, nodeURL.Host, ""
			return http.DefaultTransport.RoundTrip(cp)
		}),
	}}
	h.attach(box)
	// A computer whose home no pattern knows; the hub knows it.
	h.attach(&Machine{ID: "odd", Name: "odd", Home: "/srv/people/me", Online: true})
	s := &Server{herdr: h, home: "/root"}

	for _, p := range []string{"~/projects/sample", repo, "/Users/collie-nobody/projects/sample", "/srv/people/me/projects/sample"} {
		if got, err := s.resolveDirOn(box, p); err != nil || got != repo {
			t.Errorf("resolveDirOn(%q) = %q, %v; want %s", p, got, err, repo)
		}
	}
	_, err := s.resolveDirOn(box, "/Users/collie-nobody/nope")
	if err == nil || !strings.Contains(err.Error(), "directory not found") || !strings.Contains(err.Error(), "devbox") {
		t.Errorf("missing dir on devbox: %v", err)
	}
}

func TestOrHome(t *testing.T) {
	if dir, fb := orHome("/h", "/h/x", nil); dir != "/h/x" || fb != "" {
		t.Errorf("found: %q %q", dir, fb)
	}
	dir, fb := orHome("/h", "", errors.New("directory not found: /h/nope"))
	if dir != "/h" || !strings.Contains(fb, "/h/nope") || !strings.Contains(fb, "home directory /h") {
		t.Errorf("missing: %q %q", dir, fb)
	}
	v := withCwd(map[string]any{"warning": "agent 停在对话框上"}, "/h", fb)
	if v["cwd"] != "/h" || !strings.HasPrefix(v["warning"].(string), fb) || !strings.HasSuffix(v["warning"].(string), "agent 停在对话框上") {
		t.Errorf("withCwd = %v", v)
	}
	if v := withCwd(map[string]any{}, "/h/x", ""); v["cwd"] != "/h/x" || v["warning"] != nil {
		t.Errorf("withCwd, no fallback = %v", v)
	}
}

func TestLaunchAgentChecksExplicitDirectory(t *testing.T) {
	f := newFakeHerdr(t)
	s := newRouterTestSuper(t, f).s
	repo := filepath.Join(s.home, "project")
	denied := filepath.Join(s.home, "denied")
	for _, dir := range []string{repo, denied} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(denied, 0o600); err != nil {
		t.Fatal(err)
	}

	for i, tc := range []struct {
		name, kind, cwd, result string
		status                  int
	}{
		{"missing", "claude", "removed-worktree", "目录不存在", 400},
		{"permission", "claude", denied, "没有权限进入目录", 400},
		{"empty", "claude", "", s.home, 200},
		{"present", "claude", "project", repo, 200},
		{"rehome", "claude", "/Users/collie-nobody/project", repo, 200},
		{"rehome-missing", "claude", "/Users/collie-nobody/removed-worktree", filepath.Join(s.home, "removed-worktree"), 400},
		{"shell-missing", "shell", "removed-worktree", "目录不存在", 400},
		{"shell-rehome", "shell", "/Users/collie-nobody/project", repo, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "permission" && os.Geteuid() == 0 {
				t.Skip("root can enter a directory without execute bits")
			}
			calls := f.count("workspace.create")
			body, err := json.Marshal(map[string]any{
				"kind": tc.kind, "name": tc.name, "cwd": tc.cwd, "require_cwd": true,
			})
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			s.launchAgent(w, httptest.NewRequest("POST", "/api/agents", bytes.NewReader(body)))
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.result) {
				t.Fatalf("case %d: status = %d, body = %s", i, w.Code, w.Body)
			}
			if created := f.count("workspace.create") - calls; (tc.status == 200 && created != 1) || (tc.status != 200 && created != 0) {
				t.Errorf("created %d workspaces", created)
			}
		})
	}
}

func TestCheckedLaunchRoutesToTargetNode(t *testing.T) {
	f := newFakeHerdr(t)
	s := newRouterTestSuper(t, f).s
	if err := os.Mkdir(filepath.Join(s.home, "project"), 0o700); err != nil {
		t.Fatal(err)
	}
	node := &Server{home: t.TempDir(), node: true}
	legacy := http.NewServeMux()
	legacy.HandleFunc("POST /api/agents", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]string{"pane_id": "legacy-pane"})
	})
	for _, tc := range []struct {
		name, cwd, endpoint, wantPath, want string
		handler                             http.Handler
		status                              int
	}{
		{"node", "project", "/api/agents", nodeLaunchAgentPath, "目录不存在", node.NodeRoutes(), 400},
		{"remote-hub", "project", nodeLaunchAgentPath, nodeLaunchAgentPath, "目录不存在", node.NodeRoutes(), 400},
		{"offline", "project", "/api/agents", "", "不在线", nil, 503},
		{"older", "project", "/api/agents", nodeLaunchAgentPath, "需要更新 Collie", legacy, 502},
		{"older-home", "~", "/api/agents", "/api/agents", "legacy-pane", legacy, 200},
		{"older-home-slash", "~/", "/api/agents", "/api/agents", "legacy-pane", legacy, 200},
		{"older-blank", "", "/api/agents", "/api/agents", "legacy-pane", legacy, 200},
		{"business-not-found", "project", "/api/agents", nodeLaunchAgentPath, "workspace not found", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 404, map[string]string{"error": "workspace not found"})
		}), 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var path string
			if tc.handler != nil {
				s.herdr.attach(&Machine{ID: tc.name, Online: true, client: &http.Client{
					Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
						path = r.URL.Path
						w := httptest.NewRecorder()
						tc.handler.ServeHTTP(w, r)
						return w.Result(), nil
					}),
				}})
			}
			body, err := json.Marshal(map[string]any{"kind": "claude", "cwd": tc.cwd, "machine": tc.name, "require_cwd": true})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", tc.endpoint, bytes.NewReader(body))
			w := httptest.NewRecorder()
			s.routed(s.launchAgent)(w, req)
			if path != tc.wantPath || w.Code != tc.status || !strings.Contains(w.Body.String(), tc.want) {
				t.Errorf("path = %q, status = %d, body = %s", path, w.Code, w.Body)
			}
		})
	}
	if f.count("workspace.create") != 0 {
		t.Fatal("started a workspace on the hub")
	}
}

func TestSpawnCreatesMissingDir(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	w, started, err := sp.Spawn(SpawnSpec{Kind: "claude", Cwd: "/Users/collie-nobody/nope", Task: "x", Name: "lost", Alias: new(string)})
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	if err := <-started; err != nil {
		t.Fatalf("start: %v", err)
	}
	want := filepath.Join(sp.s.home, "nope")
	if w.Cwd != want || w.CwdFallback != "" || !isDir(want) {
		t.Fatalf("cwd = %q, fallback = %q, want created directory %q", w.Cwd, w.CwdFallback, want)
	}
	sp.flush()
	persisted, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	if restored := persisted.Workers[w.Name]; restored == nil || restored.Cwd != want {
		t.Fatalf("working directory was lost on reload: %+v", restored)
	}
}

func TestSuperSpawnRemoteDirectory(t *testing.T) {
	for _, tc := range []struct {
		name, category string
		lookupError    error
		createError    error
		conflict       bool
		denyCreate     bool
		remap          bool
		readError      bool
	}{
		{name: "missing"},
		{name: "missing on remap", remap: true},
		{name: "create timeout", category: "retry", createError: context.DeadlineExceeded},
		{name: "create disconnected", category: "retry", createError: io.ErrUnexpectedEOF},
		{name: "file conflict", category: "configuration", conflict: true},
		{name: "permission denied during creation", category: "configuration", denyCreate: true},
		{name: "timeout", category: "retry", lookupError: context.DeadlineExceeded},
		{name: "disconnected", category: "retry", lookupError: io.EOF},
		{name: "disconnected on remap", category: "retry", lookupError: io.EOF, remap: true},
		{name: "read error", category: "unknown", readError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			nodeRoot := t.TempDir()
			nodeHome := filepath.Join(t.TempDir(), "home-link")
			if err := os.Symlink(nodeRoot, nodeHome); err != nil {
				t.Fatal(err)
			}
			if tc.conflict {
				if err := os.WriteFile(filepath.Join(nodeHome, "missing"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			node := (&Server{home: nodeHome, node: true, web: fstest.MapFS{}}).NodeRoutes()
			cwd := "missing"
			if tc.denyCreate {
				if os.Geteuid() == 0 {
					t.Skip("root can create directories despite write permission bits")
				}
				if err := os.Mkdir(filepath.Join(nodeHome, "readonly"), 0o500); err != nil {
					t.Fatal(err)
				}
				cwd = "readonly/missing"
			}
			if tc.remap {
				const sourceHome = "/srv/sample"
				sp.s.herdr.attach(&Machine{ID: "source", Home: sourceHome, Online: true})
				cwd = filepath.Join(sourceHome, cwd)
			}
			sp.s.herdr.attach(&Machine{ID: "node", Name: "node", Home: nodeHome, Online: true,
				conn: &herdrConn{dial: f.dial},
				client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					w := httptest.NewRecorder()
					if r.URL.Path == workerDirPath && tc.createError != nil {
						return nil, tc.createError
					}
					if r.URL.Path == "/api/dirs" {
						switch {
						case tc.lookupError != nil && (!tc.remap || r.URL.Query().Get("path") == "~/missing"):
							return nil, tc.lookupError
						case tc.readError:
							writeJSON(w, http.StatusBadRequest, map[string]string{"error": "permission denied"})
							return w.Result(), nil
						}
					}
					node.ServeHTTP(w, r)
					return w.Result(), nil
				})},
			})

			machine := "node"
			body, err := json.Marshal(spawnBody{Kind: "claude", Machine: &machine, Cwd: cwd, Name: "job", Task: "work", Alias: new(string)})
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			sp.s.superSpawn(w, httptest.NewRequest(http.MethodPost, "/api/super/spawn", bytes.NewReader(body)))
			var response struct {
				Cwd      string
				Fallback string        `json:"cwd_fallback"`
				Failure  launchFailure `json:"launch_failure"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			events := chatEvents(sp)
			if tc.category == "" {
				want := filepath.Join(nodeHome, "missing")
				if w.Code != http.StatusAccepted || response.Cwd != want || response.Fallback != "" ||
					!isDir(filepath.Join(nodeRoot, "missing")) || f.count("workspace.create") != 1 {
					t.Fatalf("wanted created remote cwd %q, got %d: %s, events: %s", want, w.Code, w.Body, events)
				}
				return
			}
			if tc.denyCreate && !strings.Contains(w.Body.String(), "permission denied") {
				t.Fatalf("wanted permission denied, got %s", w.Body)
			}
			if tc.conflict && !strings.Contains(w.Body.String(), "这不是目录") {
				t.Fatalf("wanted a file conflict, got %s", w.Body)
			}
			if w.Code != http.StatusBadRequest || response.Failure.Category != tc.category || response.Fallback != "" ||
				strings.Contains(w.Body.String()+events, "目录不存在") || len(sp.st.Workers) != 0 || f.count("workspace.create") != 0 {
				t.Fatalf("wanted %s failure before dispatch, got %d: %s, events: %s", tc.category, w.Code, w.Body, events)
			}
		})
	}
}

func TestSpawnRemoteDirectoryTransport(t *testing.T) {
	for _, tc := range []struct {
		name, botLaunch string
		lookupError     error
		detach          bool
	}{
		{name: "dedicated node goes offline", lookupError: io.EOF, detach: true},
		{name: "bot timeout", botLaunch: "configured", lookupError: context.DeadlineExceeded},
		{name: "bot disconnected stream", botLaunch: "configured", lookupError: io.EOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			node := &Machine{ID: "node", Name: "node", Home: t.TempDir(), Online: true, conn: &herdrConn{dial: f.dial}}
			node.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path != "/api/dirs" {
					t.Errorf("unexpected request: %s", r.URL.Path)
				}
				if tc.detach {
					sp.s.herdr.detach(node.ID, node)
				}
				return nil, tc.lookupError
			})}
			sp.s.herdr.attach(node)

			w, started, err := sp.Spawn(SpawnSpec{Kind: "claude", Machine: node.ID, Cwd: "project",
				Conv: "sample:conversation", BotAgentLaunch: tc.botLaunch})
			var failure *workerLaunchError
			if !errors.As(err, &failure) || failure.Category != "retry" {
				t.Fatalf("wanted a retryable error, got %v", err)
			}
			if tc.detach {
				var offline *HerdrError
				if !errors.As(err, &offline) || offline.Code != "machine_offline" {
					t.Fatalf("dedicated conversation should wait for reconnect, got %v", err)
				}
			} else if !errors.Is(err, tc.lookupError) {
				t.Fatalf("wanted the original transport error, got %v", err)
			}
			if w != nil || started != nil || len(sp.st.Workers) != 0 || f.count("workspace.create") != 0 {
				t.Fatal("started a worker after a failed directory check")
			}
		})
	}
}
