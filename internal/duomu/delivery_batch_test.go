package duomu

import (
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDeliveryBatchRouterSkipsInterleavedExternalEvents(t *testing.T) {
	list := make([]*Trigger, 0, 2*(maxDeliveryBatch+1))
	var ordinary []*Trigger
	for i := range maxDeliveryBatch + 1 {
		event := &Trigger{Source: []string{"worker", "timer", taskFollowupSource}[i%3]}
		list = append(list, event, &Trigger{Source: larkSource})
		ordinary = append(ordinary, event)
	}
	before := slices.Clone(list)
	batch, tracked := deliveryBatch(list, routerName)
	if tracked || !slices.Equal(batch, ordinary[:maxDeliveryBatch]) {
		t.Fatalf("got %d events (tracked %v), want the first %d ordinary events in order", len(batch), tracked, maxDeliveryBatch)
	}
	if !slices.Equal(list, before) {
		t.Fatal("selection changed the input queue")
	}
}

func TestDeliveryBatchIsolatedEvents(t *testing.T) {
	for _, tc := range []struct {
		name  string
		event *Trigger
	}{
		{"larkx", &Trigger{Source: larkSource}},
		{"lark bot", &Trigger{Source: larkBotSource}},
		{"other extension", &Trigger{Source: extThreadPrefix + "example"}},
		{"watch origin", &Trigger{Source: watchSource, WatchOriginSource: larkSource}},
		{"workbench", &Trigger{Source: wbAskSource}},
		{"draft result", &Trigger{Source: inboxDraftResultSource}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			worker := &Trigger{Source: "worker"}
			for _, target := range []string{routerName, "test-worker"} {
				batch, _ := deliveryBatch([]*Trigger{tc.event, {Source: larkSource}, worker}, target)
				if tc.event.Source == wbAskSource && target != routerName {
					if len(batch) != 0 {
						t.Fatal("private Workbench request was selected for a worker")
					}
				} else if !slices.Equal(batch, []*Trigger{tc.event}) {
					t.Fatalf("isolated event did not get a singleton batch for %s", target)
				}
			}
		})
	}
}

func TestDeliveryBatchHumanChatWithHeldNotice(t *testing.T) {
	evt := &Trigger{Source: larkSource}
	// A held flag cannot override isolation, even on an old queue record.
	heldExt := &Trigger{Source: watchSource, WatchOriginSource: larkSource, HoldForHuman: true}
	held := &Trigger{Source: "worker", HoldForHuman: true}
	chat := &Trigger{Thread: mainThread, Source: "chat", Receipt: &deliveryReceipt{Target: routerName}}
	queue := []*Trigger{evt, {Source: "worker"}, heldExt, held, chat}
	sp := &Super{routerPreferOrdinary: true}
	batch, tracked := sp.routerDeliveryBatchLocked(queue, false)
	if !tracked || !slices.Equal(batch, []*Trigger{held, chat}) {
		t.Fatal("human chat did not take priority with only its eligible held notice")
	}
	legacyChat := &Trigger{Thread: mainThread, Source: "chat"}
	batch, tracked = sp.routerDeliveryBatchLocked([]*Trigger{evt, legacyChat}, false)
	if tracked || !slices.Equal(batch, []*Trigger{evt}) {
		t.Fatal("legacy chat without a receipt took the ordinary batch's fairness slot")
	}
}

func TestDeliveryBatchPreservesReceiptAndWorkerBriefBoundaries(t *testing.T) {
	ordinary := &Trigger{Source: "timer"}
	ext := &Trigger{Source: larkSource}
	tracked := &Trigger{Source: "system", Receipt: &deliveryReceipt{Target: routerName}}
	later := &Trigger{Source: "worker"}
	batch, gotTracked := deliveryBatch([]*Trigger{ordinary, ext, tracked, later}, routerName)
	if gotTracked || !slices.Equal(batch, []*Trigger{ordinary}) {
		t.Fatal("ordinary batch crossed a receipt boundary")
	}
	const worker = "test-worker"
	brief := &Trigger{Source: "system", From: routerName, Thread: mainThread, Ref: worker,
		Text: workerBriefHeader(worker, mainThread) + "\nfirst task"}
	for _, tc := range []struct{ queue, want []*Trigger }{
		{[]*Trigger{ordinary, ext, later}, []*Trigger{ordinary}},
		{[]*Trigger{ordinary, brief, later}, []*Trigger{ordinary}},
		{[]*Trigger{brief, later}, []*Trigger{brief}},
	} {
		got, _ := deliveryBatch(tc.queue, worker)
		if !slices.Equal(got, tc.want) {
			t.Fatal("worker batch crossed an isolated prompt")
		}
	}
}

