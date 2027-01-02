package duomu

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func seedPendingFixture(t *testing.T, sp *Super, now time.Time) {
	t.Helper()
	convs := []*InboxConv{
		{ID: "larkx:dm1", Ext: larkxID, Chat: "dm1", Name: "同事甲", Kind: "dm", LastAt: now, Unread: 1, AppUnread: 1},
		{ID: "larkx:g-atme", Ext: larkxID, Chat: "g-atme", Name: "值班群", Kind: "group", LastAt: now, Unread: 2, AppUnread: 2, AtMe: true},
		{ID: "larkx:g-plain", Ext: larkxID, Chat: "g-plain", Name: "普通群", Kind: "group", LastAt: now, Unread: 3, AppUnread: 3},
		{ID: "larkx:doc1", Ext: larkxID, Chat: "doc1", Name: "需求文档", Kind: "doc", LastAt: now, Unread: 1, AppUnread: 1},
		{ID: "larkx:dm-muted", Ext: larkxID, Chat: "dm-muted", Name: "免打扰单聊", Kind: "dm", LastAt: now, Unread: 1, AppUnread: 1, Muted: true},
		{ID: "wechat:w1", Ext: "wechat", Chat: "w1", Name: "微信联系", Kind: "dm", LastAt: now, Unread: 4, AppUnread: 4},
	}
	for _, c := range convs {
		seedTestConv(sp.s.currentExt().store, c)
	}
}

func larkPendingIDList(items []InboxPendingItem) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.ID)
	}
	return out
}

func TestLarkPendingSwitchMatrix(t *testing.T) {
	sp, _, _ := setupClearPendingServer(t)
	now := time.Now().UTC().Truncate(time.Second)
	seedPendingFixture(t, sp, now)

	// Both switches off (default): nothing external enters the main chat surface.
	if got := larkPendingIDList(sp.s.inboxPending()); len(got) != 0 {
		t.Fatalf("default off: inboxPending = %v, want empty", got)
	}

	// Chat switch only: direct chats and @me groups, nothing else.
	setLarkPendingSwitches(t, sp, true, false)
	got := larkPendingIDList(sp.s.inboxPending())
	want := []string{"larkx:dm1", "larkx:g-atme"}
	if !equalStrings(got, want) {
		t.Fatalf("chat only: inboxPending = %v, want %v", got, want)
	}

	// Document switch only: document comments alone.
	setLarkPendingSwitches(t, sp, false, true)
	got = larkPendingIDList(sp.s.inboxPending())
	want = []string{"larkx:doc1"}
	if !equalStrings(got, want) {
		t.Fatalf("doc only: inboxPending = %v, want %v", got, want)
	}

	// Both on: dm + @me group + doc; plain group, muted chat, WeChat still excluded.
	setLarkPendingSwitches(t, sp, true, true)
	got = larkPendingIDList(sp.s.inboxPending())
	want = []string{"larkx:dm1", "larkx:doc1", "larkx:g-atme"}
	if !equalStrings(got, want) {
		t.Fatalf("both on: inboxPending = %v, want %v", got, want)
	}

	// Back to off: the surface empties even though the store still holds unread items.
	setLarkPendingSwitches(t, sp, false, false)
	if got := larkPendingIDList(sp.s.inboxPending()); len(got) != 0 {
		t.Fatalf("back off: inboxPending = %v, want empty", got)
	}
}

