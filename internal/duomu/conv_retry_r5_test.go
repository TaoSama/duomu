package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestWorkerHardQuotaDistinguishesReplyProseFromAuthDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name, line string
		wantQuota  bool
	}{
		{"historical 401", "旧 gateway HTTP 401 已恢复", true},
		{"historical credentials", "上次的 invalid api key 已修复", true},
		{"HTTP status", "HTTP 401", false},
		{"gateway status", "gateway returned HTTP 403", false},
		{"error log", "[error] HTTP 401", false},
		{"Anthropic JSON", `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`, false},
		{"error log detail", "[error] upstream request failed\n  detail: HTTP 401 Unauthorized", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			screen := strings.Join([]string{
				"⏺ 正在整理检查结果",
				"  " + tc.line,
				"API Error: 429 quota exceeded",
				"Retrying in 10s (attempt 2/5)",
			}, "\n")
			if msg, hit := detectWorkerHardQuotaScreen(screen, ""); hit != tc.wantQuota {
				t.Fatalf("detected quota = %v (%q), want %v for %q", hit, msg, tc.wantQuota, tc.line)
			}
		})
	}
}

func TestConvRetryHistoricalRequestPreservesNewerFailure(t *testing.T) {
	for _, tc := range []struct {
		name, worker         string
		live, busyDuringStop bool
	}{
		{name: "ended current worker", worker: "historical-worker"},
		{name: "live with historical worker", worker: "historical-worker", live: true},
		{name: "live without worker", live: true},
		{name: "live with current worker", worker: "current-worker", live: true},
		{name: "live with concurrent delivery", live: true, busyDuringStop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testConvRetryHistoricalRequest(t, tc.worker, tc.live, tc.busyDuringStop)
		})
	}
}

func testConvRetryHistoricalRequest(t *testing.T, worker string, live, busyDuringStop bool) {
	t.Helper()
	f := newFakeHerdr(t)
	hrd := newHerdr("", "test", t.TempDir())
	hrd.local.Online = true
	hrd.local.Agents = []string{"claude", "codex"}
	sp, h, srv := newConvRetryTestEnvWithHerdr(t, hrd)
	conv, older := seedDedicatedLarkConv(t, sp, h, "oc_retry_history", larkOwner)
	thread := conv.threadOf("")
	sp.mu.Lock()
	older.Status = "failed"
	newer, th := sp.prepareTriggerLocked(larkSource, thread, "成员", "新请求", "om_newer", "", "")
	newer.Status, newer.WaitForConvWorker, newer.LarkRequest = "failed", true, older.LarkRequest
	sp.publishTriggerLocked(newer, th)
	current := &Worker{
		Name: "current-worker", Kind: "claude", Thread: thread, Conv: conv.ID, OwnerSession: true,
		Status: "error", Ended: !live, CreatedAt: time.Now(),
		RuntimeError: true, LastError: "HTTP 403 Forbidden", LastFailedTrigger: newer.ID,
	}
	if live {
		current.Status = "idle"
		current.WorkspaceID = "current-workspace"
		current.PaneID = f.add(current.WorkspaceID, "label", current.Name, current.Kind, t.TempDir())
	}
	historical := &Worker{
		Name: "historical-worker", Kind: "claude", Thread: thread, Conv: conv.ID, OwnerSession: true,
		Status: "error", Ended: true, CreatedAt: current.CreatedAt.Add(-time.Minute),
		RuntimeError: true, LastError: "HTTP 401 Unauthorized", LastFailedTrigger: older.ID,
	}
	sp.st.Workers[current.Name] = current
	sp.st.Workers[historical.Name] = historical
	h.store.update(conv.ID, func(c *InboxConv) { c.setAsk("", func(a *ConvAsk) { a.OwnerWorker = current.Name }) })
	sp.mu.Unlock()
	var startDelivery sync.Once
	hrd.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
		if busyDuringStop {
			startDelivery.Do(func() {
				sp.mu.Lock()
				defer sp.mu.Unlock()
				sp.st.Workers["draining-worker"] = &Worker{
					Name: "draining-worker", Kind: "claude", Thread: thread, Conv: conv.ID,
					Status: "working", ConvTrigger: "another-turn", BotAgentRetiring: true,
				}
			})
		}
		return f.dial(ctx)
	}

	body, err := json.Marshal(struct {
		TriggerID string `json:"trigger_id"`
		Worker    string `json:"worker,omitempty"`
		ChannelID string `json:"channel_id"`
		Force     bool   `json:"force,omitempty"`
	}{TriggerID: older.ID, Worker: worker, ChannelID: "backup1", Force: true})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	srv.superConvRetryChannel(rec, httptest.NewRequest(http.MethodPost, "/api/super/conv/retry-channel", bytes.NewReader(body)))
	wantStatus := http.StatusAccepted
	if busyDuringStop {
		wantStatus = http.StatusConflict
	}
	if rec.Code != wantStatus {
		t.Fatalf("status=%d body=%s, want %d", rec.Code, rec.Body.String(), wantStatus)
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if live && (!current.Stopped || current.PaneID != "") {
		t.Fatal("expected the live pane to go through worker stop")
	}
	if !current.RuntimeError || current.LastError != "HTTP 403 Forbidden" || current.LastFailedTrigger != newer.ID {
		t.Fatalf("newer failure after %d: got (%v, %q, %q), want (%v, %q, %q)",
			rec.Code, current.RuntimeError, current.LastError, current.LastFailedTrigger, true, "HTTP 403 Forbidden", newer.ID)
	}
	if busyDuringStop {
		if !historical.RuntimeError || historical.LastError != "HTTP 401 Unauthorized" || historical.LastFailedTrigger != older.ID {
			t.Fatal("conflicted replay must preserve the historical failure")
		}
	} else if historical.RuntimeError || historical.LastError != "" || historical.LastFailedTrigger != "" {
		t.Fatal("accepted replay must clear the historical failure")
	}
}

