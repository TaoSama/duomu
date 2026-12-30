package duomu

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestTopicViewsIgnoreBackgroundEventsForLastChatAtAndOrder(t *testing.T) {
	sp := topicsTestSuper(t)
	base := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)

	sp.mu.Lock()
	sp.st.Entries = []*Entry{
		{ID: "e1", Role: "user", Thread: mainThread, Text: "开始甲", At: base, Topic: "甲"},
		{ID: "e2", Role: "collie", Thread: mainThread, Text: "回复乙", At: base.Add(2 * time.Minute), Topic: "乙"},
		// Background worker event for 甲 arrives later than 乙's real chat message.
		{ID: "e3", Role: "event", Thread: mainThread, Text: "w-a 回报完成", At: base.Add(10 * time.Minute), Topic: "甲", Ref: "w-a"},
		// Event-only topic must stay after topics with real conversation messages.
		{ID: "e4", Role: "event", Thread: mainThread, Text: "w-c 启动", At: base.Add(15 * time.Minute), Topic: "丙", Ref: "w-c"},
	}
	sp.st.Workers = map[string]*Worker{
		"w-a": {Name: "w-a", Status: "working", CreatedAt: base, Topic: "甲"},
		"w-b": {Name: "w-b", Status: "working", CreatedAt: base, Topic: "乙"},
		"w-c": {Name: "w-c", Status: "working", CreatedAt: base, Topic: "丙"},
	}
	views := sp.topicViewsLocked(nil)
	sp.mu.Unlock()

	if len(views) != 3 {
		t.Fatalf("got %d views: %+v", len(views), views)
	}
	if views[0].Name != "乙" || views[1].Name != "甲" || views[2].Name != "丙" {
		t.Fatalf("background events reordered topics: %+v", views)
	}
	if !views[0].LastChatAt.Equal(base.Add(2*time.Minute)) || !views[1].LastChatAt.Equal(base) {
		t.Fatalf("unexpected last_chat_at: %+v", views)
	}
	if !views[2].LastChatAt.IsZero() || !views[2].Latest.IsZero() {
		t.Fatalf("event-only topic should have zero last_chat_at: %+v", views[2])
	}
}

func TestTopicViewsDeterministicTieBreakerAndHeldPending(t *testing.T) {
	sp := topicsTestSuper(t)
	base := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)

	heldEntry := &Entry{
		ID: "e0", Role: "collie", Thread: mainThread, Text: "历史待拍板",
		At: base.Add(-2 * time.Hour), Topic: "历史确认", Options: []string{"确认"},
	}
	sp.mu.Lock()
	sp.st.Entries = []*Entry{
		heldEntry,
		{ID: "e1", Role: "collie", Thread: mainThread, Text: "zeta", At: base, Topic: "zeta"},
		{ID: "e2", Role: "collie", Thread: mainThread, Text: "alpha", At: base, Topic: "alpha"},
		{ID: "e3", Role: "collie", Thread: mainThread, Text: "done-b", At: base, Topic: "done-b"},
		{ID: "e4", Role: "collie", Thread: mainThread, Text: "done-a", At: base, Topic: "done-a"},
	}
	if err := saveState(sp.db, sp.st, nil); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	// Simulate e0 sliding out of the 600-entry memory window while still held pending.
	sp.st.Entries = sp.st.Entries[1:]
	sp.st.Held = []string{heldEntry.ID}
	sp.st.Workers = map[string]*Worker{
		"w-z": {Name: "w-z", Status: "working", CreatedAt: base, Topic: "zeta"},
		"w-a": {Name: "w-a", Status: "working", CreatedAt: base, Topic: "alpha"},
	}
	views := sp.topicViewsLocked([]PendingItem{{ID: heldEntry.ID, At: heldEntry.At}})
	sp.mu.Unlock()

	wantNames := []string{"历史确认", "alpha", "zeta", "done-a", "done-b"}
	if len(views) != len(wantNames) {
		t.Fatalf("views count = %d, want %d: %+v", len(views), len(wantNames), views)
	}
	for i, want := range wantNames {
		if views[i].Name != want {
			t.Fatalf("views[%d] = %q, want %q (all=%+v)", i, views[i].Name, want, views)
		}
	}
	if views[0].State != topicPending || !views[0].LastChatAt.Equal(heldEntry.At) {
		t.Fatalf("held pending topic lost pending state or last_chat_at: %+v", views[0])
	}
}