func TestClearPendingRejectsNonAdmittedChannelsWhenSwitchesOff(t *testing.T) {
	sp, _, _ := setupClearPendingServer(t)
	now := time.Now().UTC().Truncate(time.Second)
	seedPendingFixture(t, sp, now)

	code, raw := postJSON(t, sp.s.superClearPending, "/api/super/clear-pending", clearPendingReq{
		InboxIDs: []string{"larkx:dm1", "larkx:g-atme", "larkx:doc1", "larkx:g-plain", "wechat:w1", "larkx:nonexistent"},
	})
	if code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", code, string(raw))
	}
	var res clearPendingResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	if res.InboxRead != 0 || res.Cleared != 0 || res.FailedCount != 6 {
		t.Fatalf("switches off: result = %+v, want all 6 refused", res)
	}
	if len(res.InboxClearedIDs) != 0 || len(res.SyncWarnings) != 0 {
		t.Fatalf("switches off: cleared=%v warnings=%v, want none", res.InboxClearedIDs, res.SyncWarnings)
	}
	// The refused conversations keep their unread state.
	for _, id := range []string{"larkx:dm1", "wechat:w1"} {
		c, ok := sp.s.currentExt().store.conv(id)
		if !ok || c.Unread == 0 {
			t.Fatalf("%s should remain unread after refusal", id)
		}
	}
}

func TestClearPendingLarkChatAdmissionAndReadConvsFailure(t *testing.T) {
	sp, _, _ := setupClearPendingServer(t)
	now := time.Now().UTC().Truncate(time.Second)
	seedPendingFixture(t, sp, now)
	setLarkPendingSwitches(t, sp, true, false)

	// Direct readConvs failure reporting (missing id) is surfaced, not swallowed.
	marked, failed := sp.s.currentExt().readConvs([]string{"larkx:missing"})
	if len(marked) != 0 || len(failed) != 1 || failed[0] != "larkx:missing" {
		t.Fatalf("readConvs missing id: marked=%v failed=%v", marked, failed)
	}

	code, raw := postJSON(t, sp.s.superClearPending, "/api/super/clear-pending", clearPendingReq{
		InboxIDs: []string{"larkx:dm1", "larkx:g-atme", "larkx:g-plain", "larkx:doc1", "wechat:w1"},
	})
	if code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", code, string(raw))
	}
	var res clearPendingResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	// Only the dm and the @me group are admissible; plain group, doc and WeChat fail.
	if res.InboxRead != 2 || res.FailedCount != 3 {
		t.Fatalf("chat switch: result = %+v, want 2 read / 3 failed", res)
	}
	if !equalStrings(res.InboxClearedIDs, []string{"larkx:dm1", "larkx:g-atme"}) {
		t.Fatalf("inbox_cleared_ids = %v", res.InboxClearedIDs)
	}
	if len(res.InboxRestorable) != 2 {
		t.Fatalf("restorable = %+v, want 2 entries", res.InboxRestorable)
	}
	if c, _ := sp.s.currentExt().store.conv("larkx:dm1"); c.Unread != 0 {
		t.Fatalf("dm1 should be marked read, got unread=%d", c.Unread)
	}
	if c, _ := sp.s.currentExt().store.conv("wechat:w1"); c.Unread != 4 {
		t.Fatalf("wechat unread changed: %d", c.Unread)
	}
}

// installFailingLarkDocRun registers a larkx run whose read_many RPC always
// fails, so document local marks succeed while Feishu read-back cannot confirm.
func installFailingLarkDocRun(t *testing.T, sp *Super, account string) {
	t.Helper()
	hubConn, connectorConn := net.Pipe()
	t.Cleanup(func() {
		hubConn.Close()
		connectorConn.Close()
	})
	remote := extproto.NewPeer(connectorConn, connectorConn, "doc-fail", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MInboxLarkDoc {
			t.Errorf("unexpected connector call %s", method)
		}
		return nil, extproto.Errorf("hub_unavailable", "fixture offline")
	}, nil)
	go remote.Serve(t.Context())
	manifest := fakeManifest(larkxID, "receive")
	manifest.Contributes.Connector.Capabilities = append(manifest.Contributes.Connector.Capabilities, capLarkDoc)
	local := extproto.NewPeer(hubConn, hubConn, "hub", nil, nil)
	go local.Serve(t.Context())
	run := &extRun{
		h:      sp.s.currentExt(),
		man:    manifest,
		peer:   local,
		proc:   extProcState{State: extRunning},
		status: extproto.Status{State: extproto.StateOK, AccountID: account},
	}
	sp.s.currentExt().mu.Lock()
	sp.s.currentExt().cat[larkxID], sp.s.currentExt().runs[larkxID] = manifest, run
	sp.s.currentExt().mu.Unlock()
}

