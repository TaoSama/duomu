package duomu

import (
	"encoding/json"
	"testing"
	"time"
)

func TestReplyWithoutReAttributesLatestTurnUserEntry(t *testing.T) {
	t.Parallel()

	sp, _, _ := newPendingTestEnv(t)
	sp.mu.Lock()
	e1, t1, err := sp.sayWithOptionsLocked("第一条用户消息", "", "", "", "cid-1", false, false, "", false)
	if err != nil {
		sp.mu.Unlock()
		t.Fatalf("say 1: %v", err)
	}
	tm := sp.ingestLocked("timer", mainThread, "timer:noon", "午间定时提醒", "", routerName, "timer:noon")
	e2, t2, err := sp.sayWithOptionsLocked("第二条用户消息", "", "", "", "cid-2", false, false, "", false)
	if err != nil {
		sp.mu.Unlock()
		t.Fatalf("say 2: %v", err)
	}
	sp.routerTurn = &routerTurn{
		Pane:      "router:p1",
		StartedAt: time.Now().Add(-2 * time.Second),
		LastAt:    time.Now(),
		Triggers:  []string{t1.ID, tm.ID, t2.ID},
	}
	sp.mu.Unlock()

	reply, warn, err := sp.replyWithAutoPick(mainThread, "收到，按第二条处理", "", nil, false, nil, nil, "", "", "", nil, "router:p1")
	if err != nil || warn != "" {
		t.Fatalf("reply err=%v warn=%q", err, warn)
	}
	if reply.Re != nil {
		t.Fatalf("unquoted reply must keep Re=nil so main chat UI stays unchanged, got %+v", reply.Re)
	}
	if reply.TurnReplyTo != e2.ID {
		t.Fatalf("TurnReplyTo = %q, want latest user entry %q (first was %q)", reply.TurnReplyTo, e2.ID, e1.ID)
	}

	// Verify persistence in SQLite entries.data JSON.
	sp.mu.Lock()
	if err := saveState(sp.db, sp.st, nil); err != nil {
		sp.mu.Unlock()
		t.Fatalf("saveState: %v", err)
	}
	var raw string
	qErr := sp.db.QueryRow(`SELECT data FROM entries WHERE id = ?`, reply.ID).Scan(&raw)
	sp.mu.Unlock()
	if qErr != nil {
		t.Fatalf("query saved entry from db: %v", qErr)
	}
	var reloaded Entry
	if err := json.Unmarshal([]byte(raw), &reloaded); err != nil {
		t.Fatalf("unmarshal saved entry: %v", err)
	}
	if reloaded.TurnReplyTo != e2.ID || reloaded.Re != nil {
		t.Fatalf("reloaded entry = %+v, want TurnReplyTo=%q Re=nil", reloaded, e2.ID)
	}
}

func TestReplyWithoutReSkipsNonHumanOrProactiveTurn(t *testing.T) {
	t.Parallel()

	sp, _, _ := newPendingTestEnv(t)
	sp.mu.Lock()
	tm := sp.ingestLocked("timer", mainThread, "timer:daily", "定时巡检", "", routerName, "timer:daily")
	wk := sp.ingestLocked("worker", mainThread, "wk-1", "report from wk-1:\ndone", "", routerName, "wk-1")
	sp.routerTurn = &routerTurn{
		Pane:      "router:p1",
		StartedAt: time.Now().Add(-2 * time.Second),
		LastAt:    time.Now(),
		Triggers:  []string{tm.ID, wk.ID},
	}
	sp.mu.Unlock()

	reply, _, err := sp.replyWithAutoPick(mainThread, "定时巡检完成，一切正常", "", nil, false, nil, nil, "", "", "", nil, "router:p1")
	if err != nil {
		t.Fatalf("timer-only reply: %v", err)
	}
	if reply.TurnReplyTo != "" {
		t.Fatalf("timer/worker-only turn must NOT set TurnReplyTo, got %q", reply.TurnReplyTo)
	}

	// Proactive update with no active routerTurn.
	sp.mu.Lock()
	sp.routerTurn = nil
	sp.mu.Unlock()
	proactive, _, err := sp.replyWithAutoPick(mainThread, "主动通知", "", nil, false, nil, nil, "", "", "", nil, "router:p1")
	if err != nil {
		t.Fatalf("proactive reply: %v", err)
	}
	if proactive.TurnReplyTo != "" {
		t.Fatalf("proactive reply must NOT set TurnReplyTo, got %q", proactive.TurnReplyTo)
	}
}

func TestReplyWithExplicitReDoesNotSetTurnReplyTo(t *testing.T) {
	t.Parallel()

	sp, _, _ := newPendingTestEnv(t)
	sp.mu.Lock()
	e1, t1, err := sp.sayWithOptionsLocked("第一条", "", "", "", "cid-a", false, false, "", false)
	if err != nil {
		sp.mu.Unlock()
		t.Fatalf("say 1: %v", err)
	}
	_, t2, err := sp.sayWithOptionsLocked("第二条", "", "", "", "cid-b", false, false, "", false)
	if err != nil {
		sp.mu.Unlock()
		t.Fatalf("say 2: %v", err)
	}
	sp.routerTurn = &routerTurn{
		Pane:      "router:p1",
		StartedAt: time.Now().Add(-2 * time.Second),
		LastAt:    time.Now(),
		Triggers:  []string{t1.ID, t2.ID},
	}
	sp.mu.Unlock()

	reply, _, err := sp.replyWithAutoPick(mainThread, "回答第一条", e1.ID, nil, false, nil, nil, "", "", "", nil, "router:p1")
	if err != nil {
		t.Fatalf("explicit --re reply: %v", err)
	}
	if reply.Re == nil || reply.Re.Entry != e1.ID {
		t.Fatalf("explicit --re must keep Re.Entry=%q, got %+v", e1.ID, reply.Re)
	}
	if reply.TurnReplyTo != "" {
		t.Fatalf("explicit --re must leave TurnReplyTo empty, got %q", reply.TurnReplyTo)
	}
}

