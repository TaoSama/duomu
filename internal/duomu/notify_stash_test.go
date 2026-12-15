package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestNotifyStashSettingDefaultsOffAndSavesBothWays(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)
	if sp.st.Settings.NotifyStash {
		t.Fatal("notify_stash must default off")
	}
	for _, enabled := range []bool{true, false} {
		rec := call("POST", "/api/super/settings", map[string]any{"settings": map[string]any{
			"router_kind": "claude", "worker_kind": "claude", "worker_cwd": "~", "notify_stash": enabled,
		}})
		if rec.Code != http.StatusOK {
			t.Fatalf("save notify_stash=%v: %d %s", enabled, rec.Code, rec.Body.String())
		}
		if sp.st.Settings.NotifyStash != enabled {
			t.Fatalf("in-memory notify_stash = %v, want %v", sp.st.Settings.NotifyStash, enabled)
		}
		sp.mu.Lock()
		err := sp.flushLocked()
		sp.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		reloaded, err := loadState(db)
		if err != nil {
			t.Fatal(err)
		}
		if reloaded.Settings.NotifyStash != enabled {
			t.Fatalf("persisted notify_stash = %v, want %v", reloaded.Settings.NotifyStash, enabled)
		}
	}
}

func TestNotifyStashEligibleAllowlistAndImmediateExemptions(t *testing.T) {
	base := func() (*Trigger, *Entry) {
		t := &Trigger{ID: "t1", Source: "worker", Thread: mainThread, Entry: "e1", Text: "report", Status: "queued"}
		e := &Entry{ID: "e1", Role: "event", Thread: mainThread, Tone: "done", Text: "done"}
		return t, e
	}
	tests := []struct {
		name   string
		mutate func(*Trigger, *Entry)
		want   bool
	}{
		{name: "ordinary worker done", want: true},
		{name: "ordinary worker spawn", mutate: func(_ *Trigger, e *Entry) { e.Tone = "spawn" }, want: true},
		{name: "ordinary worker info", mutate: func(_ *Trigger, e *Entry) { e.Tone = "info" }, want: true},
		{name: "decision", mutate: func(_ *Trigger, e *Entry) { e.Options = []string{"yes", "no"} }},
		{name: "check", mutate: func(_ *Trigger, e *Entry) { e.Check = true }},
		{name: "dialog", mutate: func(_ *Trigger, e *Entry) { e.Ask = &DialogAsk{} }},
		{name: "blocked", mutate: func(_ *Trigger, e *Entry) { e.Tone = "blocked" }},
		{name: "error", mutate: func(_ *Trigger, e *Entry) { e.Tone = "error" }},
		{name: "unknown tone", mutate: func(_ *Trigger, e *Entry) { e.Tone = "future" }},
		{name: "human chat", mutate: func(t *Trigger, _ *Entry) { t.Source = "chat" }},
		{name: "unknown source", mutate: func(t *Trigger, _ *Entry) { t.Source = "future" }},
		{name: "other thread", mutate: func(t *Trigger, _ *Entry) { t.Thread = "ext:other" }},
		{name: "receipt tracked", mutate: func(t *Trigger, _ *Entry) { t.Receipt = &deliveryReceipt{} }},
		{name: "external request", mutate: func(t *Trigger, _ *Entry) { t.LarkRequestTrigger = "t0" }},
		{name: "watch request", mutate: func(t *Trigger, _ *Entry) { t.WatchOriginSource = "lark" }},
		{name: "immediate", mutate: func(t *Trigger, _ *Entry) { t.Immediate = true }},
		{name: "in flight", mutate: func(t *Trigger, _ *Entry) { t.Deliveries = map[string]deliveryAttempt{routerName: {}} }},
		{name: "wrong target", mutate: func(t *Trigger, _ *Entry) { t.Targets = []string{"worker-1"} }},
		{name: "missing entry link", mutate: func(t *Trigger, e *Entry) { t.Entry = "other" }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			trig, entry := base()
			if tc.mutate != nil {
				tc.mutate(trig, entry)
			}
			if got := notifyStashEligible(trig, entry); got != tc.want {
				t.Fatalf("notifyStashEligible = %v, want %v", got, tc.want)
			}
		})
	}
	trig, _ := base()
	trig.Source, trig.Entry = "timer", ""
	if notifyStashEligible(trig, nil) {
		t.Fatal("scheduled work and reminders must stay immediate")
	}
}

