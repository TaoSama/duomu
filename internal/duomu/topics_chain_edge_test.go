package duomu

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
)

// Exact 12-hop and >12-hop historical cross-topic boundaries must never let an
// untagged entry belong to two topics or let a cross-topic reply mutate SQLite
// and shrink the original topic's chain.
func TestTopicsTwelfthHopAndBeyondCrossTopicBoundary(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	call := topicsAPI(t, sp)

	// Build e1[Alpha] <- e2[""] <- ... <- e13[""] <- e14[Beta] (e13 is 12 edges from e1).
	sp.mu.Lock()
	sp.st.Entries = nil
	alphaWant := make([]string, 0, 13)
	for i := 1; i <= 14; i++ {
		id := fmt.Sprintf("e%d", i)
		role := "collie"
		if i%2 == 0 {
			role = "user"
		}
		e := &Entry{ID: id, Role: role, Thread: mainThread, Text: fmt.Sprintf("hop-%d", i)}
		if i == 1 {
			e.Topic = "Alpha"
		} else if i == 14 {
			e.Topic = "Beta"
		}
		if i > 1 {
			e.Re = &Quote{Entry: fmt.Sprintf("e%d", i-1), Who: "你", Text: fmt.Sprintf("hop-%d", i-1)}
		}
		if i <= 13 {
			alphaWant = append(alphaWant, id)
		}
		sp.st.Entries = append(sp.st.Entries, e)
	}
	// Also build a 13-hop chain u1[Gamma] <- u2[""] <- ... <- u14[""] <- u15[Delta]
	// where u14 is beyond the 12-edge scan bound from Gamma.
	for i := 1; i <= 15; i++ {
		id := fmt.Sprintf("e%d", 20+i)
		e := &Entry{ID: id, Role: "collie", Thread: mainThread, Text: fmt.Sprintf("deep-%d", i)}
		if i == 1 {
			e.Topic = "Gamma"
		} else if i == 15 {
			e.Topic = "Delta"
		}
		if i > 1 {
			e.Re = &Quote{Entry: fmt.Sprintf("e%d", 20+i-1), Who: "Collie", Text: fmt.Sprintf("deep-%d", i-1)}
		}
		sp.st.Entries = append(sp.st.Entries, e)
	}
	sp.st.Seq = 40
	sp.dirty = true
	sp.mu.Unlock()
	pushFillers(sp, keepEntries+10, 0) // roll all e1..e35 out of memory into SQLite

	if got := readTopicIDs(t, call, "Alpha"); !slices.Equal(got, alphaWant) {
		t.Fatalf("Alpha = %v, want %v", got, alphaWant)
	}
	if got := readTopicIDs(t, call, "Beta"); !slices.Equal(got, []string{"e14"}) {
		t.Fatalf("Beta = %v, want [e14] (12th-hop e13 must not join Beta)", got)
	}
	if got := readTopicIDs(t, call, "Delta"); !slices.Equal(got, []string{"e35"}) {
		t.Fatalf("Delta = %v, want [e35] (unbounded 13th-hop e34 must not join Delta)", got)
	}

	// Cross-topic reply quoting #e13 under Beta must NOT rewrite e13 in SQLite or shrink Alpha.
	betaReply, _, err := sp.reply("", "Beta 跟进", "#e13", nil, false, nil, nil, "", "", "Beta")
	if err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	gotE13, _ := sp.entryLocked("e13")
	sp.mu.Unlock()
	if gotE13 == nil || gotE13.Topic != "" {
		t.Fatalf("cross-topic reply mutated 12th-hop e13 in SQLite: %+v", gotE13)
	}
	if got := readTopicIDs(t, call, "Alpha"); !slices.Equal(got, alphaWant) {
		t.Fatalf("Alpha shrank after Beta reply: got %v, want %v", got, alphaWant)
	}
	if got := readTopicIDs(t, call, "Beta"); !slices.Equal(got, []string{"e14", betaReply.ID}) {
		t.Fatalf("Beta after reply = %v, want [e14 %s]", got, betaReply.ID)
	}

	// Cross-topic reply quoting 13th-hop #e34 under Delta must also refuse to mutate e34.
	if _, _, err := sp.reply("", "Delta 跟进", "#e34", nil, false, nil, nil, "", "", "Delta"); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	gotE34, _ := sp.entryLocked("e34")
	sp.mu.Unlock()
	if gotE34 == nil || gotE34.Topic != "" {
		t.Fatalf("cross-topic reply mutated bounded-unknown 13th-hop e34: %+v", gotE34)
	}
}

