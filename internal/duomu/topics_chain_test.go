package duomu

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func readTopicIDs(t *testing.T, call func(string, string, any) *httptest.ResponseRecorder, name string) []string {
	t.Helper()
	res := call("GET", "/api/super/topic?name="+name, nil)
	if res.Code != http.StatusOK {
		t.Fatalf("topic %s: %d %s", name, res.Code, res.Body)
	}
	var got struct{ Entries []Entry }
	if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(got.Entries))
	for i, e := range got.Entries {
		out[i] = e.ID
	}
	return out
}

// pushFillers forces real keepEntries / keepTriggers rollover via sp.flush().
func pushFillers(sp *Super, nEntries, nTriggers int) {
	sp.mu.Lock()
	for i := 0; i < nEntries; i++ {
		sp.st.Entries = append(sp.st.Entries, &Entry{
			ID:     sp.st.nextID("e"),
			Role:   "collie",
			Thread: mainThread,
			Text:   fmt.Sprintf("filler-%d", i),
		})
	}
	for i := 0; i < nTriggers; i++ {
		sp.st.Triggers = append(sp.st.Triggers, &Trigger{
			ID:     sp.st.nextID("t"),
			Source: "system",
			Thread: mainThread,
			Text:   fmt.Sprintf("trig-filler-%d", i),
		})
	}
	sp.dirty = true
	sp.mu.Unlock()
	sp.flush()
}

