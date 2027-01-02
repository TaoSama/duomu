package duomu

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSuperSnapshotCompactEntriesZero(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	st := defaultState()
	st.Workers["w1"] = &Worker{
		Name: "w1", Kind: "codex", Status: "working", PaneID: "w1:p1",
		CreatedAt: now, Task: "long private task prompt " + strings.Repeat("a", 512),
		LastReport: "long private report " + strings.Repeat("b", 512),
	}

	// Populate 200 realistic chat entries (~650 bytes each -> ~130 KB full payload)
	// plus leader card & dialog ask activity entries.
	for i := 0; i < 195; i++ {
		st.Entries = append(st.Entries, &Entry{
			ID:     st.nextID("e"),
			Role:   "collie",
			Thread: mainThread,
			Text:   strings.Repeat("这是一段较长的日常对话正文内容，用来模拟线上两百条聊天历史。", 12),
			At:     now.Add(-time.Duration(200-i) * time.Second),
		})
	}
	cardEntry := &Entry{
		ID: st.nextID("e"), Role: "collie", Thread: mainThread,
		Text: "leader card body", At: now.Add(-40 * time.Second),
	}
	removedCard := &Entry{
		ID: st.nextID("e"), Role: "collie", Thread: mainThread,
		Text: "removed card", At: now.Add(-35 * time.Second), Removed: true,
	}
	oldAsk := &Entry{
		ID: st.nextID("e"), Role: "event", Thread: mainThread, Text: "old dialog",
		At: now.Add(-30 * time.Second), Ask: &DialogAsk{Pane: "w1:p1", Sig: "sig-old"},
	}
	newAsk := &Entry{
		ID: st.nextID("e"), Role: "event", Thread: mainThread, Text: "new dialog",
		At: now.Add(-20 * time.Second), Ask: &DialogAsk{Pane: "w1:p1", Sig: "sig-new"},
	}
	doneAsk := &Entry{
		ID: st.nextID("e"), Role: "event", Thread: mainThread, Text: "done dialog",
		At:  now.Add(-15 * time.Second),
		Ask: &DialogAsk{Pane: "w2:p2", Sig: "sig-done", Done: &Answer{Choice: "允许", At: now.Add(-10 * time.Second)}},
	}
	// Answered quiet ask still carrying GraceUntil must stay private (matching receiptEntriesLocked).
	quietAnsweredAsk := &Entry{
		ID: st.nextID("e"), Role: "event", Thread: mainThread, Text: "private quiet dialog",
		At: now.Add(-12 * time.Second),
		Ask: &DialogAsk{
			Pane:       "w3:p3",
			Sig:        "sig-private-quiet",
			GraceUntil: now.Add(15 * time.Second),
			Done:       &Answer{Choice: "Continue", By: "byCollie", At: now.Add(-11 * time.Second)},
		},
	}
	pendingEntry := &Entry{
		ID: st.nextID("e"), Role: "collie", Thread: mainThread,
		Text: "要继续发布吗？", At: now.Add(-5 * time.Second),
		Options: []string{"继续", "取消"},
	}
	st.Entries = append(st.Entries, cardEntry, removedCard, oldAsk, newAsk, doneAsk, quietAnsweredAsk, pendingEntry)

	s := &Server{}
	sp := &Super{s: s, st: st}
	sp.leaders.runs = map[string]leaderRun{
		"lead-1": {ID: "lead-1", Title: "发布流程", State: "running", Card: cardEntry.ID},
		"lead-2": {ID: "lead-2", Title: "已删卡片", State: "running", Card: removedCard.ID},
	}
	s.setSuper(sp)

	get := func(query string) []byte {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/super"+query, nil)
		w := httptest.NewRecorder()
		s.superSnapshot(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/super%s = %d: %s", query, w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}

	fullRaw := get("?workers=summary")
	compactRaw := get("?workers=summary&entries=0")
	t.Logf("super payload bytes: full=%d compact=%d (%.1f%% smaller)",
		len(fullRaw), len(compactRaw), 100*(1-float64(len(compactRaw))/float64(len(fullRaw))))

	if len(fullRaw) < 100_000 {
		t.Fatalf("expected realistic full snapshot > 100KB, got %d bytes", len(fullRaw))
	}
	if len(compactRaw) > 3_000 {
		t.Fatalf("expected compact snapshot <= 3KB, got %d bytes: %s", len(compactRaw), compactRaw)
	}

	// Default full snapshot keeps entries and router intact.
	var fullMap map[string]json.RawMessage
	if err := json.Unmarshal(fullRaw, &fullMap); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"entries", "router", "pending", "workers", "pinned", "workbench"} {
		if _, ok := fullMap[key]; !ok {
			t.Fatalf("full snapshot missing %q", key)
		}
	}

	// Compact snapshot omits chat entries and browser-only fields, keeping Android's required fields.
	var compactMap map[string]json.RawMessage
	if err := json.Unmarshal(compactRaw, &compactMap); err != nil {
		t.Fatal(err)
	}
	for _, omitted := range []string{"entries", "router", "pinned", "read", "topics", "offline_receipts", "late_receipts"} {
		if _, ok := compactMap[omitted]; ok {
			t.Fatalf("compact snapshot unexpectedly included %q", omitted)
		}
	}
	for _, kept := range []string{"pending", "workers", "leaders", "workbench", "activity"} {
		if _, ok := compactMap[kept]; !ok {
			t.Fatalf("compact snapshot missing %q", kept)
		}
	}

	var parsed struct {
		Pending   []PendingItem   `json:"pending"`
		Workers   []workerSummary `json:"workers"`
		Leaders   []leaderView    `json:"leaders"`
		Workbench bool            `json:"workbench"`
		Activity  superActivity   `json:"activity"`
	}
	if err := json.Unmarshal(compactRaw, &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Pending) != 1 || parsed.Pending[0].ID != pendingEntry.ID {
		t.Fatalf("compact pending = %+v, want [%s]", parsed.Pending, pendingEntry.ID)
	}
	if len(parsed.Workers) != 1 || parsed.Workers[0].Name != "w1" {
		t.Fatalf("compact workers = %+v", parsed.Workers)
	}
	if strings.Contains(string(compactRaw), "long private task prompt") {
		t.Fatal("compact snapshot leaked worker task prompt")
	}
	if got := parsed.Activity.Cards[cardEntry.ID]; !got.Equal(cardEntry.At) {
		t.Fatalf("activity card[%s] = %v, want %v", cardEntry.ID, got, cardEntry.At)
	}
	if _, ok := parsed.Activity.Cards[removedCard.ID]; ok {
		t.Fatal("removed card entry should not appear in activity.cards")
	}
	if got := parsed.Activity.Dialogs["w1:p1"]; got.Sig != "sig-new" || got.Done || !got.At.Equal(newAsk.At) {
		t.Fatalf("activity dialog w1:p1 = %+v, want latest sig-new undone", got)
	}
	if got := parsed.Activity.Dialogs["w2:p2"]; got.Sig != "sig-done" || !got.Done || !got.At.Equal(doneAsk.At) {
		t.Fatalf("activity dialog w2:p2 = %+v, want sig-done done=true", got)
	}
	if _, leaked := parsed.Activity.Dialogs["w3:p3"]; leaked || strings.Contains(string(compactRaw), "sig-private-quiet") {
		t.Fatalf("compact snapshot leaked answered quiet ask metadata: %s", compactRaw)
	}
}

func TestStreamStateSuperNotBlockedBySlowState(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	now := time.Now().UTC().Truncate(time.Second)
	sp.mu.Lock()
	sp.st.Entries = append(sp.st.Entries, &Entry{
		ID: sp.st.nextID("e"), Role: "event", Thread: mainThread, Text: "private quiet dialog",
		At: now.Add(-10 * time.Second),
		Ask: &DialogAsk{
			Pane:       "w-quiet:p1",
			Sig:        "sig-sse-quiet",
			GraceUntil: now.Add(20 * time.Second),
			Done:       &Answer{Choice: "Continue", By: "byCollie", At: now.Add(-9 * time.Second)},
		},
	})
	sp.mu.Unlock()
	e1, _ := sp.Reply(mainThread, "先确认这一条", "", []string{"继续", "取消"})

	// Fake herdr whose workspace.list stalls until test cleanup, simulating a slow s.state().
	stateBlocked := make(chan struct{}, 4)
	releaseHerdr := make(chan struct{})
	t.Cleanup(func() { close(releaseHerdr) })

	sp.s.herdr = newHerdr("", "test", sp.dir)
	sp.s.herdr.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
		c1, c2 := net.Pipe()
		go func() {
			defer c2.Close()
			sc := bufio.NewScanner(c2)
			if !sc.Scan() {
				return
			}
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			_ = json.Unmarshal(sc.Bytes(), &req)
			if req.Method == "workspace.list" {
				select {
				case stateBlocked <- struct{}{}:
				default:
				}
				select {
				case <-releaseHerdr:
				case <-ctx.Done():
					return
				}
			}
			resp, _ := json.Marshal(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{}})
			_, _ = c2.Write(append(resp, '\n'))
		}()
		return c1, nil
	}

	srv := httptest.NewServer(sp.s.Routes())
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/events?workers=summary&entries=0", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+sp.s.token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	if got := res.Header.Get(sseHeartbeatHeader); got != "10" {
		t.Fatalf("%s header = %q, want %q", sseHeartbeatHeader, got, "10")
	}

	superFrames := make(chan map[string]json.RawMessage, 8)
	go func() {
		defer close(superFrames)
		reader := bufio.NewReader(res.Body)
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			if line != "event: super\n" {
				continue
			}
			dataLine, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			raw := strings.TrimSpace(strings.TrimPrefix(dataLine, "data:"))
			var m map[string]json.RawMessage
			if json.Unmarshal([]byte(raw), &m) == nil {
				select {
				case superFrames <- m:
				case <-ctx.Done():
					return
				}
			}
		}
	}()

	// Initial compact super frame arrives immediately even though s.state() is blocked.
	select {
	case frame := <-superFrames:
		if _, hasEntries := frame["entries"]; hasEntries {
			t.Fatal("compact SSE super frame must omit entries")
		}
		if strings.Contains(string(frame["activity"]), "sig-sse-quiet") || strings.Contains(string(frame["activity"]), "w-quiet:p1") {
			t.Fatalf("compact SSE super frame leaked answered quiet ask: %s", frame["activity"])
		}
		var pending []PendingItem
		if err := json.Unmarshal(frame["pending"], &pending); err != nil {
			t.Fatal(err)
		}
		if len(pending) != 1 || pending[0].ID != e1.ID {
			t.Fatalf("initial SSE pending = %+v, want [%s]", pending, e1.ID)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for initial compact super frame")
	}

	// Confirm s.state() is actively blocked inside workspace.list.
	select {
	case <-stateBlocked:
	case <-time.After(1 * time.Second):
		t.Fatal("expected s.state() to be blocked in workspace.list")
	}

	// Dismissing e1 signals <-ch and must push the updated super frame immediately without waiting for s.state().
	start := time.Now()
	sp.Dismiss(e1.ID)
	select {
	case frame := <-superFrames:
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("dismiss super frame took %s, expected immediate delivery while s.state() is blocked", elapsed)
		}
		var pending []PendingItem
		if err := json.Unmarshal(frame["pending"], &pending); err != nil {
			t.Fatal(err)
		}
		if len(pending) != 0 {
			t.Fatalf("pending after dismiss = %+v, want empty", pending)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("dismiss super frame was head-of-line blocked by slow s.state()")
	}
}

