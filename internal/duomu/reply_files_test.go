package duomu

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TaoSama/duomu/web"
)

type replyFilesTestHarness struct {
	dir         string
	db          *sql.DB
	s           *Server
	machine     *Machine
	remoteHerdr *fakeHerdr
	routerToken string
	mux         *http.ServeMux
}

func newReplyFilesTestHarness(t *testing.T) *replyFilesTestHarness {
	t.Helper()
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	st, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	remoteHerdr := newFakeHerdr(t)
	machine := &Machine{
		ID:   "node-1",
		Name: "Build report host",
		conn: &herdrConn{dial: remoteHerdr.dial},
	}
	s := &Server{
		token: "master", auths: newAuth(db, "master"), home: dir, web: web.FS,
		herdr: newHerdr(filepath.Join(dir, "herdr.sock"), "hub", dir),
	}
	s.herdr.local.conn.dial = newFakeHerdr(t).dial
	s.herdr.attach(machine)
	s.herdr.detach(machine.ID, machine)
	s.auths.devices[hashToken("node-token")] = &Device{ID: machine.ID, Kind: "machine"}
	s.setSuper(&Super{s: s, db: db, dir: dir, st: st})
	t.Cleanup(func() {
		s.currentSuper().stopRouterViewProbe()
		rs := &s.currentSuper().rsync
		rs.mu.Lock()
		rs.again = false
		rs.stopTimerLocked()
		rs.mu.Unlock()
		rs.run.Lock()
		rs.run.Unlock()
	})
	routerToken := launchRouterTokenForTest(t, s.currentSuper(), machine.ID)
	const remoteRouterCwd = "/work/router"
	s.currentSuper().rsync.mu.Lock()
	s.currentSuper().rsync.machine = machine.ID
	s.currentSuper().rsync.dir = remoteRouterCwd
	s.currentSuper().rsync.mu.Unlock()
	s.currentSuper().mu.Lock()
	routerSession := s.currentSuper().routerLaunchLocked().CallerID
	routerAgentName := s.currentSuper().routerAgentLocked()
	s.currentSuper().mu.Unlock()
	remoteHerdr.ws["router-workspace"] = routerLabel
	remoteHerdr.panes["router-pane"] = &fakePane{
		ws:      "router-workspace",
		name:    routerAgentName,
		kind:    "codex",
		cwd:     remoteRouterCwd,
		session: routerSession,
	}
	mux := http.NewServeMux()
	s.superRoutes(mux)
	return &replyFilesTestHarness{
		dir: dir, db: db, s: s, machine: machine, remoteHerdr: remoteHerdr, routerToken: routerToken, mux: mux,
	}
}

func (h *replyFilesTestHarness) setRemoteOnline(online bool) {
	if online {
		h.s.herdr.mu.Lock()
		h.machine.Online = true
		h.s.herdr.mu.Unlock()
		return
	}
	h.s.herdr.detach(h.machine.ID, h.machine)
}

