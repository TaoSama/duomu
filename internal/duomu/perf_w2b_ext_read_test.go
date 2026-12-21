package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestExtSyncReadPrioritizesHotAndCapsColdBatch(t *testing.T) {
	_, host, _ := newExtTestHub(t)
	manifest := fakeManifest(larkxID, "receive")
	manifest.Contributes.Connector.Capabilities = append(manifest.Contributes.Connector.Capabilities, capRead)

	hubConn, connectorConn := net.Pipe()
	t.Cleanup(func() {
		_ = hubConn.Close()
		_ = connectorConn.Close()
	})

	var mu sync.Mutex
	var batches [][]string
	client := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	connector := extproto.NewPeer(connectorConn, connectorConn, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != extproto.MReadState {
			return struct{}{}, nil
		}
		var req extproto.ReadChats
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		mu.Lock()
		batches = append(batches, append([]string(nil), req.Chats...))
		mu.Unlock()
		out := make(map[string]extproto.ChatRead, len(req.Chats))
		for _, c := range req.Chats {
			out[c] = extproto.ChatRead{Unread: 0}
		}
		return extproto.ReadStates{Chats: out}, nil
	}, nil)
	go client.Serve(t.Context())
	go connector.Serve(t.Context())

	run := &extRun{
		h:      host,
		man:    manifest,
		peer:   client,
		proc:   extProcState{State: extRunning},
		status: extproto.Status{State: extproto.StateOK},
	}
	host.mu.Lock()
	host.cat[larkxID] = manifest
	host.runs[larkxID] = run
	host.mu.Unlock()

	now := time.Now()
	old := now.Add(-7 * 24 * time.Hour)
	// Seed 5 hot chats (recent or unread) and 450 cold historical chats.
	for i := 0; i < 5; i++ {
		chat := fmt.Sprintf("1000%d", i)
		c := &InboxConv{
			ID:     convID(larkxID, chat),
			Ext:    larkxID,
			Chat:   chat,
			Kind:   "group",
			Unread: 1,
			LastAt: now.Add(-time.Duration(i) * time.Minute),
		}
		host.store.mu.Lock()
		host.store.convs[c.ID] = c
		host.store.putConvLocked(c)
		host.store.mu.Unlock()
	}
	for i := 0; i < 450; i++ {
		chat := fmt.Sprintf("200%04d", i)
		c := &InboxConv{
			ID:     convID(larkxID, chat),
			Ext:    larkxID,
			Chat:   chat,
			Kind:   "group",
			Unread: 0,
			LastAt: old.Add(-time.Duration(i) * time.Minute),
		}
		host.store.mu.Lock()
		host.store.convs[c.ID] = c
		host.store.putConvLocked(c)
		host.store.mu.Unlock()
	}

	// Single syncRead pass must prioritize all 5 hot chats first and cap cold scanning.
	run.syncRead(t.Context())

	mu.Lock()
	gotBatches := append([][]string(nil), batches...)
	mu.Unlock()

	totalQueried := 0
	for _, b := range gotBatches {
		totalQueried += len(b)
	}
	if len(gotBatches) == 0 {
		t.Fatal("expected at least one read-state batch")
	}
	if totalQueried > 250 {
		t.Fatalf("single syncRead scanned %d chats across %d batches (want bounded cold slice <= 250)", totalQueried, len(gotBatches))
	}
	firstSet := make(map[string]bool, len(gotBatches[0]))
	for _, c := range gotBatches[0] {
		firstSet[c] = true
	}
	for i := 0; i < 5; i++ {
		hot := fmt.Sprintf("1000%d", i)
		if !firstSet[hot] {
			t.Fatalf("hot chat %s missing from first batch (size=%d)", hot, len(gotBatches[0]))
		}
	}

	// Subsequent passes rotate through the remaining cold chats until all 450 are covered.
	seenCold := map[string]bool{}
	recordCold := func(bs [][]string) {
		for _, b := range bs {
			for _, c := range b {
				if len(c) == 7 && c[:3] == "200" {
					seenCold[c] = true
				}
			}
		}
	}
	recordCold(gotBatches)
	for pass := 0; pass < 8 && len(seenCold) < 450; pass++ {
		mu.Lock()
		batches = nil
		mu.Unlock()
		run.syncRead(t.Context())
		mu.Lock()
		recordCold(batches)
		mu.Unlock()
	}
	if len(seenCold) != 450 {
		t.Fatalf("cold rotation covered %d/450 cold chats across passes", len(seenCold))
	}
}

