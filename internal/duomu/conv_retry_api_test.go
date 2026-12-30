package duomu

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestSuperConvRetryChannelNoDeadlockWithoutSavedExtSetting(t *testing.T) {
	sp, h, srv := newConvRetryTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }

	// P0 reproducer: NO saved ExtSetting for larkx, manifest defaults to machineRouter.
	m := &ExtManifest{ID: larkxID, Local: false}
	m.Defaults.Machine = machineRouter
	m.Defaults.Handler = handlerAgent
	h.mu.Lock()
	delete(h.sets, larkxID)
	h.cat[larkxID] = m
	h.mu.Unlock()

	sp.mu.Lock()
	sp.st.Settings.RouterMachine = ""
	sp.mu.Unlock()

	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_nodeadlock", larkOwner)
	sp.mu.Lock()
	trig.Status = "delivered"
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	w := &Worker{
		Name:              "larkx-nodeadlock",
		Kind:              "claude",
		Thread:            conv.threadOf(""),
		Conv:              conv.ID,
		Status:            "idle",
		RuntimeError:      true,
		LastFailedTrigger: trig.ID,
		FollowedFallback:  true,
		FallbackGen:       1,
		CreatedAt:         now,
	}
	sp.st.Workers[w.Name] = w
	sp.mu.Unlock()

	done := make(chan struct{})
	var status int
	var respBody string
	go func() {
		defer close(done)
		// Also verify shouldReturnConvWorkerToDispatchLocked does not deadlock under sp.mu!
		sp.mu.Lock()
		_ = sp.shouldReturnConvWorkerToDispatchLocked(w, conv)
		sp.mu.Unlock()

		// And superStateSnapshotCtx must not deadlock either!
		snap := srv.superStateSnapshot(false, false, nil)
		if _, ok := snap.ConvDispatch[larkxID]; !ok {
			t.Errorf("expected ConvDispatch[%s] in snapshot", larkxID)
		}

		body, _ := json.Marshal(map[string]string{
			"trigger_id": trig.ID, "worker": w.Name, "channel_id": "default",
		})
		rec := httptest.NewRecorder()
		srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
		status = rec.Code
		respBody = rec.Body.String()
	}()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("DEADLOCK: superConvRetryChannel hung with unsaved router-default ExtSetting")
	}
	if status != http.StatusAccepted {
		t.Fatalf("status=%d body=%s, want 202", status, respBody)
	}
}

func TestSuperConvRetryChannelConcurrentDualPostReturns409(t *testing.T) {
	sp, h, srv := newConvRetryTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_concurrent", larkOwner)

	sp.mu.Lock()
	trig.Status = "delivered"
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	w := &Worker{
		Name:              "larkx-conc",
		Kind:              "claude",
		Thread:            conv.threadOf(""),
		Conv:              conv.ID,
		Status:            "idle",
		RuntimeError:      true,
		LastFailedTrigger: trig.ID,
		CreatedAt:         now,
	}
	sp.st.Workers[w.Name] = w
	sp.mu.Unlock()

	// Fire two concurrent POSTs on the same trigger; one must win (202) and the other must get 409.
	body, _ := json.Marshal(map[string]string{
		"trigger_id": trig.ID, "worker": w.Name, "channel_id": "backup1",
	})
	start := make(chan struct{})
	codes := make([]int, 2)
	bodies := make([]string, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			rec := httptest.NewRecorder()
			srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
			codes[idx] = rec.Code
			bodies[idx] = rec.Body.String()
		}(i)
	}
	close(start)
	wg.Wait()

	accepted, conflicted := 0, 0
	for i, c := range codes {
		switch c {
		case http.StatusAccepted:
			accepted++
		case http.StatusConflict:
			conflicted++
			if !strings.Contains(bodies[i], "换通道重试中") {
				t.Fatalf("409 body=%s, expected in-progress conflict message", bodies[i])
			}
		default:
			t.Fatalf("unexpected status=%d body=%s", c, bodies[i])
		}
	}
	if accepted != 1 || conflicted != 1 {
		t.Fatalf("concurrent dual POST results codes=%v bodies=%v, want exactly one 202 and one 409", codes, bodies)
	}
}