// Retracting a quiet_chat SilentAck on a trimmed topic user message must commit
// the reply's restored re.entry directly in the retraction transaction (before
// any subsequent flush).
func TestTopicsQuietChatRetractPersistsQuoteAtomically(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.mu.Lock()
	sp.st.Settings.QuietChat = true
	sp.mu.Unlock()

	ask, _, err := sp.reply("", "静默前的问题", "", nil, false, nil, nil, "", "", "静默话题")
	if err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	userMsg, trig, err := sp.sayLocked("收到先忙", ask.ID, "", "")
	if err == nil {
		userMsg.SilentAck = true
		trig.Status = "delivered"
	}
	sp.dirty = true
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	pushFillers(sp, keepEntries+10, keepTriggers+10)

	sp.mu.Lock()
	if _, idx := sp.entryLocked(userMsg.ID); idx >= 0 {
		sp.mu.Unlock()
		t.Fatalf("expected userMsg %s trimmed out of memory", userMsg.ID)
	}
	if sp.st.trigger(trig.ID) != nil {
		sp.mu.Unlock()
		t.Fatalf("expected trigger %s trimmed out of memory", trig.ID)
	}
	sp.mu.Unlock()

	reply, warn, err := sp.reply(mainThread, "正式答复", "#"+trig.ID, nil, false, nil, nil, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if warn != "" || reply.Topic != "静默话题" || reply.ClearedAck != userMsg.ID || reply.Re == nil || reply.Re.Entry != userMsg.ID {
		t.Fatalf("in-memory reply = %+v warn=%q", reply, warn)
	}

	// Read SQLite DIRECTLY BEFORE any sp.flush(): the retraction tx must already
	// hold the complete reply (including re.entry) and cleared SilentAck.
	var rawReply, rawUser string
	if err := sp.db.QueryRow(`SELECT data FROM entries WHERE id = ?`, reply.ID).Scan(&rawReply); err != nil {
		t.Fatalf("reply %s missing in SQLite before flush: %v", reply.ID, err)
	}
	if err := sp.db.QueryRow(`SELECT data FROM entries WHERE id = ?`, userMsg.ID).Scan(&rawUser); err != nil {
		t.Fatalf("userMsg %s missing in SQLite: %v", userMsg.ID, err)
	}
	var dbReply, dbUser Entry
	if err := json.Unmarshal([]byte(rawReply), &dbReply); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(rawUser), &dbUser); err != nil {
		t.Fatal(err)
	}
	if dbReply.Re == nil || dbReply.Re.Entry != userMsg.ID || dbReply.ClearedAck != userMsg.ID || dbReply.Topic != "静默话题" {
		t.Fatalf("SQLite reply before flush lost quote: %+v", dbReply)
	}
	if dbUser.SilentAck {
		t.Fatalf("SQLite userMsg still has SilentAck=true: %+v", dbUser)
	}
}