func TestExtHousekeepStatusNotBlockedBySlowSyncRead(t *testing.T) {
	_, host, _ := newExtTestHub(t)
	manifest := fakeManifest(larkxID, "receive")
	manifest.Contributes.Connector.Capabilities = append(manifest.Contributes.Connector.Capabilities, capRead)

	hubConn, connectorConn := net.Pipe()
	t.Cleanup(func() {
		_ = hubConn.Close()
		_ = connectorConn.Close()
	})

	readEntered := make(chan struct{}, 1)
	readGate := make(chan struct{})
	releaseRead := sync.OnceFunc(func() { close(readGate) })
	t.Cleanup(releaseRead)

	var statusCalls atomic.Int32
	client := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	connector := extproto.NewPeer(connectorConn, connectorConn, "p", func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extproto.MReadState:
			select {
			case readEntered <- struct{}{}:
			default:
			}
			select {
			case <-readGate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return extproto.ReadStates{Chats: map[string]extproto.ChatRead{}}, nil
		case extproto.MStatus:
			statusCalls.Add(1)
			return extproto.Status{State: extproto.StateOK}, nil
		default:
			return struct{}{}, nil
		}
	}, nil)
	go client.Serve(t.Context())
	go connector.Serve(t.Context())

	run := &extRun{
		h:      host,
		man:    manifest,
		peer:   client,
		pull:   make(chan struct{}, 1),
		proc:   extProcState{State: extRunning},
		status: extproto.Status{State: extproto.StateOK},
	}
	host.mu.Lock()
	host.cat[larkxID] = manifest
	host.runs[larkxID] = run
	host.mu.Unlock()

	c := &InboxConv{
		ID:     convID(larkxID, "12345"),
		Ext:    larkxID,
		Chat:   "12345",
		Kind:   "group",
		Unread: 1,
		LastAt: time.Now(),
	}
	host.store.mu.Lock()
	host.store.convs[c.ID] = c
	host.store.putConvLocked(c)
	host.store.mu.Unlock()

	origFirst := extReadFirst
	origReadEvery := extReadEvery
	origStatusEvery := extStatusEvery
	extReadFirst = 15 * time.Millisecond
	extReadEvery = 500 * time.Millisecond
	extStatusEvery = 30 * time.Millisecond
	t.Cleanup(func() {
		extReadFirst = origFirst
		extReadEvery = origReadEvery
		extStatusEvery = origStatusEvery
	})

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		run.housekeep(ctx, client)
	}()
	t.Cleanup(func() {
		releaseRead()
		cancel()
		<-done
	})

	select {
	case <-readEntered:
	case <-time.After(time.Second):
		t.Fatal("housekeep did not start syncRead")
	}

	// While syncRead is stalled on readGate, status ticks must continue unimpeded.
	before := statusCalls.Load()
	deadline := time.After(400 * time.Millisecond)
	for statusCalls.Load() <= before {
		select {
		case <-deadline:
			t.Fatalf("slow syncRead blocked housekeep status refresh (statusCalls=%d)", statusCalls.Load())
		case <-time.After(15 * time.Millisecond):
		}
	}
}

// P1-6: When the first hot batch exhausts extReadSyncBudget, subsequent passes
// must rotate through the remaining hot tail AND give cold chats a fair turn
// instead of starving them forever; budget must also cover replay/lock wait.
func TestExtSyncReadRotatesHotTailAndColdUnderTightBudget(t *testing.T) {
	_, host, _ := newExtTestHub(t)
	manifest := fakeManifest(larkxID, "receive")
	manifest.Contributes.Connector.Capabilities = append(manifest.Contributes.Connector.Capabilities, capRead)

	hubConn, connectorConn := net.Pipe()
	t.Cleanup(func() {
		_ = hubConn.Close()
		_ = connectorConn.Close()
	})

	origBudget := extReadSyncBudget
	extReadSyncBudget = 80 * time.Millisecond
	t.Cleanup(func() { extReadSyncBudget = origBudget })

	var mu sync.Mutex
	seenCounts := map[string]int{}
	client := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	connector := extproto.NewPeer(connectorConn, connectorConn, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != extproto.MReadState {
			return struct{}{}, nil
		}
		var req extproto.ReadChats
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		// Delay the first full batch (200 chats) past the 80ms budget.
		if len(req.Chats) >= extReadBatch {
			time.Sleep(105 * time.Millisecond)
		}
		mu.Lock()
		for _, c := range req.Chats {
			seenCounts[c]++
		}
		mu.Unlock()
		out := make(map[string]extproto.ChatRead, len(req.Chats))
		for _, c := range req.Chats {
			out[c] = extproto.ChatRead{Unread: 0}
		}
		return extproto.ReadStates{Chats: out}, nil
	}, nil)
	go client.Serve(t.Context())
	go connector.Serve(t.Context())

	run := &extRun{
		h:      host,
		man:    manifest,
		peer:   client,
		proc:   extProcState{State: extRunning},
		status: extproto.Status{State: extproto.StateOK},
	}
	host.mu.Lock()
	host.cat[larkxID] = manifest
	host.runs[larkxID] = run
	host.mu.Unlock()

	now := time.Now()
	// 201 hot chats (within 24h) + 1 cold chat (7d old).
	for i := 0; i < 201; i++ {
		chat := fmt.Sprintf("hot-%03d", i)
		c := &InboxConv{
			ID:     convID(larkxID, chat),
			Ext:    larkxID,
			Chat:   chat,
			Kind:   "group",
			Unread: 0,
			LastAt: now.Add(-time.Duration(i) * time.Minute),
		}
		host.store.mu.Lock()
		host.store.convs[c.ID] = c
		host.store.putConvLocked(c)
		host.store.mu.Unlock()
	}
	coldConv := &InboxConv{
		ID:     convID(larkxID, "cold-000"),
		Ext:    larkxID,
		Chat:   "cold-000",
		Kind:   "group",
		Unread: 0,
		LastAt: now.Add(-7 * 24 * time.Hour),
	}
	host.store.mu.Lock()
	host.store.convs[coldConv.ID] = coldConv
	host.store.putConvLocked(coldConv)
	host.store.mu.Unlock()

	for pass := 0; pass < 3; pass++ {
		run.syncRead(t.Context())
	}

	mu.Lock()
	hottest := seenCounts["hot-000"]
	hotTail := seenCounts["hot-200"]
	cold := seenCounts["cold-000"]
	mu.Unlock()

	if hottest == 0 || hotTail == 0 || cold == 0 {
		t.Fatalf("starvation across 3 tight-budget syncRead passes: hottest=%d hot_tail=%d cold=%d (want all >= 1)",
			hottest, hotTail, cold)
	}
}

