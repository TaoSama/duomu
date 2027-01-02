package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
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

func newReloadTestHub(t *testing.T, name, master string, opts HAOptions, seed func(*sql.DB)) *testHAHub {
	t.Helper()
	dir := t.TempDir()
	h := newHAHerdr(t, name)
	srv := &Server{herdr: h, token: master, dataDir: dir, home: dir}
	sup, err := openTestSuper(t, srv, dir)
	if err != nil {
		t.Fatalf("openTestSuper(%s): %v", name, err)
	}
	srv.setSuper(sup)
	if seed != nil {
		seed(sup.db)
	}
	srv.setExt(newExtHost(srv, sup, dir))
	sup.wb.ext = srv.currentExt()
	srv.auths = newAuth(sup.db, master)
	loadAgentNames(sup.db, srv.herdr)
	loadAgentRuns(sup.db, srv.herdr)
	ha := newHAManager(srv, sup.db, dir, opts)
	srv.ha = ha

	mux := http.NewServeMux()
	srv.haRoutes(mux)
	mux.Handle("POST /api/inbox/read", srv.auth(http.HandlerFunc(srv.inboxRead)))
	mux.Handle("GET /api/inbox", srv.auth(http.HandlerFunc(srv.inboxList)))
	mux.Handle("GET /api/ext", srv.auth(http.HandlerFunc(srv.extList)))
	ts := httptest.NewServer(srv.haLeaseGate(mux))
	t.Cleanup(func() {
		srv.stopActiveRuntime()
		ts.Close()
		if cur := srv.currentSuper(); cur != nil && cur.db != nil {
			waitSearchBackfillEnd(t, cur)
			_ = cur.db.Close()
		}
	})
	srv.publicURLs = []string{ts.URL}
	return &testHAHub{srv: srv, ha: ha, ts: ts, dir: dir, token: master}
}

func readInboxConvDB(t *testing.T, db *sql.DB, id string) InboxConv {
	t.Helper()
	var raw string
	if err := db.QueryRow(`SELECT data FROM ext_convs WHERE id = ?`, id).Scan(&raw); err != nil {
		t.Fatalf("query ext_convs(%s): %v", id, err)
	}
	var c InboxConv
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		t.Fatalf("unmarshal ext_convs(%s): %v", id, err)
	}
	return c
}

func assertConvState(t *testing.T, label string, hub *testHAHub, id string, wantUnix int64, wantPreview string, wantUnread, wantAppUnread, wantReadBase, wantConfirms, wantConfirmStates int) {
	t.Helper()
	dbConv := readInboxConvDB(t, hub.srv.currentSuper().db, id)
	memConv, ok := hub.srv.currentExt().store.conv(id)
	if !ok {
		t.Fatalf("%s: conversation %s missing from in-memory extStore", label, id)
	}
	check := func(where string, c InboxConv) {
		t.Helper()
		if c.LastAt.Unix() != wantUnix || c.Preview != wantPreview ||
			c.Unread != wantUnread || c.AppUnread != wantAppUnread || c.ReadBase != wantReadBase ||
			len(c.Confirms) != wantConfirms || len(c.ConfirmStates) != wantConfirmStates {
			t.Fatalf("%s (%s): got last_at=%d preview=%q unread=%d app_unread=%d read_base=%d confirms=%d confirm_states=%d; want last_at=%d preview=%q unread=%d app_unread=%d read_base=%d confirms=%d confirm_states=%d",
				label, where,
				c.LastAt.Unix(), c.Preview, c.Unread, c.AppUnread, c.ReadBase, len(c.Confirms), len(c.ConfirmStates),
				wantUnix, wantPreview, wantUnread, wantAppUnread, wantReadBase, wantConfirms, wantConfirmStates)
		}
	}
	check("db", dbConv)
	check("mem", memConv)
}

