package duomu

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
)

func TestKBRecoveryBudgetCountsAttemptsAcrossRestart(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			http.Redirect(w, r, "/redirect", http.StatusTemporaryRedirect)
		case 2:
			http.Error(w, "busy", http.StatusTooManyRequests)
		default:
			if _, err := w.Write([]byte(`{"choices":[{"message":{"content":"{}"}}]}`)); err != nil {
				t.Error(err)
			}
		}
	}))
	defer server.Close()
	o, cfg := makeKBActiveRuntime(t, 3)
	request := smallModelCall{proto: smallModelProtoOpenAIChat, baseURL: server.URL, model: "test"}
	activate := func(limit, used int) {
		t.Helper()
		cfg.Recovery = &kbRecoveryBudget{ID: "drill", Limit: limit}
		view, err := o.activateWithRefresh(t.Context(), cfg, false, true)
		if err != nil || view.Recovery == nil || view.Recovery.Limit != limit || view.Recovery.Used != used {
			t.Fatalf("activate: %+v err=%v", view.Recovery, err)
		}
	}
	activate(0, 0)
	if _, err := o.model.callProtocol(t.Context(), request); !errors.Is(err, errKBModelUnbound) || calls.Load() != 0 {
		t.Fatalf("unapproved request: %v, calls=%d", err, calls.Load())
	}
	activate(2, 0)
	bad := request
	bad.baseURL = ""
	if _, err := o.model.callProtocol(t.Context(), bad); err == nil {
		t.Fatal("invalid local request succeeded")
	}
	activate(2, 0)
	for i := 1; i <= 2; i++ {
		if _, err := o.model.callProtocol(t.Context(), request); err == nil || calls.Load() != int32(i) {
			t.Fatalf("attempt %d err=%v calls=%d", i, err, calls.Load())
		}
	}
	activate(2, 2)
	o.mu.Lock()
	err := o.closeLocked()
	o.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	activate(2, 2)
	if _, err := o.model.callProtocol(t.Context(), request); !errors.Is(err, errKBModelUnbound) {
		t.Fatalf("restart bypassed budget: %v", err)
	}
	activate(kbRecoveryDefaultCeiling, 2)
	var wg sync.WaitGroup
	for range 64 {
		wg.Go(func() {
			if _, err := o.model.callProtocol(t.Context(), request); err != nil && !errors.Is(err, errKBModelUnbound) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if calls.Load() != 30 {
		t.Fatalf("upstream requests = %d, want 30", calls.Load())
	}
	activate(30, 30)
}

func TestKBRecoveryBudgetRejectsResetAndStaleWriter(t *testing.T) {
	o, cfg := makeKBActiveRuntime(t, 2)
	meter := o.model.recovery
	ctx := t.Context()
	cfg.Recovery = &kbRecoveryBudget{ID: "a", Limit: 2}
	if _, err := o.activate(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	stale, err := openKBRecoveryMeter(o.engine.db)
	if err != nil {
		t.Fatal(err)
	}
	if err := meter.reserve(ctx, "a", nil); err != nil {
		t.Fatal(err)
	}
	if err := stale.reserve(ctx, "a", nil); !errors.Is(err, errKBRecoveryConflict) {
		t.Fatalf("stale process reserved the same call: %v", err)
	}
	for _, input := range []*kbRecoveryBudget{
		nil, {}, {ID: "b", Limit: 30}, {ID: "b", Release: true}, {ID: "a", Limit: 31}, {ID: "a", Limit: 1},
	} {
		cfg.Recovery = input
		if _, err := o.activate(ctx, cfg, false); !errors.Is(err, errKBRecoveryConflict) {
			t.Fatalf("accepted reset %+v: %v", input, err)
		}
	}
	cfg.Recovery = &kbRecoveryBudget{ID: "a", Release: true}
	for range 2 {
		v, err := o.activate(ctx, cfg, false)
		if err != nil || v.Recovery == nil || !v.Recovery.Release || v.Recovery.Used != 1 || v.Recovery.Limit != 2 {
			t.Fatalf("release confirmation %+v err=%v", v.Recovery, err)
		}
	}
	if err := meter.configure(ctx, &kbRecoveryBudget{ID: "a", Limit: 30}); !errors.Is(err, errKBRecoveryConflict) {
		t.Fatalf("replayed released campaign: %v", err)
	}
	cfg.Recovery = nil
	if v, err := o.activate(ctx, cfg, false); err != nil || v.Recovery != nil {
		t.Fatalf("normal operation after release %+v err=%v", v.Recovery, err)
	}
}

func TestKBRecoveryBudgetLeavesWaitingJobsPending(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	meter, err := openKBRecoveryMeter(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	if err := meter.configure(t.Context(), &kbRecoveryBudget{ID: "test", Limit: 1}); err != nil {
		t.Fatal(err)
	}
	if err := meter.reserve(t.Context(), "test", nil); err != nil {
		t.Fatal(err)
	}
	sp.kb.recovery = meter
	sp.kb.executor = &kbSmallModelExecutor{host: &kbOwnerModel{recovery: meter}, settingsFn: sp.kb.currentSettings}
	sp.kb.modelAvailable = func(kbSettings) bool { return true }
	startKBEngine(t, sp)
	kbJobObject(t, sp)
	if err := sp.kb.ingest.runDueJobs(t.Context(), 10); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := sp.db.QueryRow("SELECT count(*) FROM kb_jobs WHERE status='pending' AND attempt=0 AND lease_until=0 AND last_error=''").Scan(&n); err != nil || n != 1 {
		t.Fatalf("pending jobs=%d err=%v", n, err)
	}
}

func TestKBRecoveryBudgetCorruptLedgerFailsClosed(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	if err := kbPutKV(sp.db, kbRecoveryBudgetKey, kbRecoveryBudget{ID: "invalid", Limit: 31}); err != nil {
		t.Fatal(err)
	}
	if _, err := openKBRecoveryMeter(sp.db); !errors.Is(err, errKBRecoveryConflict) {
		t.Fatalf("invalid budget accepted: %v", err)
	}
}