// P1-6a (R2): A slow replayInboxItemReads call that exceeds extReadSyncBudget
// must NOT consume the entire budget and starve hot/cold read-state polling.
func TestExtSyncReadSlowReplayDoesNotStarveHotAndCold(t *testing.T) {
	_, host, _ := newExtTestHub(t)
	manifest := fakeManifest(larkxID, "receive")
	manifest.Contributes.Connector.Capabilities = append(
		manifest.Contributes.Connector.Capabilities,
		capRead,
		extproto.CapInboxItemsRead,
		extproto.CapInboxItemsReadReplay,
	)
	manifest.Configuration = &ExtConfig{
		Properties: map[string]ExtConfigProp{
			"read_back": {Type: "boolean", ReadBack: true},
		},
	}

	hubConn, connectorConn := net.Pipe()
	t.Cleanup(func() {
		_ = hubConn.Close()
		_ = connectorConn.Close()
	})

	origBudget := extReadSyncBudget
	extReadSyncBudget = 120 * time.Millisecond
	t.Cleanup(func() { extReadSyncBudget = origBudget })

	var replayCalls atomic.Int32
	var mu sync.Mutex
	seenCounts := map[string]int{}
	client := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	connector := extproto.NewPeer(connectorConn, connectorConn, "p", func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extproto.MInboxItemsReadPending:
			replayCalls.Add(1)
			select {
			case <-time.After(200 * time.Millisecond):
				return extproto.InboxItemsRead{}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		case extproto.MReadState:
			var req extproto.ReadChats
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			mu.Lock()
			for _, c := range req.Chats {
				seenCounts[c]++
			}
			mu.Unlock()
			out := make(map[string]extproto.ChatRead, len(req.Chats))
			for _, c := range req.Chats {
				out[c] = extproto.ChatRead{Unread: 0}
			}
			return extproto.ReadStates{Chats: out}, nil
		default:
			return struct{}{}, nil
		}
	}, nil)
	go client.Serve(t.Context())
	go connector.Serve(t.Context())

	run := &extRun{
		h:      host,
		man:    manifest,
		peer:   client,
		proc:   extProcState{State: extRunning},
		status: extproto.Status{State: extproto.StateOK},
	}
	host.mu.Lock()
	host.cat[larkxID] = manifest
	host.sets[larkxID] = ExtSetting{Enabled: true, Config: map[string]any{"read_back": true}}
	host.runs[larkxID] = run
	host.mu.Unlock()

	now := time.Now()
	for i := 0; i < 201; i++ {
		chat := fmt.Sprintf("hot-%03d", i)
		c := &InboxConv{ID: convID(larkxID, chat), Ext: larkxID, Chat: chat, Kind: "group", LastAt: now.Add(-time.Duration(i) * time.Minute)}
		host.store.mu.Lock()
		host.store.convs[c.ID] = c
		host.store.putConvLocked(c)
		host.store.mu.Unlock()
	}
	for i := 0; i < 101; i++ {
		chat := fmt.Sprintf("cold-%03d", i)
		c := &InboxConv{ID: convID(larkxID, chat), Ext: larkxID, Chat: chat, Kind: "group", LastAt: now.Add(-7*24*time.Hour - time.Duration(i)*time.Minute)}
		host.store.mu.Lock()
		host.store.convs[c.ID] = c
		host.store.putConvLocked(c)
		host.store.mu.Unlock()
	}

	for pass := 0; pass < 4; pass++ {
		run.syncRead(t.Context())
	}

	mu.Lock()
	hotFirst := seenCounts["hot-000"]
	hotTail := seenCounts["hot-200"]
	coldFirst := seenCounts["cold-000"]
	coldTail := seenCounts["cold-100"]
	mu.Unlock()

	if replayCalls.Load() != 4 || hotFirst == 0 || hotTail == 0 || coldFirst == 0 || coldTail == 0 {
		t.Fatalf("slow replay starved read-state sync: replay=%d hot-first=%d hot-tail=%d cold-first=%d cold-tail=%d",
			replayCalls.Load(), hotFirst, hotTail, coldFirst, coldTail)
	}
}

