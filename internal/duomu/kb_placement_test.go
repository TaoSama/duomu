package duomu

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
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
	deadline := time.Now().Add(2 * time.Second)
	for {
		stepKBPlacement(t, placement)
		if placement.view.Load().Status == kbStatusOn {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("reconnected owner did not become ready: %+v", placement.view.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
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
	expired := o.expires
	o.expiry.Store(&expired)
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

func TestKBWholeMachineFailedCopyRestoresSource(t *testing.T) {
	sp, p, node, _, mux := kbTestPlacement(t)
	sp.kb.stop()
	stepKBPlacement(t, p)

	server := &Server{kbRuntimeNode: node, node: true}
	remote := kbNodeTunnelHandler(server.NodeRoutes())
	var rejectImport atomic.Bool
	rejectImport.Store(true)
	herdr, machine := remoteNode(t, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == kbOwnerPath+"import" && rejectImport.Load() {
			// Let the source finish freezing before failing the destination.
			if _, err := io.Copy(io.Discard, r.Body); err != nil {
				t.Errorf("read test snapshot: %v", err)
			}
			w.WriteHeader(http.StatusInsufficientStorage)
			return
		}
		remote.ServeHTTP(w, r)
	}), false)
	sp.s.herdr = herdr

	before := p.view.Load().Epoch
	move := callKBPlacement(mux, http.MethodPost, "/api/super/kb/machine", "test-tok", `{"machine":"`+machine.ID+`"}`)
	if move.Code != http.StatusOK {
		t.Fatalf("move start failed: %d %s", move.Code, move.Body.String())
	}
	p.mu.Lock()
	err := p.step(t.Context())
	p.mu.Unlock()
	if err == nil || p.record.Stage != kbPlacementResume {
		t.Fatalf("failed copy did not retain source ownership: %+v %v", p.record, err)
	}
	stepKBPlacement(t, p)
	settings := callKBPlacement(mux, http.MethodGet, "/api/super/kb/settings", "test-tok", "")
	if p.view.Load().Machine != "" || p.view.Load().Epoch <= before || !strings.Contains(settings.Body.String(), `"state":"error"`) {
		t.Fatalf("source state was not recovered: %+v %s", p.view.Load(), settings.Body.String())
	}
	query := callKBPlacement(mux, http.MethodGet, "/api/super/kb/search?q=placement", "test-tok", "")
	if query.Code != http.StatusOK {
		t.Fatalf("failed copy left the source unusable: %d %s", query.Code, query.Body.String())
	}
	rejectImport.Store(false)
	move = callKBPlacement(mux, http.MethodPost, "/api/super/kb/machine", "test-tok", `{"machine":"`+machine.ID+`"}`)
	if move.Code != http.StatusOK {
		t.Fatalf("retry start failed: %d %s", move.Code, move.Body.String())
	}
	stepKBPlacement(t, p)
	stepKBPlacement(t, p)
	if p.view.Load().Machine != machine.ID || p.view.Load().Status != kbStatusOn {
		t.Fatalf("retry failed: %+v", p.view.Load())
	}
}

func TestKBPlacementPublishIgnoresFreshResponseDetails(t *testing.T) {
	_, p, _, _, _ := kbTestPlacement(t)
	owner := func() kbOwnerView {
		generation := kbGenerationStatus{State: "failed", Failed: 1}
		generation.Response = &smallModelResponseDetails{Status: "incomplete"}
		return kbOwnerView{Status: kbStatusOn, Rev: 3, Generation: generation}
	}
	p.publish(kbStatusOn, owner())
	rev := p.view.Load().Rev
	p.publish(kbStatusOn, owner())
	if got := p.view.Load().Rev; got != rev {
		t.Fatalf("rev = %d, want %d after unchanged heartbeat", got, rev)
	}
}

func kbTestPermits(t *testing.T, sp *Super) int {
	t.Helper()
	var permits int
	if err := sp.db.QueryRow("SELECT COUNT(*) FROM kb_source_permit").Scan(&permits); err != nil {
		t.Fatal(err)
	}
	return permits
}

func addExpiredKBTestPermit(t *testing.T, sp *Super, locator string) {
	t.Helper()
	if _, err := sp.db.Exec("INSERT INTO kb_source_permit(source,ref,locator,expires_at) VALUES('chat','main',?,1)", locator); err != nil {
		t.Fatal(err)
	}
}

func TestKBPlacementOffSkipsIngressPrune(t *testing.T) {
	for _, stage := range []string{kbPlacementInit, kbPlacementReady} {
		t.Run(stage, func(t *testing.T) {
			sp, _ := newKBTestEnv(t)
			p, err := newKBPlacement(sp.s, sp.dir)
			if err != nil {
				t.Fatal(err)
			}
			p.record.Stage = stage
			addExpiredKBTestPermit(t, sp, "1")
			p.mu.Lock()
			_ = p.step(t.Context()) // a ready owner may fail to refresh here; only the prune matters
			p.mu.Unlock()
			if permits := kbTestPermits(t, sp); permits != 1 {
				t.Fatalf("permits = %d, want KB off to leave sup.db untouched", permits)
			}
		})
	}
}

func TestKBPlacementPrunesIngressOncePerMinute(t *testing.T) {
	sp, p, _, _, _ := kbTestPlacement(t)
	addExpiredKBTestPermit(t, sp, "1")
	stepKBPlacement(t, p)
	if permits := kbTestPermits(t, sp); permits != 0 {
		t.Fatalf("first step left %d expired permits", permits)
	}
	addExpiredKBTestPermit(t, sp, "2")
	stepKBPlacement(t, p)
	if permits := kbTestPermits(t, sp); permits != 1 {
		t.Fatalf("permits = %d, want the next prune to wait a minute", permits)
	}
	p.lastPrune = p.lastPrune.Add(-kbIngressPruneEvery)
	stepKBPlacement(t, p)
	if permits := kbTestPermits(t, sp); permits != 0 {
		t.Fatalf("permits = %d after the minute passed", permits)
	}
}

func TestKBIngressPruneUsesIndexes(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	if _, err := newKBPlacement(sp.s, sp.dir); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"DELETE FROM kb_source_permit WHERE (source,ref,locator) IN (SELECT source,ref,locator FROM kb_source_delivery WHERE " + kbIngressUndeliverable + ")",
		"DELETE FROM kb_source_delivery WHERE " + kbIngressUndeliverable,
		"DELETE FROM kv WHERE k=? AND NOT EXISTS(SELECT 1 FROM kb_source_delivery WHERE inbox_digest='')",
		"DELETE FROM kb_source_permit WHERE expires_at<=?",
	} {
		rows, err := sp.db.Query("EXPLAIN QUERY PLAN "+query, 1)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(detail, "SCAN kb_source_") {
				t.Errorf("%s: %s", query, detail)
			}
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestKBPlacementReportsReachableFailuresAsErrors(t *testing.T) {
	t.Run("node answers 503", func(t *testing.T) {
		sp, _ := newKBTestEnv(t)
		startKBEngine(t, sp)
		p, err := newKBPlacement(sp.s, sp.dir)
		if err != nil {
			t.Fatal(err)
		}
		hub, machine := remoteNode(t, nil, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "busy", http.StatusServiceUnavailable)
		}), false)
		sp.s.herdr = hub
		p.record.Machine = machine.ID
		if _, err := p.refreshReady(t.Context()); err == nil {
			t.Fatal("refresh succeeded against a failing node")
		}
		if got := p.view.Load().Status; got != kbStatusError {
			t.Fatalf("status = %q, want error for an online node", got)
		}
		hub.detach(machine.ID, machine)
		if _, err := p.refreshReady(t.Context()); err == nil {
			t.Fatal("refresh succeeded against a detached node")
		}
		if got := p.view.Load().Status; got != "offline" {
			t.Fatalf("status = %q, want offline once the node is gone", got)
		}
	})
	t.Run("local resume fails", func(t *testing.T) {
		sp, _ := newKBTestEnv(t)
		p, err := newKBPlacement(sp.s, sp.dir)
		if err != nil {
			t.Fatal(err)
		}
		p.record.Epoch, p.record.Previous = 2, &kbOldOwner{Epoch: 1}
		if err := p.resumeSource(t.Context()); err == nil {
			t.Fatal("resume succeeded without a stored generation")
		}
		if got := p.view.Load().Status; got != kbStatusError {
			t.Fatalf("status = %q, want error for the hub's own owner", got)
		}
	})
}
