package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func postJSON(t *testing.T, handler http.HandlerFunc, path string, payload any) (int, []byte) {
	t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	handler(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func seedTestConv(st *extStore, c *InboxConv) {
	st.mu.Lock()
	st.convs[c.ID] = c
	st.putConvLocked(c)
	st.mu.Unlock()
}

func setupClearPendingServer(t *testing.T) (*Super, *fakeHerdr, string) {
	t.Helper()
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	dbPath := filepath.Join(t.TempDir(), "herd.db")
	db, err := openDB(dbPath)
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	sp.db = db
	sp.s.setExt(newExtHost(sp.s, sp, t.TempDir()))
	return sp, f, dbPath
}

// setLarkPendingSwitches flips the two hub-only larkx switches that gate
// Feishu items into the main chat pending surface.
func setLarkPendingSwitches(t *testing.T, sp *Super, chat, doc bool) {
	t.Helper()
	if _, err := sp.s.currentExt().configure(larkxID, func(x *ExtSetting) {
		cfg := make(map[string]any, len(x.Config)+2)
		for k, v := range x.Config {
			cfg[k] = v
		}
		cfg[larkMainPendingChatKey] = chat
		cfg[larkMainPendingDocKey] = doc
		x.Config = cfg
	}); err != nil {
		t.Fatalf("configure larkx pending switches: %v", err)
	}
}

func TestClearPendingPartialSelectionAndPersistence(t *testing.T) {
	sp, f, dbPath := setupClearPendingServer(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	// Two pending entries (one --opt, one --check) + one pinned entry.
	eOpt := &Entry{
		ID:      "e101",
		Role:    "collie",
		Thread:  mainThread,
		Text:    "请选择部署策略",
		Options: []string{"灰度发布", "全量发布"},
		Topic:   "release",
		At:      now.Add(-2 * time.Minute),
	}
	eCheck := &Entry{
		ID:     "e102",
		Role:   "collie",
		Thread: mainThread,
		Text:   "请看一下测试报告",
		Check:  true,
		Topic:  "qa",
		At:     now.Add(-1 * time.Minute),
	}
	ePin := &Entry{
		ID:     "e103",
		Role:   "collie",
		Thread: mainThread,
		Text:   "长期置顶注意事项",
		At:     now.Add(-3 * time.Minute),
	}
	sp.mu.Lock()
	sp.st.Entries = append(sp.st.Entries, ePin, eOpt, eCheck)
	sp.st.Pinned = []string{ePin.ID}
	sp.mu.Unlock()

	// Blocked pane awaiting permission approval.
	pane := f.add("w1", "worker-a", "worker-a", "claude", "/tmp")
	f.panes[pane].screen = testDialog
	f.panes[pane].status = "blocked"
	w := &Worker{Name: "worker-a", Kind: "claude", Thread: mainThread, PaneID: pane, Status: "blocked"}
	sp.mu.Lock()
	sp.st.Workers[w.Name] = w
	sp.mu.Unlock()
	sp.workerSettled(ctx, w, true)

	// Two unread external conversations (one checked for clear, one unchecked to keep).
	seedTestConv(sp.s.currentExt().store, &InboxConv{
		ID:      "larkx:c1",
		Ext:     "larkx",
		Chat:    "c1",
		Name:    "研发群",
		Kind:    "group",
		LastAt:  now.Add(-30 * time.Second),
		Preview: "@你 帮忙看下配置",
		Unread:  2,
		AtMe:    true,
	})
	seedTestConv(sp.s.currentExt().store, &InboxConv{
		ID:      "wechat:u2",
		Ext:     "wechat",
		Chat:    "u2",
		Name:    "测试联系",
		Kind:    "dm",
		LastAt:  now.Add(-10 * time.Second),
		Preview: "下午开会吗",
		Unread:  1,
	})
	// Muted unread conversation must never appear in inbox_pending.
	seedTestConv(sp.s.currentExt().store, &InboxConv{
		ID:     "larkx:muted",
		Ext:    "larkx",
		Chat:   "muted",
		Name:   "免打扰群",
		Kind:   "group",
		LastAt: now,
		Unread: 5,
		Muted:  true,
	})

	// Only the Feishu chat switch is on: the @me group joins the pending
	// surface, while WeChat and muted chats never do.
	setLarkPendingSwitches(t, sp, true, false)

	// Before clearing, snapshot should expose both pending items and the one eligible Feishu inbox item.
	before := sp.s.superState(ctx)
	if len(before.Pending) != 2 {
		t.Fatalf("before.Pending = %d, want 2", len(before.Pending))
	}
	if len(before.InboxPending) != 1 || before.InboxPending[0].ID != "larkx:c1" {
		t.Fatalf("before.InboxPending = %+v, want only larkx:c1", before.InboxPending)
	}

	// Clear ONLY a checked subset: e101, blocked pane, and larkx:c1.
	// Leave e102 and wechat:u2 unchecked!
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()

	code, raw := postJSON(t, sp.s.superClearPending, "/api/super/clear-pending", clearPendingReq{
		PendingIDs: []string{eOpt.ID},
		MuteAsks:   []muteAskTarget{{Pane: pane}},
		InboxIDs:   []string{"larkx:c1"},
	})
	if code != http.StatusOK {
		t.Fatalf("clear-pending status = %d, body = %s", code, string(raw))
	}
	var res clearPendingResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !res.OK || res.Cleared != 3 || res.Dismissed != 1 || res.Muted != 1 || res.InboxRead != 1 || res.SkippedGone != 0 || res.SkippedRequired != 0 {
		t.Fatalf("unexpected clear result: %+v", res)
	}

	// Safety check 1: NEVER sent any keys/text/prompt to herdr.
	f.mu.Lock()
	if len(f.panes[pane].sentKeys) != 0 {
		t.Fatalf("SAFETY VIOLATION: sentKeys = %v, want empty", f.panes[pane].sentKeys)
	}
	for _, call := range f.calls {
		if strings.Contains(call, "send_keys") || strings.Contains(call, "send_text") || strings.Contains(call, "agent.prompt") {
			t.Fatalf("SAFETY VIOLATION: unexpected mutating herdr call %q", call)
		}
	}
	f.mu.Unlock()

	// Safety check 2: NEVER queued any outgoing reply in ext outbox.
	if outs := sp.s.currentExt().store.outs("1=1"); len(outs) != 0 {
		t.Fatalf("SAFETY VIOLATION: outbox has %d items, want 0", len(outs))
	}

	// Unchecked items must remain intact; pinned item untouched; blocked pane is now ask_muted.
	after := sp.s.superState(ctx)
	if len(after.Pending) != 1 || after.Pending[0].ID != eCheck.ID {
		t.Fatalf("after.Pending = %+v, want only %s", after.Pending, eCheck.ID)
	}
	if len(after.InboxPending) != 0 {
		t.Fatalf("after.InboxPending = %+v, want empty (WeChat is never admitted)", after.InboxPending)
	}
	if len(after.Pinned) != 1 || after.Pinned[0].ID != ePin.ID {
		t.Fatalf("after.Pinned = %+v, want %s preserved", after.Pinned, ePin.ID)
	}

	paneState := sp.s.state(ctx)
	foundMuted := false
	for _, a := range paneState.Agents {
		if a.PaneID == pane {
			if a.Status != "blocked" {
				t.Fatalf("pane status = %q, want still blocked (never auto-approved)", a.Status)
			}
			if !a.AskMuted {
				t.Fatalf("pane AskMuted = false, want true")
			}
			foundMuted = true
		}
	}
	if !foundMuted {
		t.Fatalf("pane %s missing from state", pane)
	}

	// Persistence across DB reload (multi-device / restart consistency).
	reloadedDB, err := openDB(dbPath)
	if err != nil {
		t.Fatalf("reopen db: %v", err)
	}
	defer reloadedDB.Close()
	loadedState, err := loadState(reloadedDB)
	if err != nil {
		t.Fatalf("loadState: %v", err)
	}
	if !loadedState.Dismissed[eOpt.ID] || loadedState.Dismissed[eCheck.ID] {
		t.Fatalf("reloaded Dismissed = %+v, want %s only", loadedState.Dismissed, eOpt.ID)
	}
	if _, ok := loadedState.MutedAsks[pane]; !ok {
		t.Fatalf("reloaded MutedAsks missing pane %s: %+v", pane, loadedState.MutedAsks)
	}
}

func TestClearPendingSafetySkipsLeaderDecisionAndGoneItems(t *testing.T) {
	sp, f, _ := setupClearPendingServer(t)
	now := time.Now().UTC().Truncate(time.Second)

	eLeader := &Entry{
		ID:      "e201",
		Role:    "collie",
		Thread:  mainThread,
		Tone:    "leader-decision",
		Ref:     "run-1",
		Text:    "架构方案拍板",
		Options: []string{"方案A", "方案B"},
		At:      now,
	}
	eNormal := &Entry{
		ID:     "e202",
		Role:   "collie",
		Thread: mainThread,
		Text:   "普通待看项",
		Check:  true,
		At:     now,
	}
	eAlreadyDismissed := &Entry{
		ID:     "e203",
		Role:   "collie",
		Thread: mainThread,
		Text:   "早已忽略",
		Check:  true,
		At:     now,
	}
	sp.mu.Lock()
	sp.st.Entries = append(sp.st.Entries, eLeader, eNormal, eAlreadyDismissed)
	sp.st.Dismissed[eAlreadyDismissed.ID] = true
	if sp.leaders.runs == nil {
		sp.leaders.runs = map[string]leaderRun{}
	}
	sp.leaders.runs["run-1"] = leaderRun{State: "waiting_human", Decision: eLeader.ID}
	sp.mu.Unlock()

	idlePane := f.add("w1", "idle-w", "idle-w", "claude", "/tmp")
	f.panes[idlePane].status = "idle"

	seedTestConv(sp.s.currentExt().store, &InboxConv{
		ID:     "larkx:read-already",
		Ext:    "larkx",
		Chat:   "read-already",
		Name:   "已读群",
		Kind:   "group",
		LastAt: now,
		Unread: 0,
	})

	code, raw := postJSON(t, sp.s.superClearPending, "/api/super/clear-pending", clearPendingReq{
		PendingIDs: []string{eLeader.ID, eNormal.ID, eAlreadyDismissed.ID, "e999-missing"},
		MuteAsks:   []muteAskTarget{{Pane: idlePane}},
		InboxIDs:   []string{"larkx:read-already", "larkx:nonexistent"},
	})
	if code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", code, string(raw))
	}
	var res clearPendingResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatalf("decode: %v", err)
	}
	// The two inbox requests are not admissible (one already read, one
	// missing): they are explicit failures, never folded into skipped_gone.
	if !res.OK || res.Cleared != 1 || res.Dismissed != 1 || res.SkippedRequired != 1 || res.SkippedGone != 3 || res.FailedCount != 2 {
		t.Fatalf("unexpected result: %+v", res)
	}

	// Leader decision MUST remain active in pendingLocked.
	sp.mu.Lock()
	pend := sp.pendingLocked(now)
	sp.mu.Unlock()
	if len(pend) != 1 || pend[0].ID != eLeader.ID || !pend[0].RequireChoice {
		t.Fatalf("leader decision was improperly cleared: %+v", pend)
	}
}

func TestMutedAskResurfacesOnNewPromptAndUnmuteAndSuppressesPush(t *testing.T) {
	sp, f, _ := setupClearPendingServer(t)
	ctx := context.Background()

	pane := f.add("w1", "worker-b", "worker-b", "claude", "/tmp")
	f.panes[pane].screen = testDialog
	f.panes[pane].status = "blocked"
	w := &Worker{Name: "worker-b", Kind: "claude", Thread: mainThread, PaneID: pane, Status: "blocked"}
	sp.mu.Lock()
	sp.st.Workers[w.Name] = w
	sp.mu.Unlock()
	sp.workerSettled(ctx, w, true)

	// Mute the approval reminder.
	code, raw := postJSON(t, sp.s.superClearPending, "/api/super/clear-pending", clearPendingReq{
		MuteAsks: []muteAskTarget{{Pane: pane}},
	})
	if code != http.StatusOK {
		t.Fatalf("mute failed: %d %s", code, string(raw))
	}

	// Push notifications for this muted pane must be suppressed.
	if notes := sp.dialogNotes(ctx, []string{pane}); len(notes) != 0 {
		t.Fatalf("expected muted pane to produce 0 push notes, got %d", len(notes))
	}

	// Manual unmute via /api/super/unmute-ask restores AskMuted = false.
	code, raw = postJSON(t, sp.s.superUnmuteAsk, "/api/super/unmute-ask", map[string]string{"pane": pane})
	if code != http.StatusOK {
		t.Fatalf("unmute failed: %d %s", code, string(raw))
	}
	for _, a := range sp.s.state(ctx).Agents {
		if a.PaneID == pane && a.AskMuted {
			t.Fatalf("expected pane AskMuted=false after unmute")
		}
	}

	// Mute again, then simulate a DIFFERENT approval dialog on the same pane -> must auto-unmute!
	postJSON(t, sp.s.superClearPending, "/api/super/clear-pending", clearPendingReq{
		MuteAsks: []muteAskTarget{{Pane: pane}},
	})
	newDialog := "╭────╮\n│ Bash command\n│   rm -rf build/\n│ Do you want to proceed?\n│ ❯ 1. Yes\n│   2. No\n╰────╯"
	f.panes[pane].screen = newDialog
	sp.workerSettled(ctx, w, true)

	for _, a := range sp.s.state(ctx).Agents {
		if a.PaneID == pane && a.AskMuted {
			t.Fatalf("expected new dialog sig on same pane to auto-unmute")
		}
	}

	// Mute again, then pane leaves blocked state -> pruneMutedAsksLocked cleans up MutedAsks.
	postJSON(t, sp.s.superClearPending, "/api/super/clear-pending", clearPendingReq{
		MuteAsks: []muteAskTarget{{Pane: pane}},
	})
	f.mu.Lock()
	f.panes[pane].status = "idle"
	f.panes[pane].screen = ""
	f.mu.Unlock()
	stAfterIdle := sp.s.state(ctx)
	sp.mu.Lock()
	_, stillMuted := sp.st.MutedAsks[pane]
	sp.mu.Unlock()
	if stillMuted {
		t.Fatalf("expected MutedAsks[%s] to be pruned once pane left blocked state; agents=%+v", pane, stAfterIdle.Agents)
	}
}

func TestRestorePendingRestoresDismissedMutedAndLocalUnread(t *testing.T) {
	sp, f, _ := setupClearPendingServer(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	eCheck := &Entry{ID: "e301", Role: "collie", Thread: mainThread, Text: "待确认项", Check: true, At: now}
	sp.mu.Lock()
	sp.st.Entries = append(sp.st.Entries, eCheck)
	sp.mu.Unlock()

	pane := f.add("w1", "worker-c", "worker-c", "claude", "/tmp")
	f.panes[pane].screen = testDialog
	f.panes[pane].status = "blocked"
	w := &Worker{Name: "worker-c", Kind: "claude", Thread: mainThread, PaneID: pane, Status: "blocked"}
	sp.mu.Lock()
	sp.st.Workers[w.Name] = w
	sp.mu.Unlock()

	seedTestConv(sp.s.currentExt().store, &InboxConv{
		ID:        "larkx:restore1",
		Ext:       "larkx",
		Chat:      "restore1",
		Name:      "项目群",
		Kind:      "group",
		LastAt:    now,
		Unread:    3,
		AppUnread: 3,
		AtMe:      true,
	})
	setLarkPendingSwitches(t, sp, true, false)

	code, raw := postJSON(t, sp.s.superClearPending, "/api/super/clear-pending", clearPendingReq{
		PendingIDs: []string{eCheck.ID},
		MuteAsks:   []muteAskTarget{{Pane: pane}},
		InboxIDs:   []string{"larkx:restore1"},
	})
	if code != http.StatusOK {
		t.Fatalf("clear failed: %d %s", code, string(raw))
	}
	var clearRes clearPendingResult
	json.Unmarshal(raw, &clearRes)
	if clearRes.Cleared != 3 {
		t.Fatalf("cleared = %d, want 3", clearRes.Cleared)
	}

	// Undo via restore-pending.
	code, raw = postJSON(t, sp.s.superRestorePending, "/api/super/restore-pending", map[string]any{
		"pending_ids":  clearRes.DismissedIDs,
		"unmute_panes": clearRes.MutedPanes,
		"inbox":        clearRes.InboxRestorable,
	})
	if code != http.StatusOK {
		t.Fatalf("restore failed: %d %s", code, string(raw))
	}

	snap := sp.s.superState(ctx)
	if len(snap.Pending) != 1 || snap.Pending[0].ID != eCheck.ID {
		t.Fatalf("restored Pending = %+v, want %s", snap.Pending, eCheck.ID)
	}
	if len(snap.InboxPending) != 1 || snap.InboxPending[0].ID != "larkx:restore1" || snap.InboxPending[0].Unread != 3 || !snap.InboxPending[0].AtMe {
		t.Fatalf("restored InboxPending = %+v, want larkx:restore1 unread=3 at_me=true", snap.InboxPending)
	}
	for _, a := range sp.s.state(ctx).Agents {
		if a.PaneID == pane && a.AskMuted {
			t.Fatalf("pane should be unmuted after restore")
		}
	}
}

func TestClearPendingDBErrorLeavesMemoryUnchanged(t *testing.T) {
	sp, f, _ := setupClearPendingServer(t)
	now := time.Now().UTC().Truncate(time.Second)

	eCheck := &Entry{ID: "e401", Role: "collie", Thread: mainThread, Text: "DB故障测试", Check: true, At: now}
	pane := f.add("w1", "worker-d", "worker-d", "claude", "/tmp")
	f.panes[pane].screen = testDialog
	f.panes[pane].status = "blocked"
	sp.mu.Lock()
	sp.st.Entries = append(sp.st.Entries, eCheck)
	sp.st.Workers["worker-d"] = &Worker{Name: "worker-d", Kind: "claude", Thread: mainThread, PaneID: pane, Status: "blocked"}
	sp.mu.Unlock()

	// Close DB to force write error.
	sp.db.Close()

	code, _ := postJSON(t, sp.s.superClearPending, "/api/super/clear-pending", clearPendingReq{
		PendingIDs: []string{eCheck.ID},
		MuteAsks:   []muteAskTarget{{Pane: pane}},
	})
	if code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", code)
	}

	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.st.Dismissed[eCheck.ID] {
		t.Fatalf("in-memory Dismissed mutated despite DB write failure")
	}
	if _, ok := sp.st.MutedAsks[pane]; ok {
		t.Fatalf("in-memory MutedAsks mutated despite DB write failure")
	}
}

func TestRestorePendingHeldEntryReturnsToSnapshotAndPersists(t *testing.T) {
	t.Run("db-backed held entry trimmed out of live window", func(t *testing.T) {
		sp, _, dbPath := setupClearPendingServer(t)
		ctx := context.Background()
		tNow := time.Date(2026, 12, 9, 2, 0, 0, 0, time.UTC)
		sp.nowFn = func() time.Time { return tNow }

		heldCard, _, err := sp.reply(mainThread, "旧待查看项", "", nil, true, nil, nil, "", "", "held-topic")
		if err != nil {
			t.Fatal(err)
		}
		chatter(sp, keepEntries+10)
		sp.flush()

		sp.mu.Lock()
		inHeld := sp.heldLocked(heldCard.ID)
		inLive := sp.memEntryLocked(heldCard.ID) != nil
		sp.mu.Unlock()
		if !inHeld || inLive {
			t.Fatalf("setup failed: inHeld=%v inLive=%v, want true/false", inHeld, inLive)
		}

		// Clear the held entry.
		code, raw := postJSON(t, sp.s.superClearPending, "/api/super/clear-pending", clearPendingReq{
			PendingIDs: []string{heldCard.ID},
		})
		if code != http.StatusOK {
			t.Fatalf("clear-pending status=%d body=%s", code, string(raw))
		}
		var clearRes clearPendingResult
		if err := json.Unmarshal(raw, &clearRes); err != nil {
			t.Fatal(err)
		}
		if clearRes.Cleared != 1 || clearRes.Dismissed != 1 {
			t.Fatalf("clearRes = %+v, want Cleared=1 Dismissed=1", clearRes)
		}
		if snap := sp.s.superState(ctx); len(snap.Pending) != 0 {
			t.Fatalf("after clear pending = %+v, want empty", snap.Pending)
		}

		// Undo via restore-pending must put heldCard back into Held & snapshot.
		code, raw = postJSON(t, sp.s.superRestorePending, "/api/super/restore-pending", map[string]any{
			"pending_ids": clearRes.DismissedIDs,
		})
		if code != http.StatusOK {
			t.Fatalf("restore-pending status=%d body=%s", code, string(raw))
		}
		var restoreRes struct {
			OK       bool `json:"ok"`
			Restored int  `json:"restored"`
			Skipped  int  `json:"skipped"`
		}
		if err := json.Unmarshal(raw, &restoreRes); err != nil {
			t.Fatal(err)
		}
		if !restoreRes.OK || restoreRes.Restored != 1 || restoreRes.Skipped != 0 {
			t.Fatalf("restoreRes = %+v, want ok=true restored=1 skipped=0", restoreRes)
		}

		snap := sp.s.superState(ctx)
		if len(snap.Pending) != 1 || snap.Pending[0].ID != heldCard.ID {
			t.Fatalf("after restore pending = %+v, want [%s]", snap.Pending, heldCard.ID)
		}
		sp.mu.Lock()
		heldNow := slices.Clone(sp.st.Held)
		dismissedNow := sp.st.Dismissed[heldCard.ID]
		sp.mu.Unlock()
		if !slices.Contains(heldNow, heldCard.ID) || dismissedNow {
			t.Fatalf("after restore state: held=%v dismissed=%v", heldNow, dismissedNow)
		}

		// Verify persistence across DB reload.
		reloadedDB, err := openDB(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer reloadedDB.Close()
		loadedState, err := loadState(reloadedDB)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(loadedState.Held, heldCard.ID) || loadedState.Dismissed[heldCard.ID] {
			t.Fatalf("reloaded DB state: held=%v dismissed=%v", loadedState.Held, loadedState.Dismissed)
		}
		restarted := &Super{db: reloadedDB, st: loadedState}
		restarted.mu.Lock()
		restartedPending := restarted.pendingLocked(tNow)
		restarted.mu.Unlock()
		if len(restartedPending) != 1 || restartedPending[0].ID != heldCard.ID {
			t.Fatalf("reloaded pendingLocked = %+v, want [%s]", restartedPending, heldCard.ID)
		}
	})

	t.Run("heldCache-only held entry restores cleanly", func(t *testing.T) {
		sp, _, _ := setupClearPendingServer(t)
		tNow := time.Date(2026, 12, 9, 2, 10, 0, 0, time.UTC)
		sp.nowFn = func() time.Time { return tNow }

		heldEntry := &Entry{
			ID:     "review-held",
			Role:   "collie",
			Thread: mainThread,
			Text:   "历史遗留待查看",
			Check:  true,
			At:     tNow.Add(-2 * time.Hour),
		}
		sp.mu.Lock()
		sp.st.Entries = nil
		sp.st.Held = []string{heldEntry.ID}
		sp.heldCache = map[string]*Entry{heldEntry.ID: heldEntry}
		sp.mu.Unlock()

		code, raw := postJSON(t, sp.s.superClearPending, "/api/super/clear-pending", clearPendingReq{
			PendingIDs: []string{heldEntry.ID},
		})
		if code != http.StatusOK {
			t.Fatalf("clear failed: %d %s", code, string(raw))
		}
		code, raw = postJSON(t, sp.s.superRestorePending, "/api/super/restore-pending", map[string]any{
			"pending_ids": []string{heldEntry.ID},
		})
		if code != http.StatusOK {
			t.Fatalf("restore failed: %d %s", code, string(raw))
		}
		sp.mu.Lock()
		pend := sp.pendingLocked(tNow)
		held := slices.Clone(sp.st.Held)
		dismissed := sp.st.Dismissed[heldEntry.ID]
		sp.mu.Unlock()
		if len(pend) != 1 || pend[0].ID != heldEntry.ID || !slices.Contains(held, heldEntry.ID) || dismissed {
			t.Fatalf("restored held pending missing: pending=%+v held=%v dismissed=%v", pend, held, dismissed)
		}
	})
}

func TestExternalSessionNewApprovalResurfacesAndFailOpen(t *testing.T) {
	sp, f, _ := setupClearPendingServer(t)
	ctx := context.Background()

	// Ordinary external pane: NOT in sp.st.Workers and NO Entry.Ask.
	pane := f.add("w1", "ext-claude", "ext-claude", "claude", "/tmp")
	f.mu.Lock()
	f.panes[pane].screen = testDialog
	f.panes[pane].status = "blocked"
	f.mu.Unlock()

	a1, ok := visibleApproval(testDialog)
	if !ok {
		t.Fatal("testDialog did not parse as visibleApproval")
	}
	sigA := askSig(a1)

	// Mute approval A on external pane.
	code, raw := postJSON(t, sp.s.superClearPending, "/api/super/clear-pending", clearPendingReq{
		MuteAsks: []muteAskTarget{{Pane: pane}},
	})
	if code != http.StatusOK {
		t.Fatalf("clear-pending status=%d body=%s", code, string(raw))
	}
	var res clearPendingResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	if res.Muted != 1 {
		t.Fatalf("res = %+v, want Muted=1", res)
	}

	// While approval A is still on screen, state reports AskMuted=true with sigA.
	stA := sp.s.state(ctx)
	var agentA *AgentView
	for i := range stA.Agents {
		if stA.Agents[i].PaneID == pane {
			agentA = &stA.Agents[i]
		}
	}
	if agentA == nil || agentA.Status != "blocked" || !agentA.AskMuted || agentA.AskSig != sigA {
		t.Fatalf("state under approval A = %+v, want blocked AskMuted=true AskSig=%q", agentA, sigA)
	}

	// Replace screen with DIFFERENT approval B while status stays "blocked".
	newDialog := "╭────╮\n│ Bash command\n│   rm -rf build/\n│ Do you want to proceed?\n│ ❯ 1. Yes\n│   2. No\n╰────╯"
	a2, ok := visibleApproval(newDialog)
	if !ok {
		t.Fatal("newDialog did not parse as visibleApproval")
	}
	sigB := askSig(a2)
	if sigB == sigA {
		t.Fatalf("expected distinct sigs, both %q", sigA)
	}
	f.mu.Lock()
	f.panes[pane].screen = newDialog
	f.mu.Unlock()

	stB := sp.s.state(ctx)
	var agentB *AgentView
	for i := range stB.Agents {
		if stB.Agents[i].PaneID == pane {
			agentB = &stB.Agents[i]
		}
	}
	if agentB == nil || agentB.Status != "blocked" || agentB.AskMuted || agentB.AskSig != sigB {
		t.Fatalf("new external approval remains muted: %+v, want blocked AskMuted=false AskSig=%q", agentB, sigB)
	}
	sp.mu.Lock()
	_, stillStored := sp.st.MutedAsks[pane]
	sp.mu.Unlock()
	if stillStored {
		t.Fatalf("expected stale MutedAsks[%s] to be pruned on new approval", pane)
	}

	// Mute approval B, then make screen unreadable (no visible approval) while
	// still blocked -> MUST fail open (AskMuted=false).
	code, raw = postJSON(t, sp.s.superClearPending, "/api/super/clear-pending", clearPendingReq{
		MuteAsks: []muteAskTarget{{Pane: pane, Sig: sigB}},
	})
	if code != http.StatusOK {
		t.Fatalf("mute B failed: %d %s", code, string(raw))
	}
	f.mu.Lock()
	f.panes[pane].screen = "unparsed terminal state"
	f.mu.Unlock()

	stUnparsed := sp.s.state(ctx)
	for _, a := range stUnparsed.Agents {
		if a.PaneID == pane && a.AskMuted {
			t.Fatalf("unreadable approval must fail open (AskMuted=false), got %+v", a)
		}
	}

	// Stale client signature must not silence a newer approval that appeared in the meantime.
	f.mu.Lock()
	f.panes[pane].screen = testDialog
	f.mu.Unlock()
	code, raw = postJSON(t, sp.s.superClearPending, "/api/super/clear-pending", clearPendingReq{
		MuteAsks: []muteAskTarget{{Pane: pane, Sig: sigB}},
	})
	if code != http.StatusOK {
		t.Fatalf("stale mute request failed: %d %s", code, string(raw))
	}
	var staleRes clearPendingResult
	if err := json.Unmarshal(raw, &staleRes); err != nil {
		t.Fatal(err)
	}
	if staleRes.Muted != 0 || staleRes.SkippedGone != 1 {
		t.Fatalf("stale sig should be skipped, got %+v", staleRes)
	}
}

func TestInboxPendingIncomingAndAppReadNotifySuperSubscribers(t *testing.T) {
	sp, _, _ := setupClearPendingServer(t)
	now := time.Now().UTC().Truncate(time.Second)

	sub, unsub := sp.subscribe()
	defer unsub()
	drainSub := func() {
		for {
			select {
			case <-sub:
			default:
				return
			}
		}
	}
	expectNotified := func(label string) {
		t.Helper()
		select {
		case <-sub:
		case <-time.After(200 * time.Millisecond):
			t.Fatalf("%s: expected super subscriber notification", label)
		}
	}
	expectSilent := func(label string) {
		t.Helper()
		select {
		case <-sub:
			t.Fatalf("%s: unexpected super subscriber notification", label)
		case <-time.After(30 * time.Millisecond):
		}
	}

	// 1. With both switches off (the default), Feishu traffic neither enters
	// inbox_pending nor wakes main chat subscribers.
	drainSub()
	man := &ExtManifest{ID: "larkx", Name: "飞书"}
	_, trig, err := sp.s.currentExt().fileIncoming(man, incomingMsg{
		Chat:       "c-notify",
		ChatKind:   "dm",
		ChatName:   "研发同事",
		Sender:     "u-peer",
		SenderName: "研发同事",
		ID:         "msg-1",
		Text:       "麻烦看下这个变更",
		At:         now,
		Live:       true,
	})
	if err != nil {
		t.Fatalf("fileIncoming: %v", err)
	}
	if trig != nil {
		t.Fatalf("expected no trigger on closed conversation, got %+v", trig)
	}
	if pend := sp.s.inboxPending(); len(pend) != 0 {
		t.Fatalf("switches off: inboxPending = %+v, want empty", pend)
	}
	expectSilent("incoming Feishu dm while switches off")

	// 2. Other channels stay silent under every switch combination.
	seedTestConv(sp.s.currentExt().store, &InboxConv{
		ID: "wechat:w1", Ext: "wechat", Chat: "w1", Name: "微信联系", Kind: "dm",
		LastAt: now, Unread: 2, AppUnread: 2,
	})
	expectSilent("wechat unread while switches off")

	// 3. Turning the chat switch on admits the existing Feishu dm and notifies once.
	drainSub()
	setLarkPendingSwitches(t, sp, true, false)
	expectNotified("switching chat opt-in on")
	if pend := sp.s.inboxPending(); len(pend) != 1 || pend[0].ID != "larkx:c-notify" {
		t.Fatalf("chat switch on: inboxPending = %+v, want [larkx:c-notify]", pend)
	}
	// WeChat still never joins, even with the Feishu chat switch on.
	drainSub()
	sp.s.currentExt().store.appRead("wechat", map[string]extproto.ChatRead{"w1": {Unread: 5}})
	expectSilent("wechat change with Feishu chat switch on")

	// 4. Authoritative appRead clearing unread must notify super subscribers.
	drainSub()
	sp.s.currentExt().store.appRead("larkx", map[string]extproto.ChatRead{
		"c-notify": {Unread: 0},
	})
	if pend := sp.s.inboxPending(); len(pend) != 0 {
		t.Fatalf("after appRead(0) inboxPending = %+v, want empty", pend)
	}
	expectNotified("appRead clear unread")

	// 5. Authoritative appRead raising unread must notify super subscribers.
	drainSub()
	sp.s.currentExt().store.appRead("larkx", map[string]extproto.ChatRead{
		"c-notify": {Unread: 2},
	})
	if pend := sp.s.inboxPending(); len(pend) != 1 || pend[0].Unread != 2 {
		t.Fatalf("after appRead(2) inboxPending = %+v, want unread=2", pend)
	}
	expectNotified("appRead new unread")

	// 6. Muted conversation and ordinary group unread changes must not spuriously notify.
	seedTestConv(sp.s.currentExt().store, &InboxConv{
		ID:        "larkx:c-muted",
		Ext:       "larkx",
		Chat:      "c-muted",
		Name:      "免打扰群",
		Kind:      "group",
		LastAt:    now,
		Unread:    1,
		AppUnread: 1,
		Muted:     true,
	})
	seedTestConv(sp.s.currentExt().store, &InboxConv{
		ID:        "larkx:c-plain-group",
		Ext:       "larkx",
		Chat:      "c-plain-group",
		Name:      "普通群",
		Kind:      "group",
		LastAt:    now,
		Unread:    1,
		AppUnread: 1,
	})
	drainSub()
	sp.s.currentExt().store.appRead("larkx", map[string]extproto.ChatRead{
		"c-muted":       {Unread: 4},
		"c-plain-group": {Unread: 4},
	})
	expectSilent("muted chat and non-@me group appRead")

	// 7. Switching the opt-in back off empties the summary and notifies once;
	// afterwards Feishu changes are silent again.
	drainSub()
	setLarkPendingSwitches(t, sp, false, false)
	expectNotified("switching chat opt-in off")
	if pend := sp.s.inboxPending(); len(pend) != 0 {
		t.Fatalf("switches off again: inboxPending = %+v, want empty", pend)
	}
	drainSub()
	sp.s.currentExt().store.appRead("larkx", map[string]extproto.ChatRead{"c-notify": {Unread: 9}})
	expectSilent("Feishu change after switching opt-in off")
}

func TestRestorePendingInboxAfterReadBackPreservesUnreadInvariant(t *testing.T) {
	t.Run("count-based read-back drops AppUnread to zero", func(t *testing.T) {
		sp, _, _ := setupClearPendingServer(t)
		now := time.Now().UTC().Truncate(time.Second)

		seedTestConv(sp.s.currentExt().store, &InboxConv{
			ID:        "larkx:rb1",
			Ext:       "larkx",
			Chat:      "rb1",
			Name:      "同步已读群",
			Kind:      "group",
			LastAt:    now,
			Unread:    3,
			AppUnread: 3,
			AtMe:      true,
		})
		setLarkPendingSwitches(t, sp, true, false)

		code, raw := postJSON(t, sp.s.superClearPending, "/api/super/clear-pending", clearPendingReq{
			InboxIDs: []string{"larkx:rb1"},
		})
		if code != http.StatusOK {
			t.Fatalf("clear failed: %d %s", code, string(raw))
		}
		var clearRes clearPendingResult
		if err := json.Unmarshal(raw, &clearRes); err != nil {
			t.Fatal(err)
		}
		if len(clearRes.InboxRestorable) != 1 || clearRes.InboxRestorable[0].AppUnread != 3 {
			t.Fatalf("InboxRestorable = %+v, want AppUnread=3", clearRes.InboxRestorable)
		}

		// Simulate authoritative extension read-back syncing AppUnread down to 0.
		sp.s.currentExt().store.appRead("larkx", map[string]extproto.ChatRead{
			"rb1": {Unread: 0},
		})

		// Undo must refuse to violate Unread = AppUnread - ReadBase and report skipped.
		code, raw = postJSON(t, sp.s.superRestorePending, "/api/super/restore-pending", map[string]any{
			"inbox": clearRes.InboxRestorable,
		})
		if code != http.StatusOK {
			t.Fatalf("restore failed: %d %s", code, string(raw))
		}
		var restoreRes struct {
			OK       bool `json:"ok"`
			Restored int  `json:"restored"`
			Skipped  int  `json:"skipped"`
		}
		if err := json.Unmarshal(raw, &restoreRes); err != nil {
			t.Fatal(err)
		}
		if !restoreRes.OK || restoreRes.Restored != 0 || restoreRes.Skipped != 1 {
			t.Fatalf("restoreRes = %+v, want ok=true restored=0 skipped=1", restoreRes)
		}

		c, ok := sp.s.currentExt().store.conv("larkx:rb1")
		if !ok {
			t.Fatal("conv missing")
		}
		if c.Unread != c.AppUnread-c.ReadBase || c.Unread != 0 || c.AppUnread != 0 || c.ReadBase != 0 {
			t.Fatalf("restore broke unread invariant: unread=%d app_unread=%d read_base=%d want=0/0/0", c.Unread, c.AppUnread, c.ReadBase)
		}
	})

	t.Run("boundary-based read-back advances ReadSource", func(t *testing.T) {
		sp, _, _ := setupClearPendingServer(t)
		now := time.Now().UTC().Truncate(time.Second)

		srcBefore := &extproto.InboxReadBoundary{
			Account:   "acct-1",
			Stream:    "m",
			Position:  10,
			Badge:     5,
			LastBadge: 8,
		}
		seedTestConv(sp.s.currentExt().store, &InboxConv{
			ID:         "larkx:rb-bound",
			Ext:        "larkx",
			Chat:       "rb-bound",
			Name:       "边界群",
			Kind:       "group",
			LastAt:     now,
			Unread:     3,
			AppUnread:  3,
			AtMe:       true,
			ReadSource: cloneReadBoundary(srcBefore),
		})
		setLarkPendingSwitches(t, sp, true, false)

		// First clear -> immediate undo before read-back succeeds cleanly.
		code, raw := postJSON(t, sp.s.superClearPending, "/api/super/clear-pending", clearPendingReq{
			InboxIDs: []string{"larkx:rb-bound"},
		})
		if code != http.StatusOK {
			t.Fatalf("clear 1 failed: %d %s", code, string(raw))
		}
		var clear1 clearPendingResult
		json.Unmarshal(raw, &clear1)

		code, raw = postJSON(t, sp.s.superRestorePending, "/api/super/restore-pending", map[string]any{
			"inbox": clear1.InboxRestorable,
		})
		if code != http.StatusOK {
			t.Fatalf("restore 1 failed: %d %s", code, string(raw))
		}
		var res1 struct {
			Restored int `json:"restored"`
			Skipped  int `json:"skipped"`
		}
		json.Unmarshal(raw, &res1)
		c1, _ := sp.s.currentExt().store.conv("larkx:rb-bound")
		if res1.Restored != 1 || c1.Unread != 3 || c1.ReadBase != 0 || c1.Unread != c1.AppUnread-c1.ReadBase {
			t.Fatalf("immediate boundary undo failed: res=%+v conv=%+v", res1, c1)
		}

		// Second clear -> authoritative boundary read-back -> undo must skip and preserve invariant.
		code, raw = postJSON(t, sp.s.superClearPending, "/api/super/clear-pending", clearPendingReq{
			InboxIDs: []string{"larkx:rb-bound"},
		})
		if code != http.StatusOK {
			t.Fatalf("clear 2 failed: %d %s", code, string(raw))
		}
		var clear2 clearPendingResult
		json.Unmarshal(raw, &clear2)

		sp.s.currentExt().store.appRead("larkx", map[string]extproto.ChatRead{
			"rb-bound": {
				Boundary: &extproto.InboxReadBoundary{
					Account:   "acct-1",
					Stream:    "m",
					Position:  13,
					Badge:     8,
					LastBadge: 8,
				},
			},
		})

		code, raw = postJSON(t, sp.s.superRestorePending, "/api/super/restore-pending", map[string]any{
			"inbox": clear2.InboxRestorable,
		})
		if code != http.StatusOK {
			t.Fatalf("restore 2 failed: %d %s", code, string(raw))
		}
		var res2 struct {
			Restored int `json:"restored"`
			Skipped  int `json:"skipped"`
		}
		json.Unmarshal(raw, &res2)
		c2, _ := sp.s.currentExt().store.conv("larkx:rb-bound")
		if res2.Restored != 0 || res2.Skipped != 1 || c2.Unread != 0 || c2.AppUnread != 0 || c2.ReadBase != 0 {
			t.Fatalf("post-readback boundary undo broke invariant: res=%+v conv=%+v", res2, c2)
		}
	})
}

type paneReadInterceptConn struct {
	net.Conn
	onPaneRead func(closed <-chan struct{}) error
	closed     chan struct{}
	closeOnce  sync.Once
}

func (c *paneReadInterceptConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

func (c *paneReadInterceptConn) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(`"pane.read"`)) && c.onPaneRead != nil {
		if err := c.onPaneRead(c.closed); err != nil {
			return 0, err
		}
	}
	return c.Conn.Write(p)
}

func wrapPaneRead(sp *Super, onPaneRead func(closed <-chan struct{}) error) {
	origDial := sp.s.herdr.local.conn.dial
	sp.s.herdr.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
		conn, err := origDial(ctx)
		if err != nil {
			return nil, err
		}
		return &paneReadInterceptConn{Conn: conn, onPaneRead: onPaneRead, closed: make(chan struct{})}, nil
	}
}