// Option picks, custom inline answers, delegate clicks and quoted replies keep
// their topic and re.entry quote link even after real keepEntries/keepTriggers
// rollover evicts the original messages and triggers into SQLite.
func TestTopicsOptionPickWriteAndQuoteInheritAcrossTrimmedDB(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	call := topicsAPI(t, sp)

	askPick, _, err := sp.reply("", "请选择方案", "", []string{"方案A", "方案B"}, false, nil, nil, "", "", "开关方案")
	if err != nil {
		t.Fatal(err)
	}
	askWrite, _, err := sp.reply("", "请选择回滚策略", "", []string{"立即回滚", "延后回滚"}, false, nil, nil, "", "", "开关方案")
	if err != nil {
		t.Fatal(err)
	}
	// Roll both asks out of the in-memory entries window using real sp.flush() trim.
	pushFillers(sp, keepEntries+10, 0)
	sp.mu.Lock()
	_, askPickIdx := sp.entryLocked(askPick.ID)
	_, askWriteIdx := sp.entryLocked(askWrite.ID)
	sp.mu.Unlock()
	if askPickIdx >= 0 || askWriteIdx >= 0 {
		t.Fatalf("expected asks trimmed out of memory, still at idx (%d, %d)", askPickIdx, askWriteIdx)
	}

	cases := []struct {
		name   string
		target string
		body   map[string]any
	}{
		{"preset option", askPick.ID, map[string]any{"text": "方案B", "re": askPick.ID, "pick": true}},
		{"custom write", askWrite.ID, map[string]any{"text": "先保留默认开关", "re": askWrite.ID, "answer": true, "pick": true}},
		{"quote reply", askPick.ID, map[string]any{"text": "补充一条引用回复", "re": askPick.ID}},
	}
	var userEntries []string
	var userTriggers []string
	for _, tc := range cases {
		rec := call("POST", "/api/super/say", tc.body)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d %s", tc.name, rec.Code, rec.Body)
		}
		var out struct {
			Entry   string `json:"entry"`
			Trigger string `json:"trigger"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		sp.mu.Lock()
		e, _ := sp.entryLocked(out.Entry)
		tr := sp.triggerLocked(out.Trigger)
		sp.mu.Unlock()
		if e == nil || e.Topic != "开关方案" || e.Re == nil || e.Re.Entry != tc.target {
			t.Fatalf("%s: entry = %+v", tc.name, e)
		}
		dt := sp.deliveryTopics(routerName, []*Trigger{tr})
		if dt[out.Trigger] != "开关方案" {
			t.Fatalf("%s: delivery topic = %q, want 开关方案", tc.name, dt[out.Trigger])
		}
		userEntries = append(userEntries, out.Entry)
		userTriggers = append(userTriggers, out.Trigger)
	}

	// Case A: only entries rolled out (trigger still in memory).
	pushFillers(sp, keepEntries+10, 0)
	ackA, warnA, err := sp.reply("", "收到选项", userTriggers[0], nil, false, nil, nil, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if ackA.Topic != "开关方案" || ackA.Re == nil || ackA.Re.Entry != userEntries[0] || warnA != "" {
		t.Fatalf("entry-trimmed reply = %+v warn=%q, want topic=开关方案 re.entry=%s", ackA, warnA, userEntries[0])
	}

	// Case B: both entries AND triggers rolled out into SQLite via real trim
	// (once the trigger has been delivered, st.trim() evicts it past keepTriggers).
	sp.mu.Lock()
	if tr := sp.st.trigger(userTriggers[2]); tr != nil {
		tr.Status = "delivered"
	}
	sp.mu.Unlock()
	pushFillers(sp, keepEntries+10, keepTriggers+10)
	sp.mu.Lock()
	if sp.st.trigger(userTriggers[2]) != nil {
		sp.mu.Unlock()
		t.Fatalf("expected trigger %s trimmed out of memory", userTriggers[2])
	}
	sp.mu.Unlock()

	ackB, warnB, err := sp.reply("", "收到，马上落地", userTriggers[2], nil, false, nil, nil, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if ackB.Topic != "开关方案" || ackB.Re == nil || ackB.Re.Entry != userEntries[2] || warnB != "" {
		t.Fatalf("both-trimmed reply = %+v warn=%q, want topic=开关方案 re.entry=%s", ackB, warnB, userEntries[2])
	}

	got := readTopicIDs(t, call, "开关方案")
	want := append([]string{askPick.ID, askWrite.ID}, append(userEntries, ackA.ID, ackB.ID)...)
	if !slices.Equal(got, want) {
		t.Fatalf("topic entries = %v, want %v", got, want)
	}
}

// Naming or inheriting a topic backfills unambiguous untagged chains, while
// strictly respecting cross-topic boundaries (neither reading another topic's
// untagged chain nor rewriting intermediate entries into a new topic).
func TestTopicsCrossTopicBoundaryAndBackfill(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	call := topicsAPI(t, sp)

	// 1. Untagged Collie --opt prompt trimmed into SQLite, then human picks,
	// then Collie names the topic: both pick (mem) and ask (SQLite) backfill.
	ask, _, err := sp.reply("", "要怎么处理？", "", []string{"保留", "删除"}, false, nil, nil, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	pushFillers(sp, keepEntries+10, 0)

	sp.mu.Lock()
	pick, trig, err := sp.sayLocked("保留", ask.ID, "", "")
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if pick.Topic != "" {
		t.Fatalf("expected untagged pick before Collie names topic, got %q", pick.Topic)
	}
	ack, _, err := sp.reply("", "好的，已保留", trig.ID, nil, false, nil, nil, "", "", "按钮修复")
	if err != nil {
		t.Fatal(err)
	}
	if got := readTopicIDs(t, call, "按钮修复"); !slices.Equal(got, []string{ask.ID, pick.ID, ack.ID}) {
		t.Fatalf("按钮修复 entries = %v, want [%s %s %s]", got, ask.ID, pick.ID, ack.ID)
	}

	// 2. Inherited topic (no --topic flag) backfills an untagged middle entry
	// anchored under the same topic.
	root, _, err := sp.reply("", "起点", "", nil, false, nil, nil, "", "", "已有话题")
	if err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	mid, midTrig, err := sp.sayLocked("中间", root.ID, "", "")
	if err == nil {
		mid.Topic = ""
	}
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	tail, _, err := sp.reply("", "收尾", midTrig.ID, nil, false, nil, nil, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if tail.Topic != "已有话题" || mid.Topic != "已有话题" {
		t.Fatalf("inherited backfill failed: tail=%q mid=%q", tail.Topic, mid.Topic)
	}

	// 3. Strict cross-topic boundary:
	// e1[Alpha] <- e2["", SQLite] <- e3["", mem] <- e4[Beta]
	// Alpha owns [e1, e2, e3]; Beta owns ONLY [e4]. Replying under Beta to e3
	// must NOT steal e2 or e3 from Alpha.
	e1, _, err := sp.reply("", "Alpha 起点", "", nil, false, nil, nil, "", "", "Alpha")
	if err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	e2, _, err := sp.sayLocked("Alpha 跟进1", e1.ID, "", "")
	if err == nil {
		e2.Topic = ""
	}
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	pushFillers(sp, keepEntries+10, 0) // e1 and e2 are now in SQLite only

	sp.mu.Lock()
	e3, e3Trig, err := sp.sayLocked("Alpha 跟进2", e2.ID, "", "")
	if err == nil {
		e3.Topic = ""
	}
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	e4, _, err := sp.reply("", "切到 Beta", e3.ID, nil, false, nil, nil, "", "", "Beta")
	if err != nil {
		t.Fatal(err)
	}
	if got := readTopicIDs(t, call, "Alpha"); !slices.Equal(got, []string{e1.ID, e2.ID, e3.ID}) {
		t.Fatalf("Alpha entries = %v, want [%s %s %s]", got, e1.ID, e2.ID, e3.ID)
	}
	if got := readTopicIDs(t, call, "Beta"); !slices.Equal(got, []string{e4.ID}) {
		t.Fatalf("Beta entries = %v, want [%s] (must not pull Alpha chain)", got, e4.ID)
	}
	e5, _, err := sp.reply("", "Beta 补充", e3Trig.ID, nil, false, nil, nil, "", "", "Beta")
	if err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	gotE2, _ := sp.entryLocked(e2.ID)
	gotE3, _ := sp.entryLocked(e3.ID)
	sp.mu.Unlock()
	if gotE2.Topic != "" || gotE3.Topic != "" {
		t.Fatalf("cross-topic reply mutated Alpha chain: e2=%q e3=%q", gotE2.Topic, gotE3.Topic)
	}
	if got := readTopicIDs(t, call, "Alpha"); !slices.Equal(got, []string{e1.ID, e2.ID, e3.ID}) {
		t.Fatalf("Alpha entries after Beta reply = %v, want [%s %s %s]", got, e1.ID, e2.ID, e3.ID)
	}
	if got := readTopicIDs(t, call, "Beta"); !slices.Equal(got, []string{e4.ID, e5.ID}) {
		t.Fatalf("Beta entries after Beta reply = %v, want [%s %s]", got, e4.ID, e5.ID)
	}

	// 4. An untagged entry BELOW e4[Beta] IS filed under Beta without crossing e4.
	sp.mu.Lock()
	bChild, bChildTrig, err := sp.sayLocked("Beta 子回复", e4.ID, "", "")
	if err == nil {
		bChild.Topic = ""
	}
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	bAck, _, err := sp.reply("", "Beta 确认", bChildTrig.ID, nil, false, nil, nil, "", "", "Beta")
	if err != nil {
		t.Fatal(err)
	}
	if bChild.Topic != "Beta" || gotE3.Topic != "" {
		t.Fatalf("child under Beta should backfill without crossing e4: bChild=%q e3=%q", bChild.Topic, gotE3.Topic)
	}
	if got := readTopicIDs(t, call, "Beta"); !slices.Equal(got, []string{e4.ID, e5.ID, bChild.ID, bAck.ID}) {
		t.Fatalf("Beta entries = %v", got)
	}

	// 5. Shared untagged root branching into two topics is never stolen by either.
	sp.mu.Lock()
	sharedRoot := &Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: "共享起点"}
	brMid := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Text: "分支中段", Re: &Quote{Entry: sharedRoot.ID, Who: "Collie"}}
	brTwo := &Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: "分支二", Re: &Quote{Entry: brMid.ID, Who: "你"}, Topic: "分支乙"}
	brOneU := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Text: "分支一", Re: &Quote{Entry: sharedRoot.ID, Who: "Collie"}}
	sp.st.Entries = append(sp.st.Entries, sharedRoot, brMid, brTwo, brOneU)
	sp.dirty = true
	sp.mu.Unlock()
	sp.flush()

	brOneAck, _, err := sp.reply("", "按分支甲处理", brOneU.ID, nil, false, nil, nil, "", "", "分支甲")
	if err != nil {
		t.Fatal(err)
	}
	if sharedRoot.Topic != "" || brOneU.Topic != "分支甲" {
		t.Fatalf("conflicted root should stay untagged while brOneU files under 分支甲: root=%q u=%q", sharedRoot.Topic, brOneU.Topic)
	}
	if got := readTopicIDs(t, call, "分支甲"); !slices.Equal(got, []string{brOneU.ID, brOneAck.ID}) {
		t.Fatalf("分支甲 entries = %v, want [%s %s]", got, brOneU.ID, brOneAck.ID)
	}
	if got := readTopicIDs(t, call, "分支乙"); !slices.Equal(got, []string{brMid.ID, brTwo.ID}) {
		t.Fatalf("分支乙 entries = %v, want [%s %s]", got, brMid.ID, brTwo.ID)
	}
}

// Historical topic reads follow multi-hop (>4) untagged quote chains in SQLite
// without truncating at the 4th hop, exclude removed/other-topic rows, and
// terminate cleanly on malformed quote cycles.
func TestTopicReadDeepHistoricalChainAndCycleSafety(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	call := topicsAPI(t, sp)

	sp.mu.Lock()
	sp.st.Entries = nil
	e1 := &Entry{ID: "e1", Role: "collie", Thread: mainThread, Text: "第1条", Topic: "历史长链"}
	e2 := &Entry{ID: "e2", Role: "user", Thread: mainThread, Text: "第2条", Re: &Quote{Entry: "e1", Who: "Collie"}}
	e3 := &Entry{ID: "e3", Role: "collie", Thread: mainThread, Text: "第3条", Re: &Quote{Entry: "e2", Who: "你"}}
	e4 := &Entry{ID: "e4", Role: "user", Thread: mainThread, Text: "第4条", Re: &Quote{Entry: "e3", Who: "Collie"}}
	e5 := &Entry{ID: "e5", Role: "collie", Thread: mainThread, Text: "第5条", Re: &Quote{Entry: "e4", Who: "你"}}
	e6 := &Entry{ID: "e6", Role: "user", Thread: mainThread, Text: "第6条", Re: &Quote{Entry: "e5", Who: "Collie"}}
	eOther := &Entry{ID: "e7", Role: "user", Thread: mainThread, Text: "改去别的话题", Re: &Quote{Entry: "e4", Who: "你"}, Topic: "别的话题"}
	eRemoved := &Entry{ID: "e8", Role: "user", Thread: mainThread, Text: "已撤回", Re: &Quote{Entry: "e4", Who: "你"}}
	// Cyclic untagged nodes attached to a topic must terminate cleanly.
	c0 := &Entry{ID: "e9", Role: "collie", Thread: mainThread, Text: "环起点", Topic: "环测试"}
	c1 := &Entry{ID: "e10", Role: "user", Thread: mainThread, Text: "环1", Re: &Quote{Entry: "e9", Who: "Collie"}}
	c2 := &Entry{ID: "e11", Role: "collie", Thread: mainThread, Text: "环2", Re: &Quote{Entry: "e10", Who: "你"}}
	sp.st.Entries = []*Entry{e1, e2, e3, e4, e5, e6, eOther, eRemoved, c0, c1, c2}
	sp.st.Seq = 11
	sp.dirty = true
	sp.mu.Unlock()
	sp.flush()

	// Create a cycle between c1 and c2 in DB (c1 -> c2 -> c1, while c0 <- c1 via memory/DB).
	sp.mu.Lock()
	c1Cycle := &Entry{ID: "e10", Role: "user", Thread: mainThread, Text: "环1", Re: &Quote{Entry: "e11", Who: "Collie"}}
	c2Cycle := &Entry{ID: "e11", Role: "collie", Thread: mainThread, Text: "环2", Re: &Quote{Entry: "e10", Who: "你"}}
	c0Cycle := &Entry{ID: "e9", Role: "collie", Thread: mainThread, Text: "环起点", Re: &Quote{Entry: "e10", Who: "你"}, Topic: "环测试"}
	if tx, err := sp.db.Begin(); err == nil {
		_ = writeEntry(tx, c0Cycle)
		_ = writeEntry(tx, c1Cycle)
		_ = writeEntry(tx, c2Cycle)
		_ = tx.Commit()
	}
	eRemoved.Removed = true
	sp.st.Entries = []*Entry{eOther, eRemoved}
	sp.mu.Unlock()

	if got := readTopicIDs(t, call, "历史长链"); !slices.Equal(got, []string{"e1", "e2", "e3", "e4", "e5", "e6"}) {
		t.Fatalf("历史长链 entries = %v, want [e1 e2 e3 e4 e5 e6]", got)
	}
	if got := readTopicIDs(t, call, "别的话题"); !slices.Equal(got, []string{"e7"}) {
		t.Fatalf("别的话题 entries = %v, want [e7]", got)
	}
	if got := readTopicIDs(t, call, "环测试"); !slices.Equal(got, []string{"e9", "e10", "e11"}) {
		t.Fatalf("环测试 entries = %v, want [e9 e10 e11]", got)
	}
}
