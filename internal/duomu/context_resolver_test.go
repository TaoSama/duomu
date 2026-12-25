package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/TaoSama/duomu/internal/extproto"
)

func attachTestLarkxPeer(t *testing.T, h *extHost, handler func(context.Context, string, json.RawMessage) (any, error)) {
	t.Helper()
	loadBuiltinLarkxManifest(t, h)
	m := h.manifest(larkxID)
	if m == nil {
		t.Fatal("larkx manifest not loaded")
	}
	hubConn, extConn := net.Pipe()
	t.Cleanup(func() {
		_ = hubConn.Close()
		_ = extConn.Close()
	})
	peer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	remote := extproto.NewPeer(extConn, extConn, "p", handler, nil)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go peer.Serve(ctx)
	go remote.Serve(ctx)
	h.mu.Lock()
	h.runs[larkxID] = &extRun{h: h, man: m, peer: peer, proc: extProcState{State: extRunning}}
	h.mu.Unlock()
}

func seedContextConv(t *testing.T, h *extHost, c InboxConv) {
	t.Helper()
	h.store.mu.Lock()
	cp := c
	h.store.convs[cp.ID] = &cp
	h.store.putConvLocked(&cp)
	h.store.mu.Unlock()
}

func insertRecallTombstone(t *testing.T, h *extHost, convID, msgID string, at time.Time) {
	t.Helper()
	if _, err := h.store.db.Exec(
		`INSERT INTO ext_msg_recalls(conv,id,at) VALUES(?,?,?) ON CONFLICT(conv,id) DO UPDATE SET at=excluded.at`,
		convID, msgID, at.UnixMilli(),
	); err != nil {
		t.Fatal(err)
	}
}