func TestDeliveryBatchRouterFairnessRespectsRejectedIDs(t *testing.T) {
	ext := &Trigger{ID: "external", Source: larkSource}
	worker := &Trigger{ID: "worker", Source: "worker"}
	timer := &Trigger{ID: "timer", Source: "timer"}
	sp := &Super{routerPreferOrdinary: true, routerTurn: &routerTurn{Rejected: []string{ext.ID}}}
	list, retrying := sp.pendingRejectedDeliveryLocked(routerName, []*Trigger{ext, worker, timer})
	batch, _ := sp.routerDeliveryBatchLocked(list, retrying)
	if !retrying || !slices.Equal(batch, []*Trigger{ext}) {
		t.Fatal("new ordinary events displaced or joined a pending external retry")
	}
	sp.routerTurn.Rejected = []string{worker.ID, timer.ID}
	later := &Trigger{ID: "later", Source: "worker"}
	list, retrying = sp.pendingRejectedDeliveryLocked(routerName, []*Trigger{worker, ext, timer, later})
	batch, _ = sp.routerDeliveryBatchLocked(list, retrying)
	if !retrying || !slices.Equal(batch, []*Trigger{worker, timer}) {
		t.Fatal("ordinary retry did not preserve the selected event IDs")
	}
}

func TestDeliveryBatchRouterDispatchAndQueueCount(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.panes[f.add("router", routerLabel, routerName, "claude", sp.routerDir())]
	pane.sim = true
	start := time.Now()
	var elapsed atomic.Int64
	sp.nowFn = func() time.Time { return start.Add(time.Duration(elapsed.Load())) }
	enqueue := func(source string) *Trigger {
		thread := mainThread
		if source == larkSource {
			thread = larkSource + ":example"
		}
		event := sp.Ingest(source, thread, "test", "sample event", "", routerName, "")
		if event.Status != "queued" {
			t.Fatalf("%s has status %s", source, event.Status)
		}
		if source == larkSource {
			event.LarkRequest = &larkRequest{Actor: larkOwner}
		}
		return event
	}
	ext1, ext2, ext3 := enqueue(larkSource), enqueue(larkSource), enqueue(larkSource)
	worker, timer := enqueue("worker"), enqueue("timer")
	ext4, lastWorker := enqueue(larkSource), enqueue("worker")
	all := []*Trigger{ext1, ext2, ext3, worker, timer, ext4, lastWorker}
	delivered := 0
	for i, want := range [][]*Trigger{{ext1}, {worker, timer, lastWorker}, {ext2}, {ext3}, {ext4}} {
		f.mu.Lock()
		pane.status = "idle"
		f.mu.Unlock()
		elapsed.Add(int64(routerDebounceBackgroundMax))
		sp.tick(t.Context())
		f.mu.Lock()
		prompts := slices.Clone(pane.said)
		f.mu.Unlock()
		if len(prompts) != i+1 {
			t.Fatalf("turn %d sent %d total prompts, want %d", i+1, len(prompts), i+1)
		}
		prompt := prompts[i]
		for _, event := range all {
			hasEvent := strings.Contains(prompt, "#"+event.ID+" · ")
			if hasEvent != slices.Contains(want, event) {
				t.Fatalf("turn %d has event %s = %v, want batch %v", i+1, event.ID, hasEvent, want)
			}
		}
		for _, event := range want {
			if event.Status != "delivered" {
				t.Fatalf("%s has status %q after dispatch", event.ID, event.Status)
			}
		}
		delivered += len(want)
		if got := sp.s.superState(t.Context()).QueuedRouter; got != len(all)-delivered {
			t.Fatalf("after turn %d queued_router = %d, want %d", i+1, got, len(all)-delivered)
		}
	}
}
