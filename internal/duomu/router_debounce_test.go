package duomu

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRouterCoalescingWebHumanAndTypingHeartbeat(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.routerDebounceDisabled = false
	defer sp.stopRouterDebounceTimer()

	clockMu := sync.Mutex{}
	cur := time.Now().UTC().Add(time.Minute)
	sp.nowFn = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return cur
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		cur = cur.Add(d)
		clockMu.Unlock()
	}

	paneID := f.add("router", routerLabel, routerName, "claude", sp.routerDir())
	p := f.panes[paneID]
	p.sim = true

	postTyping := func(active, uploading bool) {
		body, _ := json.Marshal(map[string]any{"active": active, "uploading": uploading})
		rec := httptest.NewRecorder()
		sp.s.superTyping(rec, httptest.NewRequest(http.MethodPost, "/api/super/typing", bytes.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("superTyping status=%d body=%s", rec.Code, rec.Body)
		}
	}

	// Case 1: Pre-send typing before msg #1 must be cleared by sayLocked so msg #1
	// uses the standard 1s quiet window, coalescing rapid msg #2 into a single turn.
	postTyping(true, false)
	_, t1, err := sp.sayLocked("first line", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sp.tick(t.Context())
	if len(p.said) != 0 {
		t.Fatalf("msg #1 dispatched immediately without coalescing: %d", len(p.said))
	}

	advance(600 * time.Millisecond)
	_, t2, err := sp.sayLocked("second line", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	sp.tick(t.Context())
	if len(p.said) != 0 {
		t.Fatalf("burst should hold past msg #2 arrival: %d", len(p.said))
	}

	// 1.0s after msg #1 (0.4s after msg #2) -> still within quiet window of msg #2.
	advance(500 * time.Millisecond)
	sp.tick(t.Context())
	if len(p.said) != 0 {
		t.Fatalf("quiet window should slide to last message: %d", len(p.said))
	}

	// 1.0s after msg #2 -> dispatches both in ONE prompt.
	advance(500 * time.Millisecond)
	sp.tick(t.Context())
	if len(p.said) != 1 || !strings.Contains(p.said[0], "#"+t1.ID+" · ") || !strings.Contains(p.said[0], "#"+t2.ID+" · ") {
		t.Fatalf("expected one coalesced prompt with %s and %s, got %q", t1.ID, t2.ID, p.said)
	}

	// Settle turn cleanly.
	p.status = "idle"
	advance(5 * time.Second)
	sp.tick(t.Context())

	// Case 2: Active typing extends window past 1s; stopping typing wakes routerWakeCh
	// and dispatches immediately.
	_, t3, err := sp.sayLocked("third line", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	advance(400 * time.Millisecond)
	postTyping(true, false)
	advance(800 * time.Millisecond) // +1.2s from t3, typing active until +2.6s
	sp.tick(t.Context())
	if len(p.said) != 1 || t3.Status != "queued" {
		t.Fatalf("active typing failed to hold msg #3 past 1s: prompts=%d status=%s", len(p.said), t3.Status)
	}

	select {
	case <-sp.routerWakeCh:
	default:
	}
	advance(400 * time.Millisecond) // +1.6s from t3
	postTyping(false, false)
	select {
	case <-sp.routerWakeCh:
	default:
		t.Fatal("stopping typing with queued Web human message must signal routerWakeCh")
	}
	sp.tick(t.Context())
	if len(p.said) != 2 || t3.Status != "delivered" {
		t.Fatalf("stopping typing did not dispatch held message immediately: prompts=%d status=%s", len(p.said), t3.Status)
	}

	// Settle turn cleanly.
	p.status = "idle"
	advance(5 * time.Second)
	sp.tick(t.Context())

	// Case 3: Continuous uploading heartbeats hit hard 7s cap.
	_, t4, err := sp.sayLocked("with attachment coming", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	for range 4 {
		advance(1500 * time.Millisecond)
		postTyping(true, true)
		sp.tick(t.Context())
	}
	if len(p.said) != 2 || t4.Status != "queued" {
		t.Fatalf("uploading should hold up to 6s (< 7s cap): prompts=%d status=%s", len(p.said), t4.Status)
	}
	advance(1000 * time.Millisecond) // +7.0s hard cap reached
	postTyping(true, true)
	sp.tick(t.Context())
	if len(p.said) != 3 || t4.Status != "delivered" {
		t.Fatalf("7s hard cap did not force dispatch: prompts=%d status=%s", len(p.said), t4.Status)
	}
}

func TestRouterCoalescingOptionPickAndExemptBatchesImmediate(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.routerDebounceDisabled = false
	defer sp.stopRouterDebounceTimer()

	cur := time.Now().UTC().Add(time.Minute)
	sp.nowFn = func() time.Time { return cur }

	paneID := f.add("router", routerLabel, routerName, "claude", sp.routerDir())
	p := f.panes[paneID]
	p.sim = true

	// 1. Option pick via POST /api/super/say with pick:true -> 0ms dispatch + immediate wake,
	// without wiping an active typing/upload heartbeat for another message.
	sp.SetWebTyping(true)
	select {
	case <-sp.routerWakeCh:
	default:
	}
	rec := httptest.NewRecorder()
	sp.s.superSay(rec, httptest.NewRequest(http.MethodPost, "/api/super/say", strings.NewReader(`{"text":"Proceed","pick":true}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("superSay pick: %d %s", rec.Code, rec.Body)
	}
	sp.mu.Lock()
	typingStillActive := !sp.webTypingUntilLocked(cur).IsZero()
	sp.mu.Unlock()
	if !typingStillActive {
		t.Fatal("option pick must not clear active web typing heartbeat")
	}
	sp.SetWebTyping(false)
	select {
	case <-sp.routerWakeCh:
	default:
		t.Fatal("option pick must signal routerWakeCh immediately")
	}
	sp.tick(t.Context())
	if len(p.said) != 1 {
		t.Fatalf("option pick was delayed by debounce: prompts=%d", len(p.said))
	}

	// Settle turn.
	p.status = "idle"
	cur = cur.Add(5 * time.Second)
	sp.tick(t.Context())

	// 2. Option pick via POST /api/super/decide -> 0ms dispatch + immediate wake.
	e := sp.addEntryReplyLocked("collie", mainThread, "Choose one", "", "", nil, []string{"Go ahead", "Stop"}, false)
	select {
	case <-sp.routerWakeCh:
	default:
	}
	decRec := httptest.NewRecorder()
	decBody, _ := json.Marshal(map[string]string{"id": e.ID, "choice": "Go ahead"})
	sp.s.superDecide(decRec, httptest.NewRequest(http.MethodPost, "/api/super/decide", bytes.NewReader(decBody)))
	if decRec.Code != http.StatusOK {
		t.Fatalf("superDecide: %d %s", decRec.Code, decRec.Body)
	}
	select {
	case <-sp.routerWakeCh:
	default:
		t.Fatal("superDecide option pick must signal routerWakeCh immediately")
	}
	sp.tick(t.Context())
	if len(p.said) != 2 {
		t.Fatalf("superDecide option pick was delayed: prompts=%d", len(p.said))
	}

	// 3. Exempt special batches return 0ms wait.
	for _, tc := range []struct {
		name string
		tr   *Trigger
	}{
		{"handoff", &Trigger{ID: "th", Source: "system", Ref: routerHandoffRef, At: cur}},
		{"workbench ask", &Trigger{ID: "tw", Source: wbAskSource, At: cur}},
		{"feishu bot", &Trigger{ID: "tl", Source: larkBotSource, At: cur}},
		{"feishu ext", &Trigger{ID: "tx", Source: larkSource, At: cur}},
		{"inbox draft", &Trigger{ID: "td", Source: inboxDraftSource, At: cur}},
	} {
		if w := routerDeliveryWait([]*Trigger{tc.tr}, cur.Add(2*time.Second), cur); w != 0 {
			t.Errorf("%s wait = %v, want 0 (exempt)", tc.name, w)
		}
	}

	// 4. Background events coalesce with 3.5s quiet / 6s max cap.
	bg1 := &Trigger{ID: "tb1", Source: "worker", From: "w1", At: cur}
	if w := routerDeliveryWait([]*Trigger{bg1}, time.Time{}, cur.Add(2*time.Second)); w != 1500*time.Millisecond {
		t.Fatalf("bg1 at +2s wait = %v, want 1.5s", w)
	}
	bg2 := &Trigger{ID: "tb2", Source: "worker", From: "w2", At: cur.Add(3 * time.Second)}
	if w := routerDeliveryWait([]*Trigger{bg1, bg2}, time.Time{}, cur.Add(5*time.Second)); w != 1*time.Second {
		t.Fatalf("bg1+bg2 at +5s should clamp to 6s cap (1s left), got %v", w)
	}
	if w := routerDeliveryWait([]*Trigger{bg1, bg2}, time.Time{}, cur.Add(6*time.Second)); w != 0 {
		t.Fatalf("bg1+bg2 at +6s cap should be ready (0), got %v", w)
	}
}

func TestRouterDebounceConcurrentReceiptUpdateRace(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.routerDebounceDisabled = false
	defer sp.stopRouterDebounceTimer()

	_, tr, err := sp.sayLocked("race test", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bg := sp.Ingest("worker", mainThread, "worker-1", "done", "", routerName, "")
	list := []*Trigger{bg, tr}

	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			for j := range 40 {
				sp.SetWebTyping((i+j)%2 == 0)
				_ = sp.routerDebounceRemaining(list, time.Now())
			}
		})
	}
	wg.Go(func() {
		for range 40 {
			sp.mu.Lock()
			if tr.Receipt != nil {
				next := *tr.Receipt
				now := time.Now()
				next.Confirmed = &now
				tr.Receipt = &next
			}
			sp.mu.Unlock()
		}
	})
	wg.Wait()
}

func TestRouterCoalescingMultiTabUploadHeartbeatIsolation(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	sp.routerDebounceDisabled = false
	defer sp.stopRouterDebounceTimer()

	var clockMu sync.Mutex
	cur := time.Now().UTC().Add(time.Minute)
	sp.nowFn = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return cur
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		cur = cur.Add(d)
		clockMu.Unlock()
	}
	paneID := f.add("router", routerLabel, routerName, "claude", sp.routerDir())
	p := f.panes[paneID]
	p.sim = true

	postTyping := func(tabID string, active, uploading bool) {
		body, _ := json.Marshal(map[string]any{"tab_id": tabID, "active": active, "uploading": uploading})
		rec := httptest.NewRecorder()
		sp.s.superTyping(rec, httptest.NewRequest(http.MethodPost, "/api/super/typing", bytes.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("superTyping status=%d body=%s", rec.Code, rec.Body)
		}
	}
	postSay := func(tabID, text string, uploading bool) {
		body, _ := json.Marshal(map[string]any{"tab_id": tabID, "text": text, "uploading": uploading})
		rec := httptest.NewRecorder()
		sp.s.superSay(rec, httptest.NewRequest(http.MethodPost, "/api/super/say", bytes.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("superSay status=%d body=%s", rec.Code, rec.Body)
		}
	}

	// 1. Tab A queues text #1, then starts uploading past the 1s quiet window.
	postSay("tab-A", "first text from A", false)
	advance(800 * time.Millisecond)
	postTyping("tab-A", true, true)
	advance(400 * time.Millisecond) // +1.2s from msg #1
	sp.tick(t.Context())
	if len(p.said) != 0 {
		t.Fatalf("Tab A upload should hold msg #1 past 1.2s: prompts=%d", len(p.said))
	}

	// 2. Tab B stops typing / hides page (active:false) -> must NOT clear Tab A or wake early.
	select {
	case <-sp.routerWakeCh:
	default:
	}
	postTyping("tab-B", false, false)
	select {
	case <-sp.routerWakeCh:
		t.Fatal("Tab B active:false must not wake router while Tab A is uploading")
	default:
	}
	sp.tick(t.Context())
	if len(p.said) != 0 {
		t.Fatalf("Tab B stop dispatched msg #1 prematurely: prompts=%d", len(p.said))
	}

	// 3. Tab B sends a normal message -> clears only Tab B, preserves Tab A's active upload heartbeat.
	postSay("tab-B", "normal message from B", false)
	advance(1100 * time.Millisecond) // +2.3s from msg #1, +1.1s from msg #2; Tab A TTL still alive until +3.0s
	sp.tick(t.Context())
	if len(p.said) != 0 {
		t.Fatalf("Tab B normal send cleared Tab A upload heartbeat: prompts=%d", len(p.said))
	}

	// 4. Tab A sends one message with uploading:true (second attachment still in flight) -> keeps Tab A alive.
	postSay("tab-A", "part 1 from A", true)
	postTyping("tab-A", true, true)
	advance(1100 * time.Millisecond)
	sp.tick(t.Context())
	if len(p.said) != 0 {
		t.Fatalf("Tab A concurrent uploading send should remain held: prompts=%d", len(p.said))
	}

	// 5. Tab A finishes/cancels upload -> last active tab cleared -> wakes immediately and dispatches all 3 together.
	select {
	case <-sp.routerWakeCh:
	default:
	}
	postTyping("tab-A", false, false)
	select {
	case <-sp.routerWakeCh:
	default:
		t.Fatal("clearing the last active tab must wake routerWakeCh")
	}
	sp.tick(t.Context())
	if len(p.said) != 1 || !strings.Contains(p.said[0], "first text from A") ||
		!strings.Contains(p.said[0], "normal message from B") || !strings.Contains(p.said[0], "part 1 from A") {
		t.Fatalf("expected all 3 messages coalesced after Tab A stopped, got %q", p.said)
	}

	// 6. Hard 7s cap still fires even when multiple tabs keep pulsing.
	p.status = "idle"
	advance(5 * time.Second)
	sp.tick(t.Context())
	postSay("tab-A", "cap check", false)
	for range 4 {
		advance(1500 * time.Millisecond)
		postTyping("tab-A", true, true)
		postTyping("tab-B", true, true)
		sp.tick(t.Context())
	}
	if len(p.said) != 1 {
		t.Fatalf("multi-tab uploads should hold until 7s cap: prompts=%d", len(p.said))
	}
	advance(1000 * time.Millisecond)
	postTyping("tab-A", true, true)
	postTyping("tab-B", true, true)
	sp.tick(t.Context())
	if len(p.said) != 2 {
		t.Fatalf("7s hard cap did not dispatch under multi-tab uploads: prompts=%d", len(p.said))
	}
}