func TestContextResolverLiveDMGroupAndTopicGroupTimeline(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	now := time.Date(2026, 12, 25, 16, 0, 0, 0, time.Local)
	ownerTrue := true
	ownerFalse := false

	// 1) DM + Ordinary Group + Topic Group conversations (all On=false to prove live source works without local ext_msgs).
	dmConv := InboxConv{ID: convID(larkxID, "dm1"), Ext: larkxID, Chat: "dm1", Name: "同事甲", Kind: "dm", On: false}
	grpConv := InboxConv{ID: convID(larkxID, "g1"), Ext: larkxID, Chat: "g1", Name: "研发群", Kind: chatGroup, On: false}
	tgConv := InboxConv{ID: convID(larkxID, "tg1"), Ext: larkxID, Chat: "tg1", Name: "话题群", Kind: chatGroup, TopicGroup: true, On: false}
	seedContextConv(t, h, dmConv)
	seedContextConv(t, h, grpConv)
	seedContextConv(t, h, tgConv)

	attachTestLarkxPeer(t, h, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extproto.MInboxRecent:
			var req extproto.InboxRecentRequest
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			switch req.ChatID {
			case "dm1":
				return extproto.InboxRecentResult{
					Messages: []extproto.Message{
						{ID: "old", ChatID: "dm1", SenderName: "同事甲", Text: "超窗老消息", At: now.Add(-30 * time.Hour).Format(time.RFC3339)},
						{ID: "sys1", ChatID: "dm1", Text: "系统提示", At: now.Add(-5 * time.Minute).Format(time.RFC3339), View: &extproto.MessageView{Kind: "system"}},
						{ID: "m1", ChatID: "dm1", SenderName: "同事甲\u202e", Owner: &ownerFalse, Text: "方案\x07确认一下\r\n第二行", At: now.Add(-4 * time.Minute).Format(time.RFC3339)},
						{ID: "q1", ChatID: "dm1", SenderName: "同事甲", Owner: &ownerFalse, Text: "已展开引用不应重复", At: now.Add(-3 * time.Minute).Format(time.RFC3339)},
						{ID: "m2", ChatID: "dm1", SenderName: "我", Owner: &ownerTrue, Text: "好的我看下", At: now.Add(-2 * time.Minute).Format(time.RFC3339)},
						{ID: "anchor", ChatID: "dm1", SenderName: "同事甲", Owner: &ownerFalse, Text: "当前触发消息", At: now.Format(time.RFC3339)},
						{ID: "future", ChatID: "dm1", SenderName: "同事甲", Owner: &ownerFalse, Text: "未来消息不应混入", At: now.Add(time.Minute).Format(time.RFC3339)},
					},
					History: &extproto.InboxHistory{Next: "m:90"},
				}, nil
			case "g1":
				msgs := make([]extproto.Message, 0, 12)
				for i := 0; i < 12; i++ {
					msgs = append(msgs, extproto.Message{
						ID: fmt.Sprintf("gm%d", i), ChatID: "g1", SenderName: "成员",
						Text: strings.Repeat("群", 300), At: now.Add(-time.Duration(12-i) * time.Minute).Format(time.RFC3339),
					})
				}
				return extproto.InboxRecentResult{Messages: msgs}, nil
			case "tg1":
				return extproto.InboxRecentResult{
					Messages: []extproto.Message{
						{ID: "t_root", ChatID: "tg1", SenderName: "甲", Text: "当前话题根帖重复副本", At: now.Add(-10 * time.Minute).Format(time.RFC3339), LarkMessage: extproto.LarkMessage{RootID: "t_root", ThreadID: "th1"}},
						{ID: "t_dup", ChatID: "tg1", SenderName: "乙", Text: "当前话题回复重复副本", At: now.Add(-8 * time.Minute).Format(time.RFC3339), LarkMessage: extproto.LarkMessage{RootID: "t_root", ThreadID: "th1"}},
						{ID: "other_old", ChatID: "tg1", SenderName: "丙", Text: "超过24小时的同群旧消息", At: now.Add(-26 * time.Hour).Format(time.RFC3339)},
						{ID: "other1", ChatID: "tg1", SenderName: "丙", Text: "同群相邻话题：今晚发布", At: now.Add(-6 * time.Minute).Format(time.RFC3339)},
						{ID: "other2", ChatID: "tg1", SenderName: "丁", Text: "已确认灰度名单", At: now.Add(-3 * time.Minute).Format(time.RFC3339)},
					},
				}, nil
			}
		case extproto.MInboxLarkAction:
			var req extproto.InboxLarkActionRequest
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			if req.Action == "topic" && req.ChatID == "tg1" {
				return extproto.InboxLarkActionResult{
					Messages: []extproto.Message{
						{ID: "t_root", ChatID: "tg1", SenderName: "甲", Text: "当前话题根帖正文", At: now.Add(-10 * time.Minute).Format(time.RFC3339), LarkMessage: extproto.LarkMessage{RootID: "t_root", ThreadID: "th1"}},
						{ID: "t_dup", ChatID: "tg1", SenderName: "乙", Text: "当前话题楼层回复", At: now.Add(-8 * time.Minute).Format(time.RFC3339), LarkMessage: extproto.LarkMessage{RootID: "t_root", ThreadID: "th1"}},
						{ID: "t_cur", ChatID: "tg1", SenderName: "甲", Text: "当前锚点消息", At: now.Format(time.RFC3339), LarkMessage: extproto.LarkMessage{RootID: "t_root", ThreadID: "th1"}},
					},
				}, nil
			}
		}
		return nil, errors.New("unexpected rpc " + method)
	})

	resolver := h.contextResolver()

	t.Run("DM live bounds, exclusions, pagination, and sanitization", func(t *testing.T) {
		win, err := resolver.Resolve(t.Context(), ContextQuery{
			ConvID:      dmConv.ID,
			Scope:       ScopeChat,
			AnchorMsgID: "anchor",
			ExcludeIDs:  []string{"q1"},
			AnchorAt:    now,
			MaxMsgs:     10,
			MaxChars:    4000,
			RowRunes:    1000,
			MaxAge:      24 * time.Hour,
			AllowLive:   true,
			Now:         now,
		})
		if err != nil {
			t.Fatal(err)
		}
		if win.Source != contextSourceLive || !win.HasMore || win.NextCursor != "m:90" {
			t.Fatalf("unexpected window meta: %+v", win)
		}
		if len(win.Items) != 2 || win.Items[0].ID != "m1" || win.Items[1].ID != "m2" {
			t.Fatalf("unexpected DM items: %+v", win.Items)
		}
		if strings.Contains(win.Items[0].SenderName, "\u202e") || strings.Contains(win.Items[0].Text, "\x07") {
			t.Fatalf("bidi/control chars were not stripped: %+v", win.Items[0])
		}
	})

	t.Run("Ordinary group strict rune budget including newlines", func(t *testing.T) {
		win, err := resolver.Resolve(t.Context(), ContextQuery{
			ConvID:    grpConv.ID,
			Scope:     ScopeChat,
			AnchorAt:  now,
			MaxMsgs:   8,
			MaxChars:  1000,
			RowRunes:  400,
			MaxAge:    12 * time.Hour,
			AllowLive: true,
			Now:       now,
		})
		if err != nil {
			t.Fatal(err)
		}
		if win.Source != contextSourceLive || !win.Truncated || len(win.Items) == 0 || len(win.Items) > 8 {
			t.Fatalf("unexpected group window: source=%q trunc=%v len=%d", win.Source, win.Truncated, len(win.Items))
		}
		block := formatContextWindowBlock(win, contextFormatOpts{})
		_, body, _ := strings.Cut(block, extContextHeader)
		if got := utf8.RuneCountInString(strings.TrimSuffix(body, "\n")); got > 1000 {
			t.Fatalf("formatted runes = %d, exceeded strict 1000 budget", got)
		}
	})

	t.Run("Topic group separates topic and deduplicated same-group timeline", func(t *testing.T) {
		win, err := resolver.Resolve(t.Context(), ContextQuery{
			ConvID:           tgConv.ID,
			Scope:            ScopeTopic,
			TopicID:          "t_root",
			ThreadID:         "th1",
			TopicGroup:       true,
			AnchorMsgID:      "t_cur",
			AnchorAt:         now,
			MaxMsgs:          10,
			MaxChars:         2000,
			RowRunes:         400,
			IncludeTimeline:  true,
			TimelineMaxMsgs:  6,
			TimelineMaxChars: 1500,
			TimelineRowRunes: 500,
			TimelineMaxAge:   24 * time.Hour,
			AllowLive:        true,
			Now:              now,
		})
		if err != nil {
			t.Fatal(err)
		}
		if win.Source != contextSourceLive {
			t.Fatalf("source = %q, want live", win.Source)
		}
		block := formatContextWindowBlock(win, contextFormatOpts{includeRootTag: true})
		for _, want := range []string{
			extContextHeader,
			"根帖 · 甲",
			"当前话题楼层回复",
			extGroupTimelineHeader,
			"同群相邻话题：今晚发布",
			"已确认灰度名单",
		} {
			if !strings.Contains(block, want) {
				t.Errorf("missing %q in:\n%s", want, block)
			}
		}
		for _, forbid := range []string{"当前话题根帖重复副本", "当前话题回复重复副本", "当前锚点消息", "超过24小时的同群旧消息"} {
			if strings.Contains(block, forbid) {
				t.Errorf("leaked forbidden %q in:\n%s", forbid, block)
			}
		}
		if strings.Index(block, "当前话题楼层回复") > strings.Index(block, extGroupTimelineHeader) {
			t.Errorf("timeline must appear after primary topic section:\n%s", block)
		}
	})
}

