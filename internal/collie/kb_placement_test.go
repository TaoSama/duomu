package collie

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func kbTestPlacement(t *testing.T) (*Super, *kbPlacement, *kbOwnerRuntime, *Machine, http.Handler) {
	t.Helper()
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	p, err := newKBPlacement(sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	sp.s.kbPlacement, sp.s.kbResourceHop = p, p.serveResource
	node := &kbOwnerRuntime{root: t.TempDir()}
	server := &Server{kbRuntimeNode: node, node: true}
	handler := kbNodeTunnelHandler(server.NodeRoutes())
	hub, machine := remoteNode(t, nil, handler, false)
	sp.s.herdr = hub
	mux := http.NewServeMux()
	sp.s.kbRoutes(mux)
	t.Cleanup(func() {
		for _, runtime := range []*kbOwnerRuntime{p.local, node} {
			runtime.mu.Lock()
			err := runtime.closeLocked()
			runtime.mu.Unlock()
			if err != nil {
				t.Error(err)
			}
		}
	})
	return sp, p, node, machine, mux
}

func stepKBPlacement(t *testing.T, p *kbPlacement) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.step(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func callKBPlacement(mux http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := kbTokenRequest(method, path, token, "", body)
	mux.ServeHTTP(rec, req)
	return rec
}

func TestKBWholeMachineMigratesAndResumes(t *testing.T) {
	sp, placement, node, machine, mux := kbTestPlacement(t)
	legacy := kbEvent{Source: "ext:larkx", Ref: "conv-move", MsgID: "legacy", ChatKind: "dm", Mine: true, Text: "survives migration"}
	if err := sp.kb.ingest.enqueue(legacy); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.drainDue(t.Context(), 10); err != nil {
		t.Fatal(err)
	}
	sp.kb.stop()
	stepKBPlacement(t, placement)
	path := "/api/kb/search?q=survives"
	checkSearch := func(want int) string {
		t.Helper()
		res := callKBPlacement(mux, http.MethodGet, path, "test-tok", "")
		if res.Code != want || want == http.StatusOK && !strings.Contains(res.Body.String(), legacy.Text) {
			t.Fatalf("search code=%d body=%s", res.Code, res.Body.String())
		}
		return res.Body.String()
	}
	checkSearch(http.StatusOK)
	var legacyCount int
	if err := sp.db.QueryRow("SELECT count(*) FROM kb_objects").Scan(&legacyCount); err != nil || legacyCount != 0 {
		t.Fatalf("legacy catalog still holds served contents: %d %v", legacyCount, err)
	}

	move := callKBPlacement(mux, http.MethodPost, "/api/super/kb/machine", "test-tok", `{"machine":"`+machine.ID+`"}`)
	if move.Code != http.StatusOK || !strings.Contains(move.Body.String(), `"state":"moving"`) {
		t.Fatalf("move: %d %s", move.Code, move.Body.String())
	}
	checkSearch(http.StatusServiceUnavailable)
	stepKBPlacement(t, placement)
	stepKBPlacement(t, placement)
	stepKBPlacement(t, placement)
	checkSearch(http.StatusOK)
	if _, err := os.Stat(filepath.Join(node.livePath(), kbRuntimeDBFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(placement.local.livePath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("hub retained runtime contents: %v", err)
	}

	sp.s.auths = newAuth(sp.db, "test-tok")
	sp.s.auths.devices[hashToken("external")] = &Device{Kind: "machine", ID: "untrusted"}
	ext := callKBPlacement(mux, http.MethodGet, "/api/super/kb/search?q=survives", "external", "")
	if ext.Code != http.StatusOK || !strings.Contains(ext.Body.String(), `"external":true`) || strings.Contains(ext.Body.String(), legacy.Text) {
		t.Fatalf("remote query escaped public scope: %d %s", ext.Code, ext.Body.String())
	}
	raw := httptest.NewRecorder()
	node.serveNode(raw, httptest.NewRequest(http.MethodGet, kbOwnerPath+"capability", nil))
	if raw.Code != http.StatusNotFound {
		t.Fatalf("node API accepted request outside authenticated tunnel: %d", raw.Code)
	}

	sp.s.herdr.detach(machine.ID, machine)
	node.pause()
	placement.mu.Lock()
	err := placement.step(t.Context())
	placement.mu.Unlock()
	if err == nil {
		t.Fatal("disconnected node unexpectedly answered")
	}
	offline := callKBPlacement(mux, http.MethodGet, "/api/super/kb/search?q=survives", "test-tok", "")
	if offline.Code != http.StatusServiceUnavailable || !strings.Contains(offline.Body.String(), errKBOwnerOffline.Error()) ||
		!sp.kbRouterEnabled() {
		t.Fatalf("Router offline handling: %d %s", offline.Code, offline.Body.String())
	}
	stepFrame := callKBPlacement(mux, http.MethodGet, "/api/super/kb/settings", "test-tok", "")
	if !strings.Contains(stepFrame.Body.String(), `"state":"offline"`) {
		t.Fatalf("settings did not show offline: %s", stepFrame.Body.String())
	}

	machine.Online = true
	sp.s.herdr.attach(machine)
	stepKBPlacement(t, placement)
	checkSearch(http.StatusOK)
	epoch := placement.view.Load().Epoch
	move = callKBPlacement(mux, http.MethodPost, "/api/super/kb/machine", "test-tok", `{"machine":""}`)
	if move.Code != http.StatusOK || !strings.Contains(move.Body.String(), `"target":""`) {
		t.Fatalf("move back: %d %s", move.Code, move.Body.String())
	}
	stepKBPlacement(t, placement)
	stepKBPlacement(t, placement)
	stepKBPlacement(t, placement)
	checkSearch(http.StatusOK)
	if placement.view.Load().Epoch <= epoch || placement.view.Load().Machine != "" {
		t.Fatalf("hub failed to regain ownership: %+v", placement.view.Load())
	}
	if _, err := node.activate(t.Context(), kbOwnerConfig{Epoch: epoch}, false); err == nil {
		t.Fatal("old ownership generation restarted after move")
	}
}

func TestKBWholeMachineLeasePausesAndRejectsLateCalls(t *testing.T) {
	o := &kbOwnerRuntime{root: t.TempDir()}
	if err := o.createStage(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	if err := writeKBOwnerRecord(o.stagePath(), kbOwnerRecord{Epoch: 5, Frozen: true}); err != nil {
		t.Fatal(err)
	}
	cfg := kbOwnerConfig{Epoch: 5, Settings: kbSettings{Enabled: true}, Rules: defaultKBRules()}
	if _, err := o.activate(t.Context(), cfg, true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		if err := o.closeLocked(); err != nil {
			t.Error(err)
		}
	})
	o.mu.Lock()
	o.expires = time.Now().Add(-time.Second)
	o.mu.Unlock()
	rec := httptest.NewRecorder()
	o.serve(rec, httptest.NewRequest(http.MethodGet, "/api/kb/entries", nil), 5, kbResourceCaller{})
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), errKBOwnerOffline.Error()) {
		t.Fatalf("expired owner accepted request: %d %s", rec.Code, rec.Body.String())
	}
	if err := o.resumeGeneration(5, 6); err != nil {
		t.Fatal(err)
	}
	cfg.Epoch = 6
	if _, err := o.activate(t.Context(), cfg, false); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	o.serve(rec, httptest.NewRequest(http.MethodPost, "/api/super/kb/note", nil), 5, kbResourceCaller{internal: true})
	if !strings.Contains(rec.Body.String(), errKBOwnerGeneration.Error()) {
		t.Fatalf("old epoch accepted write: %d %s", rec.Code, rec.Body.String())
	}
	if err := o.importStage(context.Background(), 5, strings.NewReader("stale")); !errors.Is(err, errKBOwnerGeneration) {
		t.Fatalf("old epoch accepted staging archive: %v", err)
	}
}

func TestKBNodeRuntimeIsScopedToItsPairing(t *testing.T) {
	home := t.TempDir()
	pairing := nodeConfig{Hub: "https://hub.example", ID: "node", Token: "synthetic-first-pairing"}
	baseline := kbPairedRuntimeRoot(home, pairing)
	pairing.Hub = "https://same-hub.example"
	if kbPairedRuntimeRoot(home, pairing) != baseline {
		t.Fatal("a hub URL change orphaned the paired knowledge base")
	}
	pairing.Token = "synthetic-new-pairing"
	if kbPairedRuntimeRoot(home, pairing) == baseline {
		t.Fatal("a new pairing could inherit an old hub's archive")
	}
}