func TestTopicColorFixedByNameAcrossWindowEviction(t *testing.T) {
	sp := topicsTestSuper(t)
	base := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)

	names := []string{"主题一", "主题二", "主题三", "主题四", "主题五", "主题六", "主题七", "主题八"}
	sp.mu.Lock()
	sp.st.Entries = nil
	sp.st.Workers = map[string]*Worker{}
	for i, name := range names {
		sp.st.Entries = append(sp.st.Entries, &Entry{
			ID: "e" + string(rune('a'+i)), Role: "collie", Thread: mainThread,
			Text: name, At: base.Add(time.Duration(i) * time.Minute), Topic: name,
		})
	}
	before := sp.topicViewsLocked(nil)
	// Evict the oldest 4 topics from memory, mimicking sliding window trim.
	sp.st.Entries = sp.st.Entries[4:]
	after := sp.topicViewsLocked(nil)
	sp.mu.Unlock()

	colorBefore := map[string]int{}
	seenColors := map[int]bool{}
	for _, v := range before {
		if v.Color < 1 || v.Color > topicColors {
			t.Fatalf("topic %q color=%d out of 1..%d", v.Name, v.Color, topicColors)
		}
		if seenColors[v.Color] {
			t.Fatalf("unexpected collision among %d topics: %+v", len(before), before)
		}
		seenColors[v.Color] = true
		colorBefore[v.Name] = v.Color
	}
	for _, v := range after {
		if v.Color != colorBefore[v.Name] {
			t.Fatalf("topic %q color drifted after eviction: before=%d after=%d",
				v.Name, colorBefore[v.Name], v.Color)
		}
	}
}

