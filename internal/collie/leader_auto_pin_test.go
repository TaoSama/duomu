package collie

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

func superPinnedSnapshot(t *testing.T, call func(string, string, any) *httptest.ResponseRecorder) []PinnedItem {
	t.Helper()
	rec := call("GET", "/api/super", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/super = %d", rec.Code)
	}
	var snap superView
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	return snap.Pinned
}

func TestPinWithSourcePersistenceAndFlip(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	entry, _ := sp.Reply(mainThread, "leader 进度卡", "", nil)

	rec := call("POST", "/api/super/pin", map[string]any{"id": entry.ID, "pinned": true, "source": "auto"})
	if rec.Code != http.StatusOK || rec.Body.String() == "" {
		t.Fatalf("auto pin status = %d body = %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	json.Unmarshal(rec.Body.Bytes(), &out)
	if out["skipped"] != nil {
		t.Fatalf("auto pin unexpectedly skipped: %s", rec.Body.String())
	}
	pins := superPinnedSnapshot(t, call)
	if len(pins) != 1 || !pins[0].Auto {
		t.Fatalf("snapshot pin = %+v, want auto=true", pins)
	}

	sp.flush()
	reloaded, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.PinAuto[entry.ID] {
		t.Fatalf("PinAuto lost after reload: %+v", reloaded.PinAuto)
	}
	var raw string
	if err := db.QueryRow(`SELECT v FROM kv WHERE k = 'pin_auto'`).Scan(&raw); err != nil {
		t.Fatalf("pin_auto kv missing: %v", err)
	}

	// Source flip keeps membership but drops the auto ownership, and must broadcast.
	ch, unsub := sp.subscribe()
	defer unsub()
	rec = call("POST", "/api/super/pin", map[string]any{"id": entry.ID, "pinned": true, "source": "manual"})
	if rec.Code != http.StatusOK {
		t.Fatalf("manual flip status = %d", rec.Code)
	}
	select {
	case <-ch:
	default:
		t.Fatal("source flip did not notify subscribers")
	}
	sp.mu.Lock()
	stillPinned := slices.Contains(sp.st.Pinned, entry.ID)
	_, autoMarked := sp.st.PinAuto[entry.ID]
	sp.mu.Unlock()
	if !stillPinned || autoMarked {
		t.Fatalf("after manual flip: pinned=%v auto=%v", stillPinned, autoMarked)
	}
	sp.flush()
	reloaded, err = loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.PinAuto[entry.ID] {
		t.Fatalf("manual flip survived reload as auto: %+v", reloaded.PinAuto)
	}

	// Unpin removes both the membership and the ownership key, leaving no ghost kv.
	if err := sp.Pin(entry.ID, false); err != nil {
		t.Fatal(err)
	}
	sp.flush()
	reloaded, err = loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.Pinned) != 0 || len(reloaded.PinAuto) != 0 {
		t.Fatalf("after unpin: pinned=%v auto=%v", reloaded.Pinned, reloaded.PinAuto)
	}
	if err := db.QueryRow(`SELECT v FROM kv WHERE k = 'pin_auto'`).Scan(&raw); err != nil {
		t.Fatalf("pin_auto kv should still be written: %v", err)
	}
	if raw != "{}" {
		t.Fatalf("pin_auto kv = %q, want {}", raw)
	}
}

func TestPinWithSourceCapSkipsAutoAndEvictsManual(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	ids := make([]string, 0, maxPinned)
	for i := 0; i < maxPinned; i++ {
		e, _ := sp.Reply(mainThread, fmt.Sprintf("manual-pin-%d", i), "", nil)
		if err := sp.Pin(e.ID, true); err != nil {
			t.Fatalf("seed pin %d: %v", i, err)
		}
		ids = append(ids, e.ID)
	}

	autoEntry, _ := sp.Reply(mainThread, "auto overflow", "", nil)
	rec := call("POST", "/api/super/pin", map[string]any{"id": autoEntry.ID, "pinned": true, "source": "auto"})
	if rec.Code != http.StatusOK {
		t.Fatalf("auto overflow status = %d", rec.Code)
	}
	var out map[string]any
	json.Unmarshal(rec.Body.Bytes(), &out)
	if out["skipped"] != true || out["pinned"] != false {
		t.Fatalf("auto overflow response = %s, want skipped", rec.Body.String())
	}
	sp.mu.Lock()
	if len(sp.st.Pinned) != maxPinned || sp.st.PinAuto[autoEntry.ID] {
		sp.mu.Unlock()
		t.Fatalf("auto skip mutated state: pinned=%d auto=%v", len(sp.st.Pinned), sp.st.PinAuto)
	}
	sp.st.PinAuto = map[string]bool{ids[0]: true}
	sp.mu.Unlock()

	manualEntry, _ := sp.Reply(mainThread, "manual overflow", "", nil)
	if err := sp.Pin(manualEntry.ID, true); err != nil {
		t.Fatalf("manual overflow pin: %v", err)
	}
	sp.flush()
	reloaded, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.Pinned) != maxPinned || reloaded.PinAuto[ids[0]] {
		t.Fatalf("eviction left ghost auto key: pinned=%d auto=%v", len(reloaded.Pinned), reloaded.PinAuto)
	}
	if !slices.Contains(reloaded.Pinned, manualEntry.ID) {
		t.Fatal("manual overflow pin missing after reload")
	}
}