func TestExtOutboxAgedDeferredAnswerSettlesWithoutDuplicate(t *testing.T) {
	sp, h, _ := newConvRetryTestEnv(t)
	conv, trig := seedDedicatedLarkConv(t, sp, h, "oc_deferred", larkOwner)
	thread := conv.threadOf("")
	now := time.Now()
	first := &OutboxItem{
		Ref: "deferred-ref", Conv: conv.ID, Kind: extproto.KindAnswer,
		Text: "首次答复", Trigger: trig.ID, State: outPending, At: now.Add(-8 * 24 * time.Hour),
	}
	if err := h.saveThreadReply(first, thread, true); err != nil {
		t.Fatal(err)
	}
	run := &extRun{h: h, man: &ExtManifest{ID: conv.Ext}}
	if err := h.delivered(run, extproto.Delivery{Ref: first.Ref, State: extproto.DeliveryDeferred}); err != nil {
		t.Fatal(err)
	}
	h.store.trimOutbox(now)
	if err := h.delivered(run, extproto.Delivery{Ref: first.Ref, State: extproto.DeliverySent, MessageID: "message-first"}); err != nil {
		t.Fatal(err)
	}
	second := &OutboxItem{
		Ref: "duplicate-ref", Conv: conv.ID, Kind: extproto.KindAnswer,
		Text: "重复答复", Trigger: trig.ID, State: outPending, At: now,
	}
	if err := h.saveThreadReply(second, thread, true); !errors.Is(err, errDuplicateTriggerReply) {
		t.Fatalf("second answer after late sent receipt: got %v, want duplicate refusal", err)
	}
	h.store.trimOutbox(now)
	if got := h.store.out(first.Ref); got != nil {
		t.Fatalf("settled old answer should be trimmed: %+v", got)
	}
	var ref, state string
	if err := sp.db.QueryRow(
		"SELECT ref, state FROM ext_trigger_answers WHERE conv = ? AND trigger_id = ?", conv.ID, trig.ID,
	).Scan(&ref, &state); err != nil {
		t.Fatal(err)
	}
	if ref != first.Ref || state != extproto.DeliverySent {
		t.Fatalf("archived answer = (%q, %q), want (%q, sent)", ref, state, first.Ref)
	}
}