func TestChatReplyFilesAPIAndPersistence(t *testing.T) {
	h := newReplyFilesTestHarness(t)
	dir, db, s, machine, routerToken, mux := h.dir, h.db, h.s, h.machine, h.routerToken, h.mux
	call := func(method, url, token string, body any) *httptest.ResponseRecorder {
		t.Helper()
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, url, bytes.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	serve := func(want int, token string, body map[string]any) {
		t.Helper()
		rec := call("POST", "/api/super/reply", token, body)
		if rec.Code != want {
			t.Fatalf("status %d, want %d: %s", rec.Code, want, rec.Body)
		}
	}

	file := filepath.Join(dir, "report & notes.md")
	if err := os.WriteFile(file, []byte("file body kept on disk"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	local := link + "/./report & notes.md"
	remote := machine.Name + ":/work/./build.html"
	body, err := parseReply([]string{"--file", local, "Report", "--file", remote}, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if body["files"] != nil || !slices.Equal(body["file_paths"].([]string), []string{local, remote}) {
		t.Fatalf("expected file paths only, got %+v", body)
	}
	serve(200, "master", body)
	nodeReply := map[string]any{"text": "Node report", "thread": "chat:other", "cwd": "/work/./checkout", "file_paths": []string{"/work/test.md", "hub:" + local}}
	serve(http.StatusForbidden, "node-token", nodeReply)
	serve(http.StatusOK, routerToken, nodeReply)

	for _, invalid := range []string{"", "/./", dir, filepath.Join(dir, "missing"), "relative.md", "node-1:", "node-1:relative", "no-such-machine:/report.md", "/bad\x00path"} {
		t.Run(invalid, func(t *testing.T) {
			serve(400, "master", map[string]any{"text": "Invalid", "file_paths": []string{local, invalid}})
		})
	}
	for _, prefix := range []string{"hub:", "local:"} {
		for _, invalid := range []string{dir, filepath.Join(dir, "missing")} {
			serve(400, routerToken, map[string]any{"text": "Invalid", "file_paths": []string{prefix + invalid}})
		}
	}
	for _, thread := range []string{"ext:wechat:test", "draft:e1", "workbench:asks"} {
		serve(400, "master", map[string]any{"text": "Invalid", "thread": thread, "file_paths": []string{local}})
	}
	serve(400, "master", map[string]any{"text": "Invalid", "to": "wechat", "file_paths": []string{local}})

	want := []replyFile{
		{Name: "report & notes.md", Path: filepath.Clean(local), Fallback: true},
		{Name: "build.html", Path: "/work/build.html", Machine: machine.ID},
	}
	h.setRemoteOnline(true)
	missing := filepath.Join(dir, "node-only.md")
	body, err = parseReply([]string{"--file", missing, "--file", "NODE-1:/work/locked.md", "Remote report"}, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	serve(200, "master", body)
	remoteWant := []replyFile{
		{Name: "node-only.md", Path: missing, Fallback: true},
		{Name: "locked.md", Path: "/work/locked.md", Machine: machine.ID},
	}
	for _, prefix := range []string{"hub:", "local:"} {
		serve(400, "master", map[string]any{"text": "Invalid", "file_paths": []string{prefix + missing}})
	}

	serve(200, routerToken, map[string]any{"text": "[Notes](/work/notes.md)", "thread": "chat:other", "cwd": "relative/project"})
	h.setRemoteOnline(false)
	rec := call("GET", "/api/super", "master", nil)
	var view superView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if len(view.Entries) == 0 || !slices.Equal(view.Entries[0].Files, want) || strings.Contains(rec.Body.String(), "file body kept on disk") {
		t.Fatalf("unexpected snapshot: %s", rec.Body)
	}
	s.currentSuper().mu.Lock()
	err = s.currentSuper().flushLocked()
	s.currentSuper().mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.Entries) != 4 || !slices.Equal(reloaded.Entries[0].Files, want) ||
		reloaded.Entries[1].Machine != machine.ID || reloaded.Entries[1].Cwd != "/work/checkout" ||
		!slices.Equal(reloaded.Entries[1].Files, []replyFile{
			{Name: "test.md", Path: "/work/test.md", Machine: machine.ID, Fallback: true},
			{Name: want[0].Name, Path: want[0].Path},
		}) || !slices.Equal(reloaded.Entries[2].Files, remoteWant) ||
		reloaded.Entries[3].Machine != machine.ID || reloaded.Entries[3].Cwd != "" || len(reloaded.Entries[3].Files) != 0 {
		t.Fatalf("unexpected stored entries: %+v", reloaded.Entries)
	}
}

func TestChatReplyFilesRouterSyncBeforeOnlineReply(t *testing.T) {
	h := newReplyFilesTestHarness(t)
	h.setRemoteOnline(true)
	// Force background routerSync to inspect the newly-online machine before the
	// router-authenticated reply arrives, invalidating the offline epoch=0 cache
	// and exercising fanOutSnapshotWithCached("agent.list", "node-1").
	_ = h.s.currentSuper().syncRouter(context.Background())

	payload, err := json.Marshal(map[string]any{"text": "[Notes](/work/notes.md)", "thread": "chat:other", "cwd": "relative/project"})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/api/super/reply", bytes.NewReader(payload))
	req.Header.Set("Authorization", "Bearer "+h.routerToken)
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200: %s", rec.Code, rec.Body)
	}
	h.remoteHerdr.mu.Lock()
	sawAgentList := slices.Contains(h.remoteHerdr.calls, "agent.list")
	h.remoteHerdr.mu.Unlock()
	if !sawAgentList {
		t.Fatal("expected refreshRouterAuth to query agent.list on remote herdr after online epoch change")
	}
}

func TestLegacyReplyFilesStayLocked(t *testing.T) {
	var entry Entry
	legacy := `{"files":[{"name":"old.md","path":"/work/old.md","machine":""},{"name":"old.png","path":"/work/old.png","machine":"node-1"}]}`
	if err := json.Unmarshal([]byte(legacy), &entry); err != nil {
		t.Fatal(err)
	}
	want := []replyFile{{Name: "old.md", Path: "/work/old.md"}, {Name: "old.png", Path: "/work/old.png", Machine: "node-1"}}
	if !slices.Equal(entry.Files, want) {
		t.Fatalf("legacy files changed: %+v", entry.Files)
	}
	got, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(got, []byte(`"fallback"`)) {
		t.Fatalf("legacy files grew a fallback flag: %s", got)
	}
}