func TestHARoundTripReloadsInboxState(t *testing.T) {
	const (
		peerTok     = "ha-reload-peer-tok"
		convMain    = "mock:alpha"
		convStandby = "mock:beta" // changes only while the standby is serving
	)
	now := time.Now().UTC().Truncate(time.Second)

	primary := newReloadTestHub(t, "hub-primary", "p-master", HAOptions{PeerToken: peerTok}, func(db *sql.DB) {
		must(t, putInboxConv(db, &InboxConv{
			ID: convMain, Ext: "mock", Chat: "alpha", Name: "Alpha", Kind: "group",
			LastAt: time.Unix(200, 0), Preview: "before-switch",
			AppUnread: 4, ReadBase: 1, Unread: 3,
			Confirms: []ownerConfirm{{ID: "p1", At: now.Add(-2 * time.Hour)}},
			ConfirmStates: []ownerConfirmState{
				{ID: "c1", State: "succeeded", At: now.Add(-48 * time.Hour)},
				{ID: "c2", State: "succeeded", At: now.Add(-24 * time.Hour)},
			},
		}))
		must(t, putInboxConv(db, &InboxConv{
			ID: convStandby, Ext: "mock", Chat: "beta", Name: "Beta", Kind: "group",
			LastAt: time.Unix(150, 0), Preview: "beta-before-switch",
			AppUnread: 1, ReadBase: 0, Unread: 1,
		}))
	})
	standby := newReloadTestHub(t, "hub-standby", "s-master", HAOptions{
		Standby:    true,
		PrimaryURL: primary.ts.URL,
		PeerToken:  peerTok,
	}, func(db *sql.DB) {
		// Older pre-existing state loaded into standby's memory days earlier.
		must(t, putInboxConv(db, &InboxConv{
			ID: convMain, Ext: "mock", Chat: "alpha", Name: "Alpha", Kind: "group",
			LastAt: time.Unix(100, 0), Preview: "stale-standby",
			AppUnread: 9, ReadBase: 0, Unread: 9,
		}))
		must(t, putInboxConv(db, &InboxConv{
			ID: convStandby, Ext: "mock", Chat: "beta", Name: "Beta", Kind: "group",
			LastAt: time.Unix(90, 0), Preview: "beta-stale-standby",
			AppUnread: 5, ReadBase: 0, Unread: 5,
		}))
	})

	rig := &keysRig{primary: primary, standby: standby}
	if code, body := primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
		"name": "hub-standby", "url": standby.ts.URL, "enable": true,
	}); code != http.StatusOK {
		t.Fatalf("register standby: %d %v", code, body)
	}

	// Standby must reject writes while primary is active.
	if code, _ := standby.doJSON(t, http.MethodPost, "/api/inbox/read", map[string]any{"ids": []string{convMain}}); code != http.StatusServiceUnavailable {
		t.Fatalf("standby accepted write before switch: HTTP %d", code)
	}

	// Simulate a long-lived standby that has received multiple DB syncs after
	// loading its initial in-memory state, while primary keeps advancing.
	for i := int64(1); i <= 3; i++ {
		if _, ok := primary.srv.currentExt().store.update(convMain, func(c *InboxConv) {
			c.LastAt = time.Unix(200+i*10, 0)
			c.Preview = "before-switch-sync"
		}); !ok {
			t.Fatalf("primary pre-sync update %d failed", i)
		}
		rig.sync(t)
	}

	// Final pre-switch mutations on primary: conversation, confirmation, and read mark.
	if _, ok := primary.srv.currentExt().store.update(convMain, func(c *InboxConv) {
		c.LastAt = time.Unix(250, 0)
		c.Preview = "before-switch-final"
		c.ConfirmStates = append(c.ConfirmStates, ownerConfirmState{ID: "c3", State: "succeeded", At: now.Add(-12 * time.Hour)})
	}); !ok {
		t.Fatal("primary pre-switch update failed")
	}
	if code, body := primary.doJSON(t, http.MethodPost, "/api/inbox/read", map[string]any{"ids": []string{convMain}}); code != http.StatusOK {
		t.Fatalf("primary pre-switch mark read: %d %v", code, body)
	}
	assertConvState(t, "before switch on primary (alpha)", primary, convMain, 250, "before-switch-final", 0, 4, 4, 1, 3)
	assertConvState(t, "before switch on primary (beta)", primary, convStandby, 150, "beta-before-switch", 1, 1, 0, 0, 0)

	// Switch out: primary -> standby.
	rig.ready(t)
	rig.failover(t, "drill")

	// Primary must be fenced; never both accept writes.
	if code, _ := primary.doJSON(t, http.MethodPost, "/api/inbox/read", map[string]any{"ids": []string{convMain}}); code != http.StatusServiceUnavailable {
		t.Fatalf("primary accepted write after promotion: HTTP %d", code)
	}
	assertConvState(t, "right after promotion on standby (alpha)", standby, convMain, 250, "before-switch-final", 0, 4, 4, 1, 3)
	assertConvState(t, "right after promotion on standby (beta)", standby, convStandby, 150, "beta-before-switch", 1, 1, 0, 0, 0)

	// Ordinary appRead on promoted standby must NOT overwrite DB with stale standby memory.
	standby.srv.currentExt().store.appRead("mock", map[string]extproto.ChatRead{"alpha": {Unread: 6}})
	assertConvState(t, "after appRead on promoted standby (alpha)", standby, convMain, 250, "before-switch-final", 2, 6, 4, 1, 3)

	// Mutate both conversations during standby operation (beta changes ONLY here).
	if _, ok := standby.srv.currentExt().store.update(convMain, func(c *InboxConv) {
		c.LastAt = time.Unix(350, 0)
		c.Preview = "during-standby"
		c.Confirms = append(c.Confirms, ownerConfirm{ID: "p2", At: now.Add(-1 * time.Hour)})
		c.ConfirmStates = append(c.ConfirmStates, ownerConfirmState{ID: "c4", State: "succeeded", At: now.Add(-30 * time.Minute)})
	}); !ok {
		t.Fatal("standby alpha update failed")
	}
	if _, ok := standby.srv.currentExt().store.update(convStandby, func(c *InboxConv) {
		c.LastAt = time.Unix(360, 0)
		c.Preview = "beta-during-standby"
		c.ConfirmStates = append(c.ConfirmStates, ownerConfirmState{ID: "bc1", State: "succeeded", At: now.Add(-20 * time.Minute)})
	}); !ok {
		t.Fatal("standby beta update failed")
	}
	if code, body := standby.doJSON(t, http.MethodPost, "/api/inbox/read", map[string]any{"ids": []string{convMain, convStandby}}); code != http.StatusOK {
		t.Fatalf("standby mark read: %d %v", code, body)
	}
	assertConvState(t, "before failback on standby (alpha)", standby, convMain, 350, "during-standby", 0, 6, 6, 2, 4)
	assertConvState(t, "before failback on standby (beta)", standby, convStandby, 360, "beta-during-standby", 0, 1, 1, 0, 1)

	// Return switch: standby -> primary.
	rig.failover(t, "failback")

	// Standby must reject writes again; never both accept writes.
	if code, _ := standby.doJSON(t, http.MethodPost, "/api/inbox/read", map[string]any{"ids": []string{convMain}}); code != http.StatusServiceUnavailable {
		t.Fatalf("standby accepted write after failback: HTTP %d", code)
	}
	assertConvState(t, "right after failback on primary (alpha)", primary, convMain, 350, "during-standby", 0, 6, 6, 2, 4)
	assertConvState(t, "right after failback on primary (beta)", primary, convStandby, 360, "beta-during-standby", 0, 1, 1, 0, 1)

	// Ordinary appRead on returned primary must NOT overwrite DB with pre-switch primary memory.
	primary.srv.currentExt().store.appRead("mock", map[string]extproto.ChatRead{
		"alpha": {Unread: 9},
		"beta":  {Unread: 2},
	})
	assertConvState(t, "after appRead on returned primary (alpha)", primary, convMain, 350, "during-standby", 3, 9, 6, 2, 4)
	assertConvState(t, "after appRead on returned primary (beta)", primary, convStandby, 360, "beta-during-standby", 1, 2, 1, 0, 1)

	// Mutate conversation, confirmations, and read marks after return.
	if _, ok := primary.srv.currentExt().store.update(convMain, func(c *InboxConv) {
		c.LastAt = time.Unix(450, 0)
		c.Preview = "after-return"
		c.ConfirmStates = append(c.ConfirmStates, ownerConfirmState{ID: "c5", State: "succeeded", At: now})
	}); !ok {
		t.Fatal("primary post-return update failed")
	}
	if code, body := primary.doJSON(t, http.MethodPost, "/api/inbox/read", map[string]any{"ids": []string{convMain}}); code != http.StatusOK {
		t.Fatalf("primary post-return mark read: %d %v", code, body)
	}
	assertConvState(t, "after post-return mutations on primary (alpha)", primary, convMain, 450, "after-return", 0, 9, 9, 2, 5)
	assertConvState(t, "after post-return mutations on primary (beta)", primary, convStandby, 360, "beta-during-standby", 1, 2, 1, 0, 1)
}

