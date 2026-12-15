package duomu

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestWriteMessagesSQLiteBackfillPastRemovedAndEvents(t *testing.T) {
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	sp := &Super{dir: dir, db: db, st: defaultState()}
	base := time.Date(2026, 12, 8, 13, 0, 0, 0, time.UTC)

	sp.mu.Lock()
	for turn := 1; turn <= 10; turn++ {
		sp.st.Entries = append(sp.st.Entries,
			&Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Text: fmt.Sprintf("历史提问-%02d", turn), At: base.Add(time.Duration(turn*2) * time.Minute)},
			&Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: fmt.Sprintf("历史回复-%02d", turn), At: base.Add(time.Duration(turn*2+1) * time.Minute)},
		)
	}
	for i := range 205 {
		sp.st.Entries = append(sp.st.Entries, &Entry{
			ID:      sp.st.nextID("e"),
			Role:    "user",
			Thread:  mainThread,
			Text:    fmt.Sprintf("已撤回噪声-%d", i),
			Removed: true,
			At:      base.Add(time.Duration(30+i) * time.Minute),
		})
	}
	for i := range 395 {
		sp.st.Entries = append(sp.st.Entries, &Entry{
			ID:     sp.st.nextID("e"),
			Role:   "event",
			Thread: mainThread,
			Text:   fmt.Sprintf("noise event %d", i),
			At:     base.Add(time.Duration(250+i) * time.Minute),
		})
	}
	sp.dirty = true
	sp.mu.Unlock()

	sp.flush()

	sp.ensureMemory()
	raw, err := os.ReadFile(filepath.Join(sp.memDir(), "messages.md"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)

	for turn := 1; turn <= 10; turn++ {
		for _, want := range []string{fmt.Sprintf("历史提问-%02d", turn), fmt.Sprintf("历史回复-%02d", turn)} {
			if !strings.Contains(got, want) {
				t.Fatalf("SQLite cursor backfill missed %q:\n%s", want, got)
			}
		}
	}
	if strings.Contains(got, "已撤回噪声") {
		t.Fatalf("removed entries leaked into messages.md:\n%s", got)
	}
}

func TestWriteMessagesSQLiteTrimBoundaryWithSideThreadNotice(t *testing.T) {
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	sp := &Super{dir: dir, db: db, st: defaultState()}
	base := time.Date(2026, 12, 8, 13, 15, 0, 0, time.UTC)

	// Reproduces r2 P1-3: main-chat prompt -> side-thread notice -> main-chat unquoted reply,
	// followed by 9 complete Q&A turns + enough events so flush() trims ONLY the first prompt
	// out of memory while leaving 11 turns (1 side-thread + 10 main-chat) in memory.
	sp.mu.Lock()
	sp.st.Entries = append(sp.st.Entries,
		&Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Text: "边界主聊天提问-被裁进库", At: base},
		&Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: "t-side", Text: "侧线程通知-占第11轮", At: base.Add(time.Minute)},
		&Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: "边界主聊天答复", At: base.Add(2 * time.Minute)},
	)
	for turn := 1; turn <= 9; turn++ {
		sp.st.Entries = append(sp.st.Entries,
			&Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Text: fmt.Sprintf("后续提问-%02d", turn), At: base.Add(time.Duration(turn*2+5) * time.Minute)},
			&Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: fmt.Sprintf("后续回复-%02d", turn), At: base.Add(time.Duration(turn*2+6) * time.Minute)},
		)
	}
	// Total so far = 21 entries; add 580 events so total = 601 and keepEntries (600) trims ONLY e1.
	for i := range 580 {
		sp.st.Entries = append(sp.st.Entries, &Entry{
			ID:     sp.st.nextID("e"),
			Role:   "event",
			Thread: mainThread,
			Text:   fmt.Sprintf("filler event %d", i),
			At:     base.Add(time.Duration(40+i) * time.Minute),
		})
	}
	sp.dirty = true
	sp.mu.Unlock()

	sp.flush()

	sp.mu.Lock()
	if len(sp.st.Entries) != keepEntries || sp.st.Entries[0].Thread != "t-side" {
		sp.mu.Unlock()
		t.Fatalf("expected flush() to trim only e1 leaving t-side at index 0, got len=%d first=%+v", len(sp.st.Entries), sp.st.Entries[0])
	}
	sp.mu.Unlock()

	sp.ensureMemory()
	raw, err := os.ReadFile(filepath.Join(sp.memDir(), "messages.md"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)

	if !strings.Contains(got, "边界主聊天提问-被裁进库") || !strings.Contains(got, "边界主聊天答复") {
		t.Fatalf("expected trimmed main-chat prompt to be backfilled from SQLite despite 11 in-memory turns:\n%s", got)
	}
}