func TestPinWithSourceAutoDoesNotOverwriteManual(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	entry, _ := sp.Reply(mainThread, "manual first", "", nil)
	if err := sp.Pin(entry.ID, true); err != nil {
		t.Fatalf("manual pin: %v", err)
	}

	// A delayed/retried auto request from another device must keep the manual ownership.
	rec := call("POST", "/api/super/pin", map[string]any{"id": entry.ID, "pinned": true, "source": "auto"})
	if rec.Code != http.StatusOK {
		t.Fatalf("late auto pin status = %d", rec.Code)
	}
	var out map[string]any
	json.Unmarshal(rec.Body.Bytes(), &out)
	if out["skipped"] == true {
		t.Fatalf("an existing pin must not be reported skipped: %s", rec.Body.String())
	}
	sp.mu.Lock()
	_, autoMarked := sp.st.PinAuto[entry.ID]
	stillPinned := slices.Contains(sp.st.Pinned, entry.ID)
	sp.mu.Unlock()
	if !stillPinned || autoMarked {
		t.Fatalf("late auto request mutated manual pin: pinned=%v auto=%v", stillPinned, autoMarked)
	}
	sp.flush()
	reloaded, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.PinAuto[entry.ID] {
		t.Fatalf("manual ownership lost after reload: %+v", reloaded.PinAuto)
	}

	// A genuinely new auto pin on another entry still records ownership.
	autoEntry, _ := sp.Reply(mainThread, "auto second", "", nil)
	if skipped, err := sp.PinWithSource(autoEntry.ID, true, pinSourceAuto); err != nil || skipped {
		t.Fatalf("new auto pin: skipped=%v err=%v", skipped, err)
	}
	sp.mu.Lock()
	_, newAuto := sp.st.PinAuto[autoEntry.ID]
	sp.mu.Unlock()
	if !newAuto {
		t.Fatal("new auto pin did not record ownership")
	}
}

func TestStateTrimDropsPinAutoGhosts(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	sp.mu.Lock()
	for i := 0; i < maxPinned+2; i++ {
		sp.st.Pinned = append(sp.st.Pinned, fmt.Sprintf("e%d", i))
	}
	sp.st.PinAuto = map[string]bool{"e0": true, "e1": true, "e5": true}
	sp.st.trim()
	sp.mu.Unlock()
	if len(sp.st.Pinned) != maxPinned {
		t.Fatalf("trimmed pinned len = %d", len(sp.st.Pinned))
	}
	if sp.st.PinAuto["e0"] || sp.st.PinAuto["e1"] || !sp.st.PinAuto["e5"] {
		t.Fatalf("PinAuto after trim = %+v", sp.st.PinAuto)
	}
}

func TestLeaderAutoPinBypassesTerminalLimit(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	reviewLeaderSetup(t, sp)

	oldest := addLeaderTreeRun(t, sp, "oldest", "")
	oldest.State = "failed"
	oldest.Card = "card-oldest"
	oldest.Created = time.Now().Add(-time.Hour)
	if err := sp.saveLeaderLocked(&oldest, nil); err != nil {
		t.Fatal(err)
	}
	for i := range leaderRecentTerminalLimit {
		run := addLeaderTreeRun(t, sp, fmt.Sprintf("term-%d", i), "")
		run.State = "completed"
		if err := sp.saveLeaderLocked(&run, nil); err != nil {
			t.Fatal(err)
		}
	}

	hasView := func(views []leaderView, id string) bool {
		for _, v := range views {
			if v.ID == id {
				return true
			}
		}
		return false
	}

	views := sp.leaderViewsLocked()
	if len(views) != leaderRecentTerminalLimit || hasView(views, "oldest") {
		t.Fatalf("without auto pin, oldest should be trimmed, got %d views", len(views))
	}

	sp.mu.Lock()
	sp.st.PinAuto = map[string]bool{"card-oldest": true}
	sp.mu.Unlock()
	views = sp.leaderViewsLocked()
	if len(views) != leaderRecentTerminalLimit+1 || !hasView(views, "oldest") {
		t.Fatalf("auto-pinned failed run should bypass trim, got %d views", len(views))
	}

	sp.mu.Lock()
	delete(sp.st.PinAuto, "card-oldest")
	sp.mu.Unlock()
	views = sp.leaderViewsLocked()
	if len(views) != leaderRecentTerminalLimit || hasView(views, "oldest") {
		t.Fatalf("trim should resume after auto unpin, got %d views", len(views))
	}
}