func TestHAReloadBlocksInFlightAndTimerStaleWrites(t *testing.T) {
	const (
		peerTok = "ha-inflight-peer-tok"
		convID1 = "mock:gamma"
	)
	now := time.Now().UTC().Truncate(time.Second)

	primary := newReloadTestHub(t, "hub-primary", "p-master", HAOptions{PeerToken: peerTok}, func(db *sql.DB) {
		must(t, putInboxConv(db, &InboxConv{
			ID: convID1, Ext: "mock", Chat: "gamma", Name: "Gamma", Kind: "group",
			LastAt: time.Unix(500, 0), Preview: "fresh-primary",
			AppUnread: 2, ReadBase: 2, Unread: 0,
			ConfirmStates: []ownerConfirmState{{ID: "k1", State: "succeeded", At: now}},
		}))
		// Seed a pending inbox draft and an outbox item on primary; neither may
		// be duplicated by rebuild, and pending draft must resume on new host.
		draftData, err := json.Marshal(storedInboxDraft{
			inboxDraft: inboxDraft{ID: "draft-1", Conv: convID1, Status: "pending"},
			CreatedAt:  now,
		})
		must(t, err)
		_, err = db.Exec(`INSERT INTO inbox_drafts(id, created_at, status, receipt, data) VALUES(?,?,?,?,?)`,
			"draft-1", now.Unix(), "pending", "", string(draftData))
		must(t, err)
		must(t, putOut(db, &OutboxItem{
			Ref: "out-1", Conv: convID1, Kind: extproto.KindAnswer, Text: "sent-once",
			State: extproto.DeliverySent, At: now, DoneAt: now,
		}))
	})
	standby := newReloadTestHub(t, "hub-standby", "s-master", HAOptions{
		Standby:    true,
		PrimaryURL: primary.ts.URL,
		PeerToken:  peerTok,
	}, func(db *sql.DB) {
		must(t, putInboxConv(db, &InboxConv{
			ID: convID1, Ext: "mock", Chat: "gamma", Name: "Gamma", Kind: "group",
			LastAt: time.Unix(100, 0), Preview: "stale-standby",
			AppUnread: 8, ReadBase: 0, Unread: 8,
		}))
	})

	// Seed a persisted action-echo hold on primary AFTER boot (simulating an
	// in-flight action echo when primary hands over) so the promoted standby's
	// new extHost recovers it once, just like a normal restart.
	holdData, err := json.Marshal(persistedActionEchoHold{
		Ext: larkxID, Conv: larkxID + ":heldchat", MsgID: "m-hold-1",
		In:     incomingMsg{ID: "m-hold-1", Chat: "heldchat", ChatName: "Held", Text: "held-msg", At: time.Unix(501, 0)},
		HeldAt: now,
	})
	must(t, err)
	_, err = primary.srv.currentSuper().db.Exec(
		`INSERT INTO ext_action_echo_holds(id, conv, msg_id, held_at, data) VALUES(?,?,?,?,?)`,
		"hold-1", larkxID+":heldchat", "m-hold-1", now.Unix(), string(holdData))
	must(t, err)

	rig := &keysRig{primary: primary, standby: standby}
	if code, body := primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
		"name": "hub-standby", "url": standby.ts.URL, "enable": true,
	}); code != http.StatusOK {
		t.Fatalf("register standby: %d %v", code, body)
	}

	// Capture old pointers and arm pre-swap timer + subUsageHub + docDraft + recall writer.
	oldExt := standby.srv.currentExt()
	oldStore := oldExt.store

	var timerFired atomic.Bool
	staleTimer := time.AfterFunc(30*time.Second, func() {
		timerFired.Store(true)
		oldStore.appRead("mock", map[string]extproto.ChatRead{"gamma": {Unread: 99}})
	})
	oldExt.actionEchoMu.Lock()
	oldExt.heldActionEchoes["stale-hold"] = &heldActionEcho{
		id:    "stale-hold",
		timer: staleTimer,
	}
	oldExt.actionEchoMu.Unlock()

	docCtx, docCancel := context.WithCancel(context.Background())
	oldExt.docDraftMu.Lock()
	oldExt.docDraftsByID = map[string]*activeDocDraft{"d-old": {id: "d-old", cancel: docCancel}}
	oldExt.docDraftMu.Unlock()

	// Seed a stale subUsageHub entry that simulates an in-flight collection.
	oldUsage := standby.srv.usageHub()
	oldUsage.mu.Lock()
	oldUsage.cacheLoaded = true
	oldUsage.acctState["stale-acct"] = &acctCacheEntry{
		lastGood:   &subUsageAccount{Provider: "test", Status: "ok", Windows: []subUsageWindow{{Label: "5H", UsedPercent: 10}}},
		lastGoodAt: now,
	}
	oldUsage.cacheGen++
	oldUsage.mu.Unlock()

	// Hammer concurrent GET /api/inbox and GET /api/ext during failover to verify
	// pointer swapping is race-free under -race.
	stopReads := make(chan struct{})
	var readWG sync.WaitGroup
	for range 2 {
		readWG.Add(1)
		go func() {
			defer readWG.Done()
			for {
				select {
				case <-stopReads:
					return
				default:
					_, _ = standby.doJSON(t, http.MethodGet, "/api/inbox", nil)
					_, _ = standby.doJSON(t, http.MethodGet, "/api/ext", nil)
				}
			}
		}()
	}

	rig.ready(t)
	rig.failover(t, "drill")
	close(stopReads)
	readWG.Wait()

	newExt := standby.srv.currentExt()
	if newExt == oldExt || newExt.store == oldStore {
		t.Fatal("promotion did not replace extHost/extStore with fresh instances")
	}
	if docCtx.Err() == nil {
		t.Fatal("in-flight docDraft context on old extHost was not canceled on swap")
	}

	// Verify the armed pre-swap action-echo timer was cancelled by stopForSwap
	// (Stop() returns false when already stopped) and never fired.
	if staleTimer.Stop() || timerFired.Load() {
		t.Fatal("pre-swap action-echo timer was not cancelled by stopForSwap")
	}
	oldExt.actionEchoMu.Lock()
	remHolds := len(oldExt.heldActionEchoes)
	oldExt.actionEchoMu.Unlock()
	if remHolds != 0 {
		t.Fatalf("oldExt still holds %d action-echo entries after swap", remHolds)
	}

	// Any late write on the detached oldStore must return an error (never look successful)
	// and must not corrupt the new DB or new in-memory store.
	if _, _, err := oldStore.changeConv(convID1, func(c *InboxConv) error {
		c.Preview = "corrupted-by-old-writer"
		return nil
	}); err == nil {
		t.Fatal("oldStore.changeConv unexpectedly succeeded on closed pre-swap DB")
	}
	if _, ok := oldStore.update(convID1, func(c *InboxConv) {
		c.Preview = "corrupted-by-old-update"
	}); ok {
		t.Fatal("oldStore.update unexpectedly reported ok=true on closed pre-swap DB")
	}
	if err := oldStore.writeKV("stale_kv", "bad"); err == nil {
		t.Fatal("oldStore.writeKV unexpectedly succeeded on closed pre-swap DB")
	}
	oldStore.appRead("mock", map[string]extproto.ChatRead{"gamma": {Unread: 77}})

	// Late persistCache from the retired old subUsageHub must be refused and not
	// write stale cache into the new DB.
	if oldUsage.persistCache(now) {
		t.Fatal("retired subUsageHub.persistCache unexpectedly returned true")
	}
	if raw, err := newExt.store.readKV(usageCacheKVKey); err != nil || raw != "" {
		t.Fatalf("retired subUsageHub polluted new DB kv: raw=%q err=%v", raw, err)
	}

	// Verify persisted action-echo hold was recovered once (table now empty),
	// outbox count stayed 1 (not duplicated), and pending draft resumes cleanly.
	var holdCount, outCount int
	must(t, standby.srv.currentSuper().db.QueryRow(`SELECT COUNT(*) FROM ext_action_echo_holds`).Scan(&holdCount))
	must(t, standby.srv.currentSuper().db.QueryRow(`SELECT COUNT(*) FROM ext_outbox`).Scan(&outCount))
	if holdCount != 0 {
		t.Fatalf("expected action-echo hold to be recovered on new host, remaining=%d", holdCount)
	}
	if outCount != 1 {
		t.Fatalf("expected 1 outbox row after rebuild (no duplicates), got %d", outCount)
	}
	newExt.advanceActionDrafts(now)
	newExt.draftMu.Lock()
	_, draftRestored := newExt.drafts["draft-1"]
	newExt.draftMu.Unlock()
	if !draftRestored {
		t.Fatal("pending inbox draft from incoming DB did not resume on new extHost")
	}

	// Verify the held echo message was actually replayed into the new host once
	// and the fresh conversation state remained intact (never reverted or corrupted).
	heldConv, ok := newExt.store.conv(larkxID + ":heldchat")
	if !ok || heldConv.Preview != "held-msg" {
		t.Fatalf("persisted action-echo hold was not replayed into new extHost: ok=%v conv=%+v", ok, heldConv)
	}
	dbConv := readInboxConvDB(t, standby.srv.currentSuper().db, convID1)
	if dbConv.Preview != "fresh-primary" || len(dbConv.ConfirmStates) != 1 {
		t.Fatalf("unexpected post-swap conversation state: %+v", dbConv)
	}
}