func TestWriteMessagesSQLiteCrossThreadQuoteNotPaired(t *testing.T) {
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	sp := &Super{dir: dir, db: db, st: defaultState()}
	base := time.Date(2026, 12, 8, 13, 25, 0, 0, time.UTC)

	sp.mu.Lock()
	mainQ := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Text: "主聊天历史A", At: base}
	sp.st.Entries = append(sp.st.Entries, mainQ)
	for i := range 600 {
		sp.st.Entries = append(sp.st.Entries, &Entry{
			ID:     sp.st.nextID("e"),
			Role:   "event",
			Thread: mainThread,
			Text:   fmt.Sprintf("event %d", i),
			At:     base.Add(time.Duration(i+1) * time.Minute),
		})
	}
	for turn := 1; turn <= 9; turn++ {
		sp.st.Entries = append(sp.st.Entries,
			&Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Text: fmt.Sprintf("近提问-%02d", turn), At: base.Add(time.Duration(700+turn*2) * time.Minute)},
			&Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: fmt.Sprintf("近回复-%02d", turn), At: base.Add(time.Duration(700+turn*2+1) * time.Minute)},
		)
	}
	sp.st.Entries = append(sp.st.Entries, &Entry{
		ID:     sp.st.nextID("e"),
		Role:   "collie",
		Thread: "t-side",
		Text:   "侧线程跨线程引用历史A",
		At:     base.Add(800 * time.Minute),
		Re:     &Quote{Entry: mainQ.ID, Who: "你", Text: "主聊天历史A"},
	})
	sp.dirty = true
	sp.mu.Unlock()
	sp.flush()

	sp.mu.Lock()
	snap := sp.snapshotForMessagesLocked()
	sp.mu.Unlock()

	turns, err := collectConversationTurns(snap, recentMessages)
	if err != nil {
		t.Fatal(err)
	}
	last := turns[len(turns)-1]
	if last.Collie == nil || last.Collie.Thread != "t-side" || len(last.Users) != 0 {
		t.Fatalf("SQLite PK lookup must not pair cross-thread mainQ into t-side reply, got %+v", last)
	}
}

func TestWriteMessagesSQLiteInMemoryRemovalShadowing(t *testing.T) {
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	sp := &Super{dir: dir, db: db, st: defaultState()}
	base := time.Date(2026, 12, 8, 13, 30, 0, 0, time.UTC)

	sp.mu.Lock()
	for turn := 1; turn <= 10; turn++ {
		sp.st.Entries = append(sp.st.Entries,
			&Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Text: fmt.Sprintf("旧提问-%02d", turn), At: base.Add(time.Duration(turn*2) * time.Minute)},
			&Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: fmt.Sprintf("旧回复-%02d", turn), At: base.Add(time.Duration(turn*2+1) * time.Minute)},
		)
	}
	removedEntry := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Text: "刚撤回未落盘", At: base.Add(40 * time.Minute)}
	sp.st.Entries = append(sp.st.Entries,
		removedEntry,
		&Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Text: "最新内存提问", At: base.Add(41 * time.Minute)},
		&Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: "最新内存回复", At: base.Add(42 * time.Minute)},
	)
	sp.dirty = true
	sp.mu.Unlock()
	sp.flush()

	sp.mu.Lock()
	sp.st.Entries = append([]*Entry(nil), sp.st.Entries[len(sp.st.Entries)-3:]...)
	sp.st.Entries[0].Removed = true
	sp.mu.Unlock()

	sp.ensureMemory()
	raw, err := os.ReadFile(filepath.Join(sp.memDir(), "messages.md"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)

	if strings.Contains(got, "刚撤回未落盘") {
		t.Fatalf("in-memory Removed entry was resurrected from SQLite:\n%s", got)
	}
	if strings.Contains(got, "旧提问-01") || !strings.Contains(got, "旧提问-02") || !strings.Contains(got, "最新内存回复") {
		t.Fatalf("unexpected 10-turn window across memory+SQLite:\n%s", got)
	}
}