func TestNotifyStashWorkerSnapshotAndReload(t *testing.T) {
	sp, db, _ := newPendingTestEnv(t)
	sp.st.Settings.NotifyStash = true
	trig := sp.ingestWorkerEventLocked(mainThread, "sync-worker", "report from sync-worker: done", "sync-worker 回报：同步完成。", "done")
	if trig == nil || !trig.HoldForHuman {
		t.Fatalf("worker trigger was not held: %+v", trig)
	}
	items := sp.notifyStashItemsLocked()
	if len(items) != 1 || items[0].Entry != trig.Entry || items[0].Text != "sync-worker 回报：同步完成。" {
		t.Fatalf("stash items = %+v", items)
	}
	sp.mu.Lock()
	err := sp.flushLocked()
	sp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	got := reloaded.trigger(trig.ID)
	if got == nil || !got.HoldForHuman || got.Entry != trig.Entry {
		t.Fatalf("reloaded held trigger = %+v", got)
	}
}

func TestNotifyStashWorkerReportUsesMainProgressPath(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	sp.st.Settings.NotifyStash = true
	sp.st.Workers["sync-worker"] = &Worker{Name: "sync-worker", Thread: mainThread}
	if err := sp.Report(context.Background(), "sync-worker", "同步完成"); err != nil {
		t.Fatal(err)
	}
	items := sp.notifyStashItemsLocked()
	if len(items) != 1 || items[0].Text != "sync-worker 回报：同步完成" || items[0].Entry == "" {
		t.Fatalf("ordinary report was not stashed: %+v", items)
	}
	if err := sp.Report(context.Background(), "sync-worker", "BLOCKED: 需要人确认"); err != nil {
		t.Fatal(err)
	}
	var blocked *Trigger
	for _, trig := range sp.st.Triggers {
		if trig.Entry != items[0].Entry {
			blocked = trig
		}
	}
	if blocked == nil || blocked.HoldForHuman {
		t.Fatalf("blocked report must stay immediate: %+v", blocked)
	}
}

func TestNotifyStashCapacityFailsOpen(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	sp.st.Settings.NotifyStash = true
	for range maxDeliveryBatch + 2 {
		sp.ingestWorkerEventLocked(mainThread, "sync-worker", "progress", "sync-worker 回报：同步完成。", "done")
	}
	held := 0
	for _, trig := range sp.st.Triggers {
		if trig.HoldForHuman {
			held++
		}
	}
	if held != maxNotifyStash || len(sp.notifyStashItemsLocked()) != maxNotifyStash {
		t.Fatalf("held notices = %d, want cap %d", held, maxNotifyStash)
	}
}

func TestNotifyStashProjectionAndCapacityIgnoreTerminalFlags(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	sp.st.Settings.NotifyStash = true
	for range maxNotifyStash {
		sp.st.Triggers = append(sp.st.Triggers, &Trigger{Status: "failed", HoldForHuman: true})
	}
	if got := sp.notifyStashItemsLocked(); len(got) != 0 {
		t.Fatalf("terminal triggers leaked into stash projection: %+v", got)
	}
	entry := &Entry{ID: "e1", Role: "event", Thread: mainThread, Tone: "done", Text: "done"}
	trig := &Trigger{ID: "t1", Source: "worker", Thread: mainThread, Entry: entry.ID, Text: "progress", Status: "queued"}
	sp.markNotifyStashLocked(trig, entry)
	if !trig.HoldForHuman {
		t.Fatal("terminal hold flags consumed the live queue's capacity")
	}
}

func TestNotifyStashReleaseRequiresHumanInSameBatch(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	held := &Trigger{ID: "t1", Source: "worker", Thread: mainThread, Text: "progress", Status: "queued", HoldForHuman: true, At: time.Now()}
	if sp.notifyStashReleaseLocked() {
		t.Fatal("empty queue must not release stash")
	}
	if got, _ := deliveryBatch([]*Trigger{held}, routerName); len(got) != 0 {
		t.Fatalf("held-only batch escaped: %+v", got)
	}
	human := &Trigger{ID: "t2", Source: "chat", Thread: mainThread, Text: "next", Status: "queued", Targets: []string{routerName}, At: held.At.Add(time.Second)}
	trackReceipt(&Entry{ID: "e2"}, human, routerName, "")
	sp.st.Triggers = []*Trigger{held, human}
	if !sp.notifyStashReleaseLocked() {
		t.Fatal("queued human chat should release stash")
	}
	got, _ := deliveryBatch([]*Trigger{held, human}, routerName)
	if len(got) != 2 || got[0] != held || got[1] != human {
		t.Fatalf("combined batch = %+v", got)
	}
	ordinary := &Trigger{ID: "t3", Source: "worker", Thread: mainThread, Text: "ordinary", Status: "queued"}
	if busy := fromHumanDelivery([]*Trigger{held, ordinary, human}, true); len(busy) != 2 || busy[0] != held || busy[1] != human {
		t.Fatalf("busy Router dropped the releasing stash: %+v", busy)
	}
	if busy := fromHumanDelivery([]*Trigger{held, ordinary, human}, false); len(busy) != 1 || busy[0] != human {
		t.Fatalf("ordinary busy-Router filtering changed: %+v", busy)
	}
	human.Deliveries = map[string]deliveryAttempt{routerName: {}}
	if sp.notifyStashReleaseLocked() {
		t.Fatal("an in-flight human message must not release a new held-only batch")
	}
}