func TestTopicLastChatAtSurvivesMemoryTrimRestartRetagAndDelete(t *testing.T) {
	sp := topicsTestSuper(t)
	base := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	zChatAt := base.Add(2 * time.Minute)
	aChatAt := base.Add(1 * time.Minute)

	sp.mu.Lock()
	sp.st.Entries = make([]*Entry, 0, keepEntries)
	// Entry 0: z's only real chat message (newer than a).
	sp.st.Entries = append(sp.st.Entries, &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Text: "z chat", At: zChatAt, Topic: "z"})
	// Entry 1: a's real chat message (older than z).
	sp.st.Entries = append(sp.st.Entries, &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Text: "a chat", At: aChatAt, Topic: "a"})
	for i := 2; i < keepEntries-1; i++ {
		sp.st.Entries = append(sp.st.Entries, &Entry{ID: sp.st.nextID("e"), Role: "event", Thread: mainThread, Text: "filler", At: base.Add(time.Duration(i) * time.Second)})
	}
	// Entry 599: z's background event inside the window keeps z present after entry 0 is trimmed.
	sp.st.Entries = append(sp.st.Entries, &Entry{ID: sp.st.nextID("e"), Role: "event", Thread: mainThread, Text: "z worker ping", At: base.Add(20 * time.Minute), Topic: "z", Ref: "w-z"})
	sp.st.Workers = map[string]*Worker{
		"w-z": {Name: "w-z", Status: "working", CreatedAt: base, Topic: "z"},
		"w-a": {Name: "w-a", Status: "working", CreatedAt: base, Topic: "a"},
	}
	before := sp.topicViewsLocked(nil)
	sp.mu.Unlock()
	if len(before) != 2 || before[0].Name != "z" || before[1].Name != "a" {
		t.Fatalf("before trim = %+v, want [z, a]", before)
	}
	zColor := before[0].Color

	// Append entry #601 (background event) and flush so entry 0 is trimmed out of memory.
	sp.mu.Lock()
	sp.appendEntryLocked(&Entry{ID: sp.st.nextID("e"), Role: "event", Thread: mainThread, Text: "evict first", At: base.Add(21 * time.Minute)})
	sp.mu.Unlock()
	sp.flush()

	sp.mu.Lock()
	afterTrim := sp.topicViewsLocked(nil)
	sp.mu.Unlock()
	if len(afterTrim) != 2 || afterTrim[0].Name != "z" || afterTrim[1].Name != "a" {
		t.Fatalf("after 601-entry trim = %+v, want [z, a]", afterTrim)
	}
	if !afterTrim[0].LastChatAt.Equal(zChatAt) || afterTrim[0].Color != zColor {
		t.Fatalf("z drifted after trim: %+v (want at=%v color=%d)", afterTrim[0], zChatAt, zColor)
	}

	// Simulate restart loading persisted kv['topic_chat_at'], and upgrade path without kv.
	restarted, err := openTestSuper(t, sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.db.Close()
	restarted.mu.Lock()
	afterRestart := restarted.topicViewsLocked(nil)
	restarted.mu.Unlock()
	if len(afterRestart) != 2 || afterRestart[0].Name != "z" || !afterRestart[0].LastChatAt.Equal(zChatAt) {
		t.Fatalf("after restart = %+v, want z at %v", afterRestart, zChatAt)
	}

	// Upgrade path: clear kv['topic_chat_at'] and in-memory cache so SQLite fallback runs.
	if _, err := restarted.db.Exec(`DELETE FROM kv WHERE k = ?`, topicChatAtKVKey); err != nil {
		t.Fatal(err)
	}
	restarted.mu.Lock()
	restarted.topicChatAt = nil
	restarted.topicChatChecked = nil
	afterUpgrade := restarted.topicViewsLocked(nil)
	restarted.mu.Unlock()
	if len(afterUpgrade) != 2 || afterUpgrade[0].Name != "z" || !afterUpgrade[0].LastChatAt.Equal(zChatAt) {
		t.Fatalf("after DB fallback = %+v, want z at %v", afterUpgrade, zChatAt)
	}

	// Historical re-tag via fileQuotedLocked updates topicChatAt.
	retagAt := base.Add(30 * time.Minute)
	sp.mu.Lock()
	quoted := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Text: "later question", At: retagAt}
	sp.appendEntryLocked(quoted)
	sp.fileQuotedLocked("a", &Quote{Entry: quoted.ID})
	afterRetag := sp.topicViewsLocked(nil)
	sp.mu.Unlock()
	if afterRetag[0].Name != "a" || !afterRetag[0].LastChatAt.Equal(retagAt) {
		t.Fatalf("after retag = %+v, want a at %v", afterRetag, retagAt)
	}

	// Deleting the re-tagged message via removeReceiptsLocked recomputes a back to aChatAt.
	sp.mu.Lock()
	trig := &Trigger{
		ID: sp.st.nextID("t"), Source: "chat", Thread: mainThread, Status: "queued",
		Receipt: &deliveryReceipt{EntryID: quoted.ID, State: "queued"},
	}
	sp.st.Triggers = append(sp.st.Triggers, trig)
	if err := sp.removeReceiptsLocked([]*Trigger{trig}); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	afterDelete := sp.topicViewsLocked(nil)
	sp.mu.Unlock()
	if afterDelete[0].Name != "z" || afterDelete[1].Name != "a" || !afterDelete[1].LastChatAt.Equal(aChatAt) {
		t.Fatalf("after delete = %+v, want [z(%v), a(%v)]", afterDelete, zChatAt, aChatAt)
	}
}