func TestWriteMessagesSQLiteIndexPlanAndErrorPreservesSnapshot(t *testing.T) {
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "herd.db"))
	if err != nil {
		t.Fatal(err)
	}

	rows, err := db.Query("EXPLAIN QUERY PLAN "+recentConvPageQuery, int64(1000), recentMessagesSQLPage)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	var details []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			rows.Close()
			db.Close()
			t.Fatal(err)
		}
		details = append(details, detail)
	}
	rows.Close()
	plan := strings.Join(details, "\n")
	if !strings.Contains(plan, "USING INDEX entries_conv_n") {
		db.Close()
		t.Fatalf("expected query plan to use partial index entries_conv_n, got:\n%s", plan)
	}
	if strings.Contains(plan, "TEMP B-TREE") {
		db.Close()
		t.Fatalf("expected no TEMP B-TREE in query plan, got:\n%s", plan)
	}

	reRows, err := db.Query("EXPLAIN QUERY PLAN "+earliestTrimmedExplicitReplyQuery, "e1", int64(1000))
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	var reDetails []string
	for reRows.Next() {
		var id, parent, notused int
		var detail string
		if err := reRows.Scan(&id, &parent, &notused, &detail); err != nil {
			reRows.Close()
			db.Close()
			t.Fatal(err)
		}
		reDetails = append(reDetails, detail)
	}
	reRows.Close()
	rePlan := strings.Join(reDetails, "\n")
	if !strings.Contains(rePlan, "USING INDEX entries_re_entry") {
		db.Close()
		t.Fatalf("expected explicit reply lookup to use entries_re_entry, got:\n%s", rePlan)
	}
	if strings.Contains(rePlan, "TEMP B-TREE") {
		db.Close()
		t.Fatalf("expected no TEMP B-TREE in explicit reply lookup plan, got:\n%s", rePlan)
	}

	sp := &Super{dir: dir, db: db, st: defaultState()}
	base := time.Date(2026, 12, 8, 14, 0, 0, 0, time.UTC)
	sp.mu.Lock()
	sp.st.Entries = []*Entry{
		{ID: "e1", Role: "user", Thread: mainThread, Text: "保留下来的有效对话", At: base},
		{ID: "e2", Role: "collie", Thread: mainThread, Text: "保留下来的有效回复", At: base.Add(time.Minute)},
	}
	sp.mu.Unlock()
	sp.ensureMemory()
	msgPath := filepath.Join(sp.memDir(), "messages.md")
	before, err := os.ReadFile(msgPath)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}

	db.Close()
	sp.mu.Lock()
	sp.st.Entries = nil
	sp.mu.Unlock()
	sp.writeMessages()

	after, err := os.ReadFile(msgPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("expected existing messages.md to be preserved on DB error;\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestWriteMessagesConcurrentSafety(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	base := time.Date(2026, 12, 8, 14, 0, 0, 0, time.UTC)
	sp.mu.Lock()
	sp.st.Entries = []*Entry{
		{ID: "e1", Role: "user", Thread: mainThread, Text: "并发测试提问", At: base},
		{ID: "e2", Role: "collie", Thread: mainThread, Text: "并发测试回复", At: base.Add(time.Minute)},
	}
	sp.mu.Unlock()
	sp.ensureMemory()

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 10 {
				sp.writeMessages()
			}
		})
	}
	wg.Wait()

	raw, err := os.ReadFile(filepath.Join(sp.memDir(), "messages.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "并发测试提问") || !strings.Contains(string(raw), "并发测试回复") {
		t.Fatalf("unexpected concurrent output:\n%s", raw)
	}
}