func TestHAReloadPreservesPreSwapDBWithRetention(t *testing.T) {
	hub := newReloadTestHub(t, "hub-keep", "master-tok", HAOptions{PeerToken: "keep-peer"}, func(db *sql.DB) {
		must(t, putInboxConv(db, &InboxConv{
			ID: "mock:wal", Ext: "mock", Chat: "wal", Name: "WAL", Kind: "group",
			LastAt: time.Unix(10, 0), Preview: "initial-row",
		}))
	})

	// Write a row that sits in the WAL without manual checkpoint before swap.
	if _, ok := hub.srv.currentExt().store.update("mock:wal", func(c *InboxConv) {
		c.LastAt = time.Unix(20, 0)
		c.Preview = "wal-before-swap"
	}); !ok {
		t.Fatal("update pre-swap WAL row failed")
	}
	// Create a distinct incoming snapshot DB from a second isolated temp hub.
	makeSnap := func(preview string) (string, string) {
		src := newReloadTestHub(t, "hub-src", "src-tok", HAOptions{PeerToken: "keep-peer"}, func(db *sql.DB) {
			must(t, putInboxConv(db, &InboxConv{
				ID: "mock:wal", Ext: "mock", Chat: "wal", Name: "WAL", Kind: "group",
				LastAt: time.Unix(99, 0), Preview: preview,
			}))
		})
		path, _, sha, cleanup, err := src.ha.buildConsistentDBSnapshotFile(t.Context())
		must(t, err)
		t.Cleanup(cleanup)
		return path, sha
	}

	// Failure case 1: an open read transaction on herd.db blocks TRUNCATE checkpoint;
	// the switch MUST abort before overwriting herd.db.
	blockerDB, err := sql.Open("sqlite", filepath.Join(hub.dir, "herd.db"))
	must(t, err)
	tx, err := blockerDB.Begin()
	must(t, err)
	var dummy int
	must(t, tx.QueryRow(`SELECT COUNT(*) FROM ext_convs`).Scan(&dummy))
	snapBlocked, shaBlocked := makeSnap("should-not-install")
	if err := hub.srv.reloadFromHASnapshotWithSHA(snapBlocked, shaBlocked); err == nil {
		t.Fatal("reloadFromHASnapshotWithSHA succeeded despite blocked WAL checkpoint")
	}
	_ = tx.Rollback()
	_ = blockerDB.Close()
	if got := readInboxConvDB(t, hub.srv.currentSuper().db, "mock:wal").Preview; got != "wal-before-swap" {
		t.Fatalf("blocked checkpoint still modified live DB: preview=%q", got)
	}

	// Failure case 2: symlink at ha-prev-db makes preservation fail; switch MUST
	// abort before closing or overwriting herd.db.
	prevDirPath := filepath.Join(hub.dir, haPrevDBDir)
	must(t, os.RemoveAll(prevDirPath))
	must(t, os.Symlink(t.TempDir(), prevDirPath))
	if err := hub.srv.reloadFromHASnapshotWithSHA(snapBlocked, shaBlocked); err == nil {
		t.Fatal("reloadFromHASnapshotWithSHA succeeded despite symlinked ha-prev-db")
	}
	if got := readInboxConvDB(t, hub.srv.currentSuper().db, "mock:wal").Preview; got != "wal-before-swap" {
		t.Fatalf("symlinked ha-prev-db still modified live DB: preview=%q", got)
	}
	must(t, os.Remove(prevDirPath))
	// Reopen DB for clean state after closed-DB failure test by using a fresh hub.
	hub2 := newReloadTestHub(t, "hub-keep-2", "master-tok", HAOptions{PeerToken: "keep-peer"}, func(db *sql.DB) {
		must(t, putInboxConv(db, &InboxConv{
			ID: "mock:wal", Ext: "mock", Chat: "wal", Name: "WAL", Kind: "group",
			LastAt: time.Unix(20, 0), Preview: "wal-before-swap-2",
		}))
	})
	liveDBPath := filepath.Join(hub2.dir, "herd.db")
	origFI, err := os.Stat(liveDBPath)
	must(t, err)

	// Perform swap #1 and verify the kept pre-swap DB.
	snap1, sha1 := makeSnap("after-swap-1")
	must(t, hub2.srv.reloadFromHASnapshotWithSHA(snap1, sha1))

	entries, err := os.ReadDir(filepath.Join(hub2.dir, haPrevDBDir))
	must(t, err)
	if len(entries) != 1 {
		t.Fatalf("expected 1 preserved DB after first swap, got %d", len(entries))
	}
	keptPath := filepath.Join(hub2.dir, haPrevDBDir, entries[0].Name())
	keptFI, err := os.Stat(keptPath)
	must(t, err)
	newLiveFI, err := os.Stat(liveDBPath)
	must(t, err)
	if os.SameFile(keptFI, newLiveFI) {
		t.Fatal("kept pre-swap DB shares inode with new live herd.db")
	}
	if keptFI.Mode().Perm() != origFI.Mode().Perm() {
		t.Fatalf("kept DB permissions %o != original %o", keptFI.Mode().Perm(), origFI.Mode().Perm())
	}
	shaBeforePostWrites, _, err := hashLocalRegularFile(keptPath)
	must(t, err)

	// Write more data to the live herd.db AFTER the swap; kept file must not change!
	if _, ok := hub2.srv.currentExt().store.update("mock:wal", func(c *InboxConv) {
		c.LastAt = time.Unix(200, 0)
		c.Preview = "mutated-after-swap-1"
	}); !ok {
		t.Fatal("post-swap update failed")
	}
	shaAfterPostWrites, _, err := hashLocalRegularFile(keptPath)
	must(t, err)
	if shaBeforePostWrites != shaAfterPostWrites {
		t.Fatalf("kept pre-swap DB changed after post-swap live writes: %s != %s", shaBeforePostWrites, shaAfterPostWrites)
	}

	// Verify kept DB passes PRAGMA integrity_check and has the WAL pre-swap row!
	keptDB, err := sql.Open("sqlite", keptPath+"?mode=ro")
	must(t, err)
	var integrity string
	must(t, keptDB.QueryRow(`PRAGMA integrity_check`).Scan(&integrity))
	if integrity != "ok" {
		t.Fatalf("kept pre-swap DB integrity_check = %q, want ok", integrity)
	}
	if got := readInboxConvDB(t, keptDB, "mock:wal").Preview; got != "wal-before-swap-2" {
		t.Fatalf("kept pre-swap DB preview = %q, want wal-before-swap-2", got)
	}
	_ = keptDB.Close()

	// Perform 4 more swaps (total 5) and verify fixed retention keeps at most haPrevDBKeep (3).
	for i := 2; i <= 5; i++ {
		snapN, shaN := makeSnap(fmt.Sprintf("after-swap-%d", i))
		must(t, hub2.srv.reloadFromHASnapshotWithSHA(snapN, shaN))
	}
	entries, err = os.ReadDir(filepath.Join(hub2.dir, haPrevDBDir))
	must(t, err)
	if len(entries) != haPrevDBKeep {
		t.Fatalf("expected %d kept pre-swap DBs after 5 swaps, got %d", haPrevDBKeep, len(entries))
	}
	// Release live lock and verify offline startup cleanup leaves ha-prev-db untouched.
	hub2.srv.currentSuper().releaseHubLiveLock()
	removeStandbyLeftovers(hub2.dir)
	removeSwitchLeftovers(hub2.dir, false)
	entriesAfterClean, err := os.ReadDir(filepath.Join(hub2.dir, haPrevDBDir))
	must(t, err)
	if len(entriesAfterClean) != haPrevDBKeep {
		t.Fatalf("offline cleanup removed kept pre-swap DBs: got %d, want %d", len(entriesAfterClean), haPrevDBKeep)
	}
}