// P1-6b (R2): Persistent non-timeout RPC errors on the first batch of hot or cold
// chats must still rotate to subsequent hot/cold tail batches while preserving
// retry eligibility for the errored batch in subsequent cycles.
func TestExtSyncReadNonTimeoutBatchErrorDoesNotStarveTail(t *testing.T) {
	_, host, _ := newExtTestHub(t)
	manifest := fakeManifest(larkxID, "receive")
	manifest.Contributes.Connector.Capabilities = append(manifest.Contributes.Connector.Capabilities, capRead)

	hubConn, connectorConn := net.Pipe()
	t.Cleanup(func() {
		_ = hubConn.Close()
		_ = connectorConn.Close()
	})

	var mu sync.Mutex
	attempts := map[string]int{}
	succeeded := map[string]int{}
	client := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	connector := extproto.NewPeer(connectorConn, connectorConn, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != extproto.MReadState {
			return struct{}{}, nil
		}
		var req extproto.ReadChats
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		mu.Lock()
		for _, c := range req.Chats {
			attempts[c]++
		}
		mu.Unlock()
		if slices.Contains(req.Chats, "hot-000") || slices.Contains(req.Chats, "cold-000") {
			return nil, errors.New("upstream persistent chat error")
		}
		mu.Lock()
		for _, c := range req.Chats {
			succeeded[c]++
		}
		mu.Unlock()
		out := make(map[string]extproto.ChatRead, len(req.Chats))
		for _, c := range req.Chats {
			out[c] = extproto.ChatRead{Unread: 0}
		}
		return extproto.ReadStates{Chats: out}, nil
	}, nil)
	go client.Serve(t.Context())
	go connector.Serve(t.Context())

	run := &extRun{
		h:      host,
		man:    manifest,
		peer:   client,
		proc:   extProcState{State: extRunning},
		status: extproto.Status{State: extproto.StateOK},
	}
	host.mu.Lock()
	host.cat[larkxID] = manifest
	host.runs[larkxID] = run
	host.mu.Unlock()

	now := time.Now()
	for i := 0; i < 201; i++ {
		chat := fmt.Sprintf("hot-%03d", i)
		c := &InboxConv{ID: convID(larkxID, chat), Ext: larkxID, Chat: chat, Kind: "group", LastAt: now.Add(-time.Duration(i) * time.Minute)}
		host.store.mu.Lock()
		host.store.convs[c.ID] = c
		host.store.putConvLocked(c)
		host.store.mu.Unlock()
	}
	for i := 0; i < 101; i++ {
		chat := fmt.Sprintf("cold-%03d", i)
		c := &InboxConv{ID: convID(larkxID, chat), Ext: larkxID, Chat: chat, Kind: "group", LastAt: now.Add(-7*24*time.Hour - time.Duration(i)*time.Minute)}
		host.store.mu.Lock()
		host.store.convs[c.ID] = c
		host.store.putConvLocked(c)
		host.store.mu.Unlock()
	}

	for pass := 0; pass < 4; pass++ {
		run.syncRead(t.Context())
	}

	mu.Lock()
	hotFirst := attempts["hot-000"]
	hotTail := succeeded["hot-200"]
	coldFirst := attempts["cold-000"]
	coldTail := succeeded["cold-100"]
	mu.Unlock()

	if hotFirst < 2 || hotTail == 0 || coldFirst < 2 || coldTail == 0 {
		t.Fatalf("non-timeout batch error starved tail or dropped retry: hot-first=%d hot-tail=%d cold-first=%d cold-tail=%d",
			hotFirst, hotTail, coldFirst, coldTail)
	}
}
