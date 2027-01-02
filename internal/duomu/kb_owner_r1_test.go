package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestKBNodeResourceDispatchKeepsOperationAndCallerBoundaries(t *testing.T) {
	var calls int
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/super/kb/show/{id}", func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.PathValue("id") != "archive-123" || r.URL.Query().Get("q") != "example" {
			t.Error("registered operation lost its parameters")
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/kb/entries", func(w http.ResponseWriter, _ *http.Request) {
		t.Error("external caller reached browser-only operation")
	})
	for _, tc := range []struct {
		pattern string
		id      string
		status  int
	}{
		{"GET /api/super/kb/show/{id}", "archive-123", http.StatusNoContent},
		{"GET /api/super/kb/show/{id}", "archive/part", http.StatusNotFound},
		{"GET /api/kb/entries", "", http.StatusNotFound},
		{"GET /api/super/kb/unknown", "", http.StatusNotFound},
	} {
		req := httptest.NewRequest(http.MethodGet, kbOwnerPath+"resource?q=example", nil)
		req.Pattern = tc.pattern
		req.SetPathValue("id", tc.id)
		rec := httptest.NewRecorder()
		kbDispatchResource(mux, rec, req, kbResourceCaller{})
		if rec.Code != tc.status {
			t.Fatalf("operation %s: status %d, want %d", tc.pattern, rec.Code, tc.status)
		}
	}
	if calls != 1 {
		t.Fatalf("allowed operation calls = %d, want 1", calls)
	}
}

func TestKBNodeClientDoesNotFollowRedirects(t *testing.T) {
	requests := 0
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		header := make(http.Header)
		header.Set("Location", "/different")
		return &http.Response{StatusCode: http.StatusFound, Header: header, Request: req}, nil
	})}
	req, err := http.NewRequest(http.MethodGet, "http://node"+kbOwnerPath+"resource", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := kbDoNode(client, req)
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if requests != 1 || resp.StatusCode != http.StatusFound || client.CheckRedirect != nil {
		t.Fatalf("redirect was followed or shared client changed: calls=%d status=%d", requests, resp.StatusCode)
	}
}