func TestHAReloadResetsAllDBBackedState(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	hub := newReloadTestHub(t, "hub-old", "m-tok", HAOptions{PeerToken: "p-tok"}, func(db *sql.DB) {
		_, err := db.Exec(`INSERT INTO kv(k,v) VALUES('agent_names',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, `{"p-old":"worker-old"}`)
		must(t, err)
		_, err = db.Exec(`INSERT INTO kv(k,v) VALUES('agent_runs',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, `{"p-old":["old-model","low"]}`)
		must(t, err)
		_, err = db.Exec(`INSERT INTO kv(k,v) VALUES('session_marks',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, `{"s-old":{"pinned":true}}`)
		must(t, err)
		_, err = db.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, upgradeRunKVKey, `{"run":"old-run","tag":"v1"}`)
		must(t, err)
		_, err = db.Exec(`INSERT INTO pane_seen(pane,session,completion_seq,done,done_since,seen,seen_at,first_seen_at,used_at,user_created,updated_at) VALUES('p-old','s-old',1,1,1,1,1,1,1,0,1)`)
		must(t, err)
	})
	// Force lazy caches to load pre-swap state into memory.
	hub.srv.marks.Lock()
	must(t, hub.srv.loadMarksLocked(t.Context()))
	hub.srv.marks.Unlock()
	hub.srv.upgradeRun.mu.Lock()
	hub.srv.loadUpgradeRunLocked()
	hub.srv.upgradeRun.mu.Unlock()
	hub.srv.larkPerm.mu.Lock()
	hub.srv.larkPerm.mem = map[string]larkPermApplied{"doc-old": {Perm: "view", AppliedAt: now.Unix()}}
	hub.srv.larkPerm.mu.Unlock()

	src := newReloadTestHub(t, "hub-new", "m-tok", HAOptions{PeerToken: "p-tok"}, func(db *sql.DB) {
		_, err := db.Exec(`INSERT INTO kv(k,v) VALUES('agent_names',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, `{"p-new":"worker-new"}`)
		must(t, err)
		_, err = db.Exec(`INSERT INTO kv(k,v) VALUES('agent_runs',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, `{"p-new":["new-model","high"]}`)
		must(t, err)
		_, err = db.Exec(`INSERT INTO kv(k,v) VALUES('session_marks',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, `{"s-new":{"pinned":true}}`)
		must(t, err)
		_, err = db.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, upgradeRunKVKey, `{"run":"new-run","tag":"v2"}`)
		must(t, err)
		_, err = db.Exec(`INSERT INTO pane_seen(pane,session,completion_seq,done,done_since,seen,seen_at,first_seen_at,used_at,user_created,updated_at) VALUES('p-new','s-new',2,1,2,1,2,2,2,0,2)`)
		must(t, err)
	})
	snap, _, sha, cleanup, err := src.ha.buildConsistentDBSnapshotFile(t.Context())
	must(t, err)
	defer cleanup()

	must(t, hub.srv.reloadFromHASnapshotWithSHA(snap, sha))

	// 1. Herdr names & runs must replace (not merge), and next write must not revive p-old.
	if got := hub.srv.herdr.namedFor("p-old"); got != "" {
		t.Fatalf("stale agent_name survived reload: %q", got)
	}
	if got := hub.srv.herdr.namedFor("p-new"); got != "worker-new" {
		t.Fatalf("new agent_name missing after reload: %q", got)
	}
	hub.srv.herdr.Remember("p-extra", "worker-extra")
	var rawNames string
	must(t, hub.srv.currentSuper().db.QueryRow(`SELECT v FROM kv WHERE k='agent_names'`).Scan(&rawNames))
	if strings.Contains(rawNames, "p-old") || !strings.Contains(rawNames, "p-new") {
		t.Fatalf("agent_names after Remember contained stale entry: %s", rawNames)
	}

	hub.srv.herdr.mu.RLock()
	_, hasOldRun := hub.srv.herdr.runs["p-old"]
	newRun := hub.srv.herdr.runs["p-new"]
	hub.srv.herdr.mu.RUnlock()
	if hasOldRun || newRun != [2]string{"new-model", "high"} {
		t.Fatalf("agent_runs after reload: hasOld=%v new=%v", hasOldRun, newRun)
	}

	// 2. seenPanes must replace stale entries.
	hub.srv.seen.mu.Lock()
	_, hasOldSeen := hub.srv.seen.entries["p-old"]
	_, hasNewSeen := hub.srv.seen.entries["p-new"]
	hub.srv.seen.mu.Unlock()
	if hasOldSeen || !hasNewSeen {
		t.Fatalf("seenPanes after reload: hasOld=%v hasNew=%v", hasOldSeen, hasNewSeen)
	}

	// 3. sessionMarks must reset and reload s-new (not s-old).
	hub.srv.marks.Lock()
	must(t, hub.srv.loadMarksLocked(t.Context()))
	_, hasOldMark := hub.srv.marks.m["s-old"]
	_, hasNewMark := hub.srv.marks.m["s-new"]
	hub.srv.marks.Unlock()
	if hasOldMark || !hasNewMark {
		t.Fatalf("sessionMarks after reload: hasOld=%v hasNew=%v", hasOldMark, hasNewMark)
	}

	// 4. upgradeRun must reset and reload new-run.
	hub.srv.upgradeRun.mu.Lock()
	hub.srv.loadUpgradeRunLocked()
	gotRun := hub.srv.upgradeRun.cur.Run
	hub.srv.upgradeRun.mu.Unlock()
	if gotRun != "new-run" {
		t.Fatalf("upgradeRun after reload = %q, want new-run", gotRun)
	}

	// 5. larkPerm.mem must be cleared.
	hub.srv.larkPerm.mu.Lock()
	permLen := len(hub.srv.larkPerm.mem)
	hub.srv.larkPerm.mu.Unlock()
	if permLen != 0 {
		t.Fatalf("larkPerm.mem not cleared after reload: len=%d", permLen)
	}
}

func TestHAReloadTimingScale(t *testing.T) {
	const (
		peerTok   = "ha-timing-peer-tok"
		convCount = 300
	)
	now := time.Now().UTC().Truncate(time.Second)

	primary := newReloadTestHub(t, "hub-primary", "p-master", HAOptions{PeerToken: peerTok}, func(db *sql.DB) {
		for i := range convCount {
			id := fmt.Sprintf("mock:chat-%03d", i)
			c := InboxConv{
				ID: id, Ext: "mock", Chat: fmt.Sprintf("chat-%03d", i),
				Name: fmt.Sprintf("Chat %03d", i), Kind: "group",
				LastAt: time.Unix(int64(1000+i), 0), Preview: fmt.Sprintf("msg-%03d", i),
				AppUnread: i % 5, ReadBase: 0, Unread: i % 5,
			}
			if i < 65 {
				c.ConfirmStates = []ownerConfirmState{{ID: fmt.Sprintf("cf-%03d", i), State: "succeeded", At: now}}
			}
			must(t, putInboxConv(db, &c))
		}
	})
	standby := newReloadTestHub(t, "hub-standby", "s-master", HAOptions{
		Standby:    true,
		PrimaryURL: primary.ts.URL,
		PeerToken:  peerTok,
	}, func(db *sql.DB) {
		for i := range convCount {
			id := fmt.Sprintf("mock:chat-%03d", i)
			must(t, putInboxConv(db, &InboxConv{
				ID: id, Ext: "mock", Chat: fmt.Sprintf("chat-%03d", i),
				Name: fmt.Sprintf("Chat %03d", i), Kind: "group",
				LastAt: time.Unix(100, 0), Preview: "old",
			}))
		}
	})

	rig := &keysRig{primary: primary, standby: standby}
	if code, body := primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{
		"name": "hub-standby", "url": standby.ts.URL, "enable": true,
	}); code != http.StatusOK {
		t.Fatalf("register standby: %d %v", code, body)
	}
	rig.ready(t)

	outStart := time.Now()
	rig.failover(t, "drill")
	outDur := time.Since(outStart)

	// Measure standalone newExtHost reload time directly on the 300-conv DB.
	extReloadStart := time.Now()
	_ = newExtHost(standby.srv, standby.srv.currentSuper(), standby.dir)
	extReloadDur := time.Since(extReloadStart)

	backStart := time.Now()
	rig.failover(t, "failback")
	backDur := time.Since(backStart)

	t.Logf("scale=%d convs (65 confirms): drill_out=%v failback=%v newExtHost_reload=%v",
		convCount, outDur.Round(time.Millisecond), backDur.Round(time.Millisecond), extReloadDur.Round(time.Millisecond))
}