// POST /api/super/say quoting an untagged historical source that is attributed
// to one topic purely via downstream replies persists and acknowledges that
// topic, while leaving conflicted multi-topic sources untagged.
func TestTopicsSayQuotingDownstreamAttributedHistoricalSource(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	call := topicsAPI(t, sp)

	sp.mu.Lock()
	sp.st.Entries = nil
	e1 := &Entry{ID: "e1", Role: "collie", Thread: mainThread, Text: "无标历史原问"}
	e2 := &Entry{ID: "e2", Role: "collie", Thread: mainThread, Text: "后续纳入话题", Re: &Quote{Entry: "e1", Who: "Collie", Text: "无标历史原问"}, Topic: "下游归属"}
	c1 := &Entry{ID: "e3", Role: "collie", Thread: mainThread, Text: "冲突历史源"}
	c2 := &Entry{ID: "e4", Role: "user", Thread: mainThread, Text: "分支甲", Re: &Quote{Entry: "e3", Who: "Collie"}, Topic: "冲突甲"}
	c3 := &Entry{ID: "e5", Role: "user", Thread: mainThread, Text: "分支乙", Re: &Quote{Entry: "e3", Who: "Collie"}, Topic: "冲突乙"}
	sp.st.Entries = []*Entry{e1, e2, c1, c2, c3}
	sp.st.Seq = 5
	sp.dirty = true
	sp.mu.Unlock()
	pushFillers(sp, keepEntries+10, 0) // roll e1..e5 out of memory into SQLite

	if got := readTopicIDs(t, call, "下游归属"); !slices.Equal(got, []string{"e1", "e2"}) {
		t.Fatalf("precondition topic read = %v, want [e1 e2]", got)
	}

	rec := call("POST", "/api/super/say", map[string]any{
		"text":      "从阅读器追问 e1",
		"re":        "e1",
		"client_id": "cid-downstream-1",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("say status %d %s", rec.Code, rec.Body)
	}
	var ack struct {
		Entry   string `json:"entry"`
		Trigger string `json:"trigger"`
		Topic   string `json:"topic"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ack); err != nil {
		t.Fatal(err)
	}
	if ack.Topic != "下游归属" {
		t.Fatalf("ACK topic = %q, want 下游归属 (body=%s)", ack.Topic, rec.Body)
	}
	// Idempotent duplicate with same client_id also returns topic.
	dup := call("POST", "/api/super/say", map[string]any{
		"text":      "从阅读器追问 e1",
		"re":        "e1",
		"client_id": "cid-downstream-1",
	})
	var dupAck struct {
		Entry string `json:"entry"`
		Topic string `json:"topic"`
	}
	if err := json.Unmarshal(dup.Body.Bytes(), &dupAck); err != nil {
		t.Fatal(err)
	}
	if dupAck.Entry != ack.Entry || dupAck.Topic != "下游归属" {
		t.Fatalf("idempotent ACK = %+v, want entry=%s topic=下游归属", dupAck, ack.Entry)
	}

	sp.mu.Lock()
	saved, _ := sp.entryLocked(ack.Entry)
	tr := sp.triggerLocked(ack.Trigger)
	sp.mu.Unlock()
	if saved == nil || saved.Topic != "下游归属" || saved.Re == nil || saved.Re.Entry != "e1" {
		t.Fatalf("saved entry = %+v, want topic=下游归属 re.entry=e1", saved)
	}
	if dt := sp.deliveryTopics(routerName, []*Trigger{tr}); dt[ack.Trigger] != "下游归属" {
		t.Fatalf("delivery topic = %q, want 下游归属", dt[ack.Trigger])
	}
	if got := readTopicIDs(t, call, "下游归属"); !slices.Equal(got, []string{"e1", "e2", ack.Entry}) {
		t.Fatalf("topic read after say = %v, want [e1 e2 %s]", got, ack.Entry)
	}

	// Quoting conflicted historical source c1 must NOT claim either topic.
	crec := call("POST", "/api/super/say", map[string]any{"text": "追问冲突源", "re": "e3"})
	if crec.Code != http.StatusOK {
		t.Fatalf("conflict say status %d %s", crec.Code, crec.Body)
	}
	var cack struct {
		Entry string `json:"entry"`
		Topic string `json:"topic"`
	}
	if err := json.Unmarshal(crec.Body.Bytes(), &cack); err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	csaved, _ := sp.entryLocked(cack.Entry)
	sp.mu.Unlock()
	if cack.Topic != "" || csaved == nil || csaved.Topic != "" {
		t.Fatalf("conflicted source should stay untagged: ack=%+v entry=%+v", cack, csaved)
	}
}

// Dual anchors in the same topic must not let downward expansion pull an
// untagged 13th-hop sibling (in SQLite or memory) into the topic reader when
// the write path treats that entry as undetermined.
func TestTopicsDualAnchorThirteenthHopSiblingBoundary(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	call := topicsAPI(t, sp)

	sayJSON := func(reID, text string) (entryID, topic string) {
		t.Helper()
		rec := call("POST", "/api/super/say", map[string]any{"text": text, "re": reID})
		if rec.Code != http.StatusOK {
			t.Fatalf("say re=%s: status %d %s", reID, rec.Code, rec.Body)
		}
		var ack struct {
			Entry string `json:"entry"`
			Topic string `json:"topic"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &ack); err != nil {
			t.Fatal(err)
		}
		return ack.Entry, ack.Topic
	}
	readDBEntry := func(id string) Entry {
		t.Helper()
		var raw string
		if err := sp.db.QueryRow(`SELECT data FROM entries WHERE id = ?`, id).Scan(&raw); err != nil {
			t.Fatalf("read SQLite entry %s: %v", id, err)
		}
		var e Entry
		if err := json.Unmarshal([]byte(raw), &e); err != nil {
			t.Fatal(err)
		}
		return e
	}

	sp.mu.Lock()
	sp.st.Entries = nil
	// Case 1 (Alpha): e1[Alpha] <- e2[""] <- ... <- e13[""] (12 edges),
	// e14[Alpha] and e15[""] both quote e13; e16[""] quotes e14 (1 edge from
	// 2nd anchor); e17[""] quotes e15 (14 edges from e1).
	alphaWant := make([]string, 0, 15)
	for i := 1; i <= 13; i++ {
		id := fmt.Sprintf("e%d", i)
		role := "collie"
		if i%2 == 0 {
			role = "user"
		}
		e := &Entry{ID: id, Role: role, Thread: mainThread, Text: fmt.Sprintf("alpha-%d", i)}
		if i == 1 {
			e.Topic = "Alpha"
		}
		if i > 1 {
			e.Re = &Quote{Entry: fmt.Sprintf("e%d", i-1), Who: "你", Text: fmt.Sprintf("alpha-%d", i-1)}
		}
		alphaWant = append(alphaWant, id)
		sp.st.Entries = append(sp.st.Entries, e)
	}
	e14 := &Entry{ID: "e14", Role: "collie", Thread: mainThread, Text: "alpha-anchor-2", Topic: "Alpha", Re: &Quote{Entry: "e13", Who: "Collie"}}
	e15 := &Entry{ID: "e15", Role: "user", Thread: mainThread, Text: "alpha-13hop-sibling", Re: &Quote{Entry: "e13", Who: "Collie"}}
	e16 := &Entry{ID: "e16", Role: "user", Thread: mainThread, Text: "alpha-under-anchor-2", Re: &Quote{Entry: "e14", Who: "Collie"}}
	e17 := &Entry{ID: "e17", Role: "collie", Thread: mainThread, Text: "alpha-14hop-child", Re: &Quote{Entry: "e15", Who: "你"}}
	alphaWant = append(alphaWant, "e14", "e16")
	sp.st.Entries = append(sp.st.Entries, e14, e15, e16, e17)

	// Case 2 (Beta): e21[Beta] <- ... <- e32[""] (11 edges), e33[Beta] and
	// e34[""] (exact 12th hop) both quote e32; e35[""] (13th hop) quotes e34.
	betaWant := make([]string, 0, 14)
	for i := 1; i <= 12; i++ {
		id := fmt.Sprintf("e%d", 20+i)
		e := &Entry{ID: id, Role: "collie", Thread: mainThread, Text: fmt.Sprintf("beta-%d", i)}
		if i == 1 {
			e.Topic = "Beta"
		} else {
			e.Re = &Quote{Entry: fmt.Sprintf("e%d", 20+i-1), Who: "Collie"}
		}
		betaWant = append(betaWant, id)
		sp.st.Entries = append(sp.st.Entries, e)
	}
	e33 := &Entry{ID: "e33", Role: "collie", Thread: mainThread, Text: "beta-anchor-2", Topic: "Beta", Re: &Quote{Entry: "e32", Who: "Collie"}}
	e34 := &Entry{ID: "e34", Role: "user", Thread: mainThread, Text: "beta-12hop-sibling", Re: &Quote{Entry: "e32", Who: "Collie"}}
	e35 := &Entry{ID: "e35", Role: "collie", Thread: mainThread, Text: "beta-13hop-child", Re: &Quote{Entry: "e34", Who: "你"}}
	betaWant = append(betaWant, "e33", "e34")
	sp.st.Entries = append(sp.st.Entries, e33, e34, e35)

	// Case 3 (Gamma): unanchored e41[""] <- ... <- e53[""] (12 edges),
	// e54[Gamma] and e55[""] (13 edges to root) both quote e53. Because e55 is
	// untagged at depth 12 below e42, e41/e42 have an incomplete descendant scan
	// and e55 exceeds the upward edge budget; e43..e54 stay in Gamma.
	gammaWant := make([]string, 0, 12)
	for i := 1; i <= 13; i++ {
		id := fmt.Sprintf("e%d", 40+i)
		e := &Entry{ID: id, Role: "collie", Thread: mainThread, Text: fmt.Sprintf("gamma-%d", i)}
		if i > 1 {
			e.Re = &Quote{Entry: fmt.Sprintf("e%d", 40+i-1), Who: "Collie"}
		}
		if i >= 3 {
			gammaWant = append(gammaWant, id)
		}
		sp.st.Entries = append(sp.st.Entries, e)
	}
	e54 := &Entry{ID: "e54", Role: "collie", Thread: mainThread, Text: "gamma-anchor", Topic: "Gamma", Re: &Quote{Entry: "e53", Who: "Collie"}}
	e55 := &Entry{ID: "e55", Role: "user", Thread: mainThread, Text: "gamma-13hop-sibling", Re: &Quote{Entry: "e53", Who: "Collie"}}
	gammaWant = append(gammaWant, "e54")
	sp.st.Entries = append(sp.st.Entries, e54, e55)

	sp.st.Seq = 60
	sp.dirty = true
	sp.mu.Unlock()
	pushFillers(sp, keepEntries+10, 0) // roll all e1..e55 out of memory into SQLite

	// Add an in-memory 13th-hop untagged sibling of e14 quoting e13 to verify
	// the in-memory downward expansion branch enforces the same budget.
	sp.mu.Lock()
	if _, idx := sp.entryLocked("e15"); idx >= 0 {
		sp.mu.Unlock()
		t.Fatalf("expected e15 trimmed out of memory, still at idx %d", idx)
	}
	mem13 := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Text: "alpha-13hop-mem", Re: &Quote{Entry: "e13", Who: "Collie"}}
	sp.st.Entries = append(sp.st.Entries, mem13)
	sp.dirty = true
	sp.mu.Unlock()

	if got := readTopicIDs(t, call, "Alpha"); !slices.Equal(got, alphaWant) {
		t.Fatalf("Alpha = %v, want %v (must exclude SQLite e15/e17 and in-mem %s)", got, alphaWant, mem13.ID)
	}
	if got := readTopicIDs(t, call, "Beta"); !slices.Equal(got, betaWant) {
		t.Fatalf("Beta = %v, want %v (12th-hop e34 stays, 13th-hop e35 excluded)", got, betaWant)
	}
	if got := readTopicIDs(t, call, "Gamma"); !slices.Equal(got, gammaWant) {
		t.Fatalf("Gamma = %v, want %v (unanchored 13th-hop e55 excluded)", got, gammaWant)
	}

	// Write path agrees with reader on every boundary entry.
	q13, t13 := sayJSON("e13", "追问第12跳")
	q16, t16 := sayJSON("e16", "追问双锚点下游")
	q15, t15 := sayJSON("e15", "追问第13跳历史同级")
	qMem, tMem := sayJSON(mem13.ID, "追问第13跳内存同级")
	q34, t34 := sayJSON("e34", "追问Beta第12跳同级")
	q35, t35 := sayJSON("e35", "追问Beta第13跳")
	q42, t42 := sayJSON("e42", "追问Gamma未闭合祖先")
	q43, t43 := sayJSON("e43", "追问Gamma闭合边界")
	q53, t53 := sayJSON("e53", "追问Gamma第12跳")
	q55, t55 := sayJSON("e55", "追问Gamma第13跳同级")
	sp.flush()

	if t13 != "Alpha" || readDBEntry(q13).Topic != "Alpha" {
		t.Fatalf("quoting 12th-hop e13: ack=%q db=%+v", t13, readDBEntry(q13))
	}
	if t16 != "Alpha" || readDBEntry(q16).Topic != "Alpha" {
		t.Fatalf("quoting e16 under 2nd anchor: ack=%q db=%+v", t16, readDBEntry(q16))
	}
	if db15 := readDBEntry(q15); t15 != "" || db15.Topic != "" || db15.Re == nil || db15.Re.Entry != "e15" {
		t.Fatalf("quoting 13th-hop e15 must stay untagged: ack=%q db=%+v", t15, db15)
	}
	if dbMem := readDBEntry(qMem); tMem != "" || dbMem.Topic != "" {
		t.Fatalf("quoting in-mem 13th-hop %s must stay untagged: ack=%q db=%+v", mem13.ID, tMem, dbMem)
	}
	if t34 != "Beta" || readDBEntry(q34).Topic != "Beta" {
		t.Fatalf("quoting Beta 12th-hop e34: ack=%q db=%+v", t34, readDBEntry(q34))
	}
	if t35 != "" || readDBEntry(q35).Topic != "" {
		t.Fatalf("quoting Beta 13th-hop e35 must stay untagged: ack=%q db=%+v", t35, readDBEntry(q35))
	}
	if t42 != "" || readDBEntry(q42).Topic != "" {
		t.Fatalf("quoting Gamma incomplete-horizon e42 must stay untagged: ack=%q db=%+v", t42, readDBEntry(q42))
	}
	if t43 != "Gamma" || readDBEntry(q43).Topic != "Gamma" {
		t.Fatalf("quoting Gamma complete-horizon e43: ack=%q db=%+v", t43, readDBEntry(q43))
	}
	if t53 != "Gamma" || readDBEntry(q53).Topic != "Gamma" {
		t.Fatalf("quoting Gamma e53: ack=%q db=%+v", t53, readDBEntry(q53))
	}
	if t55 != "" || readDBEntry(q55).Topic != "" {
		t.Fatalf("quoting Gamma 13th-hop e55 must stay untagged: ack=%q db=%+v", t55, readDBEntry(q55))
	}

	// Explicit reply under Alpha quoting 13th-hop e15 must not backfill e15 in SQLite.
	alphaReply, _, err := sp.reply("", "超界引用跟进", "#e15", nil, false, nil, nil, "", "", "Alpha")
	if err != nil {
		t.Fatal(err)
	}
	if dbE15 := readDBEntry("e15"); dbE15.Topic != "" {
		t.Fatalf("reply under Alpha mutated undetermined 13th-hop e15 in SQLite: %+v", dbE15)
	}
	wantAlphaAfter := append(slices.Clone(alphaWant), q13, q16, alphaReply.ID)
	if got := readTopicIDs(t, call, "Alpha"); !slices.Equal(got, wantAlphaAfter) {
		t.Fatalf("Alpha after replies = %v, want %v", got, wantAlphaAfter)
	}
}