func TestSuperStateSlowRouterAndWarmTimeoutFallback(t *testing.T) {
	t.Parallel()
	sp, _, _ := newPendingTestEnv(t)
	routerDir := sp.routerDir()

	// 1. Cold slow Herdr (2.2s, within 2–5s range) returning a working Router must NOT mark it asleep.
	var delay atomic.Int64
	delay.Store(int64(2200 * time.Millisecond))
	var returnAgents atomic.Bool
	returnAgents.Store(true)
	releaseHung := make(chan struct{})
	t.Cleanup(func() { close(releaseHung) })

	sp.s.herdr = newHerdr("", "test", sp.dir)
	sp.s.herdr.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
		c1, c2 := net.Pipe()
		go func() {
			defer c2.Close()
			sc := bufio.NewScanner(c2)
			if !sc.Scan() {
				return
			}
			var req struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			_ = json.Unmarshal(sc.Bytes(), &req)
			d := time.Duration(delay.Load())
			if d < 0 {
				select {
				case <-releaseHung:
				case <-ctx.Done():
				}
				return
			}
			if d > 0 {
				timer := time.NewTimer(d)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return
				}
			}
			agents := []map[string]any{}
			if returnAgents.Load() {
				agents = append(agents, map[string]any{
					"pane_id": "w0:p1", "workspace_id": "w0", "cwd": routerDir,
					"name": routerName, "agent": "claude", "agent_status": "working",
				})
			}
			resp, _ := json.Marshal(map[string]any{"id": req.ID, "ok": true, "result": map[string]any{"agents": agents}})
			_, _ = c2.Write(append(resp, '\n'))
		}()
		return c1, nil
	}

	viewSlow := sp.s.superState(t.Context())
	if !viewSlow.Router.Alive || viewSlow.Router.Status != "working" || viewSlow.Router.PaneID != "w0:p1" {
		t.Fatalf("2.2s slow response misreported Router: %+v", viewSlow.Router)
	}

	// 2. Once Router has been confirmed, a hung agent.list bounds at ~2s and preserves the confirmed Router view.
	delay.Store(-1)
	start := time.Now()
	viewTimedOut := sp.s.superState(t.Context())
	elapsed := time.Since(start)
	if elapsed > superLiveAgentsTimeout+800*time.Millisecond {
		t.Fatalf("warm superState took %s, expected <= ~%s", elapsed, superLiveAgentsTimeout)
	}
	if !viewTimedOut.Router.Alive || viewTimedOut.Router.Status != "working" || viewTimedOut.Router.PaneID != "w0:p1" {
		t.Fatalf("short timeout fabricated asleep Router instead of reusing last confirmed view: %+v", viewTimedOut.Router)
	}

	// 3. When Herdr confirms Router is gone, superState accurately reports asleep.
	returnAgents.Store(false)
	delay.Store(0)
	viewAbsent := sp.s.superState(t.Context())
	if viewAbsent.Router.Alive || viewAbsent.Router.Status != "asleep" {
		t.Fatalf("confirmed absent Router = %+v, want alive=false status=asleep", viewAbsent.Router)
	}
}
