package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRouterDraftScopesBeforeTerminalSubmission(t *testing.T) {
	for _, tier := range []callerTier{callerTierScopedExt, callerTierOwnerExt} {
		name := "scoped request"
		if tier == callerTierOwnerExt {
			name = "owner external worker"
		}
		t.Run(name, func(t *testing.T) {
			sp, h, f, mux, _ := newContextAPITestEnv(t, nil)
			now := time.Now()
			const conv = "larkx:chat_draft"
			putLarkActionConv(t, sp, h, InboxConv{ID: conv, Ext: larkxID, Chat: "chat_draft", Kind: chatGroup, On: true, Anyone: true})
			pane := f.add("router", "Router", sp.routerAgent(), "claude", sp.routerCwd(""))
			tok := issueRouterTokenForTest(t, sp)
			auth := &draftAuthScope{CallerTier: uint8(tier), Conv: conv, Thread: "ext:" + conv, MinTime: now.Add(-time.Hour)}
			d, err := h.queueActionDraft(conv, routerName, routerName, "draft about our meeting", nil, auth, "")
			if err != nil {
				t.Fatal(err)
			}
			another, err := h.queueActionDraft(conv, routerName, routerName, "other draft", nil, auth, "")
			if err != nil {
				t.Fatal(err)
			}
			sp.mu.Lock()
			draft, err := sp.deliveryTriggerLocked(d.triggerID)
			sp.routerTurn = &routerTurn{Pane: pane, Triggers: []string{"t_owner_chat"}}
			mayOverlap := sp.routerDeliveryReadyLocked(pane, draft)
			sp.routerTurn = nil
			sp.mu.Unlock()
			if err != nil || draft == nil || mayOverlap || len(fromHumanDelivery([]*Trigger{draft}, false)) != 0 {
				t.Fatalf("draft overlaps an active Router or is missing: %v, %v", mayOverlap, err)
			}

			call := func(method, path string, body map[string]string) *httptest.ResponseRecorder {
				raw, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
				req.Header.Set("Authorization", "Bearer "+tok)
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				return rec
			}
			if rec := call(http.MethodGet, "/api/super/list", nil); rec.Code != http.StatusOK {
				t.Fatalf("owner list before draft returned %d %s", rec.Code, rec.Body)
			}

			entered, release := make(chan struct{}), make(chan struct{})
			var enterOnce, releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			defer unblock()
			f.mu.Lock()
			f.beforeWrite = func(string) { enterOnce.Do(func() { close(entered); <-release }) }
			f.mu.Unlock()
			done := make(chan struct{})
			go func() { defer close(done); sp.deliver(t.Context(), routerName, []*Trigger{draft}) }()
			select {
			case <-entered:
			case <-done:
				t.Fatal("delivery ended before agent.prompt")
			case <-time.After(10 * time.Second):
				t.Fatal("delivery never reached agent.prompt")
			}
			sp.mu.Lock()
			var persisted []Trigger
			err = loadRows(sp.db, "SELECT data FROM triggers WHERE id=?", func(t *Trigger) { persisted = append(persisted, *t) }, draft.ID)
			scope := sp.routerCallerScopeLocked()
			unsettled := sp.routerTurn
			sp.mu.Unlock()
			if err != nil || len(persisted) != 1 || persisted[0].Deliveries[routerName].Pane != pane || scope.draft == nil || unsettled != nil {
				t.Fatalf("scope before receipt = %+v, turn = %+v, persisted attempts = %+v, err=%v", scope, unsettled, persisted, err)
			}
			for _, route := range []string{"spawn", "send", "subscribe", "stop", "settings"} {
				if rec := call(http.MethodPost, "/api/super/"+route, nil); rec.Code != http.StatusForbidden {
					t.Errorf("draft %s returned %d %s", route, rec.Code, rec.Body)
				}
			}
			for _, thread := range []string{mainThread, "ext:" + conv, draftThreadPrefix + another.ID} {
				if rec := call(http.MethodPost, "/api/super/reply", map[string]string{"thread": thread, "text": "wrong"}); rec.Code != http.StatusForbidden {
					t.Errorf("draft reply to %s returned %d %s", thread, rec.Code, rec.Body)
				}
			}
			if rec := call(http.MethodPost, "/api/super/reply", map[string]string{"thread": draftThreadPrefix + d.ID, "text": "right draft"}); rec.Code != http.StatusOK {
				t.Errorf("correct draft reply returned %d %s", rec.Code, rec.Body)
			}
			unblock()
			<-done
			sp.mu.Lock()
			scope = sp.routerCallerScopeLocked()
			status := draft.Status
			sp.mu.Unlock()
			if status != "delivered" || scope.draft == nil {
				t.Fatalf("draft receipt did not retain scope: status=%s, scope=%+v", status, scope)
			}
			f.mu.Lock()
			said := strings.Join(f.panes[pane].said, " ")
			f.mu.Unlock()
			if !strings.Contains(said, "reply --thread "+shellQuote(draftThreadPrefix+d.ID)) || strings.Contains(said, "reply to the original Feishu message") {
				t.Fatalf("draft delivery did not give a single destination: %q", said)
			}
		})
	}
}

func TestRouterDraftUncertainReceiptKeepsRestrictedTurn(t *testing.T) {
	sp, _, _, _, _ := newContextAPITestEnv(t, nil)
	const pane = "router-pane"
	now := time.Now().Add(-time.Minute)
	draft := &Trigger{ID: "t_draft", Source: inboxDraftSource, Thread: "draft:example", Status: "queued", Targets: []string{routerName}, DraftAuthScope: &draftAuthScope{Conv: "larkx:chat"}}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.st.Triggers = append(sp.st.Triggers, draft)
	if !sp.beginDeliveryLocked(routerName, pane, []*Trigger{draft}, false) || !sp.deferDeliveryReadBackLocked(routerName, []*Trigger{draft}, "uncertain", &now) {
		t.Fatal("could not journal draft and its read-back window")
	}
	sp.finishDeliveryLocked(routerName, []*Trigger{draft}, false, "uncertain")
	if draft.Status != "failed" || sp.routerDraftLocked() != draft || sp.routerDeliveryReadyLocked(pane, &Trigger{Source: "chat"}) {
		t.Fatalf("uncertain draft released its Router scope: %s, %+v", draft.Status, sp.routerTurn)
	}
	if !sp.finishRouterTurnLocked(sp.routerTurn) || sp.routerDraftLocked() != nil {
		t.Fatal("idle settlement failed to release draft scope")
	}
}