func turnSignature(turns []conversationTurn) string {
	parts := make([]string, len(turns))
	for i, t := range turns {
		uids := make([]string, len(t.Users))
		for j, u := range t.Users {
			uids[j] = u.ID
		}
		cid := "-"
		if t.Collie != nil {
			cid = t.Collie.ID
		}
		parts[i] = fmt.Sprintf("[%s->%s]", strings.Join(uids, ","), cid)
	}
	return strings.Join(parts, " ")
}

func TestWriteMessagesSQLiteTrimAcrossDeliveredBatch(t *testing.T) {
	cases := []struct {
		name      string
		quoteMode string // "none", "first", "second"
		trimCount int    // how many leading entries flush() trims past keepEntries
	}{
		{name: "unquoted_reply_keeps_trimmed_first_bubble", quoteMode: "none", trimCount: 1},
		{name: "explicit_quote_first_bubble_merges_batch_and_keeps_side_notice", quoteMode: "first", trimCount: 1},
		{name: "explicit_quote_second_bubble_keeps_trimmed_first_bubble", quoteMode: "second", trimCount: 1},
		{name: "explicit_quote_backfills_side_notice_when_both_a_and_notice_trimmed", quoteMode: "first", trimCount: 2},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sp := newRouterTestSuper(t, newFakeHerdr(t))

			// 1. Main-chat bubble A -> side-thread timer notice -> main-chat bubble B,
			//    delivered to the router in a single real batch and finalized via finishDeliveryLocked.
			sp.mu.Lock()
			entryA, trigA, err := sp.sayLocked("同批首条消息A", "", "", "")
			sp.mu.Unlock()
			if err != nil {
				t.Fatalf("sayLocked A: %v", err)
			}

			sideNotice, warn := sp.Reply("t-side", "侧线程定时通知", "", nil)
			if warn != "" {
				t.Fatalf("side Reply warn: %s", warn)
			}
			sp.mu.Lock()
			sideNotice.Re = &Quote{Who: "定时", Text: "巡检"}
			sp.dirty = true
			entryB, trigB, err := sp.sayLocked("同批次条消息B", "", "", "")
			if err != nil {
				sp.mu.Unlock()
				t.Fatalf("sayLocked B: %v", err)
			}
			batch, _ := deliveryBatch([]*Trigger{trigA, trigB}, routerName)
			if len(batch) != 2 {
				sp.mu.Unlock()
				t.Fatalf("deliveryBatch returned %d of 2 triggers", len(batch))
			}
			if !sp.beginDeliveryLocked(routerName, "pane-1", batch, false) {
				sp.mu.Unlock()
				t.Fatalf("beginDeliveryLocked failed for A+B batch")
			}
			sp.finishDeliveryLocked(routerName, batch, false, "")
			sp.mu.Unlock()

			reID := ""
			switch tc.quoteMode {
			case "first":
				reID = entryA.ID
			case "second":
				reID = entryB.ID
			}
			if _, warn := sp.Reply(mainThread, "同批统一答复", reID, nil); warn != "" {
				t.Fatalf("batch Reply warn: %s", warn)
			}

			// 2. Append 8 complete Q&A turns so total is 10 turns:
			//    [sideNotice], [A+B -> reply], and 8 Q&A turns.
			for turn := 1; turn <= 8; turn++ {
				time.Sleep(time.Millisecond)
				es := deliverChatBatch(t, sp, "pane-1", []string{fmt.Sprintf("后续提问-%02d", turn)}, "")
				if _, warn := sp.Reply(mainThread, fmt.Sprintf("后续回复-%02d", turn), es[0].ID, nil); warn != "" {
					t.Fatalf("Reply turn %d warn: %s", turn, warn)
				}
			}

			// Capture pre-trim turns and rendered messages.md baseline.
			sp.flush()
			sp.mu.Lock()
			beforeSnap := sp.snapshotForMessagesLocked()
			sp.mu.Unlock()
			beforeTurns, err := collectConversationTurns(beforeSnap, recentMessages)
			if err != nil {
				t.Fatalf("before collectConversationTurns: %v", err)
			}
			sp.ensureMemory()
			beforeRaw, err := os.ReadFile(filepath.Join(sp.memDir(), "messages.md"))
			if err != nil {
				t.Fatal(err)
			}
			beforeMD := string(beforeRaw)
			if len(beforeTurns) != recentMessages {
				t.Fatalf("expected %d turns before trim, got %d: %s", recentMessages, len(beforeTurns), turnSignature(beforeTurns))
			}
			if beforeTurns[0].Collie == nil || beforeTurns[0].Collie.ID != sideNotice.ID {
				t.Fatalf("expected side notice as turn 0 before trim, got %s", turnSignature(beforeTurns))
			}
			if len(beforeTurns[1].Users) != 2 || beforeTurns[1].Users[0].ID != entryA.ID || beforeTurns[1].Users[1].ID != entryB.ID {
				t.Fatalf("expected [A,B -> reply] as turn 1 before trim, got %s", turnSignature(beforeTurns))
			}

			// 3. Add filler events so flush() trims exactly tc.trimCount entries past keepEntries.
			sp.mu.Lock()
			needFillers := keepEntries + tc.trimCount - len(sp.st.Entries)
			base := time.Now().Add(time.Minute)
			for i := range needFillers {
				sp.st.Entries = append(sp.st.Entries, &Entry{
					ID:     sp.st.nextID("e"),
					Role:   "event",
					Thread: mainThread,
					Text:   fmt.Sprintf("filler event %d", i),
					At:     base.Add(time.Duration(i) * time.Second),
				})
			}
			sp.dirty = true
			sp.mu.Unlock()
			sp.flush()

			// Verify A was trimmed from memory, still exists in SQLite, and shares A/B batchKey.
			sp.mu.Lock()
			if len(sp.st.Entries) != keepEntries {
				sp.mu.Unlock()
				t.Fatalf("expected len(Entries)=%d after trim, got %d", keepEntries, len(sp.st.Entries))
			}
			for _, e := range sp.st.Entries {
				if e.ID == entryA.ID {
					sp.mu.Unlock()
					t.Fatalf("expected entryA (%s) to be trimmed from memory", entryA.ID)
				}
			}
			afterSnap := sp.snapshotForMessagesLocked()
			sp.mu.Unlock()

			gotA, err := lookupEntryByID(sp.db, entryA.ID)
			if err != nil || gotA == nil {
				t.Fatalf("expected entryA in SQLite after trim, got entry=%v err=%v", gotA, err)
			}
			metaA, metaB := afterSnap.byEntry[entryA.ID], afterSnap.byEntry[entryB.ID]
			if metaA.state != userDeliveryDelivered || metaA.batchKey == "" || metaA.batchKey != metaB.batchKey {
				t.Fatalf("expected A and B to keep identical delivered batchKey, got A=%+v B=%+v", metaA, metaB)
			}

			// 4. Verify post-trim turns and messages.md match pre-trim baseline identically.
			afterTurns, err := collectConversationTurns(afterSnap, recentMessages)
			if err != nil {
				t.Fatalf("after collectConversationTurns: %v", err)
			}
			if turnSignature(afterTurns) != turnSignature(beforeTurns) {
				t.Fatalf("turns drifted across SQLite trim boundary:\nbefore: %s\nafter:  %s", turnSignature(beforeTurns), turnSignature(afterTurns))
			}

			sp.writeMessages()
			afterRaw, err := os.ReadFile(filepath.Join(sp.memDir(), "messages.md"))
			if err != nil {
				t.Fatal(err)
			}
			afterMD := string(afterRaw)
			if afterMD != beforeMD {
				t.Fatalf("messages.md drifted across SQLite trim boundary:\nbefore:\n%s\nafter:\n%s", beforeMD, afterMD)
			}
			for _, want := range []string{"侧线程定时通知", "同批首条消息A", "同批次条消息B", "同批统一答复"} {
				if !strings.Contains(afterMD, want) {
					t.Fatalf("messages.md missing %q after trim:\n%s", want, afterMD)
				}
			}
		})
	}
}

