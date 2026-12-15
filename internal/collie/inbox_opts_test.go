package collie

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/collie/internal/extproto"
)

func TestLarkxShowRecalledManifestDefaults(t *testing.T) {
	list, err := extCatalog()
	if err != nil {
		t.Fatalf("extCatalog: %v", err)
	}
	var m *ExtManifest
	for _, item := range list {
		if item.ID == larkxID {
			m = item
			break
		}
	}
	if m == nil {
		t.Fatalf("missing %s manifest", larkxID)
	}
	prop, ok := m.Configuration.Properties[larkShowRecalledKey]
	if !ok {
		t.Fatalf("manifest missing property %q", larkShowRecalledKey)
	}
	if prop.Type != "boolean" {
		t.Fatalf("%s type = %q, want boolean", larkShowRecalledKey, prop.Type)
	}
	if def, ok := prop.Default.(bool); !ok || def {
		t.Fatalf("%s default = %#v, want false", larkShowRecalledKey, prop.Default)
	}
	if !prop.CollieOnly {
		t.Fatalf("%s must have x-collie-only=true so toggling never restarts larkx", larkShowRecalledKey)
	}
	if prop.After != "read_back" {
		t.Fatalf("%s x-after = %q, want read_back", larkShowRecalledKey, prop.After)
	}
	readBackProp, ok := m.Configuration.Properties["read_back"]
	if !ok {
		t.Fatal("manifest missing property read_back")
	}
	if def, ok := readBackProp.Default.(bool); !ok || !def {
		t.Fatalf("read_back default = %#v, want true", readBackProp.Default)
	}
	if !readBackProp.ReadBack {
		t.Fatal("read_back must have x-read-back=true")
	}
	defaults := m.configWithDefaults(nil)
	if got, _ := defaults["read_back"].(bool); !got {
		t.Fatalf("configWithDefaults(nil)[read_back] = %#v, want true", defaults["read_back"])
	}
	if !m.readBack(nil) || !m.readBack(map[string]any{}) {
		t.Fatal("readBack(nil/{}) = false, want true by default")
	}
	if m.readBack(map[string]any{"read_back": false}) {
		t.Fatal("readBack({read_back:false}) = true, want false when explicitly saved off")
	}
	if !m.readBack(map[string]any{"read_back": true}) {
		t.Fatal("readBack({read_back:true}) = false, want true")
	}
	cfg := m.configWithDefaults(map[string]any{
		larkShowRecalledKey: true,
	})
	prog := m.programConfig(cfg)
	if _, exists := prog["read_back"]; exists {
		t.Fatal("programConfig unexpectedly contains read_back")
	}
	if _, exists := prog[larkShowRecalledKey]; exists {
		t.Fatalf("programConfig unexpectedly contains %s", larkShowRecalledKey)
	}
}

func TestLarkxShowRecalledPushedInChannelSettingsWithoutRestart(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	man := fakeManifest(larkxID, "receive")
	man.Contributes.Connector.Capabilities = append(man.Contributes.Connector.Capabilities, capWorking)
	man.Configuration = &ExtConfig{
		Type: "object",
		Properties: map[string]ExtConfigProp{
			larkShowRecalledKey: {Type: "boolean", Default: false, CollieOnly: true},
		},
	}
	h.mu.Lock()
	h.cat[larkxID] = man
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true, Config: map[string]any{}}
	h.mu.Unlock()

	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	local := extproto.NewPeer(left, left, "hub", nil, nil)
	settingsCh := make(chan extproto.ChannelSettings, 4)
	remote := extproto.NewPeer(right, right, "larkx", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == extproto.MChannelSettings {
			var s extproto.ChannelSettings
			if err := json.Unmarshal(raw, &s); err != nil {
				return nil, err
			}
			settingsCh <- s
		}
		return map[string]any{}, nil
	}, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	go local.Serve(ctx)
	go remote.Serve(ctx)

	run := &extRun{h: h, man: man, peer: local, proc: extProcState{State: extRunning}}
	h.mu.Lock()
	h.runs[larkxID] = run
	h.mu.Unlock()

	if _, err := h.configure(larkxID, func(x *ExtSetting) {
		if x.Config == nil {
			x.Config = map[string]any{}
		}
		x.Config[larkShowRecalledKey] = true
	}); err != nil {
		t.Fatalf("configure show_recalled=true: %v", err)
	}

	// Still the exact same extRun instance (not restarted).
	if h.run(larkxID) != run {
		t.Fatal("toggling show_recalled restarted larkx")
	}
	select {
	case got := <-settingsCh:
		if !got.ShowRecalled {
			t.Fatalf("channel.settings ShowRecalled = false, want true")
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for channel.settings after toggling show_recalled")
	}
}