func TestTopicLastChatAtSurvivesRepeatedCacheEvictionAndDBError(t *testing.T) {
	sp := topicsTestSuper(t)
	base := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	aChatAt := base.Add(10 * time.Second)
	zChatAt := aChatAt.Add(time.Nanosecond) // 1ns newer than a

	sp.mu.Lock()
	sp.appendEntryLocked(&Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Topic: "a", Text: "a chat", At: aChatAt})
	sp.appendEntryLocked(&Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Topic: "z", Text: "z chat", At: zChatAt})
	sp.st.Workers = map[string]*Worker{
		"w-z": {Name: "w-z", Status: "working", CreatedAt: base, Topic: "z"},
		"w-a": {Name: "w-a", Status: "working", CreatedAt: base, Topic: "a"},
		"w-e": {Name: "w-e", Status: "working", CreatedAt: base, Topic: "event-only"},
	}
	sp.mu.Unlock()
	sp.flush()

	// Append 501 newer historical topics and push z/a out of both the 500-entry kv cache and 600-entry window.
	sp.mu.Lock()
	for i := range keepTopicChatAt + 1 {
		at := base.Add(time.Minute + time.Duration(i)*time.Second)
		sp.appendEntryLocked(&Entry{
			ID: sp.st.nextID("e"), Role: "user", Thread: mainThread,
			Topic: fmt.Sprintf("hist-%03d", i), Text: "older", At: at,
		})
	}
	for i := range keepEntries + 5 {
		at := base.Add(20*time.Minute + time.Duration(i)*time.Second)
		sp.appendEntryLocked(&Entry{
			ID: sp.st.nextID("e"), Role: "event", Thread: mainThread, Text: "system noise", At: at,
		})
	}
	sp.mu.Unlock()
	sp.flush()

	checkOrder := func(stage string) {
		t.Helper()
		sp.mu.Lock()
		views := sp.topicViewsLocked(nil)
		sp.mu.Unlock()
		var got []topicView
		for _, v := range views {
			if v.Name == "z" || v.Name == "a" || v.Name == "event-only" {
				got = append(got, v)
			}
		}
		if len(got) != 3 || got[0].Name != "z" || got[1].Name != "a" || got[2].Name != "event-only" {
			t.Fatalf("%s: got %+v, want [z, a, event-only]", stage, got)
		}
		if !got[0].LastChatAt.Equal(zChatAt) || !got[1].LastChatAt.Equal(aChatAt) || !got[2].LastChatAt.IsZero() {
			t.Fatalf("%s: times z=%v a=%v eventOnly=%v", stage, got[0].LastChatAt, got[1].LastChatAt, got[2].LastChatAt)
		}
	}

	// First lookup recovers z and a from SQLite after 500-entry eviction.
	checkOrder("first eviction lookup")

	// Next system event triggers another flush + 500-entry cache eviction; z and a must NOT drop to zero.
	for round := 2; round <= 3; round++ {
		sp.mu.Lock()
		sp.appendEntryLocked(&Entry{
			ID: sp.st.nextID("e"), Role: "event", Thread: mainThread,
			Text: fmt.Sprintf("flush noise %d", round), At: base.Add(time.Duration(40+round) * time.Minute),
		})
		sp.mu.Unlock()
		sp.flush()
		checkOrder(fmt.Sprintf("eviction round %d", round))
	}

	// Transient DB lookup error must not poison topicChatChecked; once DB recovers, lookup succeeds.
	sp.mu.Lock()
	delete(sp.topicChatAt, "z")
	delete(sp.topicChatChecked, "z")
	origDB := sp.db
	badDB, err := openDB(filepath.Join(t.TempDir(), "closed.db"))
	if err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	badDB.Close()
	sp.db = badDB
	failedAt := sp.topicChatAtLocked("z", time.Time{})
	checkedAfterErr := sp.topicChatChecked["z"]
	sp.db = origDB
	recoveredAt := sp.topicChatAtLocked("z", time.Time{})
	sp.mu.Unlock()

	if !failedAt.IsZero() || checkedAfterErr {
		t.Fatalf("after DB error: at=%v checked=%v, want zero and unchecked", failedAt, checkedAfterErr)
	}
	if !recoveredAt.Equal(zChatAt) {
		t.Fatalf("after DB recovery: got %v, want %v", recoveredAt, zChatAt)
	}
}