func TestClearPendingLarkDocSyncWarningAndLocalFailure(t *testing.T) {
	t.Run("read-back failure is a warning, local clear still counts", func(t *testing.T) {
		sp, _, _ := setupClearPendingServer(t)
		now := time.Now().UTC().Truncate(time.Second)
		seedTestConv(sp.s.currentExt().store, &InboxConv{
			ID: "larkx:doc-sync", Ext: larkxID, Chat: "doc-sync", Name: "评审文档", Kind: "doc",
			LastAt: now, Unread: 1, AppUnread: 1,
			Doc: &extproto.LarkDocSource{Account: "acct-1", Token: "tok1"},
		})
		setLarkPendingSwitches(t, sp, false, true)
		installFailingLarkDocRun(t, sp, "acct-1")
		// An unread document notice is what markLarkDocRead tries to sync back.
		sp.s.currentExt().store.addMsg(InboxMsg{
			ID:        "doc:n1",
			Conv:      "larkx:doc-sync",
			At:        now,
			Text:      "文档评论",
			DocNotice: &extproto.LarkDocNotice{ID: "n1", FeedID: "feed1", Unread: true},
		})

		code, raw := postJSON(t, sp.s.superClearPending, "/api/super/clear-pending", clearPendingReq{
			InboxIDs: []string{"larkx:doc-sync"},
		})
		if code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", code, string(raw))
		}
		var res clearPendingResult
		if err := json.Unmarshal(raw, &res); err != nil {
			t.Fatal(err)
		}
		if res.InboxRead != 1 || res.FailedCount != 0 {
			t.Fatalf("sync warning result = %+v, want 1 local read / 0 failed", res)
		}
		if len(res.SyncWarnings) != 1 || res.SyncWarnings[0] != "larkx:doc-sync" {
			t.Fatalf("sync_warnings = %v, want [larkx:doc-sync]", res.SyncWarnings)
		}
		if len(res.InboxClearedIDs) != 1 || res.InboxClearedIDs[0] != "larkx:doc-sync" {
			t.Fatalf("inbox_cleared_ids = %v", res.InboxClearedIDs)
		}
		if c, _ := sp.s.currentExt().store.conv("larkx:doc-sync"); c.Unread != 0 {
			t.Fatalf("local mark should land, unread = %d", c.Unread)
		}
	})

	t.Run("local mark failure is failed_count, never skipped_gone", func(t *testing.T) {
		sp, _, dbPath := setupClearPendingServer(t)
		now := time.Now().UTC().Truncate(time.Second)
		seedTestConv(sp.s.currentExt().store, &InboxConv{
			ID: "larkx:doc-local", Ext: larkxID, Chat: "doc-local", Name: "本地失败文档", Kind: "doc",
			LastAt: now, Unread: 1, AppUnread: 1,
		})
		setLarkPendingSwitches(t, sp, false, true)
		// Closing the DB makes the local document mark fail with a non-sync error.
		if err := sp.db.Close(); err != nil {
			t.Fatalf("close db: %v", err)
		}
		t.Cleanup(func() {
			if reopened, err := openDB(dbPath); err == nil {
				reopened.Close()
			}
		})

		code, raw := postJSON(t, sp.s.superClearPending, "/api/super/clear-pending", clearPendingReq{
			InboxIDs: []string{"larkx:doc-local"},
		})
		if code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", code, string(raw))
		}
		var res clearPendingResult
		if err := json.Unmarshal(raw, &res); err != nil {
			t.Fatal(err)
		}
		if res.InboxRead != 0 || res.FailedCount != 1 || res.SkippedGone != 0 {
			t.Fatalf("local failure result = %+v, want failed_count=1 with no optimistic clear", res)
		}
		if len(res.InboxClearedIDs) != 0 || len(res.SyncWarnings) != 0 {
			t.Fatalf("nothing should be optimistically cleared: %+v", res)
		}
	})
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestLarkPendingSwitchesAreHubOnlyNotProgramConfig(t *testing.T) {
	man := newTestLarkManifest(t)
	defaults := man.configWithDefaults(nil)
	if on, _ := defaults[larkMainPendingChatKey].(bool); on {
		t.Fatalf("chat switch must default to false, got %v", defaults[larkMainPendingChatKey])
	}
	if on, _ := defaults[larkMainPendingDocKey].(bool); on {
		t.Fatalf("doc switch must default to false, got %v", defaults[larkMainPendingDocKey])
	}
	// Flipping either hub-only switch must not change what the extension program receives.
	chatOn := man.configWithDefaults(map[string]any{larkMainPendingChatKey: true})
	docOn := man.configWithDefaults(map[string]any{larkMainPendingDocKey: true})
	bothOn := man.configWithDefaults(map[string]any{larkMainPendingChatKey: true, larkMainPendingDocKey: true})
	base := man.programConfig(defaults)
	for name, cfg := range map[string]map[string]any{"chat": chatOn, "doc": docOn, "both": bothOn} {
		if !sameJSON(base, man.programConfig(cfg)) {
			t.Fatalf("%s on leaked a hub-only switch into program config: %s", name, man.programConfig(cfg))
		}
	}
}