func TestRecalledOriginalTransientOnlyNeverPersistedOrSearchableInHub(t *testing.T) {
	s := &Server{}
	_, h, _ := newExtTestHubOn(t, s)
	man := fakeManifest(larkxID, "receive")
	man.Contributes.Connector.Capabilities = append(man.Contributes.Connector.Capabilities, capInboxRecent)
	h.mu.Lock()
	h.cat[larkxID] = man
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true, Config: map[string]any{}}
	h.mu.Unlock()

	cid := convID(larkxID, "7001")
	now := time.Now().UTC().Truncate(time.Second)
	later := now.Add(time.Minute)
	convSeed := InboxConv{ID: cid, Ext: larkxID, Chat: "7001", Name: "示例会话", Kind: "dm", On: true, LastAt: now, LastMsgID: "m_rec", Preview: "林青: 机密草案内容"}
	h.store.mu.Lock()
	h.store.convs[cid] = &convSeed
	h.store.putConvLocked(&convSeed)
	h.store.mu.Unlock()

	// Seed an incoming message and an outbox-sent message (with real Text) before they are recalled.
	h.store.addMsg(InboxMsg{ID: "m_rec", Conv: cid, At: now, Sender: "u1", SenderName: "林青", Text: "机密草案内容"})
	h.store.putOut(&OutboxItem{Ref: "ref_sent", Conv: cid, At: later, State: extproto.DeliverySent, MessageID: "m_out", Text: "我发出的私密内容", Footer: "footer"})
	h.store.addMsg(InboxMsg{ID: "out:ref_sent", Ref: "ref_sent", Conv: cid, At: later, Mine: true, Human: true, Text: "我发出的私密内容"})

	// Even if a connector sends tone=cached on channel.receive (Updated=true), Hub must only persist plain placeholder
	// AND synchronously clear the conversation preview before any detail fetch.
	if _, _, err := h.fileIncoming(man, incomingMsg{
		ID: "m_rec", Chat: "7001", Sender: "u1", SenderName: "林青", At: now, Updated: true,
		Text:    "机密草案内容（已撤回）",
		Preview: "机密草案内容（已撤回）",
		View: &extproto.MessageView{
			Kind: "recalled", Tone: "cached", Subtitle: "text",
			Nodes: []extproto.MessageNode{{Kind: "text", Text: "机密草案内容"}},
		},
	}); err != nil {
		t.Fatalf("fileIncoming recall update: %v", err)
	}

	// BEFORE opening conversation detail, list_chats and GET /api/inbox must already drop the recalled original.
	if c, ok := h.store.conv(cid); !ok || strings.Contains(c.Preview, "机密草案内容") || !strings.Contains(c.Preview, recalledFallbackText) {
		t.Fatalf("conv preview before detail fetch = %q, want placeholder without original", c.Preview)
	}
	preListOut, err := h.listLarkChats(map[string]any{"query": "机密草案"})
	if err != nil {
		t.Fatalf("listLarkChats pre-detail: %v", err)
	}
	if strings.Contains(preListOut.Text, "机密草案") {
		t.Fatalf("list_chats leaked recalled original before detail fetch: %s", preListOut.Text)
	}
	preInboxRec := httptest.NewRecorder()
	s.inboxList(preInboxRec, httptest.NewRequest(http.MethodGet, "/api/inbox?ext=larkx", nil))
	if preInboxRec.Code != http.StatusOK || strings.Contains(preInboxRec.Body.String(), "机密草案") {
		t.Fatalf("GET /api/inbox leaked recalled original before detail fetch (status=%d): %s", preInboxRec.Code, preInboxRec.Body.String())
	}

	// Recalling an OLDER message must not overwrite a newer non-recalled conversation preview.
	cidNewer := convID(larkxID, "7002")
	newerConv := InboxConv{ID: cidNewer, Ext: larkxID, Chat: "7002", Name: "更新消息会话", Kind: "dm", On: false, LastAt: later, LastMsgID: "m_new", Preview: "林青: 最新未撤回消息"}
	h.store.mu.Lock()
	h.store.convs[cidNewer] = &newerConv
	h.store.putConvLocked(&newerConv)
	h.store.mu.Unlock()
	if _, _, err := h.fileIncoming(man, incomingMsg{
		ID: "m_old", Chat: "7002", Sender: "u1", SenderName: "林青", At: now, Updated: true,
		Text: recalledFallbackText, View: plainRecalledView(),
	}); err != nil {
		t.Fatalf("fileIncoming older recall update: %v", err)
	}
	if c, ok := h.store.conv(cidNewer); !ok || c.Preview != "林青: 最新未撤回消息" {
		t.Fatalf("recalling older message overwrote newer preview: %q", c.Preview)
	}

	// Wire a live connector returning cached recalled views on inbox.recent.
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	local := extproto.NewPeer(left, left, "hub", nil, nil)
	ownerFalse, ownerTrue := false, true
	remote := extproto.NewPeer(right, right, "larkx", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == extproto.MInboxRecent {
			return extproto.InboxRecentResult{
				Messages: []extproto.Message{
					{
						ID: "m_rec", ChatID: "7001", Sender: "u1", SenderName: "林青", Owner: &ownerFalse,
						At:      now.Format(time.RFC3339),
						Text:    "机密草案内容（已撤回）",
						Preview: "机密草案内容（已撤回）",
						View: &extproto.MessageView{
							Kind: "recalled", Tone: "cached", Subtitle: "text",
							Nodes: []extproto.MessageNode{{Kind: "text", Text: "机密草案内容"}},
						},
					},
					{
						ID: "m_out", ChatID: "7001", Sender: "me", SenderName: "你", Owner: &ownerTrue,
						At:      later.Format(time.RFC3339),
						Text:    "我发出的私密内容（已撤回）",
						Preview: "我发出的私密内容（已撤回）",
						View: &extproto.MessageView{
							Kind: "recalled", Tone: "cached", Subtitle: "text",
							Nodes: []extproto.MessageNode{{Kind: "text", Text: "我发出的私密内容"}},
						},
					},
				},
			}, nil
		}
		return map[string]any{}, nil
	}, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	go local.Serve(ctx)
	go remote.Serve(ctx)

	h.mu.Lock()
	h.runs[larkxID] = &extRun{h: h, man: man, peer: local, proc: extProcState{State: extRunning}}
	h.mu.Unlock()

	fetch := func() (convView, []InboxMsg, map[string]*OutboxItem, string) {
		req := httptest.NewRequest(http.MethodGet, "/api/inbox/conv?id="+cid, nil)
		rec := httptest.NewRecorder()
		s.inboxConv(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/inbox/conv status = %d body=%s", rec.Code, rec.Body.String())
		}
		var out struct {
			Conv   convView               `json:"conv"`
			Msgs   []InboxMsg             `json:"msgs"`
			Outbox map[string]*OutboxItem `json:"outbox"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		return out.Conv, out.Msgs, out.Outbox, rec.Body.String()
	}

	// Default OFF: flag is false, cached recalled content is sanitized, AND outbox never leaks original text.
	conv, msgs, outbox, rawBody := fetch()
	if conv.ShowRecalled {
		t.Fatalf("default conv ShowRecalled = %v, want false", conv.ShowRecalled)
	}
	for _, m := range msgs {
		if m.Text != recalledFallbackText || m.View == nil || m.View.Tone != "" {
			t.Fatalf("default-off msg leaked cached text: %+v (view=%+v)", m, m.View)
		}
	}
	if strings.Contains(rawBody, "我发出的私密内容") || strings.Contains(rawBody, "机密草案内容") {
		t.Fatalf("default-off GET /api/inbox/conv response leaked recalled original: %s", rawBody)
	}
	if o := outbox["ref_sent"]; o != nil && o.Text != "" {
		t.Fatalf("outbox[ref_sent].Text = %q, want empty after recall", o.Text)
	}
	if persistedOut := h.store.out("ref_sent"); persistedOut != nil && persistedOut.Text != "" {
		t.Fatalf("persisted ext_outbox.Text = %q, want empty after recall", persistedOut.Text)
	}

	// Turn show_recalled ON: live detail transiently shows cached recalled original.
	h.mu.Lock()
	h.sets[larkxID] = ExtSetting{
		ID: larkxID, Enabled: true,
		Config: map[string]any{larkShowRecalledKey: true},
	}
	h.mu.Unlock()

	conv, msgs, outbox, _ = fetch()
	if !conv.ShowRecalled {
		t.Fatalf("enabled conv ShowRecalled = %v, want true", conv.ShowRecalled)
	}
	if o := outbox["ref_sent"]; o != nil && o.Text != "" {
		t.Fatalf("enabled outbox[ref_sent].Text = %q, want scrubbed", o.Text)
	}
	if len(msgs) != 2 || msgs[0].Text != "机密草案内容（已撤回）" || msgs[0].View == nil || msgs[0].View.Tone != "cached" {
		t.Fatalf("live cached recalled msg[0] = %+v", msgs[0])
	}
	if msgs[1].Text != "我发出的私密内容（已撤回）" || msgs[1].View == nil || msgs[1].View.Tone != "cached" {
		t.Fatalf("live cached recalled msg[1] = %+v", msgs[1])
	}

	// Hub persistence, conversation preview, list_chats, and search_messages must NEVER retain recalled originals.
	for _, stored := range h.store.msgs(cid, time.Time{}) {
		if stored.Text != recalledFallbackText || stored.View == nil || stored.View.Tone != "" {
			t.Fatalf("ext_msgs persisted cached recalled original: %+v (view=%+v)", stored, stored.View)
		}
	}
	persistedConv, ok := h.store.conv(cid)
	if !ok {
		t.Fatal("missing persisted conversation")
	}
	if strings.Contains(persistedConv.Preview, "机密草案内容") || strings.Contains(persistedConv.Preview, "我发出的私密内容") {
		t.Fatalf("persisted conv preview leaked recalled original: %q", persistedConv.Preview)
	}
	for _, secret := range []string{"机密草案内容", "我发出的私密内容"} {
		out, err := h.searchLarkMessages(ctx, map[string]any{"query": secret})
		if err != nil {
			t.Fatalf("searchLarkMessages(%q): %v", secret, err)
		}
		if strings.Contains(out.Text, secret) {
			t.Fatalf("search_messages leaked recalled original %q: %s", secret, out.Text)
		}
		matches, err := h.store.searchMessages(ctx, secret, "")
		if err != nil {
			t.Fatalf("searchMessages(%q): %v", secret, err)
		}
		if len(matches) != 0 {
			t.Fatalf("HTTP inbox search leaked recalled original %q: %v", secret, matches)
		}
		chatsOut, err := h.listLarkChats(map[string]any{"query": secret})
		if err != nil {
			t.Fatalf("listLarkChats(%q): %v", secret, err)
		}
		if strings.Contains(chatsOut.Text, cid) {
			t.Fatalf("list_chats leaked recalled original %q: %s", secret, chatsOut.Text)
		}
	}
}

func TestInboxDraftNeverPersistsRecalledOriginal(t *testing.T) {
	s := &Server{}
	sp, h, _ := newExtTestHubOn(t, s)
	man := fakeManifest(larkxID, "receive")
	man.Contributes.Connector.Capabilities = append(man.Contributes.Connector.Capabilities, capInboxRecent)
	h.mu.Lock()
	h.cat[larkxID] = man
	h.sets[larkxID] = ExtSetting{
		ID: larkxID, Enabled: true,
		Config: map[string]any{larkShowRecalledKey: true},
	}
	h.mu.Unlock()

	cid := convID(larkxID, "7002")
	now := time.Now().UTC().Truncate(time.Second)
	convSeed := InboxConv{ID: cid, Ext: larkxID, Chat: "7002", Name: "草案会话", Kind: "dm", On: true, LastAt: now}
	h.store.mu.Lock()
	h.store.convs[cid] = &convSeed
	h.store.putConvLocked(&convSeed)
	h.store.mu.Unlock()

	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	local := extproto.NewPeer(left, left, "hub", nil, nil)
	ownerFalse := false
	const secret = "机密草稿撤回原文"
	remote := extproto.NewPeer(right, right, "larkx", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == extproto.MInboxRecent {
			return extproto.InboxRecentResult{
				Messages: []extproto.Message{
					{
						ID: "m_draft_rec", ChatID: "7002", Sender: "u1", SenderName: "林青", Owner: &ownerFalse,
						At:      now.Format(time.RFC3339),
						Text:    secret + "（已撤回）",
						Preview: recalledFallbackText,
						View: &extproto.MessageView{
							Kind: "recalled", Tone: "cached", Subtitle: "text",
							Nodes: []extproto.MessageNode{{Kind: "text", Text: secret}},
						},
					},
				},
			}, nil
		}
		return map[string]any{}, nil
	}, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	go local.Serve(ctx)
	go remote.Serve(ctx)

	h.mu.Lock()
	h.runs[larkxID] = &extRun{h: h, man: man, peer: local, proc: extProcState{State: extRunning}}
	h.mu.Unlock()

	// 1. Web draft path (action=false).
	if _, status, err := s.startInboxDraft(ctx, inboxDraftRequest{ID: cid, Hint: "简短回复"}); err != nil || status != 0 {
		t.Fatalf("web startInboxDraft = status %d, err %v", status, err)
	}
	// 2. Agent draft_message action path (action=true with continuation so it queues and persists immediately).
	if _, status, err := s.startInboxDraft(ctx, inboxDraftRequest{
		ID: cid, Hint: "简短回复", action: true, continuation: &draftContinuation{Thread: "chat:main"},
	}); err != nil || status != 0 {
		t.Fatalf("action startInboxDraft = status %d, err %v", status, err)
	}

	sp.mu.Lock()
	defer sp.mu.Unlock()
	if len(sp.st.Triggers) < 2 {
		t.Fatalf("expected 2 persisted draft triggers, got %d", len(sp.st.Triggers))
	}
	for _, tr := range sp.st.Triggers {
		if strings.Contains(tr.Text, secret) {
			t.Fatalf("persisted draft trigger %s leaked recalled original: %s", tr.ID, tr.Text)
		}
		if !strings.Contains(tr.Text, recalledFallbackText) {
			t.Fatalf("persisted draft trigger %s missing plain recalled placeholder: %s", tr.ID, tr.Text)
		}
	}
}

func TestRecallPushBeforeOriginalMessageNeverLeaksToListOrSearch(t *testing.T) {
	s := &Server{}
	_, h, _ := newExtTestHubOn(t, s)
	man := fakeManifest(larkxID, "receive")
	h.mu.Lock()
	h.cat[larkxID] = man
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true, Config: map[string]any{}}
	h.mu.Unlock()

	cid := convID(larkxID, "7050")
	now := time.Now().UTC().Truncate(time.Second)
	convSeed := InboxConv{ID: cid, Ext: larkxID, Chat: "7050", Name: "乱序会话", Kind: "dm", On: true, LastAt: now.Add(-time.Minute), Preview: "旧消息"}
	h.store.mu.Lock()
	h.store.convs[cid] = &convSeed
	h.store.putConvLocked(&convSeed)
	h.store.mu.Unlock()

	// 1. Recall push arrives FIRST before the original message finishes WS enrichment.
	if _, _, err := h.fileIncoming(man, incomingMsg{
		ID: "m_ooo", Chat: "7050", Sender: "u1", SenderName: "林青", At: now, Updated: true,
		Text: recalledFallbackText, Preview: recalledFallbackText, View: plainRecalledView(),
	}); err != nil {
		t.Fatalf("out-of-order recall push: %v", err)
	}

	// 2. Original non-updated WS message arrives LATE.
	secret := "乱序迟到绝密正文"
	if _, _, err := h.fileIncoming(man, incomingMsg{
		ID: "m_ooo", Chat: "7050", Sender: "u1", SenderName: "林青", At: now, Live: true,
		Text: secret, Preview: secret,
	}); err != nil {
		t.Fatalf("late original push: %v", err)
	}

	if c, ok := h.store.conv(cid); !ok || strings.Contains(c.Preview, secret) || !strings.Contains(c.Preview, recalledFallbackText) {
		t.Fatalf("conv preview after out-of-order arrival = %q, want placeholder only", c.Preview)
	}
	listOut, err := h.listLarkChats(map[string]any{"query": secret})
	if err != nil {
		t.Fatalf("listLarkChats: %v", err)
	}
	if strings.Contains(listOut.Text, secret) {
		t.Fatalf("list_chats leaked out-of-order recalled original: %s", listOut.Text)
	}
	searchOut, err := h.searchLarkMessages(t.Context(), map[string]any{"query": secret})
	if err != nil {
		t.Fatalf("searchLarkMessages: %v", err)
	}
	if strings.Contains(searchOut.Text, secret) {
		t.Fatalf("search_messages leaked out-of-order recalled original: %s", searchOut.Text)
	}
	for _, m := range h.store.msgs(cid, time.Time{}) {
		if strings.Contains(m.Text, secret) {
			t.Fatalf("ext_msgs persisted out-of-order recalled original: %+v", m)
		}
	}

	// 3. Stored original -> recall push -> late non-recalled Updated=true (e.g. delayed card update) must NOT overwrite recalled placeholder.
	cardSecret := "迟到卡片更新绝密正文"
	if _, _, err := h.fileIncoming(man, incomingMsg{
		ID: "m_card", Chat: "7050", Sender: "u1", SenderName: "林青", At: now.Add(time.Second), Live: true,
		Text: "初始卡片正文", Preview: "初始卡片正文",
	}); err != nil {
		t.Fatalf("initial card push: %v", err)
	}
	if _, _, err := h.fileIncoming(man, incomingMsg{
		ID: "m_card", Chat: "7050", Sender: "u1", SenderName: "林青", At: now.Add(2 * time.Second), Updated: true,
		Text: recalledFallbackText, Preview: recalledFallbackText, View: plainRecalledView(),
	}); err != nil {
		t.Fatalf("card recall push: %v", err)
	}
	if _, _, err := h.fileIncoming(man, incomingMsg{
		ID: "m_card", Chat: "7050", Sender: "u1", SenderName: "林青", At: now.Add(2 * time.Second), Updated: true,
		Text: cardSecret, Preview: cardSecret,
		View: &extproto.MessageView{Kind: "card", Title: cardSecret, Nodes: []extproto.MessageNode{{Kind: "text", Text: cardSecret}}},
	}); err != nil {
		t.Fatalf("late card update push: %v", err)
	}
	for _, m := range h.store.msgs(cid, time.Time{}) {
		if m.ID == "m_card" && (m.Text != recalledFallbackText || m.View == nil || m.View.Kind != "recalled" || strings.Contains(m.Text, cardSecret)) {
			t.Fatalf("late Updated=true overwrote recalled placeholder: %+v (view=%+v)", m, m.View)
		}
	}
	cardSearchOut, err := h.searchLarkMessages(t.Context(), map[string]any{"query": cardSecret})
	if err != nil {
		t.Fatalf("searchLarkMessages(cardSecret): %v", err)
	}
	if strings.Contains(cardSearchOut.Text, cardSecret) {
		t.Fatalf("search_messages leaked late card update after recall: %s", cardSearchOut.Text)
	}
}

func TestOlderPageRecallScrubsPersistedOutboxBeforeDetailFetch(t *testing.T) {
	s := &Server{}
	_, h, _ := newExtTestHubOn(t, s)
	man := fakeManifest(larkxID, "receive")
	man.Contributes.Connector.Capabilities = append(man.Contributes.Connector.Capabilities, capInboxRecent)
	h.mu.Lock()
	h.cat[larkxID] = man
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true, Config: map[string]any{}}
	h.mu.Unlock()

	cid := convID(larkxID, "7060")
	now := time.Now().UTC().Truncate(time.Second)
	convSeed := InboxConv{ID: cid, Ext: larkxID, Chat: "7060", Name: "翻页撤回会话", Kind: "dm", On: true, LastAt: now, Preview: "最新消息"}
	h.store.mu.Lock()
	h.store.convs[cid] = &convSeed
	h.store.putConvLocked(&convSeed)
	h.store.mu.Unlock()

	secret := "旧页才发现撤回的发件原文"
	h.store.putOut(&OutboxItem{Ref: "ref_old", Conv: cid, At: now.Add(-time.Hour), State: extproto.DeliverySent, MessageID: "m_old_out", Text: secret, Footer: "footer"})
	h.store.addMsg(InboxMsg{ID: "out:ref_old", Ref: "ref_old", Conv: cid, At: now.Add(-time.Hour), Mine: true, Human: true, Text: secret})

	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	local := extproto.NewPeer(left, left, "hub", nil, nil)
	ownerTrue := true
	remote := extproto.NewPeer(right, right, "larkx", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == extproto.MInboxRecent {
			var req extproto.InboxRecentRequest
			_ = json.Unmarshal(raw, &req)
			if req.Before != "" {
				// Older page discovers the outbox message was recalled while offline.
				return extproto.InboxRecentResult{
					History: &extproto.InboxHistory{Next: ""},
					Messages: []extproto.Message{{
						ID: "m_old_out", ChatID: "7060", Sender: "me", SenderName: "你", Owner: &ownerTrue,
						At:   now.Add(-time.Hour).Format(time.RFC3339),
						Text: recalledFallbackText,
						View: plainRecalledView(),
					}},
				}, nil
			}
			// Latest page only has a newer message (m_old_out already slid off the newest window).
			return extproto.InboxRecentResult{
				History: &extproto.InboxHistory{Next: "m:10"},
				Messages: []extproto.Message{{
					ID: "m_latest", ChatID: "7060", Sender: "me", SenderName: "你", Owner: &ownerTrue,
					At:   now.Format(time.RFC3339),
					Text: "最新消息",
				}},
			}, nil
		}
		return map[string]any{}, nil
	}, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	go local.Serve(ctx)
	go remote.Serve(ctx)

	h.mu.Lock()
	h.runs[larkxID] = &extRun{h: h, man: man, peer: local, proc: extProcState{State: extRunning}}
	h.mu.Unlock()

	// 1. Load older page (`before=m:10`) where recall is first observed.
	olderRec := httptest.NewRecorder()
	s.inboxConv(olderRec, httptest.NewRequest(http.MethodGet, "/api/inbox/conv?id="+cid+"&before=m:10", nil))
	if olderRec.Code != http.StatusOK {
		t.Fatalf("GET older page status = %d body=%s", olderRec.Code, olderRec.Body.String())
	}

	// 2. Subsequent normal detail response AND persisted ext_outbox / ext_msgs must contain zero original text.
	detailRec := httptest.NewRecorder()
	s.inboxConv(detailRec, httptest.NewRequest(http.MethodGet, "/api/inbox/conv?id="+cid, nil))
	if detailRec.Code != http.StatusOK {
		t.Fatalf("GET detail status = %d body=%s", detailRec.Code, detailRec.Body.String())
	}
	if strings.Contains(detailRec.Body.String(), secret) {
		t.Fatalf("detail response leaked older-page recalled outbox original: %s", detailRec.Body.String())
	}
	if o := h.store.out("ref_old"); o != nil && o.Text != "" {
		t.Fatalf("persisted ext_outbox[ref_old].Text = %q, want empty", o.Text)
	}
	for _, m := range h.store.msgs(cid, time.Time{}) {
		if strings.Contains(m.Text, secret) {
			t.Fatalf("ext_msgs retained older-page recalled outbox original: %+v", m)
		}
	}
}

func TestLarkxReattachResendsSettingsAfterDisconnectToggle(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	man := fakeManifest(larkxID, "receive")
	man.Contributes.Connector.Capabilities = append(man.Contributes.Connector.Capabilities, capWorking)
	man.Configuration = &ExtConfig{
		Type: "object",
		Properties: map[string]ExtConfigProp{
			larkShowRecalledKey: {Type: "boolean", Default: false, CollieOnly: true},
		},
	}
	h.mu.Lock()
	h.cat[larkxID] = man
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true, Config: map[string]any{larkShowRecalledKey: true}}
	h.mu.Unlock()

	// Simulate disconnected peer while toggling show_recalled OFF.
	disconnectedLeft, disconnectedRight := net.Pipe()
	disconnectedLeft.Close()
	disconnectedRight.Close()
	deadPeer := extproto.NewPeer(disconnectedLeft, disconnectedLeft, "hub", nil, nil)
	now := time.Now()
	run := &extRun{
		h: h, man: man, peer: deadPeer,
		proc:              extProcState{State: extRunning},
		statusAt:          now.Add(-time.Minute),
		channelAttachedAt: now,
	}
	h.mu.Lock()
	h.runs[larkxID] = run
	h.mu.Unlock()

	// Toggle show_recalled OFF while disconnected (delivery fails silently).
	if _, err := h.configure(larkxID, func(x *ExtSetting) {
		x.Config[larkShowRecalledKey] = false
	}); err != nil {
		t.Fatalf("configure show_recalled=false: %v", err)
	}

	// Reattach the same running process with a live transport and fire EProcState(extRunning).
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	livePeer := extproto.NewPeer(left, left, "hub", nil, nil)
	settingsCh := make(chan extproto.ChannelSettings, 4)
	remote := extproto.NewPeer(right, right, "larkx", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == extproto.MChannelSettings {
			var cs extproto.ChannelSettings
			if err := json.Unmarshal(raw, &cs); err != nil {
				return nil, err
			}
			settingsCh <- cs
		}
		return map[string]any{"state": "ok"}, nil
	}, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	go livePeer.Serve(ctx)
	go remote.Serve(ctx)

	run.mu.Lock()
	run.peer = livePeer
	run.channelAttachedAt = time.Now()
	run.mu.Unlock()

	rawState, _ := json.Marshal(extProcState{State: extRunning})
	run.event("$proc.state", rawState)

	select {
	case got := <-settingsCh:
		if got.ShowRecalled {
			t.Fatalf("reattached channel.settings ShowRecalled = true, want false")
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for channel.settings on reattach")
	}
}

func TestPagedAndTopicRecallPersistTombstoneAndScrubSearchAndPreview(t *testing.T) {
	s := &Server{}
	_, h, _ := newExtTestHubOn(t, s)
	man := fakeManifest(larkxID, "receive")
	man.Contributes.Connector.Capabilities = append(man.Contributes.Connector.Capabilities, capInboxRecent, capLarkInbox)
	now := time.Now().UTC().Truncate(time.Second)
	cid := convID(larkxID, "oc_unified")
	secretPaged := "SECRET_PAGED_RECALL_9911"
	secretTopic := "SECRET_TOPIC_RECALL_9922"

	h.store.mu.Lock()
	h.store.convs[cid] = &InboxConv{
		ID: cid, Ext: larkxID, Chat: "oc_unified", Name: "群聊", Kind: chatGroup,
		On: true, LastAt: now, LastMsgID: "m_paged", Preview: "Alice：" + secretPaged,
	}
	h.store.putConvLocked(h.store.convs[cid])
	h.store.mu.Unlock()
	h.store.addMsg(InboxMsg{ID: "m_paged", Conv: cid, At: now, Sender: "Alice", Text: secretPaged})
	h.store.addMsg(InboxMsg{ID: "m_topic", Conv: cid, At: now.Add(-time.Minute), Sender: "Bob", Text: secretTopic})

	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	peerHub := extproto.NewPeer(left, left, "hub", nil, nil)
	peerExt := extproto.NewPeer(right, right, larkxID, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extproto.MInboxRecent:
			var req extproto.InboxRecentRequest
			_ = json.Unmarshal(raw, &req)
			return extproto.InboxRecentResult{
				Messages: []extproto.Message{{
					ID: "m_paged", ChatID: "oc_unified", SenderName: "Alice", At: now.Format(time.RFC3339),
					Text: recalledFallbackText, Preview: recalledFallbackText,
					View: plainRecalledView(),
				}},
				History: &extproto.InboxHistory{Next: "cursor-2"},
			}, nil
		case extproto.MInboxLarkAction:
			return extproto.InboxLarkActionResult{
				Messages: []extproto.Message{{
					ID: "m_topic", ChatID: "oc_unified", SenderName: "Bob", At: now.Add(-time.Minute).Format(time.RFC3339),
					Text: recalledFallbackText, Preview: recalledFallbackText,
					View: plainRecalledView(),
				}},
			}, nil
		}
		return map[string]any{"ok": true}, nil
	}, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	go peerHub.Serve(ctx)
	go peerExt.Serve(ctx)

	h.mu.Lock()
	h.cat[larkxID] = man
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true, Config: map[string]any{larkShowRecalledKey: false}}
	h.runs[larkxID] = &extRun{h: h, man: man, peer: peerHub, proc: extProcState{State: extRunning}}
	h.mu.Unlock()

	// 1. Paged fetch discovers recall of m_paged: must record tombstone AND update conv preview.
	pageReq := httptest.NewRequest("GET", "/api/inbox/conv?id="+cid+"&before=cursor-1", nil)
	pageRec := httptest.NewRecorder()
	s.inboxConv(pageRec, pageReq)
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET paged conv = %d: %s", pageRec.Code, pageRec.Body.String())
	}
	if cur, ok := h.store.conv(cid); !ok || strings.Contains(cur.Preview, secretPaged) {
		t.Fatalf("conv preview still contains paged recalled secret: %+v", cur)
	}
	// Late non-recalled Updated=true push for m_paged must be dropped because tombstone is set.
	if _, _, err := h.fileIncoming(man, incomingMsg{
		ID: "m_paged", Chat: "oc_unified", Sender: "u1", SenderName: "Alice",
		Text: "LATE_PAGED_CARD_UPDATE", Preview: "LATE_PAGED_CARD_UPDATE",
		At: now, Updated: true,
	}); err != nil {
		t.Fatalf("late updated after paged recall: %v", err)
	}
	for _, m := range h.store.msgs(cid, time.Time{}) {
		if m.ID == "m_paged" && (strings.Contains(m.Text, secretPaged) || strings.Contains(m.Text, "LATE_PAGED_CARD_UPDATE")) {
			t.Fatalf("m_paged leaked original or late update after paged recall: %+v", m)
		}
	}

	// 2. Topic detail discovers recall of m_topic: must scrub ext_msgs, set tombstone, and hide from search.
	body, _ := json.Marshal(map[string]any{"id": cid, "action": "topic", "thread_id": "t_1"})
	topicReq := httptest.NewRequest("POST", "/api/inbox/lark/action", bytes.NewReader(body))
	topicRec := httptest.NewRecorder()
	s.inboxLarkAction(topicRec, topicReq)
	if topicRec.Code != http.StatusOK {
		t.Fatalf("POST topic action = %d: %s", topicRec.Code, topicRec.Body.String())
	}
	searchReq := httptest.NewRequest("GET", "/api/inbox/search?q="+secretTopic, nil)
	searchRec := httptest.NewRecorder()
	s.inboxSearch(searchRec, searchReq)
	if strings.Contains(searchRec.Body.String(), secretTopic) {
		t.Fatalf("search leaked topic-recalled original: %s", searchRec.Body.String())
	}
	// Late non-recalled Updated=true push for m_topic must also be dropped.
	if _, _, err := h.fileIncoming(man, incomingMsg{
		ID: "m_topic", Chat: "oc_unified", Sender: "u2", SenderName: "Bob",
		Text: "LATE_TOPIC_UPDATE", Preview: "LATE_TOPIC_UPDATE",
		At: now.Add(-time.Minute), Updated: true,
	}); err != nil {
		t.Fatalf("late updated after topic recall: %v", err)
	}
	for _, m := range h.store.msgs(cid, time.Time{}) {
		if m.ID == "m_topic" && (strings.Contains(m.Text, secretTopic) || strings.Contains(m.Text, "LATE_TOPIC_UPDATE")) {
			t.Fatalf("m_topic leaked original or late update after topic recall: %+v", m)
		}
	}
}

func TestOutboxReceiptAfterRecallScrubsPersistedOutboxAndOutMsg(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	now := time.Now().UTC().Truncate(time.Second)
	cid := convID(larkxID, "oc_race")
	secret := "SECRET_SEND_BEFORE_RECEIPT_7711"

	h.store.mu.Lock()
	h.store.convs[cid] = &InboxConv{
		ID: cid, Ext: larkxID, Chat: "oc_race", Name: "自聊", Kind: chatSelf,
		On: true, LastAt: now, LastMsgID: "out:ref_race", Preview: "你：" + secret,
	}
	h.store.putConvLocked(h.store.convs[cid])
	h.store.mu.Unlock()

	pending := &OutboxItem{
		Ref: "ref_race", Conv: cid, State: outPending,
		Text: secret, Footer: "— AI", At: now,
	}
	if err := h.store.putOut(pending); err != nil {
		t.Fatalf("putOut: %v", err)
	}
	h.store.addMsg(InboxMsg{ID: "out:ref_race", Conv: cid, At: now, Mine: true, Text: secret, Ref: "ref_race"})

	// Recall arrives BEFORE send receipt attaches MessageID to ext_outbox.
	h.store.recordRecalled(cid, "m_race_7711", now, "", true)

	// Send receipt arrives later and saves MessageID via putOutIfChanged.
	pending.State = extproto.DeliverySent
	pending.MessageID = "m_race_7711"
	pending.DoneAt = now.Add(time.Second)
	changed, err := h.store.putOutIfChanged(pending, outPending)
	if err != nil || !changed {
		t.Fatalf("putOutIfChanged = (%v, %v), want (true, nil)", changed, err)
	}

	gotOut := h.store.out("ref_race")
	if gotOut == nil {
		t.Fatal("expected outbox row ref_race")
	}
	if gotOut.Text != "" || gotOut.Footer != "" || len(gotOut.Feedback) > 0 {
		t.Fatalf("ext_outbox retained original text after recall-before-receipt: %+v", gotOut)
	}
	for _, m := range h.store.msgs(cid, time.Time{}) {
		if m.ID == "out:ref_race" {
			if strings.Contains(m.Text, secret) || m.View == nil || m.View.Kind != "recalled" {
				t.Fatalf("out:ref_race not scrubbed after recall-before-receipt: %+v", m)
			}
		}
	}
	if cur, ok := h.store.conv(cid); !ok || strings.Contains(cur.Preview, secret) {
		t.Fatalf("conv preview retained secret after recall-before-receipt: %+v", cur)
	}
}

func TestRecallScrubsOutMsgAfterOutboxTrimmedByRetention(t *testing.T) {
	s := &Server{}
	_, h, _ := newExtTestHubOn(t, s)
	now := time.Now().UTC().Truncate(time.Second)
	cid := convID(larkxID, "oc_trim")
	secret := "SECRET_SURVIVES_OUTBOX_TRIM_8811"

	h.store.mu.Lock()
	h.store.convs[cid] = &InboxConv{
		ID: cid, Ext: larkxID, Chat: "oc_trim", Name: "保留期测试", Kind: chatSelf,
		On: true, LastAt: now.Add(-time.Hour), Preview: "旧消息",
	}
	h.store.putConvLocked(h.store.convs[cid])
	h.store.mu.Unlock()

	o := &OutboxItem{Ref: "ref_trim", Conv: cid, State: outPending, Text: secret, At: now}
	msg := InboxMsg{ID: "out:ref_trim", Conv: cid, At: now, Mine: true, Human: true, Text: secret, Ref: "ref_trim"}
	if err := h.store.putOutWithMsgAndPreview(o, &msg, "你："+secret); err != nil {
		t.Fatalf("putOutWithMsgAndPreview: %v", err)
	}
	// Confirm delivery receipt: stamps SourceID on out:ref_trim.
	o.State = extproto.DeliverySent
	o.MessageID = "m_trim_8811"
	o.DoneAt = now.Add(time.Second)
	if changed, err := h.store.putOutIfChanged(o, outPending); err != nil || !changed {
		t.Fatalf("putOutIfChanged = (%v, %v)", changed, err)
	}
	// Simulate 7-day trimOutbox deleting ext_outbox while out:ref_trim remains in ext_msgs.
	if _, err := h.store.db.Exec(`DELETE FROM ext_outbox WHERE ref = ?`, "ref_trim"); err != nil {
		t.Fatalf("delete outbox row: %v", err)
	}
	// Later recall is discovered for native message ID m_trim_8811.
	h.store.recordRecalled(cid, "m_trim_8811", now, "", true)

	for _, m := range h.store.msgs(cid, time.Time{}) {
		if m.ID == "out:ref_trim" {
			if strings.Contains(m.Text, secret) || m.View == nil || m.View.Kind != "recalled" {
				t.Fatalf("out:ref_trim retained secret after outbox trim + recall: %+v", m)
			}
		}
	}
	searchRec := httptest.NewRecorder()
	s.inboxSearch(searchRec, httptest.NewRequest(http.MethodGet, "/api/inbox/search?q="+secret, nil))
	if strings.Contains(searchRec.Body.String(), secret) {
		t.Fatalf("inboxSearch leaked recalled outbox text after outbox retention trim: %s", searchRec.Body.String())
	}
	if cur, ok := h.store.conv(cid); !ok || strings.Contains(cur.Preview, secret) {
		t.Fatalf("conv preview retained secret after outbox trim + recall: %+v", cur)
	}
}

func TestStaleRecentPageCannotOverwriteRecalledPreviewOrLeakOriginal(t *testing.T) {
	s := &Server{}
	_, h, _ := newExtTestHubOn(t, s)
	man := fakeManifest(larkxID, "receive")
	man.Contributes.Connector.Capabilities = append(man.Contributes.Connector.Capabilities, capInboxRecent)
	now := time.Now().UTC().Truncate(time.Second)
	cid := convID(larkxID, "oc_stale_recent")
	secret := "STALE_RECENT_SECRET_5544"

	h.store.mu.Lock()
	h.store.convs[cid] = &InboxConv{
		ID: cid, Ext: larkxID, Chat: "oc_stale_recent", Name: "私聊", Kind: "dm",
		On: true, LastAt: now.Add(-time.Minute), Preview: "更早消息",
	}
	h.store.putConvLocked(h.store.convs[cid])
	h.store.mu.Unlock()

	// Hub already recorded recall of m_stale_5544.
	h.store.recordRecalled(cid, "m_stale_5544", now, "Alice", false)

	// Stale recent response arrives returning m_stale_5544 as non-recalled with newer timestamp.
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	peerHub := extproto.NewPeer(left, left, "hub", nil, nil)
	peerExt := extproto.NewPeer(right, right, larkxID, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == extproto.MInboxRecent {
			return extproto.InboxRecentResult{
				Messages: []extproto.Message{{
					ID: "m_stale_5544", ChatID: "oc_stale_recent", SenderName: "Alice",
					At: now.Add(10 * time.Second).Format(time.RFC3339),
					Text: secret, Preview: secret,
					View: &extproto.MessageView{Kind: "post", Nodes: []extproto.MessageNode{{Kind: "text", Text: secret}}},
				}},
			}, nil
		}
		return map[string]any{}, nil
	}, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	go peerHub.Serve(ctx)
	go peerExt.Serve(ctx)

	h.mu.Lock()
	h.cat[larkxID] = man
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true, Config: map[string]any{larkShowRecalledKey: false}}
	h.runs[larkxID] = &extRun{h: h, man: man, peer: peerHub, proc: extProcState{State: extRunning}}
	h.mu.Unlock()

	rec := httptest.NewRecorder()
	s.inboxConv(rec, httptest.NewRequest(http.MethodGet, "/api/inbox/conv?id="+cid, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET conv = %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), secret) {
		t.Fatalf("stale recent page leaked already-recalled secret: %s", rec.Body.String())
	}
	if cur, ok := h.store.conv(cid); !ok || strings.Contains(cur.Preview, secret) {
		t.Fatalf("stale recent page overwrote conv preview with recalled secret: %+v", cur)
	}
}

func TestWatchReplyOutboxCommitDoesNotDeadlockPendingNotify(t *testing.T) {
	s := &Server{}
	sp, h, _ := newExtTestHubOn(t, s)
	now := time.Now().UTC().Truncate(time.Second)
	cid := convID(larkxID, "oc_deadlock")

	// Seed a pending Feishu conversation whose preview change flips larkPendingMaybeDiffers.
	h.store.mu.Lock()
	h.store.convs[cid] = &InboxConv{
		ID: cid, Ext: larkxID, Chat: "oc_deadlock", Name: "私聊", Kind: "dm",
		On: true, Unread: 1, LastAt: now.Add(-time.Minute), Preview: "Alice：等回复",
	}
	h.store.putConvLocked(h.store.convs[cid])
	h.store.mu.Unlock()

	notified := 0
	h.store.onPending = func() {
		// Mirror inbox_pending.go:84 which acquires sp.mu.Lock() synchronously.
		sp.mu.Lock()
		notified++
		sp.mu.Unlock()
	}

	o := &OutboxItem{
		Ref: "ref_dl_1", Conv: cid, State: outPending, Text: "已处理", At: now,
		WatchRuleID: "r_deadlock", WatchMsgKey: cid + ":m1", WatchReplyKind: watchReplyKindApproved,
	}
	msg := InboxMsg{ID: "out:ref_dl_1", Conv: cid, At: now, Mine: true, Human: true, Text: "已处理", Ref: "ref_dl_1"}
	done := make(chan error, 1)
	go func() {
		done <- h.putInboxReplyOut(o, &msg, "你：已处理")
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("putInboxReplyOut: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("putInboxReplyOut deadlocked while notifying pending listeners under sp.mu")
	}
	if notified == 0 {
		t.Fatal("expected onPendingChange callback to run after releasing sp.mu")
	}
}

func TestDetailSnapshotScrubsRecallCommittedDuringFailedRPC(t *testing.T) {
	s := &Server{}
	_, h, _ := newExtTestHubOn(t, s)
	man := fakeManifest(larkxID, "receive")
	man.Contributes.Connector.Capabilities = append(man.Contributes.Connector.Capabilities, capInboxRecent)
	now := time.Now().UTC().Truncate(time.Second)
	cid := convID(larkxID, "oc_fail_rpc")
	secretIn := "SECRET_IN_DURING_RPC_6611"
	secretOut := "SECRET_OUT_DURING_RPC_6622"

	h.store.mu.Lock()
	h.store.convs[cid] = &InboxConv{
		ID: cid, Ext: larkxID, Chat: "oc_fail_rpc", Name: "私聊", Kind: "dm",
		On: true, LastAt: now, LastMsgID: "m_rpc_in", Preview: "Alice：" + secretIn,
	}
	h.store.putConvLocked(h.store.convs[cid])
	h.store.mu.Unlock()
	h.store.addMsg(InboxMsg{ID: "m_rpc_in", Conv: cid, At: now, Sender: "Alice", Text: secretIn})
	o := &OutboxItem{Ref: "ref_rpc", Conv: cid, State: extproto.DeliverySent, MessageID: "m_rpc_out", Text: secretOut, At: now.Add(-time.Minute)}
	if err := h.store.putOut(o); err != nil {
		t.Fatalf("putOut: %v", err)
	}
	h.store.addMsg(InboxMsg{ID: "out:ref_rpc", Conv: cid, At: now.Add(-time.Minute), Mine: true, Text: secretOut, Ref: "ref_rpc", SourceID: "m_rpc_out"})

	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	peerHub := extproto.NewPeer(left, left, "hub", nil, nil)
	peerExt := extproto.NewPeer(right, right, larkxID, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == extproto.MInboxRecent {
			// Commit recalls for both m_rpc_in and m_rpc_out WHILE RPC is in flight, then fail RPC!
			h.store.recordRecalled(cid, "m_rpc_in", now, "Alice", false)
			h.store.recordRecalled(cid, "m_rpc_out", now.Add(-time.Minute), "", true)
			return nil, &extproto.Error{Code: extproto.ErrTimeout, Message: "timeout"}
		}
		return map[string]any{}, nil
	}, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	go peerHub.Serve(ctx)
	go peerExt.Serve(ctx)

	h.mu.Lock()
	h.cat[larkxID] = man
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true, Config: map[string]any{larkShowRecalledKey: false}}
	h.runs[larkxID] = &extRun{h: h, man: man, peer: peerHub, proc: extProcState{State: extRunning}}
	h.mu.Unlock()

	rec := httptest.NewRecorder()
	s.inboxConv(rec, httptest.NewRequest(http.MethodGet, "/api/inbox/conv?id="+cid, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET conv = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, secretIn) || strings.Contains(body, secretOut) {
		t.Fatalf("detail response leaked recalled text committed during failed RPC: %s", body)
	}
}

func TestPersistFixedWatchSendTxCommitsOutboxMsgAndPreviewAtomically(t *testing.T) {
	s := &Server{}
	sp, h, _ := newExtTestHubOn(t, s)
	now := time.Now().UTC().Truncate(time.Second)
	cid := convID(larkxID, "oc_fixed_tx")

	h.store.mu.Lock()
	h.store.convs[cid] = &InboxConv{
		ID: cid, Ext: larkxID, Chat: "oc_fixed_tx", Name: "群聊", Kind: chatGroup,
		On: true, LastAt: now.Add(-time.Minute), Preview: "旧消息",
	}
	h.store.putConvLocked(h.store.convs[cid])
	h.store.mu.Unlock()

	o := &OutboxItem{Ref: "ref_fixed_tx", Conv: cid, State: outPending, Text: "固定自动回复", At: now}
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	send, err := sp.persistFixedWatchSendTx(tx, o, "固定自动回复")
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("persistFixedWatchSendTx: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit tx: %v", err)
	}
	// BEFORE publishFixedWatchReply runs, outbox + ext_msgs + ext_convs must all be committed!
	if got := h.store.out("ref_fixed_tx"); got == nil {
		t.Fatal("ext_outbox missing after batch commit")
	}
	foundMsg := false
	for _, m := range h.store.msgs(cid, time.Time{}) {
		if m.ID == "out:ref_fixed_tx" && m.Text == "固定自动回复" {
			foundMsg = true
		}
	}
	if !foundMsg {
		t.Fatal("ext_msgs[out:ref_fixed_tx] missing after batch commit")
	}
	if send.updatedConv == nil || !strings.Contains(send.updatedConv.Preview, "固定自动回复") {
		t.Fatalf("expected updatedConv preview to be committed in tx, got %+v", send.updatedConv)
	}
}