func TestSnapshotConvDispatchMatchesExecutionMachine(t *testing.T) {
	herdr := &Herdr{
		local: &Machine{ID: "", Local: true, Online: true, Agents: []string{"claude", "codex"}},
		remote: map[string]*Machine{
			"machine-a": {ID: "machine-a", Online: true, Agents: []string{"claude", "codex"}},
			"machine-b": {ID: "machine-b", Online: true, Agents: []string{"claude", "codex"}},
		},
	}
	sp, h, srv := newConvRetryTestEnvWithHerdr(t, herdr)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	sp.mu.Lock()
	sp.st.Settings.WorkerKind = "claude"
	sp.st.Settings.WorkerMachine = "machine-a"
	sp.mu.Unlock()
	h.mu.Lock()
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true, Machine: "machine-b"}
	h.mu.Unlock()

	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_machine_match", larkOwner)
	sp.mu.Lock()
	trig.Status = "delivered"
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	snap := srv.superStateSnapshot(false, false, nil)
	shown, ok := snap.ConvDispatch[larkxID]
	if !ok {
		t.Fatalf("snapshot missing ConvDispatch[%s]: %+v", larkxID, snap.ConvDispatch)
	}
	if shown.Machine != "machine-b" {
		t.Fatalf("snapshot ConvDispatch[%s].Machine = %q, want %q (not Settings.WorkerMachine %q)", larkxID, shown.Machine, "machine-b", sp.st.Settings.WorkerMachine)
	}

	// Execute channel_id="default" and verify it lands on the exact same machine-b!
	body, _ := json.Marshal(map[string]string{
		"trigger_id": trig.ID, "channel_id": "default",
	})
	rec := httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("default retry status=%d body=%s, want 202", rec.Code, rec.Body.String())
	}
	sp.mu.Lock()
	requeued := sp.st.trigger(trig.ID)
	sp.mu.Unlock()
	if requeued == nil || requeued.ConvChannel == nil || requeued.ConvChannel.Machine != shown.Machine {
		t.Fatalf("execution machine=%+v does not match displayed dispatch machine=%q", requeued.ConvChannel, shown.Machine)
	}
	_ = conv
}

func TestOutboxTriggerDedupPersistsPast7DayTrimAndBlocksReplay(t *testing.T) {
	sp, h, srv := newConvRetryTestEnv(t)
	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_dedup", larkOwner)
	oldTime := time.Now().Add(-10 * 24 * time.Hour)

	// 1. First non-watch KindAnswer succeeds and settles as sent 10 days ago.
	o1 := &OutboxItem{
		Ref: "ref-1", Conv: conv.ID, Kind: extproto.KindAnswer,
		Text: "首次答复", Trigger: trig.ID, State: outPending, At: oldTime,
	}
	if err := h.saveThreadReply(o1, conv.threadOf(""), true); err != nil {
		t.Fatalf("first saveThreadReply failed: %v", err)
	}
	// 2. Duplicate while pending is rejected.
	o2 := &OutboxItem{
		Ref: "ref-2", Conv: conv.ID, Kind: extproto.KindAnswer,
		Text: "重复答复", Trigger: trig.ID, State: outPending, At: time.Now(),
	}
	if err := h.saveThreadReply(o2, conv.threadOf(""), true); !errors.Is(err, errDuplicateTriggerReply) {
		t.Fatalf("second saveThreadReply err=%v, want errDuplicateTriggerReply", err)
	}

	// Transition o1 to DeliverySent and trim outbox past 7-day retention.
	o1.State = extproto.DeliverySent
	o1.DoneAt = oldTime.Add(time.Second)
	if changed, err := h.store.putOutIfChanged(o1, outPending); err != nil || !changed {
		t.Fatalf("settle o1 to sent failed: changed=%v err=%v", changed, err)
	}
	h.store.trimOutbox(time.Now())
	if got := h.store.out(o1.Ref); got != nil {
		t.Fatalf("expected 10-day-old outbox row to be trimmed, still found: %+v", got)
	}

	// P1-7: Even AFTER ext_outbox row is trimmed past 7 days, permanent ledger
	// MUST still block auto-fallback, manual retry API (409), and duplicate sends!
	if dup, err := hasActiveTriggerAnswerExec(sp.db, conv.ID, trig.ID); err != nil || !dup {
		t.Fatalf("hasActiveTriggerAnswerExec after 7d trim = (%v, %v), want (true, nil)", dup, err)
	}
	if err := h.saveThreadReply(o2, conv.threadOf(""), true); !errors.Is(err, errDuplicateTriggerReply) {
		t.Fatalf("saveThreadReply after 7d trim err=%v, want errDuplicateTriggerReply", err)
	}
	sp.mu.Lock()
	w := &Worker{Name: "larkx-dedup", Kind: "claude", Thread: conv.threadOf(""), Conv: conv.ID, ConvTrigger: trig.ID, Status: "idle", CreatedAt: time.Now()}
	sp.st.Workers[w.Name] = w
	sp.mu.Unlock()
	proveConvTurn(sp, w, trig)
	if sp.tryAutoFallbackConv(w, trig, "API Error: 429 quota exceeded") {
		t.Fatal("auto-fallback must refuse even after 7-day outbox trim")
	}
	body, _ := json.Marshal(map[string]string{
		"trigger_id": trig.ID, "worker": w.Name, "channel_id": "backup1",
	})
	rec := httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("manual retry after 7d outbox trim status=%d body=%s, want 409", rec.Code, rec.Body.String())
	}

	// Meanwhile, a trigger whose only outbox send genuinely FAILED (never sent) IS retryable.
	conv2, trig2 := seedDedicatedLarkConv(t, sp, h, "oc_dedup_fail", larkOwner)
	oFail := &OutboxItem{
		Ref: "ref-fail", Conv: conv2.ID, Kind: extproto.KindAnswer,
		Text: "失败尝试", Trigger: trig2.ID, State: extproto.DeliveryFailed, At: time.Now(),
	}
	if err := h.store.putOut(oFail); err != nil {
		t.Fatal(err)
	}
	oRetry := &OutboxItem{
		Ref: "ref-retry", Conv: conv2.ID, Kind: extproto.KindAnswer,
		Text: "重试答复", Trigger: trig2.ID, State: outPending, At: time.Now(),
	}
	if err := h.saveThreadReply(oRetry, conv2.threadOf(""), true); err != nil {
		t.Fatalf("saveThreadReply after failed outbox row should succeed, got: %v", err)
	}
}

