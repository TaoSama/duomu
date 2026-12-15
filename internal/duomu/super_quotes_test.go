package duomu

import "testing"

func TestIngestWorkerEventLinksTriggerEntry(t *testing.T) {
	t.Parallel()

	sp, _, _ := newPendingTestEnv(t)
	sp.mu.Lock()
	tri := sp.ingestWorkerEventLocked(mainThread, "wk-link",
		"worker wk-link exited (its herdr pane is gone).", "wk-link 已退出", "info")
	sp.mu.Unlock()

	if tri == nil || tri.Entry == "" {
		t.Fatalf("worker trigger should link its event entry: %+v", tri)
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	var found *Entry
	for _, e := range sp.st.Entries {
		if e != nil && e.ID == tri.Entry {
			found = e
		}
	}
	if found == nil || found.Ref != "wk-link" || found.Tone != "info" {
		t.Fatalf("linked entry missing or wrong: %+v", found)
	}
	if !isHiddenWorkerEventLocked(found) {
		t.Fatal("info-tone worker event with no report prefix must be hidden")
	}
}

func TestHiddenWorkerEventNameLocked(t *testing.T) {
	t.Parallel()

	sp, _, _ := newPendingTestEnv(t)
	sp.mu.Lock()
	hidden := sp.addEntryLocked("event", mainThread, "wk-h 已退出", "wk-h", "info")
	report := sp.addEntryLocked("event", mainThread, "wk-h 回报：任务完成", "wk-h", "done")
	spawn := sp.addEntryLocked("event", mainThread, "派出 wk-h（claude）：做检索", "wk-h", "spawn")
	_ = spawn
	// Trigger linked to the hidden entry.
	linked := sp.ingestLocked("worker", mainThread, "wk-h", "worker wk-h exited (its herdr pane is gone).", "", "", "wk-h")
	linked.Entry = hidden.ID
	// Semantic-only trigger without an entry link.
	semantic := sp.ingestLocked("worker", mainThread, "wk-h", "worker wk-h is back: herdr restored its pane (status idle).", "", "", "wk-h")
	// Visible report trigger.
	visible := sp.ingestLocked("worker", mainThread, "wk-h", "report from wk-h:\nall done", "", "", "wk-h")
	visible.Entry = report.ID
	sp.mu.Unlock()

	if got := sp.hiddenWorkerEventNameLocked(hidden.ID); got != "wk-h" {
		t.Fatalf("hidden entry deref = %q, want wk-h", got)
	}
	if got := sp.hiddenWorkerEventNameLocked(linked.ID); got != "wk-h" {
		t.Fatalf("entry-linked trigger deref = %q, want wk-h", got)
	}
	if got := sp.hiddenWorkerEventNameLocked(semantic.ID); got != "wk-h" {
		t.Fatalf("semantic hidden trigger deref = %q, want wk-h", got)
	}
	if got := sp.hiddenWorkerEventNameLocked(visible.ID); got != "" {
		t.Fatalf("visible report trigger must not deref as hidden, got %q", got)
	}
	if got := sp.hiddenWorkerEventNameLocked(report.ID); got != "" {
		t.Fatalf("report entry must not be hidden, got %q", got)
	}
	if got := sp.hiddenWorkerEventNameLocked("does-not-exist"); got != "" {
		t.Fatalf("unknown id = %q, want empty", got)
	}
}

func TestDerefReplyQuoteWalksToHumanOrigin(t *testing.T) {
	t.Parallel()

	sp, _, _ := newPendingTestEnv(t)
	sp.mu.Lock()
	human := sp.addEntryLocked("user", mainThread, "帮我实现检索功能", "", "")
	sp.addEntryLocked("event", mainThread, "派出 wk-origin（claude）：实现检索", "wk-origin", "spawn")
	sp.st.Workers["wk-origin"] = &Worker{Name: "wk-origin", Kind: "claude", Thread: mainThread, Task: "实现检索功能"}
	tri := sp.ingestWorkerEventLocked(mainThread, "wk-origin",
		"worker wk-origin is back: herdr restored its pane (status idle).", "wk-origin 回来了", "info")
	sp.mu.Unlock()

	// Both the hidden entry ID and its trigger ID resolve to the human message.
	for _, id := range []string{tri.Entry, tri.ID} {
		sp.mu.Lock()
		q, warn := sp.derefReplyQuoteLocked(id)
		sp.mu.Unlock()
		if warn != "" || q == nil || q.Entry != human.ID || q.Who != "你" {
			t.Fatalf("deref %s = %+v warn %q, want human origin %s", id, q, warn, human.ID)
		}
	}
}

func TestDerefReplyQuoteFallsBackToWorkerTaskWithoutHumanOrigin(t *testing.T) {
	t.Parallel()

	sp, _, _ := newPendingTestEnv(t)
	sp.mu.Lock()
	// Timer/webhook worker: no spawn entry, so no human origin to walk to.
	sp.st.Workers["wk-timer"] = &Worker{Name: "wk-timer", Kind: "claude", Thread: mainThread, Task: "定时巡检任务"}
	tri := sp.ingestWorkerEventLocked(mainThread, "wk-timer",
		"worker wk-timer exited (its herdr pane is gone).", "wk-timer 已退出", "info")
	sp.mu.Unlock()

	sp.mu.Lock()
	q, _ := sp.derefReplyQuoteLocked(tri.ID)
	sp.mu.Unlock()
	if q == nil || q.Worker != "wk-timer" || q.Text != "定时巡检任务" {
		t.Fatalf("timer worker fallback = %+v, want worker task quote", q)
	}
}

func TestReplyWithHiddenWorkerEventREUsesHumanOrigin(t *testing.T) {
	t.Parallel()

	sp, _, call := newPendingTestEnv(t)
	sp.mu.Lock()
	human := sp.addEntryLocked("user", mainThread, "把分页也查一下", "", "")
	sp.addEntryLocked("event", mainThread, "派出 wk-re（claude）：查分页", "wk-re", "spawn")
	tri := sp.ingestWorkerEventLocked(mainThread, "wk-re",
		"worker wk-re stopped on an error from its agent, not because it was done:\nboom", "wk-re 遇到错误", "info")
	sp.mu.Unlock()

	rec := call("POST", "/api/super/say", map[string]any{"text": "继续", "re": tri.ID})
	if rec.Code != 200 {
		t.Fatalf("say status = %d body = %s", rec.Code, rec.Body)
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	var said *Entry
	for _, e := range sp.st.Entries {
		if e != nil && e.Role == "user" && e.Text == "继续" {
			said = e
		}
	}
	if said == nil || said.Re == nil || said.Re.Entry != human.ID {
		t.Fatalf("say --re hidden worker event should quote the human origin %s, got %+v", human.ID, said)
	}
}

func TestHumanOriginQuoteUsesLatestSpawnForReusedWorker(t *testing.T) {
	t.Parallel()

	sp, _, _ := newPendingTestEnv(t)
	sp.mu.Lock()
	// First generation of the reused worker name, tied to an older task.
	firstHuman := sp.addEntryLocked("user", mainThread, "先做旧任务 alpha", "", "")
	sp.addEntryLocked("event", mainThread, "派出 wk-reuse（claude）：旧任务", "wk-reuse", "spawn")
	sp.ingestWorkerEventLocked(mainThread, "wk-reuse", "worker wk-reuse exited (its herdr pane is gone).", "wk-reuse 已退出", "info")
	// Second generation: a new human message and a fresh spawn with the same name.
	secondHuman := sp.addEntryLocked("user", mainThread, "再做新任务 beta", "", "")
	sp.addEntryLocked("event", mainThread, "派出 wk-reuse（claude）：新任务", "wk-reuse", "spawn")
	tri := sp.ingestWorkerEventLocked(mainThread, "wk-reuse",
		"worker wk-reuse stopped on an error from its agent, not because it was done:\nboom", "wk-reuse 遇到错误", "error")
	sp.st.Workers["wk-reuse"] = &Worker{Name: "wk-reuse", Kind: "claude", Thread: mainThread, Task: "新任务 beta"}
	sp.mu.Unlock()

	sp.mu.Lock()
	q, _ := sp.derefReplyQuoteLocked(tri.ID)
	sp.mu.Unlock()
	if q == nil || q.Entry != secondHuman.ID {
		t.Fatalf("reused worker should resolve to the newest spawn's human %s, got %+v (first=%s)", secondHuman.ID, q, firstHuman.ID)
	}
}

func TestHiddenWorkerEventErrorToneAndDBSlidingFallback(t *testing.T) {
	t.Parallel()

	sp, _, _ := newPendingTestEnv(t)
	sp.mu.Lock()
	sp.st.Workers["wk-err"] = &Worker{Name: "wk-err", Kind: "claude", Thread: mainThread, Task: "处理硬额度"}
	human := sp.addEntryLocked("user", mainThread, "把这个任务做完", "", "")
	sp.addEntryLocked("event", mainThread, "派出 wk-err（claude）：处理硬额度", "wk-err", "spawn")
	// An error-tone trigger: its entry is timeline-visible but still an
	// internal lifecycle event Router may reference with --re.
	tri := sp.ingestWorkerEventLocked(mainThread, "wk-err",
		"worker wk-err stopped on a hard quota-exhausted 429 from its agent", "wk-err 的额度已耗尽", "error")
	sp.mu.Unlock()

	sp.mu.Lock()
	if got := sp.hiddenWorkerEventNameLocked(tri.ID); got != "wk-err" {
		t.Fatalf("error-tone lifecycle trigger should dereference, got %q", got)
	}
	q, _ := sp.derefReplyQuoteLocked(tri.ID)
	sp.mu.Unlock()
	if q == nil || q.Entry != human.ID {
		t.Fatalf("error trigger should walk to human origin %s, got %+v", human.ID, q)
	}

	// Simulate the linked entry sliding out of the in-memory window while
	// remaining in SQLite: the trigger must still resolve via the semantic
	// fallback instead of dropping the quote.
	sp.mu.Lock()
	linked := tri.Entry
	sp.st.Entries = filterEntries(sp.st.Entries, func(e *Entry) bool { return e.ID != linked })
	if _, idx := sp.entryLocked(linked); idx != -1 {
		t.Fatal("test setup: linked entry should only remain in SQLite, not memory")
	}
	got := sp.hiddenWorkerEventNameLocked(tri.ID)
	sp.mu.Unlock()
	if got != "wk-err" {
		t.Fatalf("slid-out linked entry should fall back to semantic resolution, got %q", got)
	}
}

func TestHiddenWorkerEventRejectsReportAndSpawnRows(t *testing.T) {
	t.Parallel()

	sp, _, _ := newPendingTestEnv(t)
	sp.mu.Lock()
	sp.st.Workers["wk-vis"] = &Worker{Name: "wk-vis", Kind: "claude", Thread: mainThread, Task: "可见行"}
	spawn := sp.addEntryLocked("event", mainThread, "派出 wk-vis（claude）：可见行", "wk-vis", "spawn")
	report := sp.addEntryLocked("event", mainThread, "wk-vis 回报：全部完成", "wk-vis", "done")
	sp.mu.Unlock()

	if got := sp.hiddenWorkerEventNameLocked(spawn.ID); got != "" {
		t.Fatalf("spawn entry must not dereference as hidden, got %q", got)
	}
	if got := sp.hiddenWorkerEventNameLocked(report.ID); got != "" {
		t.Fatalf("report entry must not dereference as hidden, got %q", got)
	}
}

func filterEntries(list []*Entry, keep func(*Entry) bool) []*Entry {
	out := make([]*Entry, 0, len(list))
	for _, e := range list {
		if keep(e) {
			out = append(out, e)
		}
	}
	return out
}
