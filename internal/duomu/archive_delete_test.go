package duomu

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func writeDeleteClaudeFixture(t *testing.T, home, session string) string {
	t.Helper()
	dir := filepath.Join(home, ".claude", "projects", "-fixture")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, session+".jsonl")
	body := fmt.Sprintf("{\"sessionId\":%q,\"cwd\":%q}\n", session, home)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// fakeProcessList makes ps print line and nothing else.
func fakeProcessList(t *testing.T, line string) {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\necho '" + line + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "ps"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
}

func TestArchiveDeleteAcrossNodes(t *testing.T) {
	s := lifecycleFixture(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	// Deleting refuses while a claude process it cannot place is running, so
	// the ones on this computer must stay out of the test.
	fakeProcessList(t, "")
	s.auths = newAuth(s.currentSuper().db, "master-test-token")
	s.token = "master-test-token"
	s.web = os.DirFS(s.home)
	history.Lock()
	oldList, oldLoaded := history.list, history.loaded
	history.list, history.loaded = nil, true
	history.Unlock()
	t.Cleanup(func() {
		history.Lock()
		history.list, history.loaded = oldList, oldLoaded
		history.Unlock()
	})
	node := &Server{home: t.TempDir(), node: true}
	fake := newFakeHerdr(t)
	node.herdr = newHerdr("", "node", node.home)
	node.herdr.local.conn.dial = fake.dial
	var connected *Machine
	s.herdr, connected = remoteNode(t, fake, node.NodeRoutes(), true)
	now := time.Now()
	for _, machine := range []string{"mac", "offline"} {
		s.auths.devices[machine] = &Device{ID: machine, Kind: "machine", Name: machine, CreatedAt: now}
	}
	ids := map[string]string{
		"one": "a75d80eb-f2f9-45a8-bf0a-071ee2f24d12", "locked": "21b505ea-4ab4-45bc-9bbe-25c571c5c652",
		"two": "0a993b44-42a1-4e6e-b6ce-f9a5e5993350", "offline": "9bc32676-601c-4f72-8720-9104560a4391",
		"stopped": "4921d4d8-1010-4767-97b8-8a9c125fb0d6", "later": "ea5f343c-60ec-442a-85dc-cf71afc1ea3c",
	}
	paths := map[string]string{}
	archive := func(name string) string {
		t.Helper()
		machine, home := "mac", node.home
		if name == "offline" {
			machine, home = "offline", s.home
		}
		key := sessionKey(machine, "claude", ids[name])
		paths[name] = writeDeleteClaudeFixture(t, home, ids[name])
		if err := writeLocalArchive(t.Context(), s.currentSuper().db, key, &sessionArchive{Name: name, Cwd: home}, now.UnixMilli()); err != nil {
			t.Fatal(err)
		}
		return lifecycleID(key)
	}
	one, locked, two, offline := archive("one"), archive("locked"), archive("two"), archive("offline")
	// Prime the hub's external cache as a browser poll would before deletion.
	remoteExternal.Lock()
	previous := remoteExternal.m["mac"]
	remoteExternal.m["mac"] = &remoteList{at: now, list: []*External{
		{ID: "cc-one@mac", Kind: "claude", Session: ids["one"], Machine: "mac"},
		{ID: "cc-two@mac", Kind: "claude", Session: ids["two"], Machine: "mac"},
		{ID: "cc-locked@mac", Kind: "claude", Session: ids["locked"], Machine: "mac"},
	}}
	remoteExternal.Unlock()
	t.Cleanup(func() {
		remoteExternal.Lock()
		defer remoteExternal.Unlock()
		if previous == nil {
			delete(remoteExternal.m, "mac")
		} else {
			remoteExternal.m["mac"] = previous
		}
	})
	history.Lock()
	history.list = []*Ended{{ID: "ended-two", Kind: "claude", Session: ids["two"], Machine: "mac"}}
	history.Unlock()
	paths["stopped"] = writeDeleteClaudeFixture(t, node.home, ids["stopped"])
	s.recordStopped(&Ended{Machine: "mac", Kind: "claude", Session: ids["stopped"], Ended: now})
	node.headless.mu.Lock()
	node.headless.slotLocked(ids["locked"]).running = true
	node.headless.mu.Unlock()

	mux := http.NewServeMux()
	s.hubRoutes(mux)
	req := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(method, path, bytes.NewReader(raw))
		r.Header.Set("Authorization", "Bearer "+s.token)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	plan := func(query string) (string, []archivePlanItem) {
		t.Helper()
		w := req(http.MethodGet, sessionLifecyclePath+"/deletion-plan"+query, nil)
		var plan struct {
			Token    string
			Sessions []archivePlanItem
		}
		if err := json.Unmarshal(w.Body.Bytes(), &plan); w.Code != 200 || err != nil || plan.Token == "" {
			t.Fatalf("plan: %d %s (%v)", w.Code, w.Body, err)
		}
		return plan.Token, plan.Sessions
	}
	execute := func(token string) map[string]archiveDeleteResult {
		t.Helper()
		w := req(http.MethodPost, sessionLifecyclePath+"/delete", map[string]string{"token": token})
		if w.Code != 200 || w.Header().Get("Content-Type") != machineReportContentType {
			t.Fatalf("delete: %d %s", w.Code, w.Body)
		}
		dec := json.NewDecoder(w.Body)
		results := map[string]archiveDeleteResult{}
		for {
			var frame struct {
				Progress *archiveDeleteResult
				Done     bool
			}
			if err := dec.Decode(&frame); err != nil {
				t.Fatal(err)
			}
			if frame.Done {
				if err := dec.Decode(&frame); err != io.EOF {
					t.Fatalf("extra frames: %v", err)
				}
				return results
			}
			if frame.Progress == nil {
				t.Fatal("missing progress")
			}
			results[frame.Progress.ID] = *frame.Progress
		}
	}
	token, items := plan("?id=" + one)
	if len(items) != 1 || items[0].ID != one || items[0].Bytes == nil || *items[0].Bytes == 0 {
		t.Fatalf("single plan: %+v", items)
	}
	if got := execute(token)[one]; got.Status != "deleted" || got.Bytes == nil || *got.Bytes != *items[0].Bytes || got.Session != ids["one"] || got.Machine != "mac" || got.Kind != "claude" {
		t.Fatalf("single delete: %+v", got)
	}
	if w := req(http.MethodPost, sessionLifecyclePath+"/delete", map[string]string{"token": token}); w.Code != 409 {
		t.Fatalf("reused confirmation: %d %s", w.Code, w.Body)
	}

	token, items = plan("")
	if len(items) != 3 {
		t.Fatalf("bulk scope: %+v", items)
	}
	archive("later")
	// A node that was shown offline is excluded from this confirmation,
	// even if it reconnects while the dialog is open.
	reconnected := *connected
	reconnected.ID = "offline"
	s.herdr.attach(&reconnected)
	results := execute(token)
	if len(results) != 3 || results[locked].Status != "occupied" || results[offline].Status != "offline" || results[two].Status != "deleted" {
		t.Fatalf("bulk results: %+v", results)
	}
	cached, _ := remoteExternal.get("mac")
	if len(cached) != 1 || cached[0].Session != ids["locked"] {
		t.Fatalf("stale external cache: %+v", cached)
	}
	w := httptest.NewRecorder()
	s.listHistory(w, httptest.NewRequest(http.MethodGet, "/api/history", nil))
	var recent struct{ Sessions []Ended }
	if err := json.Unmarshal(w.Body.Bytes(), &recent); err != nil || len(recent.Sessions) != 0 {
		t.Fatalf("deleted session in history: %s (%v)", w.Body, err)
	}
	s.remember(&Ended{Machine: "mac", Kind: "claude", Session: ids["one"], Ended: time.Now()})
	stopped, _ := lifecyclePage(t, s, "stopped", "", "")
	if len(stopped) != 1 || stopped[0].Session != ids["stopped"] {
		t.Fatalf("late report brought back a deleted session: %+v", stopped)
	}
	for name, path := range paths {
		_, err := os.Stat(path)
		wantRemoved := name == "one" || name == "two"
		if wantRemoved && !errors.Is(err, os.ErrNotExist) || !wantRemoved && err != nil {
			t.Errorf("%s removed=%t: %v", name, wantRemoved, err)
		}
	}
	seen := map[string]bool{}
	for _, row := range mustArchiveDeleteEntries(t, s) {
		seen[row.Session] = true
	}
	if len(seen) != 3 || !seen[ids["locked"]] || !seen[ids["offline"]] || !seen[ids["later"]] {
		t.Fatalf("remaining archive: %v", seen)
	}
}

func mustArchiveDeleteEntries(t *testing.T, s *Server) []sessionLifecycle {
	t.Helper()
	current, err := s.archivedDeleteEntries(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	return current
}

func TestArchiveDeleteRejectsStalePlan(t *testing.T) {
	s := lifecycleFixture(t)
	entry := sessionLifecycle{Ended: Ended{
		ID:      lifecycleID("|claude|db28a4d8-1010-4767-97b8-8a9c125fb0d6"),
		Session: "db28a4d8-1010-4767-97b8-8a9c125fb0d6", Kind: "claude",
	}, ArchivedAt: time.UnixMilli(1), Version: 1}
	key := sessionKey(entry.Machine, entry.Kind, entry.Session)
	if err := writeLocalArchive(t.Context(), s.currentSuper().db, key, nil, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.currentDeleteArchive(t.Context(), entry); err != nil {
		t.Fatal(err)
	}
	if err := writeLocalArchive(t.Context(), s.currentSuper().db, key, nil, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.currentDeleteArchive(t.Context(), entry); !errors.Is(err, errArchiveVersion) {
		t.Fatalf("unarchived target accepted: %v", err)
	}
	if err := writeLocalArchive(t.Context(), s.currentSuper().db, key, nil, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.currentDeleteArchive(t.Context(), entry); !errors.Is(err, errArchiveVersion) {
		t.Fatalf("re-archived target accepted: %v", err)
	}
}

func TestArchiveDeleteRefusesWhileAnUnplacedClaudeRuns(t *testing.T) {
	s := lifecycleFixture(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	s.herdr = newHerdr("", "test", s.home)
	s.herdr.local.conn.dial = newFakeHerdr(t).dial
	const id = "3f1c2b58-7a49-4a0c-9d0e-5b7f7f0c6a21"
	entry := sessionLifecycle{Ended: Ended{Session: id, Kind: "claude"}, ArchivedAt: time.Now()}
	path := writeDeleteClaudeFixture(t, s.home, id)

	// An empty environment names no config directory, and nothing registered
	// the process, so it may be the one writing this session.
	stray := exec.Command("sleep", "60")
	stray.Env = []string{}
	if err := stray.Start(); err != nil {
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() { _ = stray.Process.Kill(); _ = stray.Wait() })
	t.Cleanup(stop)
	fakeProcessList(t, fmt.Sprintf("%d 1 ? 00:01 claude", stray.Process.Pid))

	if got := s.deleteLocalArchive(t.Context(), entry); got.Status != "occupied" {
		t.Fatalf("deleted beside a claude that may own the session: %+v", got)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("transcript is gone after a refusal: %v", err)
	}

	stop()
	if got := s.deleteLocalArchive(t.Context(), entry); got.Status != "deleted" {
		t.Fatalf("still refused after that claude ended: %+v", got)
	}
}

func TestClaudeArchiveDeleteRejectsWrongFile(t *testing.T) {
	s := lifecycleFixture(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	id := "860fff59-1f6b-4201-8f4a-8f3ad4b64296"
	e := sessionLifecycle{Ended: Ended{Session: id, Kind: "claude"}, ArchivedAt: time.Now()}
	outside := writeDeleteClaudeFixture(t, t.TempDir(), id)
	inside := writeDeleteClaudeFixture(t, s.home, id)
	if err := os.Remove(inside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, inside); err != nil {
		t.Fatal(err)
	}
	if err := s.deleteArchivedClaude(t.Context(), e); !errors.Is(err, errArchiveIdentity) {
		t.Fatalf("symlink target accepted: %v", err)
	}
	if err := os.Remove(inside); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inside, []byte("{\"sessionId\":\"some-other-session\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.deleteArchivedClaude(t.Context(), e); !errors.Is(err, errArchiveIdentity) {
		t.Fatalf("unrelated transcript accepted: %v", err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal(err)
	}
	traversal := e
	traversal.Session = "../" + e.Session
	if validDeleteArchive(traversal) {
		t.Fatal("path traversal accepted")
	}
}

func TestArchiveDeleteConfirmationIsBoundToItsOwner(t *testing.T) {
	store := archivePlanStore{}
	token := store.save(archivePlan{owner: "browser-a", at: time.Now()})
	if _, ok := store.take(token, "browser-b"); ok {
		t.Fatal("another browser consumed the confirmation")
	}
	if _, ok := store.take(token, "browser-a"); !ok {
		t.Fatal("owner could not redeem the confirmation")
	}
	if _, ok := store.take(token, "browser-a"); ok {
		t.Fatal("confirmation can be replayed")
	}
}

func TestCheckArchiveAgentResolvesWorkspaceSymlink(t *testing.T) {
	cwd := t.TempDir()
	alias := filepath.Join(t.TempDir(), "workspace")
	if err := os.Symlink(cwd, alias); err != nil {
		t.Fatal(err)
	}
	fake := newFakeHerdr(t)
	fake.add("work", "work", "agent", "claude", cwd)
	s := &Server{herdr: newHerdr("", "test", t.TempDir())}
	s.herdr.local.conn.dial = fake.dial
	entry := sessionLifecycle{Ended: Ended{Kind: "claude", Session: "archive", Cwd: alias}}
	if err := s.checkArchiveAgent(t.Context(), entry); !errors.Is(err, errArchiveOccupied) {
		t.Fatalf("agent on physical workspace was missed: %v", err)
	}
	entry.Cwd = t.TempDir()
	if err := s.checkArchiveAgent(t.Context(), entry); err != nil {
		t.Fatalf("unrelated workspace was blocked: %v", err)
	}
}

func TestArchiveDeleteBusinessErrors(t *testing.T) {
	typed := archiveUserError("还有 Codex 会话引用这个归档，请先处理引用会话")
	got := archivePublicError(errors.Join(errArchiveVersion, typed))
	if got.Error() != typed.Error() {
		t.Fatalf("actionable error was hidden: %v", got)
	}
	dir := t.TempDir()
	indices := filepath.Join(dir, "claude-code-sessions", "org", "account")
	if err := os.MkdirAll(indices, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"local_first.json", "local_second.json"} {
		if err := os.WriteFile(filepath.Join(indices, file), []byte(`{"cliSessionId":"same"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, err := claudeArchiveIndex([]string{dir}, "same")
	if got := archivePublicError(err).Error(); got != "Claude 桌面版有多个索引条目指向这个会话" {
		t.Fatalf("desktop conflict was hidden: %s", got)
	}
	private := &os.PathError{Op: "open", Path: "/private/example", Err: os.ErrPermission}
	if got := archivePublicError(private).Error(); got != "电脑未能完成删除，请检查会话记录后重试" {
		t.Fatalf("internal error was exposed: %s", got)
	}
}

func TestArchiveDeleteRecognizesClaudeDesktopWithSpaces(t *testing.T) {
	p := &proc{args: []string{"/Applications/With", "Spaces/Claude.app/Contents/MacOS/Claude", "--test"}}
	if !claudeDesktopProcess(p) {
		t.Fatal("desktop bundle command was missed")
	}
}

func TestArchiveDeleteDiscardsInflightRemoteSnapshot(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	fake := newFakeHerdr(t)
	h, m := remoteNode(t, fake, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
			writeJSON(w, 200, map[string]any{"sessions": []*External{{ID: "old", Kind: "claude", Session: "deleted"}}})
		case <-r.Context().Done():
		}
	}), false)
	s := &Server{herdr: h}
	remoteExternal.Lock()
	previous := remoteExternal.m[m.ID]
	remoteExternal.m[m.ID] = &remoteList{at: time.Now(), list: []*External{
		{Kind: "claude", Session: "deleted"}, {Kind: "claude", Session: "sibling"},
	}}
	remoteExternal.Unlock()
	t.Cleanup(func() {
		remoteExternal.Lock()
		defer remoteExternal.Unlock()
		if previous == nil {
			delete(remoteExternal.m, m.ID)
		} else {
			remoteExternal.m[m.ID] = previous
		}
	})
	refreshed := make(chan []*External, 1)
	go func() { refreshed <- s.refreshRemoteExternal(*m) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("node snapshot request did not start")
	}
	remoteExternal.dropSession(m.ID, "claude", "deleted")
	close(release)
	answer := <-refreshed
	cached, _ := remoteExternal.get(m.ID)
	for _, list := range [][]*External{answer, cached} {
		if len(list) != 1 || list[0].Session != "sibling" {
			t.Fatalf("pre-delete snapshot was returned or cached: %+v", list)
		}
	}
}