func TestManualConvRetryChannelAPIStickinessAndRecovery(t *testing.T) {
	sp, h, srv := newConvRetryTestEnv(t)
	now := time.Now()
	sp.nowFn = func() time.Time { return now }
	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_manual", larkMember)

	sp.mu.Lock()
	trig.Status = "delivered"
	if err := sp.flushLocked(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.st.Triggers = nil
	old := &Worker{
		Name:              "larkx-old",
		Kind:              "claude",
		Thread:            conv.threadOf(""),
		Conv:              conv.ID,
		Status:            "idle",
		RuntimeError:      true,
		LastError:         "API Error: 401 Unauthorized",
		LastFailedTrigger: trig.ID,
		CreatedAt:         now,
	}
	sp.st.Workers[old.Name] = old
	sp.mu.Unlock()

	badBody, _ := json.Marshal(map[string]string{"trigger_id": trig.ID, "channel_id": "nonexistent"})
	rec := httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(badBody)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown channel status=%d, want 400", rec.Code)
	}

	okBody, _ := json.Marshal(map[string]string{"trigger_id": trig.ID, "worker": old.Name, "channel_id": "backup1"})
	rec = httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(okBody)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("valid manual retry status=%d body=%s, want 202", rec.Code, rec.Body.String())
	}

	sp.mu.Lock()
	requeued := sp.st.trigger(trig.ID)
	if requeued == nil || requeued.Status != "queued" || !requeued.WaitForConvWorker || requeued.PendingWorking {
		sp.mu.Unlock()
		t.Fatalf("requeued trigger invalid: %+v", requeued)
	}
	if requeued.ConvChannel == nil || !requeued.ConvChannel.Manual || requeued.ConvChannel.Kind != "codex" || requeued.ConvChannel.Alias != "codex-b1" {
		sp.mu.Unlock()
		t.Fatalf("ConvChannel = %+v, want manual backup1", requeued.ConvChannel)
	}
	if !requeued.ConvChannel.Followed || requeued.ConvChannel.FallbackGen != 0 {
		sp.mu.Unlock()
		t.Fatalf("manual switch while main on primary must set Followed=true, FallbackGen=0; got %+v", requeued.ConvChannel)
	}
	if old.RuntimeError || old.LastFailedTrigger != "" || (!old.Ended && !old.BotAgentRetiring) {
		sp.mu.Unlock()
		t.Fatalf("old worker not cleaned/retired: %+v", old)
	}

	// Stickiness: manual switch while !rt.Active stays reused until 12h idle GC/stop.
	manualWorker := &Worker{
		Name:             "larkx-manual",
		Kind:             "codex",
		Thread:           conv.threadOf(""),
		Conv:             conv.ID,
		Status:           "idle",
		FollowedFallback: true,
		FallbackGen:      0,
		Session:          "sess-backup1",
		CreatedAt:        now.Add(time.Second),
	}
	if sp.shouldReturnConvWorkerToDispatchLocked(manualWorker, conv) {
		sp.mu.Unlock()
		t.Fatal("manual-switched worker (FallbackGen=0) must stay reused until 12h idle GC/stop")
	}

	// Recovery: worker spawned during active fallback returns once !rt.Active && idle.
	fallbackWorker := &Worker{
		Name:             "larkx-fb",
		Kind:             "codex",
		Thread:           conv.threadOf(""),
		Conv:             conv.ID,
		Status:           "idle",
		FollowedFallback: true,
		FallbackGen:      3,
		CreatedAt:        now.Add(2 * time.Second),
	}
	sp.routerFallback.Active = true
	if sp.shouldReturnConvWorkerToDispatchLocked(fallbackWorker, conv) {
		sp.mu.Unlock()
		t.Fatal("fallback worker must stay reused while main router is still in backup")
	}
	sp.routerFallback.Active = false
	fallbackWorker.ConvTrigger = "t-inflight"
	if sp.shouldReturnConvWorkerToDispatchLocked(fallbackWorker, conv) {
		sp.mu.Unlock()
		t.Fatal("must not retire fallback worker during an in-flight turn")
	}
	fallbackWorker.ConvTrigger = ""
	if !sp.shouldReturnConvWorkerToDispatchLocked(fallbackWorker, conv) {
		sp.mu.Unlock()
		t.Fatal("idle fallback worker should return to dispatch once main router restored")
	}

	// Clear ConvChannel before checking revoked Feishu authorization -> 403 Forbidden.
	requeued.ConvChannel = nil
	requeued.Status = "delivered"
	h.store.update(conv.ID, func(c *InboxConv) { c.Anyone = false })
	sp.mu.Unlock()

	rec = httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(okBody)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("revoked lark auth status=%d body=%s, want 403", rec.Code, rec.Body.String())
	}
}