func TestContextResolverRecallAntiLeak48h(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	now := time.Date(2026, 12, 25, 17, 0, 0, 0, time.Local)
	conv := InboxConv{ID: convID(larkxID, "c_rec"), Ext: larkxID, Chat: "c_rec", Name: "保密群", Kind: chatGroup, On: true}
	seedContextConv(t, h, conv)

	// Record a recent (<48h) recall tombstone and an expired (>48h) tombstone.
	insertRecallTombstone(t, h, conv.ID, "r_recent", now.Add(-6*time.Hour))
	insertRecallTombstone(t, h, conv.ID, "r_expired", now.Add(-49*time.Hour))

	// Local ext_msgs contains normal, recalled-by-tombstone, and recalled-by-view rows.
	for _, m := range []InboxMsg{
		{ID: "r_recent", Conv: conv.ID, At: now.Add(-10 * time.Minute), SenderName: "甲", Text: "已撤回的绝密内容(本地)"},
		{ID: "r_view", Conv: conv.ID, At: now.Add(-9 * time.Minute), SenderName: "甲", Text: "撤回了一条消息",
			View: &extproto.MessageView{Kind: "recalled", Original: &extproto.MessageView{Kind: "text", Nodes: []extproto.MessageNode{{Kind: "text", Text: "绝密原文View"}}}}},
		{ID: "r_expired", Conv: conv.ID, At: now.Add(-8 * time.Minute), SenderName: "乙", Text: "超48h墓碑后保留的正常消息"},
		{ID: "ok_local", Conv: conv.ID, At: now.Add(-5 * time.Minute), SenderName: "丙", Text: "正常本地上文"},
	} {
		if _, err := putInboxMsg(h.store.db, m); err != nil {
			t.Fatal(err)
		}
	}

	// Live RPC returns both a show_recalled message (with View.Original) and a stale-cached recalled ID.
	attachTestLarkxPeer(t, h, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MInboxRecent {
			return nil, errors.New("unexpected rpc " + method)
		}
		return extproto.InboxRecentResult{
			Messages: []extproto.Message{
				{ID: "r_recent", ChatID: "c_rec", SenderName: "甲", Text: "已撤回的绝密内容(缓存未刷新)", At: now.Add(-10 * time.Minute).Format(time.RFC3339)},
				{ID: "r_orig", ChatID: "c_rec", SenderName: "甲", Text: "撤回了一条消息", At: now.Add(-7 * time.Minute).Format(time.RFC3339),
					View: &extproto.MessageView{Kind: "recalled", Original: &extproto.MessageView{Kind: "text", Nodes: []extproto.MessageNode{{Kind: "text", Text: "绝密Original绝不能喂给模型"}}}}},
				{ID: "ok_live", ChatID: "c_rec", SenderName: "丙", Text: "正常实时上文", At: now.Add(-4 * time.Minute).Format(time.RFC3339)},
			},
		}, nil
	})

	resolver := h.contextResolver()

	// Priority 1: Supplied must filter 48h ext_msg_recalls.
	winSup, err := resolver.Resolve(t.Context(), ContextQuery{
		ConvID: conv.ID,
		Scope:  ScopeChat,
		Supplied: []extproto.ContextMessage{
			{ID: "r_recent", SenderName: "甲", Text: "已撤回的绝密内容(Supplied)", At: now.Add(-10 * time.Minute).Format(time.RFC3339)},
			{ID: "ok_sup", SenderName: "丙", Text: "正常推送上文", At: now.Add(-4 * time.Minute).Format(time.RFC3339)},
		},
		Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if winSup.Source != contextSourceSupplied || len(winSup.Items) != 1 || winSup.Items[0].ID != "ok_sup" {
		t.Fatalf("supplied recall filter failed: %+v", winSup)
	}

	// Priority 2: Live must filter both View.Kind==recalled (incl. View.Original) and 48h ext_msg_recalls.
	winLive, err := resolver.Resolve(t.Context(), ContextQuery{
		ConvID:    conv.ID,
		Scope:     ScopeChat,
		AnchorAt:  now,
		AllowLive: true,
		Now:       now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if winLive.Source != contextSourceLive || len(winLive.Items) != 1 || winLive.Items[0].ID != "ok_live" {
		t.Fatalf("live recall filter failed: %+v", winLive)
	}

	// Priority 3: Local must filter 48h ext_msg_recalls and View.Kind==recalled, while >48h expired tombstone no longer blocks.
	winLocal, err := resolver.Resolve(t.Context(), ContextQuery{
		ConvID:    conv.ID,
		Scope:     ScopeChat,
		AnchorAt:  now,
		AllowLive: false,
		Now:       now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if winLocal.Source != contextSourceLocal || len(winLocal.Items) != 2 {
		t.Fatalf("local recall filter failed: %+v", winLocal)
	}
	for _, it := range winLocal.Items {
		if it.ID == "r_recent" || it.ID == "r_view" {
			t.Fatalf("recalled item leaked from local fallback: %+v", it)
		}
	}
}

func TestExtRequestLocalFallbackSurvivesConsecutiveHandedTurns(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	man := fakeManifest("fakew", "receive")
	man.Defaults.Conversations = ""
	now := time.Date(2026, 12, 25, 16, 30, 0, 0, time.Local)
	// Simulate turn 1 already advancing conv.Handed to now-2m.
	conv := InboxConv{
		ID: convID("fakew", "dm_seq"), Ext: "fakew", Chat: "dm_seq", Name: "同事乙",
		On: true, Handed: now.Add(-2 * time.Minute),
	}
	if _, err := putInboxMsg(h.store.db, InboxMsg{
		ID: "turn1", Conv: conv.ID, At: now.Add(-2 * time.Minute), SenderName: "同事乙", Text: "上一轮关键上下文",
	}); err != nil {
		t.Fatal(err)
	}
	text, err := h.requestText(man, conv, incomingMsg{
		ID: "turn2", Chat: "dm_seq", Owner: true, At: now, Text: "/ai 按刚才说的继续",
	}, "按刚才说的继续")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "上一轮关键上下文") {
		t.Fatalf("consecutive turn lost prior context due to Handed cutoff:\n%s", text)
	}
}

func TestInboxDraftUsesRuneBudgetAndSkipsRecalls(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	now := time.Date(2026, 12, 25, 16, 40, 0, 0, time.Local)
	conv := InboxConv{ID: convID(larkxID, "draft1"), Ext: larkxID, Chat: "draft1", Name: "发布群", Kind: chatGroup, On: true}
	seedContextConv(t, h, conv)
	insertRecallTombstone(t, h, conv.ID, "rec_tomb", now.Add(-time.Hour))

	// 12 Chinese messages * 300 runes = 3600 runes (~10800 UTF-8 bytes > 4500 bytes).
	// Under Unicode rune budgeting all 12 must fit; under the old len() byte bug more than half were dropped.
	msgs := make([]InboxMsg, 0, 14)
	msgs = append(msgs,
		InboxMsg{ID: "rec_tomb", Conv: conv.ID, At: now.Add(-20 * time.Minute), SenderName: "甲", Text: "撤回墓碑内容不应出现"},
		InboxMsg{ID: "rec_view", Conv: conv.ID, At: now.Add(-19 * time.Minute), SenderName: "甲", Text: "撤回了一条消息",
			View: &extproto.MessageView{Kind: "recalled", Original: &extproto.MessageView{Kind: "text", Nodes: []extproto.MessageNode{{Kind: "text", Text: "撤回原件"}}}}},
	)
	for i := 0; i < 12; i++ {
		msgs = append(msgs, InboxMsg{
			ID:         fmt.Sprintf("cm%d", i),
			Conv:       conv.ID,
			At:         now.Add(-time.Duration(15-i) * time.Minute),
			SenderName: "甲",
			Text:       fmt.Sprintf("第%02d条：", i) + strings.Repeat("中", 290),
		})
	}
	prompt := sp.s.buildDraftPrompt(conv, msgs, "", "", "", nil)
	if strings.Contains(prompt, "撤回墓碑内容不应出现") || strings.Contains(prompt, "撤回了一条消息") || strings.Contains(prompt, "撤回原件") {
		t.Fatalf("draft prompt leaked recalled content:\n%s", prompt)
	}
	if !strings.Contains(prompt, "第00条：") || !strings.Contains(prompt, "第11条：") {
		t.Fatalf("draft prompt truncated Chinese context by UTF-8 bytes instead of runes:\n%s", prompt)
	}
}

func TestWatchClassifierDefaultNoHistoryAndOptInContext(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	now := time.Date(2026, 12, 25, 17, 10, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return now }

	conv := InboxConv{ID: convID(larkxID, "dm_cls"), Ext: larkxID, Chat: "dm_cls", Name: "同事丙", Kind: "dm", On: true}
	seedContextConv(t, h, conv)
	insertRecallTombstone(t, h, conv.ID, "cls_rec", now.Add(-30*time.Minute))

	var liveCalls atomic.Int32
	attachTestLarkxPeer(t, h, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == extproto.MInboxRecent {
			liveCalls.Add(1)
			return extproto.InboxRecentResult{
				Messages: []extproto.Message{
					{ID: "cls_old", ChatID: "dm_cls", SenderName: "同事丙", Text: "20分钟前的旧消息", At: now.Add(-20 * time.Minute).Format(time.RFC3339)},
					{ID: "cls_rec", ChatID: "dm_cls", SenderName: "同事丙", Text: "被撤回的敏感历史", At: now.Add(-5 * time.Minute).Format(time.RFC3339)},
					{ID: "cls_1", ChatID: "dm_cls", SenderName: "同事丙", Text: "前一条：选方案A还是B？", At: now.Add(-3 * time.Minute).Format(time.RFC3339)},
					{ID: "cls_2", ChatID: "dm_cls", SenderName: "同事丙", Text: "第二条：请尽快确认", At: now.Add(-1 * time.Minute).Format(time.RFC3339)},
					{ID: "cls_cur", ChatID: "dm_cls", SenderName: "同事丙", Text: "可以", At: now.Format(time.RFC3339)},
				},
			}, nil
		}
		return nil, errors.New("unexpected rpc " + method)
	})

	var mu sync.Mutex
	var capturedPrompts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
			for _, m := range body.Messages {
				if m.Role == "user" {
					mu.Lock()
					capturedPrompts = append(capturedPrompts, m.Content)
					mu.Unlock()
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"match\":true,\"reason\":\"confirmed\"}"}}]}`))
	}))
	defer srv.Close()

	h.mu.Lock()
	h.sets[featureSmallModel] = ExtSetting{ID: featureSmallModel, Enabled: true}
	h.mu.Unlock()
	prov, err := h.smallModel.upsertProvider(SmallModelUpsert{
		Name:         "test-sm",
		Protocol:     smallModelProtoOpenAIChat,
		BaseURL:      srv.URL,
		APIKey:       "sk-test",
		DefaultModel: "m-fast",
		Models:       []string{"m-fast"},
	})
	if err != nil {
		t.Fatal(err)
	}

	ev := IngressEvent{
		Channel: larkxID, ConvID: conv.ID, Chat: "dm_cls", ChatName: "同事丙", ChatKind: "dm",
		MsgID: "cls_cur", MsgKey: conv.ID + ":cls_cur", SenderName: "同事丙", Text: "可以", At: now,
	}

	// 1) Default rule: classifier_context unset -> MUST NOT fetch history or inject it.
	defaultRule := ExtWatchRule{
		ID: "w_cls_default", Name: "默认分类", Action: watchActionSemantic,
		Semantic: sanitizeWatchSemanticMap(map[string]any{
			"provider_id":   prov.ID,
			"model":         "m-fast",
			"filter_prompt": "判断对方是否在确认方案",
			"reply_mode":    watchReplyModeApproval,
		}),
	}
	if _, exists := defaultRule.Semantic["classifier_context"]; exists {
		t.Fatalf("default sanitized semantic map must omit classifier_context: %+v", defaultRule.Semantic)
	}
	if _, err := h.smallModel.classify(t.Context(), defaultRule, ev); err != nil {
		t.Fatalf("default classify failed: %v", err)
	}
	if got := liveCalls.Load(); got != 0 {
		t.Fatalf("default classifier performed %d history RPC(s), want 0", got)
	}
	mu.Lock()
	defaultPrompt := capturedPrompts[0]
	mu.Unlock()
	if strings.Contains(defaultPrompt, "[Recent context]") || strings.Contains(defaultPrompt, "选方案A还是B") {
		t.Fatalf("default classifier prompt leaked history:\n%s", defaultPrompt)
	}

	// 2) Opt-in rule: classifier_context=true -> fetches <=2 msgs within 15min, <=400 runes, recall-filtered.
	optInRule := ExtWatchRule{
		ID: "w_cls_optin", Name: "带上下文分类", Action: watchActionSemantic,
		Semantic: sanitizeWatchSemanticMap(map[string]any{
			"provider_id":        prov.ID,
			"model":              "m-fast",
			"filter_prompt":      "判断对方是否在确认方案",
			"reply_mode":         watchReplyModeApproval,
			"classifier_context": true,
		}),
	}
	if optInRule.Semantic["classifier_context"] != true {
		t.Fatalf("opt-in classifier_context was not preserved: %+v", optInRule.Semantic)
	}
	if _, err := h.smallModel.classify(t.Context(), optInRule, ev); err != nil {
		t.Fatalf("opt-in classify failed: %v", err)
	}
	if got := liveCalls.Load(); got != 1 {
		t.Fatalf("opt-in classifier made %d history RPC(s), want 1", got)
	}
	mu.Lock()
	optInPrompt := capturedPrompts[1]
	mu.Unlock()
	for _, want := range []string{"[Recent context]", "[Current message]", "选方案A还是B", "请尽快确认"} {
		if !strings.Contains(optInPrompt, want) {
			t.Errorf("opt-in classifier prompt missing %q:\n%s", want, optInPrompt)
		}
	}
	for _, forbid := range []string{"20分钟前的旧消息", "被撤回的敏感历史"} {
		if strings.Contains(optInPrompt, forbid) {
			t.Errorf("opt-in classifier prompt leaked %q:\n%s", forbid, optInPrompt)
		}
	}
}

func TestWatchLLMContextPrefetchSingleBatchAndZeroCostFixedMode(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	now := time.Date(2026, 12, 25, 17, 20, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return now }

	conv := InboxConv{ID: convID(larkxID, "tg_w"), Ext: larkxID, Chat: "tg_w", Name: "话题规则群", Kind: chatGroup, TopicGroup: true, On: false}
	seedContextConv(t, h, conv)
	insertRecallTombstone(t, h, conv.ID, "w_rec", now.Add(-time.Hour))

	var liveCalls atomic.Int32
	attachTestLarkxPeer(t, h, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		liveCalls.Add(1)
		switch method {
		case extproto.MInboxLarkAction:
			return extproto.InboxLarkActionResult{
				Messages: []extproto.Message{
					{ID: "root1", ChatID: "tg_w", SenderName: "甲", Text: "话题根帖：预算讨论", At: now.Add(-15 * time.Minute).Format(time.RFC3339), LarkMessage: extproto.LarkMessage{RootID: "root1", ThreadID: "th_w"}},
					{ID: "w_rec", ChatID: "tg_w", SenderName: "乙", Text: "撤回的讨论不应泄露", At: now.Add(-12 * time.Minute).Format(time.RFC3339), LarkMessage: extproto.LarkMessage{RootID: "root1", ThreadID: "th_w"}},
					{ID: "m_single", ChatID: "tg_w", SenderName: "乙", Text: "这条触发单条规则", At: now.Format(time.RFC3339), LarkMessage: extproto.LarkMessage{RootID: "root1", ThreadID: "th_w"}},
					{ID: "b1", ChatID: "tg_w", SenderName: "乙", Text: "批次第一条", At: now.Add(-2 * time.Minute).Format(time.RFC3339), LarkMessage: extproto.LarkMessage{RootID: "root1", ThreadID: "th_w"}},
					{ID: "b2", ChatID: "tg_w", SenderName: "乙", Text: "批次第二条", At: now.Add(-1 * time.Minute).Format(time.RFC3339), LarkMessage: extproto.LarkMessage{RootID: "root1", ThreadID: "th_w"}},
				},
			}, nil
		case extproto.MInboxRecent:
			return extproto.InboxRecentResult{
				Messages: []extproto.Message{
					{ID: "root1", ChatID: "tg_w", SenderName: "甲", Text: "重复根帖", At: now.Add(-15 * time.Minute).Format(time.RFC3339), LarkMessage: extproto.LarkMessage{RootID: "root1", ThreadID: "th_w"}},
					{ID: "tl1", ChatID: "tg_w", SenderName: "丙", Text: "同群近期进展：已批准方案", At: now.Add(-5 * time.Minute).Format(time.RFC3339)},
				},
			}, nil
		}
		return nil, errors.New("unexpected rpc " + method)
	})

	// 1) Fixed reply rule must NOT trigger any live context RPC.
	fixedRule := &ExtWatchRule{
		ID: "w_fixed", Kind: watchKindRule, Name: "固定回复", Action: watchActionSemantic, Enabled: true,
		Filter: WatchFilter{Channel: larkxID, Scopes: []string{watchScopeGroup}, Chats: []string{"tg_w"}},
		Semantic: sanitizeWatchSemanticMap(map[string]any{
			"filter_mode":  watchFilterModeExact,
			"filter_exact": "收到",
			"exec_mode":    watchExecModeFixed,
			"fixed_reply":  "好的",
			"reply_mode":   watchReplyModeApproval,
		}),
	}
	// 2) Single LLM reply rule inside topic group.
	singleRule := &ExtWatchRule{
		ID: "w_single", Kind: watchKindRule, Name: "单条回复", Action: watchActionSemantic, Enabled: true,
		Filter: WatchFilter{Channel: larkxID, Scopes: []string{watchScopeGroup}, Chats: []string{"tg_w"}},
		Semantic: sanitizeWatchSemanticMap(map[string]any{
			"provider_id":   "p1",
			"filter_prompt": "需要回复",
			"llm_prompt":    "结合背景起草回复",
			"reply_mode":    watchReplyModeApproval,
		}),
	}
	// 3) Batched LLM reply rule inside topic group.
	batchRule := &ExtWatchRule{
		ID: "w_batch", Kind: watchKindRule, Name: "合批回复", Action: watchActionSemantic, Enabled: true,
		Filter: WatchFilter{Channel: larkxID, Scopes: []string{watchScopeGroup}, Chats: []string{"tg_w"}},
		Semantic: sanitizeWatchSemanticMap(map[string]any{
			"provider_id":   "p1",
			"filter_prompt": "需要回复",
			"llm_prompt":    "合并回复",
			"reply_mode":    watchReplyModeApproval,
		}),
		WakePolicy: &WatchWakePolicy{Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet, Quiet: "30s", MaxWait: "60s"}},
	}
	sp.mu.Lock()
	sp.watches = append(sp.watches, fixedRule, singleRule, batchRule)
	for _, r := range []*ExtWatchRule{fixedRule, singleRule, batchRule} {
		if err := writeWatchRule(sp.db, r); err != nil {
			sp.mu.Unlock()
			t.Fatal(err)
		}
	}
	sp.mu.Unlock()

	baseEv := IngressEvent{
		Channel: larkxID, ConvID: conv.ID, Chat: "tg_w", ChatName: "话题规则群", ChatKind: chatGroup, ChatTopicGroup: true,
		Topic: "root1", RootID: "root1", ThreadID: "th_w", Thread: conv.threadOf("root1"),
		SenderName: "乙", Live: true, InboxHref: "#/auto/inbox/larkx/tg_w/root1",
		LarkReq: newLarkRequest(conv, incomingMsg{Chat: "tg_w", SenderName: "乙"}),
	}

	// Fixed reply: zero live context RPCs.
	evFixed := baseEv
	evFixed.MsgID, evFixed.MsgKey, evFixed.Text, evFixed.At = "m_fixed", conv.ID+":m_fixed", "收到", now
	sp.finishSemanticDecision(*fixedRule, evFixed, IngressSemanticResult{Verdict: watchActionWake, Summary: "ok"}, nil)
	if got := liveCalls.Load(); got != 0 {
		t.Fatalf("fixed reply rule made %d live context RPC(s), want 0", got)
	}

	// Single LLM wake: gets topic root + same-group nearby timeline, without recalled message or self-duplication.
	evSingle := baseEv
	evSingle.MsgID, evSingle.MsgKey, evSingle.Text, evSingle.At = "m_single", conv.ID+":m_single", "这条触发单条规则", now
	sp.finishSemanticDecision(*singleRule, evSingle, IngressSemanticResult{Verdict: watchActionWake, Summary: "hit"}, nil)
	var singleTrig *Trigger
	sp.mu.Lock()
	for _, tr := range sp.st.Triggers {
		if tr.WatchRuleID == "w_single" {
			singleTrig = tr
		}
	}
	sp.mu.Unlock()
	if singleTrig == nil {
		t.Fatal("single LLM watch trigger was not created")
	}
	for _, want := range []string{extContextHeader, "根帖 · 甲", "话题根帖：预算讨论", extGroupTimelineHeader, "同群近期进展：已批准方案"} {
		if !strings.Contains(singleTrig.Text, want) {
			t.Errorf("single watch trigger missing %q:\n%s", want, singleTrig.Text)
		}
	}
	if strings.Contains(singleTrig.Text, "撤回的讨论不应泄露") || strings.Contains(singleTrig.Text, "重复根帖") {
		t.Errorf("single watch trigger leaked recalled or duplicate text:\n%s", singleTrig.Text)
	}

	// Batched LLM wake: enqueue two messages (zero RPC during collect), flush after quiet window -> prefetches context and deduplicates b1/b2.
	callsBeforeBatch := liveCalls.Load()
	evB1 := baseEv
	evB1.MsgID, evB1.MsgKey, evB1.Text, evB1.At = "b1", conv.ID+":b1", "批次第一条", now.Add(-2*time.Minute)
	evB2 := baseEv
	evB2.MsgID, evB2.MsgKey, evB2.Text, evB2.At = "b2", conv.ID+":b2", "批次第二条", now.Add(-1*time.Minute)
	sp.finishSemanticDecision(*batchRule, evB1, IngressSemanticResult{Verdict: watchActionWake, Summary: "h1"}, nil)
	sp.finishSemanticDecision(*batchRule, evB2, IngressSemanticResult{Verdict: watchActionWake, Summary: "h2"}, nil)
	if liveCalls.Load() != callsBeforeBatch {
		t.Fatalf("batch enqueue must not prefetch live context before flush")
	}
	flushed, err := sp.flushDueWatchBatches(now.Add(2 * time.Minute))
	if err != nil || flushed != 1 {
		t.Fatalf("flushDueWatchBatches = (%d, %v), want (1, nil)", flushed, err)
	}
	var batchTrig *Trigger
	sp.mu.Lock()
	for _, tr := range sp.st.Triggers {
		if tr.WatchRuleID == "w_batch" {
			batchTrig = tr
		}
	}
	sp.mu.Unlock()
	if batchTrig == nil {
		t.Fatal("batch LLM watch trigger was not created")
	}
	for _, want := range []string{extContextHeader, "根帖 · 甲", "话题根帖：预算讨论", extGroupTimelineHeader, "同群近期进展：已批准方案"} {
		if !strings.Contains(batchTrig.Text, want) {
			t.Errorf("batch watch trigger missing %q:\n%s", want, batchTrig.Text)
		}
	}
	if strings.Contains(batchTrig.Text, "撤回的讨论不应泄露") {
		t.Errorf("batch watch trigger leaked recalled message:\n%s", batchTrig.Text)
	}
	// b1 and b2 must appear only in 【批量消息原文】, never duplicated inside the context section.
	ctxSection, _, _ := strings.Cut(batchTrig.Text, "【批量消息原文】")
	if strings.Contains(ctxSection, "批次第一条") || strings.Contains(ctxSection, "批次第二条") {
		t.Errorf("batch items were duplicated in pre-batch context:\n%s", ctxSection)
	}
	// Compact delivery formatter must stay strictly within deliveryTextLimit.
	compact := formatCompactWatchDeliveryText(batchTrig, "duomu", batchTrig.Text, deliveryTextLimit)
	if utf8.RuneCountInString(compact) > deliveryTextLimit {
		t.Fatalf("compact watch delivery exceeded %d runes: %d", deliveryTextLimit, utf8.RuneCountInString(compact))
	}
}

func TestWatchContextPrefetchHungExtensionDegradesWithoutBlockingTx(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	now := time.Now()
	conv := InboxConv{ID: convID(larkxID, "dm_hung"), Ext: larkxID, Chat: "dm_hung", Name: "卡死测试", Kind: "dm", On: false}
	seedContextConv(t, h, conv)

	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	attachTestLarkxPeer(t, h, func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
		if method == extproto.MInboxRecent {
			select {
			case entered <- struct{}{}:
			default:
			}
			select {
			case <-time.After(10 * time.Second):
			case <-ctx.Done():
			case <-release:
			}
			return nil, context.DeadlineExceeded
		}
		return nil, errors.New("unexpected rpc " + method)
	})

	rule := &ExtWatchRule{
		ID: "w_hung", Kind: watchKindRule, Name: "超时降级规则", Action: watchActionSemantic, Enabled: true,
		Filter: WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
		Semantic: sanitizeWatchSemanticMap(map[string]any{
			"provider_id":   "p1",
			"filter_prompt": "需要回复",
			"reply_mode":    watchReplyModeApproval,
		}),
	}
	sp.mu.Lock()
	sp.watches = append(sp.watches, rule)
	if err := writeWatchRule(sp.db, rule); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	ev := IngressEvent{
		Channel: larkxID, ConvID: conv.ID, Chat: "dm_hung", ChatName: "卡死测试", ChatKind: "dm",
		Thread: conv.thread(), MsgID: "m_hung", MsgKey: conv.ID + ":m_hung",
		SenderName: "同事丁", Text: "在吗", Live: true, At: now, InboxHref: "#/auto/inbox/larkx/dm_hung",
		LarkReq: newLarkRequest(conv, incomingMsg{Chat: "dm_hung", SenderName: "同事丁"}),
	}

	done := make(chan time.Duration, 1)
	go func() {
		start := time.Now()
		sp.finishSemanticDecision(*rule, ev, IngressSemanticResult{Verdict: watchActionWake, Summary: "hit"}, nil)
		done <- time.Since(start)
	}()

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("live prefetch never started")
	}

	// While the extension RPC is hung, sp.mu and SQLite write transactions must remain completely unblocked.
	txStart := time.Now()
	sp.mu.Lock()
	tx, err := sp.db.Begin()
	if err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES('hung_probe','ok') ON CONFLICT(k) DO UPDATE SET v='ok'`); err != nil {
		_ = tx.Rollback()
		sp.mu.Unlock()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()
	if elapsed := time.Since(txStart); elapsed > 500*time.Millisecond {
		t.Fatalf("SQLite transaction was blocked by hung live prefetch (%v)", elapsed)
	}

	// finishSemanticDecision must degrade around 2.5s (well below the 10s extension hang) and still emit the trigger.
	select {
	case dur := <-done:
		if dur > 6*time.Second {
			t.Fatalf("hung prefetch took %v, expected ~2.5s degradation", dur)
		}
	case <-time.After(7 * time.Second):
		t.Fatal("finishSemanticDecision did not degrade within timeout")
	}

	sp.mu.Lock()
	found := false
	for _, tr := range sp.st.Triggers {
		if tr.WatchRuleID == "w_hung" && strings.Contains(tr.Text, "在吗") {
			found = true
			break
		}
	}
	sp.mu.Unlock()
	if !found {
		t.Fatal("degraded watch wake did not create trigger")
	}

	// Also verify due batch flush degrades without blocking SQLite transactions when extension is hung.
	batchRule := &ExtWatchRule{
		ID: "w_hung_batch", Kind: watchKindRule, Name: "合批超时降级", Action: watchActionSemantic, Enabled: true,
		Filter: WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
		Semantic: sanitizeWatchSemanticMap(map[string]any{
			"provider_id":   "p1",
			"filter_prompt": "需要回复",
			"reply_mode":    watchReplyModeApproval,
		}),
		WakePolicy: &WatchWakePolicy{Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet, Quiet: "10s", MaxWait: "20s"}},
	}
	sp.mu.Lock()
	sp.watches = append(sp.watches, batchRule)
	if err := writeWatchRule(sp.db, batchRule); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	evBatch := ev
	evBatch.MsgID, evBatch.MsgKey, evBatch.Text = "m_hung_b1", conv.ID+":m_hung_b1", "合批消息"
	sp.finishSemanticDecision(*batchRule, evBatch, IngressSemanticResult{Verdict: watchActionWake, Summary: "hit"}, nil)

	flushDone := make(chan struct {
		n   int
		err error
		dur time.Duration
	}, 1)
	go func() {
		start := time.Now()
		n, err := sp.flushDueWatchBatches(now.Add(30 * time.Second))
		flushDone <- struct {
			n   int
			err error
			dur time.Duration
		}{n: n, err: err, dur: time.Since(start)}
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("batch live prefetch never started")
	}
	// Concurrent DB write must remain unblocked during batch live prefetch too.
	txStart2 := time.Now()
	if _, err := sp.db.Exec(`INSERT INTO kv(k,v) VALUES('hung_batch_probe','ok') ON CONFLICT(k) DO UPDATE SET v='ok'`); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(txStart2); elapsed > 500*time.Millisecond {
		t.Fatalf("SQLite write was blocked by hung batch live prefetch (%v)", elapsed)
	}
	select {
	case res := <-flushDone:
		if res.err != nil || res.n != 1 {
			t.Fatalf("degraded batch flush = (%d, %v), want (1, nil)", res.n, res.err)
		}
		if res.dur > 6*time.Second {
			t.Fatalf("degraded batch flush took %v, expected ~2.5s degradation", res.dur)
		}
	case <-time.After(7 * time.Second):
		t.Fatal("flushDueWatchBatches did not degrade within timeout")
	}
}