func TestClearPendingRejectsUnverifiedClientSigOnReadFailure(t *testing.T) {
	sp, f, _ := setupClearPendingServer(t)
	ctx := context.Background()

	// External blocked pane with a valid approval on screen, plus a worker pane
	// with an existing Entry.Ask so we verify neither falls back on read error.
	extPane := f.add("w1", "ext-fail", "ext-fail", "claude", "/tmp")
	wrkPane := f.add("w2", "wrk-fail", "wrk-fail", "claude", "/tmp")
	f.mu.Lock()
	f.panes[extPane].screen = testDialog
	f.panes[extPane].status = "blocked"
	f.panes[wrkPane].screen = testDialog
	f.panes[wrkPane].status = "blocked"
	f.mu.Unlock()

	w := &Worker{Name: "wrk-fail", Kind: "claude", Thread: mainThread, PaneID: wrkPane, Status: "blocked"}
	sp.mu.Lock()
	sp.st.Workers[w.Name] = w
	sp.mu.Unlock()
	sp.workerSettled(ctx, w, true)

	a, ok := visibleApproval(testDialog)
	if !ok {
		t.Fatal("testDialog did not parse")
	}
	sig := askSig(a)

	var failRead atomic.Bool
	failRead.Store(true)
	wrapPaneRead(sp, func(<-chan struct{}) error {
		if failRead.Load() {
			return errors.New("simulated transient pane.read error")
		}
		return nil
	})

	code, raw := postJSON(t, sp.s.superClearPending, "/api/super/clear-pending", clearPendingReq{
		MuteAsks: []muteAskTarget{
			{Pane: extPane, Sig: sig},
			{Pane: wrkPane, Sig: sig},
		},
	})
	if code != http.StatusOK {
		t.Fatalf("clear-pending status=%d body=%s", code, string(raw))
	}
	var res clearPendingResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	if res.Cleared != 0 || res.Muted != 0 || res.SkippedGone != 2 || len(res.MutedPanes) != 0 {
		t.Fatalf("unverified signatures must be rejected on read failure: res=%+v", res)
	}
	sp.mu.Lock()
	stored := len(sp.st.MutedAsks)
	sp.mu.Unlock()
	if stored != 0 {
		t.Fatalf("MutedAsks should stay empty on read failure, got %d entries", stored)
	}
}