func newTestLarkManifest(t *testing.T) *ExtManifest {
	t.Helper()
	cat, err := extCatalog()
	if err != nil {
		t.Fatalf("extCatalog: %v", err)
	}
	for _, m := range cat {
		if m.ID == larkxID {
			return m
		}
	}
	t.Fatal("larkx manifest missing from catalog")
	return nil
}

// pendingSigHarness wires one fresh server plus a subscriber for one subtest.
func pendingSigHarness(t *testing.T) (*Super, func(), func(string), func()) {
	t.Helper()
	sp, _, _ := setupClearPendingServer(t)
	sub, unsub := sp.subscribe()
	drain := func() {
		for {
			select {
			case <-sub:
			default:
				return
			}
		}
	}
	expect := func(label string) {
		t.Helper()
		select {
		case <-sub:
		case <-time.After(200 * time.Millisecond):
			t.Fatalf("%s: expected super subscriber notification", label)
		}
	}
	return sp, drain, expect, func() { unsub() }
}

// TestPendingSignatureStaysInSyncAfterFileIncoming guards the r1 P1: a
// fileIncoming push must update the dedup signature, otherwise the next
// appRead/clear/switch transition is silently dropped as a duplicate frame.
func TestPendingSignatureStaysInSyncAfterFileIncoming(t *testing.T) {
	// Case A: after a normal clear primes the empty signature, a later
	// fileIncoming/appRead cycle must not be deduplicated against that signature.
	t.Run("appRead after fileIncoming is not deduplicated away", func(t *testing.T) {
		sp, drain, expect, unsub := pendingSigHarness(t)
		defer unsub()
		now := time.Now().UTC().Truncate(time.Second)
		setLarkPendingSwitches(t, sp, true, false)
		drain() // the switch flip itself pushes one frame
		man := &ExtManifest{ID: "larkx", Name: "飞书"}
		fileDM := func(id string, at time.Time, muted *bool) {
			t.Helper()
			if _, trig, err := sp.s.currentExt().fileIncoming(man, incomingMsg{
				Chat: "c-a", ChatKind: "dm", ChatName: "同事",
				Sender: "u1", SenderName: "同事", ID: id,
				Text: "核对一下", At: at, Live: true, Muted: muted,
			}); err != nil {
				t.Fatalf("fileIncoming: %v", err)
			} else if trig != nil {
				t.Fatalf("closed dm must not produce a trigger, got %+v", trig)
			}
		}
		// Prime round: a full admit/clear cycle writes the empty "null" signature.
		fileDM("msg-a-1", now, nil)
		expect("prime fileIncoming admits dm")
		drain()
		sp.s.currentExt().store.appRead("larkx", map[string]extproto.ChatRead{"c-a": {Unread: 0}})
		expect("prime appRead(0) pushes and caches the empty signature")
		if pend := sp.s.inboxPending(); pend != nil {
			t.Fatalf("prime clear: inboxPending = %+v, want nil", pend)
		}
		// Failing round: another incoming then read must push again, not match the cached empty signature.
		drain()
		fileDM("msg-a-2", now.Add(time.Second), nil)
		expect("second fileIncoming re-admits dm")
		drain()
		sp.s.currentExt().store.appRead("larkx", map[string]extproto.ChatRead{"c-a": {Unread: 0}})
		expect("second appRead(0) must not be deduplicated against the cached empty signature")
		if pend := sp.s.inboxPending(); pend != nil {
			t.Fatalf("after second appRead(0) inboxPending = %+v, want nil", pend)
		}
	})

	// Case B: empty store -> enable -> incoming -> disable must always emit the clearing frame.
	t.Run("switching opt-in off after fileIncoming force-pushes clear", func(t *testing.T) {
		sp, drain, expect, unsub := pendingSigHarness(t)
		defer unsub()
		now := time.Now().UTC().Truncate(time.Second)
		setLarkPendingSwitches(t, sp, true, false)
		drain()
		man := &ExtManifest{ID: "larkx", Name: "飞书"}
		if _, _, err := sp.s.currentExt().fileIncoming(man, incomingMsg{
			Chat: "c-b", ChatKind: "dm", ChatName: "同事",
			Sender: "u1", SenderName: "同事", ID: "msg-b-1",
			Text: "核对一下", At: now, Live: true,
		}); err != nil {
			t.Fatalf("fileIncoming: %v", err)
		}
		expect("fileIncoming admits dm")
		drain()
		setLarkPendingSwitches(t, sp, false, false)
		expect("switching opt-in off force-pushes the clearing frame")
		if pend := sp.s.inboxPending(); len(pend) != 0 {
			t.Fatalf("switch off: inboxPending = %+v, want empty", pend)
		}
	})

	// Case C: a candidate dm turning muted via fileIncoming must push to leave the bar.
	t.Run("candidate turning muted pushes to leave pending", func(t *testing.T) {
		sp, drain, expect, unsub := pendingSigHarness(t)
		defer unsub()
		now := time.Now().UTC().Truncate(time.Second)
		setLarkPendingSwitches(t, sp, true, false)
		drain()
		man := &ExtManifest{ID: "larkx", Name: "飞书"}
		in := func(id string, at time.Time, muted *bool) {
			if _, trig, err := sp.s.currentExt().fileIncoming(man, incomingMsg{
				Chat: "c-c", ChatKind: "dm", ChatName: "同事",
				Sender: "u1", SenderName: "同事", ID: id,
				Text: "核对一下", At: at, Live: true, Muted: muted,
			}); err != nil {
				t.Fatalf("fileIncoming: %v", err)
			} else if trig != nil {
				t.Fatalf("closed dm must not produce a trigger, got %+v", trig)
			}
		}
		in("msg-c-1", now, nil)
		expect("fileIncoming admits dm")
		drain()
		in("msg-c-2", now.Add(time.Second), boolPtr(true))
		expect("muted transition pushes to remove the conversation from pending")
		if pend := sp.s.inboxPending(); len(pend) != 0 {
			t.Fatalf("muted dm must leave inboxPending, got %+v", pend)
		}
	})
}