func TestNotifyStashBatchAlwaysIncludesHumanAndNeverEscapesAlone(t *testing.T) {
	now := time.Now()
	list := []*Trigger{}
	for i := range maxDeliveryBatch + 1 {
		list = append(list, &Trigger{ID: "held-" + string(rune('a'+i)), Source: "worker", Thread: mainThread, Text: "progress", Status: "queued", HoldForHuman: true, At: now.Add(time.Duration(i) * time.Second)})
	}
	human := &Trigger{ID: "human", Source: "chat", Thread: mainThread, Text: "next", Status: "queued", Targets: []string{routerName}, At: now.Add(time.Hour)}
	trackReceipt(&Entry{ID: "human-entry"}, human, routerName, "")
	list = append(list, human)
	batch, tracked := deliveryBatch(list, routerName)
	if !tracked || len(batch) != maxDeliveryBatch || batch[len(batch)-1] != human {
		t.Fatalf("overflow batch lost its human turn: tracked=%v len=%d last=%+v", tracked, len(batch), batch[len(batch)-1])
	}
	selected := map[*Trigger]bool{}
	for _, trig := range batch {
		selected[trig] = true
	}
	var remaining []*Trigger
	for _, trig := range list {
		if !selected[trig] {
			remaining = append(remaining, trig)
		}
	}
	if got, _ := deliveryBatch(remaining, routerName); len(got) != 0 {
		t.Fatalf("overflow notices escaped without a human: %+v", got)
	}
}

func TestNotifyStashFinishClearsOnlyFinalDelivery(t *testing.T) {
	for _, tc := range []struct {
		name     string
		retry    bool
		failure  string
		wantHold bool
	}{
		{name: "success releases", wantHold: false},
		{name: "retry keeps held", retry: true, wantHold: true},
		{name: "final failure fails open", failure: "not delivered", wantHold: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, db, _ := newPendingTestEnv(t)
			now := time.Now()
			progressEntry := &Entry{ID: "e1", Role: "event", Thread: mainThread, Text: "progress", Tone: "done"}
			humanEntry := &Entry{ID: "e2", Role: "user", Thread: mainThread, Text: "next"}
			sp.st.Entries = []*Entry{progressEntry, humanEntry}
			held := &Trigger{ID: "t1", Source: "worker", Thread: mainThread, Entry: "e1", Text: "progress", Status: "queued", Targets: []string{routerName}, HoldForHuman: true, At: now, Deliveries: map[string]deliveryAttempt{routerName: {At: now}}}
			human := &Trigger{ID: "t2", Source: "chat", Thread: mainThread, Text: "next", Status: "queued", Targets: []string{routerName}, At: now.Add(time.Second), Deliveries: map[string]deliveryAttempt{routerName: {At: now}}}
			trackReceipt(humanEntry, human, routerName, "")
			sp.st.Triggers = []*Trigger{held, human}
			sp.finishDeliveryLocked(routerName, []*Trigger{held, human}, tc.retry, tc.failure)
			if held.HoldForHuman != tc.wantHold || human.HoldForHuman {
				t.Fatalf("hold flags after finish: held=%v human=%v", held.HoldForHuman, human.HoldForHuman)
			}
			wantAttached := ""
			if !tc.retry && tc.failure == "" {
				wantAttached = humanEntry.ID
			}
			if progressEntry.StashedWith != wantAttached {
				t.Fatalf("attached entry = %q, want %q", progressEntry.StashedWith, wantAttached)
			}
			reloaded, err := loadState(db)
			if err != nil {
				t.Fatal(err)
			}
			if got := reloaded.trigger(held.ID); got == nil || got.HoldForHuman != tc.wantHold {
				t.Fatalf("persisted held trigger = %+v, want hold %v", got, tc.wantHold)
			}
			var savedEntry *Entry
			for _, entry := range reloaded.Entries {
				if entry.ID == progressEntry.ID {
					savedEntry = entry
				}
			}
			if wantAttached != "" && (savedEntry == nil || savedEntry.StashedWith != wantAttached) {
				t.Fatalf("persisted attached entry = %+v, want %q", savedEntry, wantAttached)
			}
		})
	}
}