func TestWriteMessagesSQLiteTrimmedEarlierExplicitClaimNotReclaimed(t *testing.T) {
	t.Run("same_batch_different_bubbles", func(t *testing.T) {
		sp := newRouterTestSuper(t, newFakeHerdr(t))

		// A and B delivered in one real batch; R1 explicitly quotes A, then R2 explicitly quotes B.
		batchEntries := deliverChatBatch(t, sp, "pane-1", []string{"同批首条A", "同批次条B"}, "")
		entryA, entryB := batchEntries[0], batchEntries[1]

		r1, warn := sp.Reply(mainThread, "首次显式答复A", entryA.ID, nil)
		if warn != "" {
			t.Fatalf("R1 Reply warn: %s", warn)
		}
		r2, warn := sp.Reply(mainThread, "后续显式补充B", entryB.ID, nil)
		if warn != "" {
			t.Fatalf("R2 Reply warn: %s", warn)
		}

		// Append 9 complete explicit Q&A turns so the latest 10 turns start at R2 (with Users=[]).
		for turn := 1; turn <= 9; turn++ {
			time.Sleep(time.Millisecond)
			es := deliverChatBatch(t, sp, "pane-1", []string{fmt.Sprintf("后续提问-%02d", turn)}, "")
			if _, warn := sp.Reply(mainThread, fmt.Sprintf("后续回复-%02d", turn), es[0].ID, nil); warn != "" {
				t.Fatalf("Reply turn %d warn: %s", turn, warn)
			}
		}

		sp.flush()
		sp.mu.Lock()
		beforeSnap := sp.snapshotForMessagesLocked()
		sp.mu.Unlock()
		beforeTurns, err := collectConversationTurns(beforeSnap, recentMessages)
		if err != nil {
			t.Fatalf("before collectConversationTurns: %v", err)
		}
		sp.ensureMemory()
		beforeRaw, err := os.ReadFile(filepath.Join(sp.memDir(), "messages.md"))
		if err != nil {
			t.Fatal(err)
		}
		beforeMD := string(beforeRaw)
		if len(beforeTurns) != recentMessages || beforeTurns[0].Collie == nil || beforeTurns[0].Collie.ID != r2.ID || len(beforeTurns[0].Users) != 0 {
			t.Fatalf("expected turn 0 before trim to be R2 with empty users, got %s", turnSignature(beforeTurns))
		}

		// Trim exactly A, B, and R1 into SQLite so R2 becomes sp.st.Entries[0].
		sp.mu.Lock()
		r2Idx := -1
		for i, e := range sp.st.Entries {
			if e.ID == r2.ID {
				r2Idx = i
				break
			}
		}
		if r2Idx <= 0 {
			sp.mu.Unlock()
			t.Fatalf("expected R2 after A/B/R1, got idx=%d", r2Idx)
		}
		needFillers := keepEntries + r2Idx - len(sp.st.Entries)
		base := time.Now().Add(time.Minute)
		for i := range needFillers {
			sp.st.Entries = append(sp.st.Entries, &Entry{
				ID:     sp.st.nextID("e"),
				Role:   "event",
				Thread: mainThread,
				Text:   fmt.Sprintf("filler event %d", i),
				At:     base.Add(time.Duration(i) * time.Second),
			})
		}
		sp.dirty = true
		sp.mu.Unlock()
		sp.flush()

		sp.mu.Lock()
		if len(sp.st.Entries) != keepEntries || sp.st.Entries[0].ID != r2.ID {
			firstID := ""
			if len(sp.st.Entries) > 0 {
				firstID = sp.st.Entries[0].ID
			}
			sp.mu.Unlock()
			t.Fatalf("expected flush() to trim A/B/R1 leaving R2 (%s) at index 0, got len=%d first=%s", r2.ID, len(sp.st.Entries), firstID)
		}
		afterSnap := sp.snapshotForMessagesLocked()
		sp.mu.Unlock()

		for _, id := range []string{entryA.ID, entryB.ID, r1.ID} {
			got, err := lookupEntryByID(sp.db, id)
			if err != nil || got == nil {
				t.Fatalf("expected %s in SQLite after trim, got entry=%v err=%v", id, got, err)
			}
		}

		afterTurns, err := collectConversationTurns(afterSnap, recentMessages)
		if err != nil {
			t.Fatalf("after collectConversationTurns: %v", err)
		}
		if turnSignature(afterTurns) != turnSignature(beforeTurns) {
			t.Fatalf("turns drifted after trimming earlier claim:\nbefore: %s\nafter:  %s", turnSignature(beforeTurns), turnSignature(afterTurns))
		}

		sp.writeMessages()
		afterRaw, err := os.ReadFile(filepath.Join(sp.memDir(), "messages.md"))
		if err != nil {
			t.Fatal(err)
		}
		afterMD := string(afterRaw)
		if afterMD != beforeMD {
			t.Fatalf("messages.md drifted after trimming earlier claim:\nbefore:\n%s\nafter:\n%s", beforeMD, afterMD)
		}
		if strings.Contains(afterMD, "同批首条A") || strings.Contains(afterMD, "同批次条B") {
			t.Fatalf("already-claimed batch A/B leaked into follow-up R2 turn:\n%s", afterMD)
		}
	})

	t.Run("same_single_entry_quoted_twice", func(t *testing.T) {
		sp := newRouterTestSuper(t, newFakeHerdr(t))

		es := deliverChatBatch(t, sp, "pane-1", []string{"单条消息A"}, "")
		entryA := es[0]
		if _, warn := sp.Reply(mainThread, "首次显式答复单条A", entryA.ID, nil); warn != "" {
			t.Fatalf("R1 Reply warn: %s", warn)
		}
		r2, warn := sp.Reply(mainThread, "二次显式补充单条A", entryA.ID, nil)
		if warn != "" {
			t.Fatalf("R2 Reply warn: %s", warn)
		}
		for turn := 1; turn <= 9; turn++ {
			time.Sleep(time.Millisecond)
			q := deliverChatBatch(t, sp, "pane-1", []string{fmt.Sprintf("单条后续提问-%02d", turn)}, "")
			if _, warn := sp.Reply(mainThread, fmt.Sprintf("单条后续回复-%02d", turn), q[0].ID, nil); warn != "" {
				t.Fatalf("Reply turn %d warn: %s", turn, warn)
			}
		}

		sp.flush()
		sp.mu.Lock()
		beforeSnap := sp.snapshotForMessagesLocked()
		sp.mu.Unlock()
		beforeTurns, err := collectConversationTurns(beforeSnap, recentMessages)
		if err != nil {
			t.Fatal(err)
		}
		sp.ensureMemory()
		beforeRaw, err := os.ReadFile(filepath.Join(sp.memDir(), "messages.md"))
		if err != nil {
			t.Fatal(err)
		}

		sp.mu.Lock()
		r2Idx := -1
		for i, e := range sp.st.Entries {
			if e.ID == r2.ID {
				r2Idx = i
				break
			}
		}
		needFillers := keepEntries + r2Idx - len(sp.st.Entries)
		base := time.Now().Add(time.Minute)
		for i := range needFillers {
			sp.st.Entries = append(sp.st.Entries, &Entry{
				ID:     sp.st.nextID("e"),
				Role:   "event",
				Thread: mainThread,
				Text:   fmt.Sprintf("filler event %d", i),
				At:     base.Add(time.Duration(i) * time.Second),
			})
		}
		sp.dirty = true
		sp.mu.Unlock()
		sp.flush()

		sp.mu.Lock()
		afterSnap := sp.snapshotForMessagesLocked()
		sp.mu.Unlock()
		afterTurns, err := collectConversationTurns(afterSnap, recentMessages)
		if err != nil {
			t.Fatal(err)
		}
		if turnSignature(afterTurns) != turnSignature(beforeTurns) {
			t.Fatalf("single-entry double-quote drifted:\nbefore: %s\nafter:  %s", turnSignature(beforeTurns), turnSignature(afterTurns))
		}
		sp.writeMessages()
		afterRaw, err := os.ReadFile(filepath.Join(sp.memDir(), "messages.md"))
		if err != nil {
			t.Fatal(err)
		}
		if string(afterRaw) != string(beforeRaw) {
			t.Fatalf("messages.md drifted for single-entry double-quote:\nbefore:\n%s\nafter:\n%s", beforeRaw, afterRaw)
		}
	})

	t.Run("cross_thread_earlier_quote_does_not_block_same_thread_reply", func(t *testing.T) {
		sp := newRouterTestSuper(t, newFakeHerdr(t))

		es := deliverChatBatch(t, sp, "pane-1", []string{"跨线程校验主消息A"}, "")
		entryA := es[0]
		if _, warn := sp.Reply("t-side", "侧线程跨线程引用A", entryA.ID, nil); warn != "" {
			t.Fatalf("side Reply warn: %s", warn)
		}
		rMain, warn := sp.Reply(mainThread, "主线程同线程答复A", entryA.ID, nil)
		if warn != "" {
			t.Fatalf("main Reply warn: %s", warn)
		}
		for turn := 1; turn <= 9; turn++ {
			time.Sleep(time.Millisecond)
			q := deliverChatBatch(t, sp, "pane-1", []string{fmt.Sprintf("跨线程后续提问-%02d", turn)}, "")
			if _, warn := sp.Reply(mainThread, fmt.Sprintf("跨线程后续回复-%02d", turn), q[0].ID, nil); warn != "" {
				t.Fatalf("Reply turn %d warn: %s", turn, warn)
			}
		}

		sp.flush()
		sp.mu.Lock()
		beforeSnap := sp.snapshotForMessagesLocked()
		sp.mu.Unlock()
		beforeTurns, err := collectConversationTurns(beforeSnap, recentMessages)
		if err != nil {
			t.Fatal(err)
		}
		if len(beforeTurns[0].Users) != 1 || beforeTurns[0].Users[0].ID != entryA.ID {
			t.Fatalf("expected main reply to pair with A despite earlier cross-thread quote, got %s", turnSignature(beforeTurns))
		}
		sp.ensureMemory()
		beforeRaw, err := os.ReadFile(filepath.Join(sp.memDir(), "messages.md"))
		if err != nil {
			t.Fatal(err)
		}

		sp.mu.Lock()
		rMainIdx := -1
		for i, e := range sp.st.Entries {
			if e.ID == rMain.ID {
				rMainIdx = i
				break
			}
		}
		needFillers := keepEntries + rMainIdx - len(sp.st.Entries)
		base := time.Now().Add(time.Minute)
		for i := range needFillers {
			sp.st.Entries = append(sp.st.Entries, &Entry{
				ID:     sp.st.nextID("e"),
				Role:   "event",
				Thread: mainThread,
				Text:   fmt.Sprintf("filler event %d", i),
				At:     base.Add(time.Duration(i) * time.Second),
			})
		}
		sp.dirty = true
		sp.mu.Unlock()
		sp.flush()

		sp.mu.Lock()
		afterSnap := sp.snapshotForMessagesLocked()
		sp.mu.Unlock()
		afterTurns, err := collectConversationTurns(afterSnap, recentMessages)
		if err != nil {
			t.Fatal(err)
		}
		if turnSignature(afterTurns) != turnSignature(beforeTurns) {
			t.Fatalf("cross-thread earlier quote drifted:\nbefore: %s\nafter:  %s", turnSignature(beforeTurns), turnSignature(afterTurns))
		}
		sp.writeMessages()
		afterRaw, err := os.ReadFile(filepath.Join(sp.memDir(), "messages.md"))
		if err != nil {
			t.Fatal(err)
		}
		if string(afterRaw) != string(beforeRaw) {
			t.Fatalf("messages.md drifted with cross-thread earlier quote:\nbefore:\n%s\nafter:\n%s", beforeRaw, afterRaw)
		}
	})
}