func TestReplyFromNonRouterPaneDoesNotInheritTurnReplyTo(t *testing.T) {
	t.Parallel()

	sp, _, _ := newPendingTestEnv(t)
	sp.mu.Lock()
	_, t1, err := sp.sayWithOptionsLocked("用户提问", "", "", "", "cid-c", false, false, "", false)
	if err != nil {
		sp.mu.Unlock()
		t.Fatalf("say: %v", err)
	}
	sp.routerTurn = &routerTurn{
		Pane:      "router:p1",
		StartedAt: time.Now().Add(-2 * time.Second),
		LastAt:    time.Now(),
		Triggers:  []string{t1.ID},
	}
	sp.mu.Unlock()

	reply, _, err := sp.replyWithAutoPick(mainThread, "其他窗格发言", "", nil, false, nil, nil, "", "", "", nil, "worker:p9")
	if err != nil {
		t.Fatalf("non-router reply: %v", err)
	}
	if reply.TurnReplyTo != "" {
		t.Fatalf("non-router pane must not inherit TurnReplyTo, got %q", reply.TurnReplyTo)
	}
}

func TestReplyWithoutReIgnoresLateConfirmedEarlierMessage(t *testing.T) {
	t.Parallel()

	sp, _, _ := newPendingTestEnv(t)
	pane := "router:p1"
	t0 := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	now := t0
	sp.nowFn = func() time.Time { return now }

	sp.mu.Lock()
	machine := sp.routerOnLocked()
	sp.s.herdr = &Herdr{
		located: map[agentLocation]string{
			{sp.routerAgentLocked(), machine, sp.routerCwd(machine)}: pane,
		},
	}

	// 1. First user message sent at t0, but delivery receipt stays unknown (failed readback).
	e1, t1, err := sp.sayWithOptionsLocked("第一条未确认消息", "", "", "", "cid-late-1", false, false, "", false)
	if err != nil {
		sp.mu.Unlock()
		t.Fatalf("say 1: %v", err)
	}
	t1.Status = "failed"
	t1.Receipt = &deliveryReceipt{
		State:   "unknown",
		Target:  routerName,
		EntryID: e1.ID,
		PaneID:  pane,
		Started: &t0,
	}

	// 2. Second user message sent 5s later and delivered normally to the active turn.
	now = t0.Add(5 * time.Second)
	e2, t2, err := sp.sayWithOptionsLocked("第二条正常送达消息", "", "", "", "cid-late-2", false, false, "", false)
	if err != nil {
		sp.mu.Unlock()
		t.Fatalf("say 2: %v", err)
	}
	t2.Status = "delivered"
	sp.routerTurn = &routerTurn{
		Pane:      pane,
		StartedAt: now,
		LastAt:    now,
		Triggers:  []string{t2.ID},
	}
	sp.mu.Unlock()

	// Before late confirmation, unquoted reply attributes to e2.
	beforeReply, _, err := sp.replyWithAutoPick(mainThread, "先回第二条", "", nil, false, nil, nil, "", "", "", nil, pane)
	if err != nil {
		t.Fatalf("reply before late confirm: %v", err)
	}
	if beforeReply.TurnReplyTo != e2.ID {
		t.Fatalf("before late confirm TurnReplyTo = %q, want %q", beforeReply.TurnReplyTo, e2.ID)
	}

	// 3. First message is late-confirmed at t0+10s; lateRouterProgressLocked appends t1.ID to the end of turn.Triggers.
	now = t0.Add(10 * time.Second)
	sp.mu.Lock()
	sp.confirmReceiptFromPaneLocked(t1, pane, now)
	gotTriggers := append([]string(nil), sp.routerTurn.Triggers...)
	sp.mu.Unlock()
	if len(gotTriggers) != 2 || gotTriggers[0] != t2.ID || gotTriggers[1] != t1.ID {
		t.Fatalf("expected late confirm to append t1 after t2 in routerTurn.Triggers, got %v (want [%s %s])", gotTriggers, t2.ID, t1.ID)
	}

	// 4. Unquoted reply after late confirmation MUST still attribute to the newer message e2, NOT earlier e1.
	afterReply, _, err := sp.replyWithAutoPick(mainThread, "补确认后继续回", "", nil, false, nil, nil, "", "", "", nil, pane)
	if err != nil {
		t.Fatalf("reply after late confirm: %v", err)
	}
	if afterReply.TurnReplyTo != e2.ID {
		t.Fatalf("after late confirm TurnReplyTo = %q, want latest sent user entry %q (earlier was %q)", afterReply.TurnReplyTo, e2.ID, e1.ID)
	}
}
