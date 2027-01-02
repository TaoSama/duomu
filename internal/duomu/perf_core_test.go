package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestInboxListDoesNotWaitForItemsConnector(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	started, release := make(chan struct{}, 4), make(chan struct{})
	var unblock sync.Once
	defer unblock.Do(func() { close(release) })
	for _, id := range []string{"items-a", "items-b"} {
		m := fakeManifest(id, "receive")
		m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capInboxItems)
		hub, connector := net.Pipe()
		peer := extproto.NewPeer(hub, hub, "hub", nil, nil)
		provider := extproto.NewPeer(connector, connector, "items", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method != extproto.MInboxItems {
				t.Errorf("unexpected call: %s", method)
			}
			started <- struct{}{}
			<-release
			return map[string]bool{"loaded": true}, nil
		}, nil)
		var serving sync.WaitGroup
		for _, p := range []*extproto.Peer{peer, provider} {
			serving.Go(func() {
				if err := p.Serve(t.Context()); err != nil && !errors.Is(err, io.ErrClosedPipe) && !errors.Is(err, io.EOF) {
					t.Error(err)
				}
			})
		}
		t.Cleanup(func() {
			if err := errors.Join(hub.Close(), connector.Close()); err != nil {
				t.Error(err)
			}
			serving.Wait()
		})
		h.mu.Lock()
		h.cat[id] = m
		h.sets[id] = ExtSetting{ID: id, Enabled: true}
		h.runs[id] = &extRun{h: h, man: m, peer: peer}
		h.mu.Unlock()
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		h.s.inboxList(rec, httptest.NewRequest(http.MethodGet, "/api/inbox", nil))
		done <- rec
	}()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("first items connector did not start")
	}
	finished := false
	select {
	case rec := <-done:
		finished = true
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"convs":[]`) {
			t.Fatalf("inbox response: %d %s", rec.Code, rec.Body.String())
		}
	case <-time.After(400 * time.Millisecond):
		t.Error("inbox response blocked behind an items connector")
	}
	select {
	case <-started:
	case <-time.After(400 * time.Millisecond):
		t.Error("second items connector blocked behind the first")
	}
	unblock.Do(func() { close(release) })
	if !finished {
		<-done
		return
	}
	waitFor(t, "both inbox item snapshots publish", func() bool {
		channels := h.inboxItemChannels(t.Context())
		return strings.Contains(string(channels["items-a"].View), "loaded") &&
			strings.Contains(string(channels["items-b"].View), "loaded")
	})
}

func TestInboxListConditionalTracksConversationOutboxAndAccount(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	const firstAccount, secondAccount = "account-a", "account-b"
	run := &extRun{status: extproto.Status{AccountID: firstAccount}}
	h.mu.Lock()
	h.runs[larkxID] = run
	h.mu.Unlock()
	c, err := h.store.ensureConv(InboxConv{ID: "fakew:general", Ext: "fakew", On: true})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = h.store.ensureConv(InboxConv{ID: "larkx:document", Ext: larkxID, Kind: "doc",
		Name: "sample document", Doc: &extproto.LarkDocSource{Account: firstAccount}})

	poll := func(tag string, wantCode int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/inbox", nil)
		req.Header.Set("If-None-Match", tag)
		rec := httptest.NewRecorder()
		h.s.inboxList(rec, req)
		if rec.Code != wantCode {
			t.Fatalf("inbox status = %d, want %d, body %s", rec.Code, wantCode, rec.Body.String())
		}
		return rec
	}
	at := time.Now()
	old := &OutboxItem{Ref: "old-send", Conv: c.ID, State: "failed", At: at.Add(-time.Minute)}
	latest := &OutboxItem{Ref: "latest-send", Conv: c.ID, State: "pending", At: at}
	for _, item := range []*OutboxItem{old, latest} {
		if err := h.store.putOut(item); err != nil {
			t.Fatal(err)
		}
	}
	first := poll("", http.StatusOK)
	if body := first.Body.String(); !strings.Contains(body, "sample document") ||
		!strings.Contains(body, "latest-send") || strings.Contains(body, "old-send") {
		t.Fatalf("unexpected first snapshot: %s", body)
	}
	tag := first.Header().Get("ETag")
	if tag == "" || poll(tag, http.StatusNotModified).Body.Len() != 0 {
		t.Fatal("unchanged conditional poll must return an empty 304 with an ETag")
	}

	latest.State = "sent"
	if err := h.store.putOut(latest); err != nil {
		t.Fatal(err)
	}
	sent := poll(tag, http.StatusOK)
	if !strings.Contains(sent.Body.String(), `"state":"sent"`) {
		t.Fatalf("outbox did not refresh: %s", sent.Body.String())
	}
	if _, ok := h.store.update(c.ID, func(c *InboxConv) { c.Unread = 2 }); !ok {
		t.Fatal("update unread state")
	}
	unread := poll(sent.Header().Get("ETag"), http.StatusOK)
	if !strings.Contains(unread.Body.String(), `"unread":2`) {
		t.Fatalf("unread state did not refresh: %s", unread.Body.String())
	}
	run.mu.Lock()
	run.status.AccountID = secondAccount
	run.mu.Unlock()
	switched := poll(unread.Header().Get("ETag"), http.StatusOK)
	if strings.Contains(switched.Body.String(), "sample document") {
		t.Fatalf("another account's document remained in the snapshot: %s", switched.Body.String())
	}
}

type usageWaitingContext struct {
	context.Context
	waiting chan<- struct{}
}

func (c usageWaitingContext) Done() <-chan struct{} {
	select {
	case c.waiting <- struct{}{}:
	default:
	}
	return c.Context.Done()
}

func TestSubUsageCollectSharesInventoryWithWaiters(t *testing.T) {
	var inventories atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	s := &Server{herdr: &Herdr{local: &Machine{Home: t.TempDir()}, remote: map[string]*Machine{
		"sample": {ID: "sample", Online: true, client: fakeUsageNodeClient(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/sub-usage/inventory" {
				t.Errorf("unexpected inventory request: %s", r.URL.Path)
			}
			if inventories.Add(1) == 1 {
				close(started)
				<-release
			}
			writeJSON(w, http.StatusOK, subUsageInventory{})
		})},
	}}}
	u := s.usageHub()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	results := make(chan subUsageSnapshot, 5)
	go func() { results <- u.collect(ctx, subUsageConfig{}, true) }()
	select {
	case <-started:
	case <-ctx.Done():
		close(release)
		t.Fatal("collector did not reach node inventory")
	}
	for range 4 {
		waiting := make(chan struct{}, 1)
		go func() {
			results <- u.collect(usageWaitingContext{ctx, waiting}, subUsageConfig{}, true)
		}()
		select {
		case <-waiting:
		case <-ctx.Done():
			t.Error("request failed to join in-flight collection")
		}
	}
	close(release)
	for range 5 {
		select {
		case snap := <-results:
			if len(snap.Machines) != 1 {
				t.Errorf("expected one node, got %+v", snap)
			}
		case <-ctx.Done():
			t.Fatal("collection did not complete")
		}
	}
	if got := inventories.Load(); got != 1 {
		t.Fatalf("node inventory calls = %d, want 1", got)
	}
	t.Logf("5 callers shared %d node inventory", inventories.Load())
}

func TestUsageTodayPaceDoesNotPersistLocalBuckets(t *testing.T) {
	now := time.Now()
	meter := newTokenMeter(t.TempDir())
	key := usageBucketKey{TS: now.Truncate(time.Minute).Unix(), Agent: "codex"}
	meter.buckets[key] = usageBucket{TS: key.TS, Agent: key.Agent, InTok: 1}
	meter.bucketSeq, meter.bucketMod[key] = 1, 1
	h := &usageHub{s: &Server{sysmon: &sysMonitor{meter: meter}}, db: newUsageTestDB(t), now: time.Now}

	if h.TodayPace(t.Context(), now) == nil {
		t.Fatal("expected a pace response")
	}
	var rows int
	if err := h.db.db.QueryRow(`SELECT COUNT(*) FROM usage_buckets`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 || h.cursor("").seq != 0 {
		t.Fatalf("reading pace wrote %d bucket(s) and advanced the cursor to %d", rows, h.cursor("").seq)
	}
	h.syncLocal(t.Context(), now)
	if err := h.db.db.QueryRow(`SELECT COUNT(*) FROM usage_buckets`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || h.cursor("").seq != 1 {
		t.Fatalf("background collection wrote %d bucket(s) and left cursor at %d", rows, h.cursor("").seq)
	}
}

func TestMetricsGapPredecessorUsesEndTimeRange(t *testing.T) {
	db, err := openMetricsDB(filepath.Join(t.TempDir(), "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()

	var id, parent, unused int
	var plan string
	err = db.db.QueryRow(`EXPLAIN QUERY PLAN `+metricsGapPredecessor, "sample", 120).
		Scan(&id, &parent, &unused, &plan)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s", plan)
	if !strings.Contains(plan, "<expr><?") {
		t.Fatalf("expected an indexed range on sample end time, got %s", plan)
	}
}

type meteredSysProbe struct{}

func (meteredSysProbe) info() sysInfo { return sysInfo{} }
func (meteredSysProbe) sample(s *sysSample) []sysDisk {
	s.MemTotal = 1024
	return nil
}

func TestSysmonPublishesWhileTokenParsingWouldBlock(t *testing.T) {
	at := time.Now()
	meter := newTokenMeter(t.TempDir())
	p := filepath.Join(meter.home, "sample.jsonl")
	if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	meter.walked = at
	started, release := make(chan struct{}), make(chan struct{})
	meter.files[p] = &meterFile{dirDone: true, parse: func(usageSink, []byte, *meterFile, time.Time) {
		close(started)
		<-release
	}}
	m := &sysMonitor{probe: meteredSysProbe{}, meter: meter}
	done := make(chan struct{})
	go func() { defer close(done); m.tick(at) }()
	select {
	case <-done:
	case <-started:
		if _, _, ok := m.latestSample(at); !ok {
			t.Error("hardware sample remained unpublished while transcript parsing was blocked")
		}
	case <-time.After(2 * time.Second):
		t.Error("hardware sample did not complete")
	}
	close(release)
	<-done
}

func TestSubUsageCanceledLeaderDoesNotPoisonSharedRound(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 4*time.Second)
	defer stop()
	leaderCtx, cancelLeader := context.WithCancel(ctx)
	defer cancelLeader()
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	var unblock sync.Once
	defer unblock.Do(func() { close(release) })
	client := fakeUsageNodeClient(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
			writeJSON(w, http.StatusOK, subUsageInventory{})
		case <-r.Context().Done():
			http.Error(w, "inventory canceled", http.StatusServiceUnavailable)
		}
	})
	s := &Server{herdr: &Herdr{local: &Machine{Home: t.TempDir()}, remote: map[string]*Machine{
		"node": {ID: "node", Online: true, client: client},
	}}}
	u := s.usageHub()
	u.lastSnap = &subUsageSnapshot{Machines: []subUsageMachineNode{{ID: "cached"}}}
	leader, follower := make(chan subUsageSnapshot, 1), make(chan subUsageSnapshot, 1)
	go func() { leader <- u.collect(leaderCtx, subUsageConfig{}, false) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("no shared inventory started")
	}
	waiting := make(chan struct{}, 1)
	go func() { follower <- u.collect(usageWaitingContext{ctx, waiting}, subUsageConfig{}, false) }()
	select {
	case <-waiting:
	case <-ctx.Done():
		t.Fatal("follower did not join the shared round")
	}
	cancelLeader()
	select {
	case got := <-leader:
		if len(got.Machines) != 1 || got.Machines[0].ID != "cached" {
			t.Errorf("canceled leader did not retain cached data: %+v", got)
		}
	case <-ctx.Done():
		t.Fatal("canceled leader did not return independently of inventory")
	}
	if got := u.collectionFallback(); len(got.Machines) != 1 || got.Machines[0].ID != "cached" {
		t.Errorf("leader cancellation replaced shared cache: %+v", got)
	}
	unblock.Do(func() { close(release) })
	select {
	case got := <-follower:
		if len(got.Machines) != 1 || got.Machines[0].ID != "node" || got.Machines[0].Error != "" {
			t.Errorf("healthy follower received failed inventory: %+v", got)
		}
	case <-ctx.Done():
		t.Fatal("healthy follower did not receive inventory")
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("inventory calls = %d, want a single shared call", got)
	}
}