func makeKBActiveRuntime(t *testing.T, epoch uint64) (*kbOwnerRuntime, kbOwnerConfig) {
	t.Helper()
	o := &kbOwnerRuntime{root: t.TempDir()}
	if err := o.createStage(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	if err := writeKBOwnerRecord(o.stagePath(), kbOwnerRecord{Epoch: epoch, Frozen: true}); err != nil {
		t.Fatal(err)
	}
	cfg := kbOwnerConfig{Epoch: epoch, Settings: kbSettings{Enabled: true}, Rules: defaultKBRules()}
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
	return o, cfg
}

func TestKBNodeRenewalContinuesDuringResourceRequest(t *testing.T) {
	o, cfg := makeKBActiveRuntime(t, 5)
	started, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/kb/entries/{id}/sources/recover", func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
			t.Error("active lease unexpectedly revoked")
		}
	})
	o.resource = mux
	defer func() { close(release); <-finished }()
	go func() {
		defer close(finished)
		req := httptest.NewRequest(http.MethodPost, kbOwnerPath+"resource", nil)
		req.Pattern = "POST /api/kb/entries/{id}/sources/recover"
		req.SetPathValue("id", "archive")
		o.serve(httptest.NewRecorder(), req, cfg.Epoch, kbResourceCaller{human: true})
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("resource request did not start")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	renewed := make(chan error, 1)
	go func() { _, err := o.activate(ctx, cfg, false); renewed <- err }()
	select {
	case err := <-renewed:
		if err != nil {
			t.Fatalf("refresh failed during resource request: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("refresh waited for resource completion")
	}
}

func TestKBNodePauseErasesProviderAndProxyAndRejectsRetry(t *testing.T) {
	o, cfg := makeKBActiveRuntime(t, 5)
	cfg.Settings.ProviderID, cfg.Settings.Model = "fixture", "summary"
	cfg.Provider = &SmallModelProvider{ID: "fixture", Models: []string{"summary"}, ProxyURL: "http://proxy.example:8080"}
	cfg.Key = "fixture-key"
	if _, err := o.activate(t.Context(), cfg, false); err != nil {
		t.Fatal(err)
	}
	if _, err := o.model.client.httpClientForProxy(cfg.Provider.ProxyURL); err != nil {
		t.Fatal(err)
	}
	if err := o.pauseEpoch(cfg.Epoch); err != nil {
		t.Fatal(err)
	}
	p, key, available := o.model.providerWithSecret("fixture")
	if available || key != "" || p.ProxyURL != "" || len(o.model.client.proxyClients) != 0 {
		t.Fatal("paused owner kept model credentials or proxy transports")
	}
	if err := o.retryGeneration(cfg.Epoch); !errors.Is(err, errKBOwnerOffline) {
		t.Fatalf("paused owner accepted retry: %v", err)
	}
}

func TestKBNodeBindingWakesUnattemptedQueue(t *testing.T) {
	o, cfg := makeKBActiveRuntime(t, 5)
	if err := o.engine.ingest.enqueueJob(kbLaneTopic, "archive", "input"); err != nil {
		t.Fatal(err)
	}
	if _, err := o.engine.db.Exec("UPDATE kb_jobs SET next_run_at=2000000000"); err != nil {
		t.Fatal(err)
	}
	cfg.Settings.Version++
	cfg.Settings.ProviderID, cfg.Settings.Model = "fixture", "summary"
	cfg.Provider = &SmallModelProvider{ID: "fixture", Models: []string{"summary"}}
	if _, err := o.activate(t.Context(), cfg, false); err != nil {
		t.Fatal(err)
	}
	var next int64
	if err := o.engine.db.QueryRow("SELECT next_run_at FROM kb_jobs").Scan(&next); err != nil || next != 0 {
		t.Fatalf("new model did not wake queue: next=%d err=%v", next, err)
	}
}

func TestKBMoveWaitsForHeartbeatRatherThanReportingMigration(t *testing.T) {
	_, p, _, _, _ := kbTestPlacement(t)
	stepKBPlacement(t, p)
	p.mu.Lock()
	entered := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		close(entered)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		result <- p.requestMove(ctx, "")
	}()
	<-entered
	select {
	case err := <-result:
		p.mu.Unlock()
		t.Fatalf("ordinary heartbeat produced migration conflict: %v", err)
	case <-time.After(40 * time.Millisecond):
		p.mu.Unlock()
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

func TestKBDisabledOfflineOwnerStaysOff(t *testing.T) {
	sp, p, node, machine, mux := kbTestPlacement(t)
	fixtureKBProvider(sp)
	if err := sp.kb.saveModel(kbModelSelection{Version: sp.kb.currentSettings().Version, ProviderID: "fixture", Model: "summary"}); err != nil {
		t.Fatal(err)
	}
	stepKBPlacement(t, p)
	if err := p.requestMove(t.Context(), machine.ID); err != nil {
		t.Fatal(err)
	}
	stepKBPlacement(t, p)
	stepKBPlacement(t, p)
	sp.s.herdr.detach(machine.ID, machine)
	cfg := sp.kb.currentSettings()
	cfg.Enabled = false
	settings := callKBPlacement(mux, http.MethodPost, "/api/super/kb/settings", "test-tok", `{"enabled":false,"version":`+strconv.FormatInt(cfg.Version, 10)+`}`)
	if settings.Code != http.StatusOK || !strings.Contains(settings.Body.String(), `"status":"off"`) {
		t.Fatalf("disabling offline owner did not report off: %d %s", settings.Code, settings.Body.String())
	}
	if p.view.Load().Status != kbStatusOff || p.configuration(p.view.Load().Epoch).Provider != nil || sp.kbRouterEnabled() {
		t.Fatalf("disabled placement is active: %+v", p.view.Load())
	}
	node.pause()
	stepKBPlacement(t, p)
}

func TestKBMaintenanceCatchesUpAfterDowntime(t *testing.T) {
	o, _ := makeKBActiveRuntime(t, 5)
	now := time.Now().Truncate(time.Second)
	if err := kbPutKV(o.engine.db, kbMaintenanceKey, now.Add(-48*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	old := &kbObject{
		ID: "expired", Kind: kbKindChat, Status: kbObjectActive,
		Path: "chats/expired/messages.md", Title: "Expired archive", ExpireAt: now.Add(-time.Hour).Unix(),
	}
	if err := (&kbObjectStore{db: o.engine.db}).upsert(old); err != nil {
		t.Fatal(err)
	}
	if next, err := o.engine.maintainIfDue(t.Context(), now); err != nil || !next.Equal(now.Add(kbMaintenanceInterval)) {
		t.Fatalf("catch-up next=%v error=%v", next, err)
	}
	if _, err := (&kbObjectStore{db: o.engine.db}).get(old.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expired object survived catch-up: %v", err)
	}
	if next, err := o.engine.maintainIfDue(t.Context(), now.Add(time.Hour)); err != nil || !next.Equal(now.Add(kbMaintenanceInterval)) {
		t.Fatalf("maintenance was not persisted: next=%v error=%v", next, err)
	}
}

func TestKBLateClaimCannotWriteAndReopenedOwnerRequeues(t *testing.T) {
	o, cfg := makeKBActiveRuntime(t, 5)
	engine := o.engine
	obj := &kbObject{ID: "claim", Kind: kbKindChat, Status: kbObjectActive,
		Path: "chats/claim/messages.md", Title: "Claimed archive", InputHash: "fixture-input"}
	if err := (&kbObjectStore{db: engine.db}).upsert(obj); err != nil {
		t.Fatal(err)
	}
	if err := engine.ingest.enqueueJob(kbLaneTopic, obj.ID, obj.InputHash); err != nil {
		t.Fatal(err)
	}
	job := kbJob{Lane: kbLaneTopic, ObjectID: obj.ID, InputHash: obj.InputHash}
	if err := engine.db.QueryRow("SELECT job_id FROM kb_jobs").Scan(&job.ID); err != nil {
		t.Fatal(err)
	}
	for _, expiry := range []time.Time{time.Now().Add(-time.Second), time.Now().Add(time.Minute)} {
		job.LeaseUntil = expiry.Unix()
		storedLease := job.LeaseUntil
		if expiry.After(time.Now()) {
			storedLease++
		}
		if _, err := engine.db.Exec("UPDATE kb_jobs SET status='running', lease_until=?", storedLease); err != nil {
			t.Fatal(err)
		}
		raw := json.RawMessage(`{"points":[{"topic":"Example","path":[],"kind":"fact","text":"Late result","why":"","when":""}]}`)
		if err := engine.ingest.applyGenerated(t.Context(), job, obj, raw); !errors.Is(err, errKBStaleClaim) {
			t.Fatalf("late model reply was accepted: %v", err)
		}
	}
	if n, err := (&kbObjectStore{db: engine.db}).kindCounts(kbKindTopic, []string{kbObjectActive}); err != nil || n != 0 {
		t.Fatalf("late reply left generated objects: %d %v", n, err)
	}
	o.mu.Lock()
	err := o.closeLocked()
	o.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.activate(t.Context(), cfg, false); err != nil {
		t.Fatal(err)
	}
	var status string
	var lease int64
	if err := o.engine.db.QueryRow("SELECT status,lease_until FROM kb_jobs WHERE job_id=?", job.ID).Scan(&status, &lease); err != nil || status != kbJobPending || lease != 0 {
		t.Fatalf("reopened owner did not requeue job: %s %d %v", status, lease, err)
	}
}

func TestKBLegacyTargetIsOnlyATransitionalModelRoute(t *testing.T) {
	sp, p, _, _, _ := kbTestPlacement(t)
	stepKBPlacement(t, p)
	p.record.LegacyTarget = "old-choice"
	p.publish(kbStatusOn, p.view.Load().Owner)
	if got := p.configuration(p.record.Epoch).Settings.Machine; got != "old-choice" || p.uiStatus().Machine != "" {
		t.Fatalf("legacy route %q was treated as data placement", got)
	}
	if err := p.requestMove(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	if got := p.configuration(p.record.Epoch).Settings.Machine; got != "" || p.uiStatus().LegacyTarget != "" {
		t.Fatalf("confirmation retained obsolete model route %q", got)
	}
	if !sp.kbRouterEnabled() {
		t.Fatal("confirming the current owner disabled search")
	}
}

func fixtureKBProvider(sp *Super) {
	host := &extHost{home: sp.dir}
	host.smallModel = &smallModelHost{h: host, providers: []SmallModelProvider{
		{ID: "fixture", Models: []string{"summary"}, BaseURL: "https://provider.example", ProxyURL: "http://proxy.example:8080"},
	}}
	sp.s.setExt(host)
}

func TestKBPlacementSaveSynchronizesModelAndRetryRequiresBinding(t *testing.T) {
	sp, p, _, _, mux := kbTestPlacement(t)
	stepKBPlacement(t, p)
	retry := callKBPlacement(mux, http.MethodPost, "/api/super/kb/model/retry", "test-tok", "{}")
	if retry.Code != http.StatusConflict {
		t.Fatalf("unbound model retry: %d %s", retry.Code, retry.Body)
	}
	fixtureKBProvider(sp)
	version := strconv.FormatInt(sp.kb.currentSettings().Version, 10)
	save := callKBPlacement(mux, http.MethodPost, "/api/super/kb/model", "test-tok",
		`{"version":`+version+`,"provider_id":"fixture","model":"summary"}`)
	if save.Code != http.StatusOK || p.local.engine.currentSettings().Model != "summary" {
		t.Fatalf("save response preceded runtime synchronization: %d %s", save.Code, save.Body)
	}
}
