package duomu

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTicketApprovalRejectsSharedCredentialsWithoutTurnProof(t *testing.T) {
	s := &Server{token: "test-shared-token"}
	r := httptest.NewRequest(http.MethodPost, "/api/super/ext/larkx/do", nil)
	r.Header.Set("Authorization", "Bearer test-shared-token")
	if caller := s.resolveApproveTicketCaller(r, "", "", ""); caller.kind != approveCallerUnknown {
		t.Fatalf("shared token without turn proof resolved as %q", caller.kind)
	}
}

func TestTicketApprovalDoesNotSelectUnboundTask(t *testing.T) {
	targets := []*larkTicketTarget{
		{Status: larkTicketTargetResolved, Action: "approve", InstanceID: "instance"},
		{Status: larkTicketTargetResolved, Action: "approve", ChatID: "chat", MessageID: "card"},
	}
	for _, target := range targets {
		if _, err := verifyBoundTicketArgs(target, target.InstanceID, "other-task", target.ChatID, target.MessageID); err == nil {
			t.Errorf("accepted task not bound by original event: %+v", target)
		}
	}
}

func TestTicketApprovalAuditBusinessTime(t *testing.T) {
	item := json.RawMessage(`{"verified":true,"status":"already_approved","ticket_system":"feishu_approval","instance_id":"instance","task_id":"task","approver_id":"owner","action":"approve"}`)
	receipt, reason := parseVerifiedTicketReceipt([]json.RawMessage{item}, "owner", nil, "instance", "task")
	if receipt == nil || receipt.ExecutedAt != "" {
		t.Fatalf("historical approval with unknown execution time: %+v, %s", receipt, reason)
	}
}

func TestTicketApprovalPendingAuditOmitsTarget(t *testing.T) {
	meta := ticketApproveAuditMeta{instanceID: "incoming-instance", taskID: "incoming-task"}
	audit := meta.buildLog(time.Now(), "pending", "info", "executing")
	if strings.Contains(audit.Summary, "incoming-") {
		t.Fatalf("summary exposed unverified approval target: %q", audit.Summary)
	}
	for key, value := range audit.Detail {
		if strings.Contains(value, "incoming-") {
			t.Fatalf("detail %s exposed unverified approval target", key)
		}
	}
}

func currentTestTicketBinding(t *testing.T, h *extHost) larkRunBinding {
	t.Helper()
	binding, _, _, _, err := h.captureLarkApproveBinding(true)
	if err != nil {
		t.Fatal(err)
	}
	return binding
}

func TestTicketApprovalAtomicEventBindingAndOwnership(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.sqlite")
	open := func() *Super {
		db, err := openDB(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := db.Close(); err != nil {
				t.Error(err)
			}
		})
		return &Super{db: db}
	}
	first, second := open(), open()
	start := make(chan struct{})
	results := make(chan error, 2)
	for i, sp := range []*Super{first, second} {
		go func() {
			<-start
			key := ticketApprovalKey("feishu:owner", "instance", fmt.Sprint(i))
			results <- sp.reserveTicketApproval(t.Context(), "event", "feishu:owner", ticketApprovalAuthorization{Key: key, AttemptID: fmt.Sprint(i), Submit: true})
		}()
	}
	close(start)
	one, two := <-results, <-results
	if (one == nil) == (two == nil) {
		t.Fatalf("concurrent distinct task reservations = %v, %v", one, two)
	}
	var key string
	if err := first.db.QueryRow("SELECT business_key FROM lark_ticket_event_bindings WHERE trigger_id='event'").Scan(&key); err != nil {
		t.Fatal(err)
	}
	if err := second.reserveTicketApproval(t.Context(), "different-event", "feishu:owner", ticketApprovalAuthorization{Key: key, AttemptID: "duplicate", Submit: true}); err == nil {
		t.Fatal("duplicate business task acquired a second write across connections")
	}
	if err := second.reserveTicketApproval(t.Context(), "different-event", "feishu:owner", ticketApprovalAuthorization{Key: "another-key", AttemptID: "new"}); err == nil {
		t.Fatal("an event pointing to an already reserved task switched targets")
	}
}

func TestTicketApprovalConfirmedResultSurvivesLateFailure(t *testing.T) {
	_, h, _ := newExtTestHubOn(t, &Server{})
	sp := h.sp
	ctx := t.Context()
	if err := sp.reserveTicketApproval(ctx, "original", "feishu:owner", ticketApprovalAuthorization{Key: "key", AttemptID: "first", Submit: true}); err != nil {
		t.Fatal(err)
	}
	meta := ticketApproveAuditMeta{execID: "readback", executedAt: "2026-01-01T00:00:00Z"}
	now := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	if err := sp.recordTicketApprovalOutcome("key", "readback", false, &verifiedTicketReceipt{ExecutedAt: meta.executedAt}, meta.buildLog(now, "already_approved", "ok", "readback"), "approved"); err != nil {
		t.Fatal(err)
	}
	if err := sp.recordTicketApprovalOutcome("key", "first", true, nil, (ticketApproveAuditMeta{execID: "first"}).buildLog(now, "uncertain", "danger", "late"), "uncertain"); err != nil {
		t.Fatal(err)
	}
	var state, business string
	var observed int64
	if err := sp.db.QueryRow("SELECT state,executed_at,observed_at FROM lark_ticket_attempts WHERE business_key='key'").Scan(&state, &business, &observed); err != nil {
		t.Fatal(err)
	}
	if state != "approved" || business != meta.executedAt || observed != now.Unix() {
		t.Fatalf("confirmed business state overwritten: %q %q %d", state, business, observed)
	}
}
