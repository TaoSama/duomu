package duomu

import (
	"context"
	"encoding/json"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestInboxRecentKnownSelectsOnlyDeficientIdentities(t *testing.T) {
	at := time.Now()
	stored := []InboxMsg{
		{ID: "no-name", Sender: "ou_1", At: at, Avatar: "https://img/1.png"},
		{ID: "no-avatar", Sender: "ou_2", SenderName: "陈敏", At: at},
		{ID: "complete", Sender: "ou_3", SenderName: "林悦", Avatar: "https://img/3.png", At: at},
		{ID: "no-sender", SenderName: "无名", At: at},
		{ID: "out-ref", Sender: "ou_4", Ref: "r1", At: at},
		{ID: "out:r1", Ref: "r1", At: at},
	}
	outs := map[string]*OutboxItem{"r1": {Ref: "r1", MessageID: "native-r1"}}
	got := inboxRecentKnown(stored, outs)
	want := []extproto.InboxRecentKnown{
		{ID: "no-name", Sender: "ou_1"},
		{ID: "no-avatar", Sender: "ou_2"},
		{ID: "native-r1", Sender: "ou_4"},
	}
	if len(got) != len(want) {
		t.Fatalf("known = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("known[%d] = %+v, want %+v (all=%+v)", i, got[i], want[i], got)
		}
	}
}

func TestBackfillMsgIdentityJSONSetIsAtomicAndIdempotent(t *testing.T) {
	db, err := openDB(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st := &extStore{db: db}
	msg := InboxMsg{Conv: "lark-bot:app/g1", ID: "old-1", At: time.Now(), Sender: "ou_chen", Text: "旧正文"}
	if _, err := putInboxMsg(db, msg); err != nil {
		t.Fatal(err)
	}
	changes := func() int {
		t.Helper()
		var n int
		if err := db.QueryRow("SELECT total_changes()").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := changes()
	if err := st.backfillMsgIdentity(msg.Conv, msg.ID, "陈敏", "https://img/chen.png"); err != nil {
		t.Fatal(err)
	}
	if changes()-before == 0 {
		t.Fatal("expected the first backfill to write")
	}
	var raw string
	if err := db.QueryRow(`SELECT data FROM ext_msgs WHERE conv=? AND id=?`, msg.Conv, msg.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var got InboxMsg
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if got.SenderName != "陈敏" || got.Avatar != "https://img/chen.png" || got.Text != "旧正文" || got.Sender != "ou_chen" {
		t.Fatalf("backfilled document = %+v", got)
	}

	before = changes()
	if err := st.backfillMsgIdentity(msg.Conv, msg.ID, "陈敏", "https://img/chen.png"); err != nil {
		t.Fatal(err)
	}
	if n := changes() - before; n != 0 {
		t.Fatalf("repeat backfill wrote %d changes, want 0", n)
	}

	// Empty values never wipe an existing identity; a new avatar still lands.
	if err := st.backfillMsgIdentity(msg.Conv, msg.ID, "", "https://img/chen2.png"); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT data FROM ext_msgs WHERE conv=? AND id=?`, msg.Conv, msg.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if got.SenderName != "陈敏" || got.Avatar != "https://img/chen2.png" || got.Text != "旧正文" {
		t.Fatalf("partial backfill changed wrong fields: %+v", got)
	}

	// A missing row is a safe no-op.
	if err := st.backfillMsgIdentity(msg.Conv, "missing", "x", "y"); err != nil {
		t.Fatal(err)
	}
}

func TestBackfillOnlyPersistsRequestedIDAndMatchingSender(t *testing.T) {
	db, err := openDB(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st := &extStore{db: db}
	s := &Server{ext: &extHost{store: st}}
	c := InboxConv{ID: "lark-bot:app/oc_g", Chat: "app/oc_g", Ext: larkBotID}
	stored := []InboxMsg{
		{ID: "om_known", Conv: c.ID, Sender: "ou_expected", Text: "旧正文"},
		{ID: "om_complete", Conv: c.ID, Sender: "ou_complete", SenderName: "原名", Avatar: "https://img/old.png", Text: "完整消息"},
	}
	for _, m := range stored {
		if _, err := putInboxMsg(db, m); err != nil {
			t.Fatal(err)
		}
	}
	read := func(id string) InboxMsg {
		t.Helper()
		var raw string
		if err := db.QueryRow(`SELECT data FROM ext_msgs WHERE conv=? AND id=?`, c.ID, id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var m InboxMsg
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	s.backfillInboxIdentities(c, stored, nil, []extproto.Message{
		{ID: "om_known", ChatID: c.Chat, Sender: "ou_someone_else", SenderName: "错误身份"},
		{ID: "om_complete", ChatID: c.Chat, Sender: "ou_complete", SenderName: "未请求身份", SenderAvatar: "https://img/new.png"},
	})
	if got := read("om_known"); got.SenderName != "" || got.Text != "旧正文" {
		t.Fatalf("mismatched sender was persisted: %+v", got)
	}
	if got := read("om_complete"); got.SenderName != "原名" || got.Avatar != "https://img/old.png" {
		t.Fatalf("unrequested complete message was persisted: %+v", got)
	}
	s.backfillInboxIdentities(c, stored, nil, []extproto.Message{
		{ID: "om_known", ChatID: c.Chat, Sender: "ou_expected", SenderName: "正确身份", SenderAvatar: "https://img/expected.png"},
	})
	if got := read("om_known"); got.SenderName != "正确身份" || got.Avatar == "" || got.Text != "旧正文" {
		t.Fatalf("valid requested identity was not persisted: %+v", got)
	}
}

func TestBackfillPrefersNativeRowOverLateOutboxMirror(t *testing.T) {
	db, err := openDB(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st := &extStore{db: db}
	s := &Server{ext: &extHost{store: st}}
	c := InboxConv{ID: "lark-bot:app/oc_g", Chat: "app/oc_g", Ext: larkBotID}
	stored := []InboxMsg{
		{ID: "om_native", Conv: c.ID, Sender: "ou_a", Text: "原生行"},
		{ID: "out:r1", Conv: c.ID, Ref: "r1", Sender: "ou_a", Text: "镜像行"},
	}
	for _, m := range stored {
		if _, err := putInboxMsg(db, m); err != nil {
			t.Fatal(err)
		}
	}
	outs := map[string]*OutboxItem{"r1": {Ref: "r1", MessageID: "om_native"}}
	patches := []extproto.Message{{ID: "om_native", ChatID: c.Chat, Sender: "ou_a", SenderName: "正确成员"}}
	s.backfillInboxIdentities(c, stored, outs, patches)
	var raw string
	if err := db.QueryRow(`SELECT data FROM ext_msgs WHERE conv=? AND id=?`, c.ID, "om_native").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var native InboxMsg
	if err := json.Unmarshal([]byte(raw), &native); err != nil {
		t.Fatal(err)
	}
	if native.SenderName != "正确成员" {
		t.Fatalf("late outbox mirror stole the identity update: %+v", native)
	}
	merged := mergeInboxIdentityPatches(c, stored, outs, patches)
	if merged[0].SenderName != "正确成员" || merged[1].SenderName != "" {
		t.Fatalf("memory and database selected different rows: %+v", merged)
	}
}

func TestInboxRecentWindowSendsKnownAndPersistsChatAndIdentities(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	s := sp.s
	m := fakeManifest(larkBotID, "receive")
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capInboxRecent)
	h.mu.Lock()
	h.cat[larkBotID] = m
	h.mu.Unlock()

	at := time.Now().Truncate(time.Second)
	c0, _, err := h.fileIncoming(m, incomingMsg{Chat: "app/oc_1", ChatName: "飞书群聊", ChatKind: chatGroup, ID: "seed", At: at, Live: true, Text: "init"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := h.store.update(c0.ID, func(c *InboxConv) { c.On = true }); !ok {
		t.Fatal("missing conv when enabling handling")
	}
	h.store.addMsg(InboxMsg{ID: "old-chen", Conv: c0.ID, At: at.Add(time.Minute), Sender: "ou_chen", Text: "旧消息正文"})
	h.store.addMsg(InboxMsg{ID: "complete", Conv: c0.ID, At: at.Add(2 * time.Minute), Sender: "ou_lin", SenderName: "林悦", Avatar: "https://img/lin.png", Text: "已完整"})

	hubConn, extConn := net.Pipe()
	defer hubConn.Close()
	defer extConn.Close()
	var calls atomic.Int32
	peer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	remote := extproto.NewPeer(extConn, extConn, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != extproto.MInboxRecent {
			t.Errorf("unexpected method %s", method)
		}
		calls.Add(1)
		var req extproto.InboxRecentRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if req.ChatID != "app/oc_1" {
			t.Errorf("chat_id = %q", req.ChatID)
		}
		if calls.Load() == 1 {
			if len(req.Known) != 1 || req.Known[0] != (extproto.InboxRecentKnown{ID: "old-chen", Sender: "ou_chen"}) {
				t.Errorf("first known = %+v, want only old-chen", req.Known)
			}
		} else if len(req.Known) != 0 {
			t.Errorf("second known = %+v, want empty after backfill", req.Known)
		}
		return extproto.InboxRecentResult{
			Chat: &extproto.InboxRecentChat{Name: "开发协作", Avatar: "https://img/group.png"},
			Messages: []extproto.Message{
				{ID: "old-chen", ChatID: "app/oc_1", Sender: "ou_chen", SenderName: "陈敏", SenderAvatar: "https://img/chen.png", Text: "旧消息正文"},
			},
		}, nil
	}, nil)
	go peer.Serve(t.Context())
	go remote.Serve(t.Context())
	h.mu.Lock()
	h.runs[larkBotID] = &extRun{h: h, man: m, peer: peer, proc: extProcState{State: extRunning}}
	h.mu.Unlock()

	c, ok := h.store.conv(c0.ID)
	if !ok {
		t.Fatal("missing conv")
	}
	stored := h.store.msgs(c.ID, time.Time{})
	res := s.inboxRecentWindow(t.Context(), &c, stored, nil, "")
	if res.unavailable {
		t.Fatal("recent should be available")
	}
	if c.Name != "开发协作" || c.Avatar != "https://img/group.png" {
		t.Fatalf("current conv not updated: %+v", c)
	}
	var old *InboxMsg
	for i := range res.msgs {
		if res.msgs[i].ID == "old-chen" {
			old = &res.msgs[i]
		}
	}
	if old == nil || old.SenderName != "陈敏" || old.Avatar != "https://img/chen.png" || old.Text != "旧消息正文" {
		t.Fatalf("merged old message = %+v", old)
	}
	saved := h.store.msgs(c.ID, time.Time{})
	var savedOld *InboxMsg
	for i := range saved {
		if saved[i].ID == "old-chen" {
			savedOld = &saved[i]
		}
	}
	if savedOld == nil || savedOld.SenderName != "陈敏" || savedOld.Avatar != "https://img/chen.png" || savedOld.Text != "旧消息正文" {
		t.Fatalf("persisted old message = %+v", savedOld)
	}
	savedConv, _ := h.store.conv(c.ID)
	if savedConv.Name != "开发协作" || savedConv.Avatar != "https://img/group.png" {
		t.Fatalf("persisted conv = %+v", savedConv)
	}

	// A rerun must not ask for the now-complete identity again.
	c2, _ := h.store.conv(c.ID)
	stored2 := h.store.msgs(c.ID, time.Time{})
	if res2 := s.inboxRecentWindow(t.Context(), &c2, stored2, nil, ""); res2.unavailable {
		t.Fatal("second recent unavailable")
	}
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}
}

func TestInboxRecentWindowIgnoresProfileBackfillForLarkX(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	s := sp.s
	m := fakeManifest(larkxID, "receive")
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capInboxRecent)
	at := time.Now().Truncate(time.Second)
	c0, _, err := h.fileIncoming(m, incomingMsg{Chat: "g1", ChatName: "原会话", ChatKind: chatGroup, ID: "old", At: at, Live: true, Text: "旧正文"})
	if err != nil {
		t.Fatal(err)
	}

	hubConn, extConn := net.Pipe()
	defer hubConn.Close()
	defer extConn.Close()
	peer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	remote := extproto.NewPeer(extConn, extConn, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != extproto.MInboxRecent {
			t.Errorf("unexpected method %s", method)
		}
		var req extproto.InboxRecentRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if len(req.Known) != 0 {
			t.Errorf("larkx received lark-bot identity targets: %+v", req.Known)
		}
		return extproto.InboxRecentResult{Chat: &extproto.InboxRecentChat{Name: "不应覆盖"}}, nil
	}, nil)
	go peer.Serve(t.Context())
	go remote.Serve(t.Context())
	h.mu.Lock()
	h.cat[larkxID] = m
	h.runs[larkxID] = &extRun{h: h, man: m, peer: peer, proc: extProcState{State: extRunning}}
	h.mu.Unlock()

	c, ok := h.store.conv(c0.ID)
	if !ok {
		t.Fatal("missing conv")
	}
	res := s.inboxRecentWindow(t.Context(), &c, h.store.msgs(c.ID, time.Time{}), nil, "")
	if res.unavailable {
		t.Fatal("recent should be available")
	}
	saved, _ := h.store.conv(c.ID)
	if c.Name != "原会话" || saved.Name != "原会话" {
		t.Fatalf("larkx entered lark-bot profile backfill: current=%+v saved=%+v", c, saved)
	}
}

func TestReceivedMapsSenderAvatarIntoStoredMessage(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	m := fakeManifest(larkxID, "receive")
	h.mu.Lock()
	h.cat[larkxID] = m
	h.mu.Unlock()
	at := time.Now().Truncate(time.Second)
	c, _, err := h.fileIncoming(m, incomingMsg{Chat: "g1", ChatKind: chatGroup, ID: "seed", At: at, Live: true, Text: "init"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := h.store.update(c.ID, func(cur *InboxConv) { cur.On = true }); !ok {
		t.Fatal("missing conv when enabling handling")
	}
	r := &extRun{h: h, man: m}
	if err := h.received(t.Context(), r, extproto.Message{
		ID: "m-av", ChatID: "g1", At: at.Add(time.Second).Format(time.RFC3339),
		Sender: "ou_chen", SenderName: "陈敏", SenderAvatar: "https://img/chen.png", Text: "实时头像",
	}); err != nil {
		t.Fatal(err)
	}
	msgs := h.store.msgs(c.ID, time.Time{})
	var got *InboxMsg
	for i := range msgs {
		if msgs[i].ID == "m-av" {
			got = &msgs[i]
		}
	}
	if got == nil {
		t.Fatalf("message not stored: %+v", msgs)
	}
	if got.Avatar != "https://img/chen.png" || got.SenderName != "陈敏" {
		t.Fatalf("stored sender identity = %+v", got)
	}
}

func TestRequestedIdentityMergePreservesOwnedFields(t *testing.T) {
	c := InboxConv{ID: "lark-bot:app/g1", Chat: "app/g1", Ext: larkBotID}
	stored := []InboxMsg{
		{
			ID: "om_old", Conv: c.ID, At: time.Now(), Sender: "ou_chen",
			Text: "旧正文", AtMe: true,
			LarkMessage: extproto.LarkMessage{ThreadID: "thread-1", CanRecall: true, ReplyCount: 2},
		},
		{ID: "om_complete", Conv: c.ID, At: time.Now(), Sender: "ou_lin", SenderName: "原名", Avatar: "https://img/old.png", Text: "完整消息"},
	}
	patches := []extproto.Message{
		{ID: "om_old", ChatID: c.Chat, Sender: "ou_chen", SenderName: "陈敏", SenderAvatar: "https://img/chen.png", At: time.Now().Format(time.RFC3339), Text: "不应覆盖正文", View: &extproto.MessageView{Kind: "recalled"}},
		{ID: "om_old", ChatID: c.Chat, Sender: "ou_someone_else", SenderName: "错误身份", SenderAvatar: "https://img/wrong.png"},
		{ID: "om_complete", ChatID: c.Chat, Sender: "ou_lin", SenderName: "未请求身份", SenderAvatar: "https://img/new.png"},
	}
	got := mergeInboxIdentityPatches(c, stored, nil, patches)
	if len(got) != 2 {
		t.Fatalf("got %d messages", len(got))
	}
	m := got[0]
	if m.SenderName != "陈敏" || m.Avatar != "https://img/chen.png" {
		t.Fatalf("requested identity not filled: %+v", m)
	}
	if m.Text != "旧正文" || !m.AtMe || m.View != nil || m.ThreadID != "thread-1" || !m.CanRecall || m.ReplyCount != 2 {
		t.Fatalf("rich identity echo clobbered owned fields: %+v", m)
	}
	if got[1].SenderName != "原名" || got[1].Avatar != "https://img/old.png" {
		t.Fatalf("unrequested identity changed: %+v", got[1])
	}
}

func TestConvViewResolvesLarkBotNameByBinding(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	s := sp.s
	m := fakeManifest(larkBotID, "receive")
	h.mu.Lock()
	h.cat[larkBotID] = m
	h.mu.Unlock()

	hubConn, extConn := net.Pipe()
	defer hubConn.Close()
	defer extConn.Close()
	peer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	go peer.Serve(t.Context())
	h.mu.Lock()
	h.runs[larkBotID] = &extRun{
		h: h, man: m, peer: peer, proc: extProcState{State: extRunning},
		status: extproto.Status{State: extproto.StateOK, Bots: []extproto.BotStatus{{
			ID: "app1", State: extproto.StateOK, Name: "Duomu 助手",
			Binding: &extproto.ChannelBinding{ID: "app1", Owner: "ou_owner"},
		}}},
	}
	h.mu.Unlock()

	c := InboxConv{ID: larkBotID + ":app1/oc_1", Ext: larkBotID, Chat: "app1/oc_1", Kind: chatGroup, Name: "开发协作"}
	v := s.convView(c)
	if v.BotName != "Duomu 助手" {
		t.Fatalf("bot_name = %q, want Duomu 助手", v.BotName)
	}
	if v.Name != "开发协作" {
		t.Fatalf("conv name must stay the group name, got %q", v.Name)
	}
}