func TestStateMutedAskProbesConcurrentBoundedAndNeverSendsKeys(t *testing.T) {
	sp, f, _ := setupClearPendingServer(t)
	ctx := context.Background()

	panes := []string{
		f.add("w1", "ext-1", "ext-1", "claude", "/tmp"),
		f.add("w2", "ext-2", "ext-2", "claude", "/tmp"),
		f.add("w3", "ext-3", "ext-3", "claude", "/tmp"),
	}
	f.mu.Lock()
	for _, p := range panes {
		f.panes[p].screen = testDialog
		f.panes[p].status = "blocked"
	}
	f.mu.Unlock()

	code, raw := postJSON(t, sp.s.superClearPending, "/api/super/clear-pending", clearPendingReq{
		MuteAsks: []muteAskTarget{{Pane: panes[0]}, {Pane: panes[1]}, {Pane: panes[2]}},
	})
	if code != http.StatusOK {
		t.Fatalf("mute 3 panes failed: %d %s", code, string(raw))
	}
	var muteRes clearPendingResult
	if err := json.Unmarshal(raw, &muteRes); err != nil || muteRes.Muted != 3 {
		t.Fatalf("muteRes = %+v (err=%v), want Muted=3", muteRes, err)
	}

	// 1. Concurrency check: 3 panes × 120ms read delay must complete concurrently
	// (well under 3×120ms = 360ms).
	var readDelayMS atomic.Int64
	readDelayMS.Store(120)
	wrapPaneRead(sp, func(closed <-chan struct{}) error {
		if d := readDelayMS.Load(); d > 0 {
			timer := time.NewTimer(time.Duration(d) * time.Millisecond)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-closed:
				return net.ErrClosed
			}
		}
		return nil
	})

	start := time.Now()
	st := sp.s.state(ctx)
	elapsed := time.Since(start)
	if elapsed >= 300*time.Millisecond {
		t.Fatalf("state() with 3 muted panes took %v (want <300ms concurrent, not serial ~360ms)", elapsed)
	}
	mutedCount := 0
	for _, a := range st.Agents {
		if slices.Contains(panes, a.PaneID) && a.AskMuted {
			mutedCount++
		}
	}
	if mutedCount != 3 {
		t.Fatalf("expected all 3 muted panes to stay AskMuted=true, got %d", mutedCount)
	}

	// 2. Shared total budget check: even when all 3 panes stall beyond
	// stateAskProbeBudget, state() returns bounded by the shared budget and fails open.
	readDelayMS.Store(1200)
	start = time.Now()
	stTimeout := sp.s.state(ctx)
	elapsedTimeout := time.Since(start)
	if elapsedTimeout >= 850*time.Millisecond {
		t.Fatalf("stalled muted probes took %v, exceeded shared budget", elapsedTimeout)
	}
	for _, a := range stTimeout.Agents {
		if slices.Contains(panes, a.PaneID) && a.AskMuted {
			t.Fatalf("timed-out probe must fail open in UI, got AskMuted=true for %s", a.PaneID)
		}
	}

	// 3. Pure read check: Codex queued-question hint must NEVER trigger Shift+Left
	// key injection during state().
	readDelayMS.Store(0)
	f.mu.Lock()
	f.panes[panes[0]].screen = "? 1 question\n⇧← to answer"
	f.panes[panes[0]].sentKeys = nil
	f.calls = nil
	f.mu.Unlock()
	_ = sp.s.state(ctx)
	f.mu.Lock()
	sent := slices.Clone(f.panes[panes[0]].sentKeys)
	sendKeyCalls := 0
	for _, call := range f.calls {
		if strings.Contains(call, "send_keys") {
			sendKeyCalls++
		}
	}
	f.mu.Unlock()
	if len(sent) != 0 || sendKeyCalls != 0 {
		t.Fatalf("state() must use pure read without injecting keys: sentKeys=%v sendKeyCalls=%d", sent, sendKeyCalls)
	}
}