func TestNotifyStashRecoverySplitFindsHumanFromSameAttempt(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	now := time.Now()
	progressEntry := &Entry{ID: "e1", Role: "event", Thread: mainThread, Text: "progress", Tone: "done"}
	humanEntry := &Entry{ID: "e2", Role: "user", Thread: mainThread, Text: "next"}
	sp.st.Entries = []*Entry{progressEntry, humanEntry}
	attempt := deliveryAttempt{Pane: "p1", At: now}
	held := &Trigger{ID: "t1", Source: "worker", Thread: mainThread, Entry: "e1", Text: "progress", Status: "queued", Targets: []string{routerName}, HoldForHuman: true, At: now, Deliveries: map[string]deliveryAttempt{routerName: attempt}}
	human := &Trigger{ID: "t2", Source: "chat", Thread: mainThread, Text: "next", Status: "queued", Targets: []string{routerName}, At: now.Add(time.Second), Deliveries: map[string]deliveryAttempt{routerName: attempt}}
	trackReceipt(humanEntry, human, routerName, "")
	sp.st.Triggers = []*Trigger{held, human}
	sp.finishDeliveryLocked(routerName, []*Trigger{held}, false, "")
	if held.HoldForHuman || progressEntry.StashedWith != humanEntry.ID {
		t.Fatalf("split recovery lost attachment: hold=%v entry=%+v", held.HoldForHuman, progressEntry)
	}
}

func TestNotifyStashRejectedFinalFailureFailsOpen(t *testing.T) {
	sp, db, _ := newPendingTestEnv(t)
	now := time.Now()
	progressEntry := &Entry{ID: "e1", Role: "event", Thread: mainThread, Text: "progress", Tone: "done"}
	humanEntry := &Entry{ID: "e2", Role: "user", Thread: mainThread, Text: "next"}
	sp.st.Entries = []*Entry{progressEntry, humanEntry}
	held := &Trigger{ID: "t1", Source: "worker", Thread: mainThread, Entry: "e1", Text: "progress", Status: "queued", Targets: []string{routerName}, HoldForHuman: true, At: now, Deliveries: map[string]deliveryAttempt{routerName: {Pane: "p1", At: now}}}
	human := &Trigger{ID: "t2", Source: "chat", Thread: mainThread, Text: "next", Status: "queued", Targets: []string{routerName}, At: now.Add(time.Second), Deliveries: map[string]deliveryAttempt{routerName: {Pane: "p1", At: now}}}
	trackReceipt(humanEntry, human, routerName, "")
	sp.st.Triggers = []*Trigger{held, human}
	sp.deliveryRejectedLocked(routerName, "p1", []*Trigger{held, human}, "unauthorized")
	if held.Status != "failed" || held.HoldForHuman || len(sp.notifyStashItemsLocked()) != 0 || progressEntry.StashedWith != "" {
		t.Fatalf("permanent rejection did not fail open: held=%+v stash=%+v entry=%+v", held, sp.notifyStashItemsLocked(), progressEntry)
	}
	reloaded, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.trigger(held.ID); got == nil || got.HoldForHuman {
		t.Fatalf("rejected hold flag persisted: %+v", got)
	}
}

func TestNotifyStashHumanSayClientIDRerunsOnce(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	sp.st.Settings.NotifyStash = true
	held := sp.ingestWorkerEventLocked(mainThread, "sync-worker", "report", "sync-worker 回报：同步完成。", "done")
	body := map[string]any{"text": "继续整理发布清单", "client_id": "same-human-send"}
	first := call("POST", "/api/super/say", body)
	second := call("POST", "/api/super/say", body)
	if first.Code != http.StatusOK || second.Code != http.StatusOK {
		t.Fatalf("say responses = %d %s / %d %s", first.Code, first.Body.String(), second.Code, second.Body.String())
	}
	var a, b map[string]any
	if err := json.Unmarshal(first.Body.Bytes(), &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(second.Body.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	if a["entry"] != b["entry"] || a["trigger"] != b["trigger"] {
		t.Fatalf("same client_id produced different acknowledgements: %v / %v", a, b)
	}
	if !held.HoldForHuman || !sp.notifyStashReleaseLocked() {
		t.Fatal("accepted human message should release held notices without changing them")
	}
	human := 0
	for _, trig := range sp.st.Triggers {
		if trig.Source == "chat" {
			human++
		}
	}
	if human != 1 {
		t.Fatalf("human triggers after idempotent retry = %d, want 1", human)
	}
}
