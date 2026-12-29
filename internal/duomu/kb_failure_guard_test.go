package duomu

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestKBFailureGuardIngestRestartAndResume(t *testing.T) {
	sp, p, _, _, mux := kbTestPlacement(t)
	sp.kb.stop()
	stepKBPlacement(t, p)
	o := p.local
	e := o.engine
	// Drive the worker explicitly and stop it between the second and third
	// failure, so a fresh engine has to load the interrupted streak.
	e.cancel()
	e.wg.Wait()
	for n := range 5 {
		if _, err := e.db.Exec(`INSERT INTO kb_outbox(event_id,source,ref,payload_json,status,attempt,next_at,created_at)
		VALUES(?,?,?,'private-corrupt-payload','pending',0,0,?)`, fmt.Sprint(n), "ext:larkx", "conv", n); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.ingest.drainDue(t.Context(), 2); err != nil {
		t.Fatal(err)
	}
	if e.pauseReason() != "" {
		t.Fatal("paused before threshold")
	}
	restart := func() *kbEngine {
		t.Helper()
		o.mu.Lock()
		err := o.closeLocked()
		o.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		stepKBPlacement(t, p)
		o.engine.cancel()
		o.engine.wg.Wait()
		return o.engine
	}
	e = restart()
	if err := e.ingest.drainDue(t.Context(), 50); err != nil {
		t.Fatal(err)
	}
	e = restart()
	if err := e.ingest.drainDue(t.Context(), 50); err != nil {
		t.Fatal(err)
	}
	view, err := o.readViewLocked(t.Context())
	if err != nil || !view.Ingestion.Paused || view.Ingestion.Failed != 3 || view.Ingestion.Pending != 2 || !strings.Contains(view.Error, "invalid_json") || strings.Contains(view.Error, "private") || view.Generation.State != "paused" {
		t.Fatalf("paused status %+v err=%v", view, err)
	}
	if _, err := o.ingest(p.record.Epoch, nil); !errors.Is(err, errKBProcessingPaused) {
		t.Fatalf("delivery while paused: %v", err)
	}
	if err := o.resumeProcessing(p.record.Epoch + 1); !errors.Is(err, errKBOwnerOffline) {
		t.Fatalf("wrong epoch: %v", err)
	}
	sp.s.auths = newAuth(sp.db, "test-tok")
	sp.s.auths.devices[hashToken("external")] = &Device{Kind: "browser", ID: "test-browser"}
	const resume = "/api/super/kb/recovery"
	const action = `{"action":"resume-processing"}`
	if rec := callKBPlacement(mux, http.MethodPost, resume, "external", action); rec.Code != http.StatusForbidden {
		t.Fatalf("non-master resume: %d", rec.Code)
	}
	if rec := callKBPlacement(mux, http.MethodGet, "/api/super/kb/settings", "external", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "processing_paused") || !strings.Contains(rec.Body.String(), "invalid_json") || strings.Contains(rec.Body.String(), "private-corrupt-payload") {
		t.Fatalf("paused settings: %d %s", rec.Code, rec.Body.String())
	}
	sp.s.ha = &haManager{role: "standby"}
	if rec := callKBPlacement(mux, http.MethodPost, resume, "test-tok", action); rec.Code != http.StatusConflict || e.pauseReason() == "" {
		t.Fatalf("standby resume: %d", rec.Code)
	}
	sp.s.ha = nil
	if rec := callKBPlacement(mux, http.MethodPost, resume, "test-tok", action); rec.Code != http.StatusOK {
		t.Fatalf("resume: %d %s", rec.Code, rec.Body.String())
	}
	e = restart()
	if err := e.ingest.drainDue(t.Context(), 50); err != nil {
		t.Fatal(err)
	}
	view, err = o.readViewLocked(t.Context())
	if err != nil || view.Ingestion.Paused || view.Ingestion.Failed != 5 || view.Ingestion.Pending != 0 {
		t.Fatalf("after resume: %+v %v", view, err)
	}
}

func TestKBFailureGuardGenerationStopsWithinBatch(t *testing.T) {
	sp, _ := newKBTestEnv(t)
	startKBEngine(t, sp)
	e := sp.kb
	e.cancel()
	e.wg.Wait()
	fake := &kbFakeExecutor{err: context.DeadlineExceeded}
	e.executor = fake
	for n := range 5 {
		if err := e.ingest.enqueue(kbEvent{Source: "ext:larkx", Ref: fmt.Sprint(n), MsgID: "m", ChatKind: "dm", Text: "text"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.ingest.drainDue(t.Context(), 10); err != nil {
		t.Fatal(err)
	}
	objs, err := (&kbObjectStore{db: e.db}).list(nil, 10)
	if err != nil || len(objs) != 5 {
		t.Fatalf("objects=%d err=%v", len(objs), err)
	}
	for _, obj := range objs {
		if err := e.ingest.enqueueJob(kbLaneCompress, obj.ID, obj.InputHash); err != nil {
			t.Fatal(err)
		}
	}
	e.recordAttempt(true, kbJobFailure(context.DeadlineExceeded, 1))
	e.recordAttempt(true, kbJobDiagnostic{})
	for range 2 {
		if err := e.ingest.runDueJobs(t.Context(), 10); err != nil {
			t.Fatal(err)
		}
	}
	if len(fake.calls) != 3 || !strings.Contains(e.pauseReason(), "timeout") {
		t.Fatalf("calls=%d reason=%s", len(fake.calls), e.pauseReason())
	}
	var untouched int
	if err := e.db.QueryRow("SELECT count(*) FROM kb_jobs WHERE status='pending' AND attempt=0").Scan(&untouched); err != nil || untouched != 2 {
		t.Fatalf("untouched=%d err=%v", untouched, err)
	}
}