func TestMutedExternalAskTransientReadErrorDoesNotRePush(t *testing.T) {
	sp, f, _ := setupClearPendingServer(t)
	ctx := context.Background()

	// Production webPush initialization so repeat() and dialogNotes run the real path.
	wp, err := newWebPush(sp.db)
	if err != nil {
		t.Fatalf("newWebPush: %v", err)
	}
	sp.push = wp

	// Ordinary external blocked pane (NO Worker, NO Entry.Ask).
	pane := f.add("w1", "external-push", "external-push", "claude", "/tmp")
	f.mu.Lock()
	f.panes[pane].screen = testDialog
	f.panes[pane].status = "blocked"
	f.mu.Unlock()

	code, raw := postJSON(t, sp.s.superClearPending, "/api/super/clear-pending", clearPendingReq{
		MuteAsks: []muteAskTarget{{Pane: pane}},
	})
	if code != http.StatusOK {
		t.Fatalf("mute external pane failed: %d %s", code, string(raw))
	}
	var muteRes clearPendingResult
	if err := json.Unmarshal(raw, &muteRes); err != nil || muteRes.Muted != 1 {
		t.Fatalf("muteRes = %+v (err=%v), want Muted=1", muteRes, err)
	}

	// Same approval on screen -> 0 push notes.
	if notes := sp.dialogNotes(ctx, []string{pane}); len(notes) != 0 {
		t.Fatalf("muted external approval produced %d push notes, want 0: %+v", len(notes), notes)
	}

	// Transient pane.read failure -> sig="" must NOT re-push the muted approval!
	var failRead atomic.Bool
	failRead.Store(true)
	wrapPaneRead(sp, func(<-chan struct{}) error {
		if failRead.Load() {
			return errors.New("simulated transient pane.read error")
		}
		return nil
	})
	if notes := sp.dialogNotes(ctx, []string{pane}); len(notes) != 0 {
		t.Fatalf("muted external approval produced %d push notes after transient read failure: %+v", len(notes), notes)
	}

	// Read recovers and shows a genuinely DIFFERENT approval B -> push MUST resume!
	failRead.Store(false)
	newDialog := "╭────╮\n│ Bash command\n│   rm -rf build/\n│ Do you want to proceed?\n│ ❯ 1. Yes\n│   2. No\n╰────╯"
	aB, ok := visibleApproval(newDialog)
	if !ok {
		t.Fatal("newDialog did not parse")
	}
	sigB := askSig(aB)
	f.mu.Lock()
	f.panes[pane].screen = newDialog
	f.mu.Unlock()

	notes := sp.dialogNotes(ctx, []string{pane})
	if len(notes) != 1 || notes[0].Answer["sig"] != sigB {
		t.Fatalf("new external approval should resume push with sig=%q, got %+v", sigB, notes)
	}
}
