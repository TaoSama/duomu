package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/TaoSama/duomu/internal/extproto"
	"github.com/hashicorp/yamux"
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
	text, _, err := h.requestText(man, conv, incomingMsg{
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
	now := time.Now().Truncate(time.Minute)
	sp.nowFn = func() time.Time { return now }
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

func TestContextResolverRecallCommittedDuringLiveRPCAndWatchTx(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	now := time.Now().Truncate(time.Second)
	sp.nowFn = func() time.Time { return now }

	conv := InboxConv{ID: convID(larkxID, "chat_r1_p01"), Ext: larkxID, Chat: "chat_r1_p01", Name: "撤回竞态群", Kind: chatGroup, On: true}
	seedContextConv(t, h, conv)
	h.store.addMsg(InboxMsg{ID: "m_keep", Conv: conv.ID, At: now.Add(-4 * time.Minute), SenderName: "甲", Text: "保留消息"})
	h.store.addMsg(InboxMsg{ID: "m_inflight", Conv: conv.ID, At: now.Add(-3 * time.Minute), SenderName: "乙", Text: "RPC期间撤回的机密"})

	rpcEntered := make(chan struct{}, 2)
	rpcRelease := make(chan struct{})
	attachTestLarkxPeer(t, h, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MInboxRecent {
			return nil, errors.New("unexpected rpc " + method)
		}
		select {
		case rpcEntered <- struct{}{}:
		default:
		}
		<-rpcRelease
		// Stale RPC payload still carries plaintext of m_inflight.
		return extproto.InboxRecentResult{
			Messages: []extproto.Message{
				{ID: "m_keep", ChatID: conv.Chat, SenderName: "甲", Text: "保留消息", At: now.Add(-4 * time.Minute).Format(time.RFC3339)},
				{ID: "m_inflight", ChatID: conv.Chat, SenderName: "乙", Text: "RPC期间撤回的机密", At: now.Add(-3 * time.Minute).Format(time.RFC3339)},
			},
		}, nil
	})

	// 1) In-flight recall committed via production fileIncoming while live RPC is waiting.
	winCh := make(chan ContextWindow, 1)
	errCh := make(chan error, 1)
	go func() {
		w, err := h.contextResolver().Resolve(t.Context(), ContextQuery{
			ConvID: conv.ID, Scope: ScopeChat, AnchorMsgID: "m_cur", AnchorAt: now, AllowLive: true, Now: now,
		})
		winCh <- w
		errCh <- err
	}()
	select {
	case <-rpcEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("live RPC never started")
	}
	if _, _, err := h.fileIncoming(h.manifest(larkxID), incomingMsg{
		ID: "m_inflight", Chat: conv.Chat, ChatKind: chatGroup, At: now.Add(-3 * time.Minute),
		View: &extproto.MessageView{Kind: "recalled"},
	}); err != nil {
		t.Fatalf("commit in-flight recall: %v", err)
	}
	close(rpcRelease)
	if err := <-errCh; err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	win := <-winCh
	block := formatContextWindowBlock(win, contextFormatOpts{})
	if !strings.Contains(block, "保留消息") {
		t.Fatalf("expected non-recalled message in window:\n%s", block)
	}
	if strings.Contains(block, "RPC期间撤回的机密") {
		t.Fatalf("in-flight recalled message leaked from stale live RPC:\n%s", block)
	}

	// 2) Post-prefetch recall committed before watch commit tx (single & batch).
	prefetched := &ContextWindow{
		Source: contextSourceLive,
		Items: []ContextItem{
			{ID: "m_keep", At: now.Add(-4 * time.Minute), SenderName: "甲", Role: "user", Text: "保留消息"},
			{ID: "m_post_rec", At: now.Add(-2 * time.Minute), SenderName: "丙", Role: "user", Text: "预取后撤回的机密"},
		},
	}
	if _, _, err := h.fileIncoming(h.manifest(larkxID), incomingMsg{
		ID: "m_post_rec", Chat: conv.Chat, ChatKind: chatGroup, At: now.Add(-2 * time.Minute),
		View: &extproto.MessageView{Kind: "recalled"},
	}); err != nil {
		t.Fatalf("commit post-prefetch recall: %v", err)
	}
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	filteredSingle, err := filterWatchContextTx(tx, h.store, conv.ID, now, prefetched, nil)
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("filterWatchContextTx failed: %v", err)
	}
	b := &watchBatchRecord{
		ID: "wb_rec_test", RuleID: "w_rec_b", ConvID: conv.ID, TargetThread: mainThread, ReplyMode: watchReplyModeApproval,
		Rule: ExtWatchRule{ID: "w_rec_b", Name: "撤回校验合批", Action: watchActionSemantic},
	}
	batchItems := []watchBatchItem{{
		Seq: 1, MsgKey: conv.ID + ":m_cur",
		Event: IngressEvent{
			Channel: larkxID, ConvID: conv.ID, Chat: conv.Chat, ChatKind: chatGroup,
			MsgID: "m_cur", MsgKey: conv.ID + ":m_cur", Thread: conv.threadOf(""), Text: "请回复", At: now,
		},
	}}
	sp.mu.Lock()
	trig, trigErr := sp.flushWatchBatchTriggerTx(tx, map[string]*Thread{}, b, batchItems, now, prefetched)
	sp.mu.Unlock()
	_ = tx.Rollback()
	if trigErr != nil {
		t.Fatalf("flushWatchBatchTriggerTx failed: %v", trigErr)
	}
	singleBlock := formatWatchContextBlock(filteredSingle, false)
	if !strings.Contains(singleBlock, "保留消息") || strings.Contains(singleBlock, "预取后撤回的机密") {
		t.Fatalf("single watch tx filter leaked recalled message:\n%s", singleBlock)
	}
	if !strings.Contains(trig.Text, "保留消息") || strings.Contains(trig.Text, "预取后撤回的机密") {
		t.Fatalf("batch watch tx filter leaked recalled message:\n%s", trig.Text)
	}
}

func TestExtStoreRecallOutboxNativeIDMappingAndLivePersist(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	now := time.Now().Truncate(time.Second)
	sp.nowFn = func() time.Time { return now }

	conv := InboxConv{ID: convID(larkxID, "chat_out_rec"), Ext: larkxID, Chat: "chat_out_rec", Name: "出箱撤回群", Kind: chatGroup, On: true}
	seedContextConv(t, h, conv)

	// Outbox row maps internal "out:o_rec1" <-> native "om_native_rec1".
	if err := putOut(sp.db, &OutboxItem{
		Ref: "o_rec1", Conv: conv.ID, Kind: "reply", Text: "发错的机密出箱内容",
		State: extproto.DeliverySent, MessageID: "om_native_rec1", At: now.Add(-5 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	h.store.addMsg(InboxMsg{
		ID: "out:o_rec1", Conv: conv.ID, Ref: "o_rec1", At: now.Add(-5 * time.Minute),
		Mine: true, Text: "发错的机密出箱内容",
	})
	// Simulate legacy/browser sync writing ONLY the recalled placeholder on out:o_rec1
	// (no row in ext_msg_recalls).
	h.store.updateMsgView(conv.ID, "om_native_rec1", inboxRecallText, &extproto.MessageView{Kind: "recalled"})

	// Also persist a normal incoming message that live history will later report as recalled.
	h.store.addMsg(InboxMsg{
		ID: "om_live_rec2", Conv: conv.ID, At: now.Add(-4 * time.Minute),
		SenderName: "甲", Text: "实时首次发现撤回的正文",
	})

	recalledSet, err := h.store.recalledMsgIDs(conv.ID, now)
	if err != nil {
		t.Fatalf("recalledMsgIDs failed: %v", err)
	}
	if !recalledSet["out:o_rec1"] || !recalledSet["om_native_rec1"] {
		t.Fatalf("recalledMsgIDs must include both out:o_rec1 and om_native_rec1, got %+v", recalledSet)
	}

	var callNum atomic.Int32
	attachTestLarkxPeer(t, h, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MInboxRecent {
			return nil, errors.New("unexpected rpc " + method)
		}
		n := callNum.Add(1)
		if n == 1 {
			return extproto.InboxRecentResult{
				Messages: []extproto.Message{
					// Stale live copy of recalled outbox native ID:
					{ID: "om_native_rec1", ChatID: conv.Chat, SenderName: "你", Text: "发错的机密出箱内容", At: now.Add(-5 * time.Minute).Format(time.RFC3339)},
					// Newly discovered recall in live history (with View.Original):
					{ID: "om_live_rec2", ChatID: conv.Chat, SenderName: "甲", Text: "实时首次发现撤回的正文", At: now.Add(-4 * time.Minute).Format(time.RFC3339),
						View: &extproto.MessageView{Kind: "recalled", Original: &extproto.MessageView{Kind: "text", Nodes: []extproto.MessageNode{{Kind: "text", Text: "原始撤回秘文"}}}}},
					{ID: "om_keep", ChatID: conv.Chat, SenderName: "乙", Text: "正常历史消息", At: now.Add(-2 * time.Minute).Format(time.RFC3339)},
				},
			}, nil
		}
		// Second call simulates a stale cache returning om_live_rec2 without View.Kind=recalled.
		return extproto.InboxRecentResult{
			Messages: []extproto.Message{
				{ID: "om_native_rec1", ChatID: conv.Chat, SenderName: "你", Text: "发错的机密出箱内容", At: now.Add(-5 * time.Minute).Format(time.RFC3339)},
				{ID: "om_live_rec2", ChatID: conv.Chat, SenderName: "甲", Text: "实时首次发现撤回的正文", At: now.Add(-4 * time.Minute).Format(time.RFC3339)},
				{ID: "om_keep", ChatID: conv.Chat, SenderName: "乙", Text: "正常历史消息", At: now.Add(-2 * time.Minute).Format(time.RFC3339)},
			},
		}, nil
	})

	// First resolve: blocks om_native_rec1 via outbox mapping AND persists om_live_rec2 recall.
	win1, err := h.contextResolver().Resolve(t.Context(), ContextQuery{
		ConvID: conv.ID, Scope: ScopeChat, AnchorMsgID: "om_cur", AnchorAt: now, AllowLive: true, Now: now,
	})
	if err != nil {
		t.Fatalf("first Resolve failed: %v", err)
	}
	b1 := formatContextWindowBlock(win1, contextFormatOpts{})
	if !strings.Contains(b1, "正常历史消息") {
		t.Fatalf("first resolve missing normal message:\n%s", b1)
	}
	for _, leak := range []string{"发错的机密出箱内容", "实时首次发现撤回的正文", "原始撤回秘文"} {
		if strings.Contains(b1, leak) {
			t.Fatalf("first resolve leaked %q:\n%s", leak, b1)
		}
	}

	// Verify om_live_rec2 recall was persisted to ext_msg_recalls and redacted in ext_msgs.
	var tombstoneCount int
	if err := sp.db.QueryRow(`SELECT COUNT(*) FROM ext_msg_recalls WHERE conv = ? AND id = ?`, conv.ID, "om_live_rec2").Scan(&tombstoneCount); err != nil {
		t.Fatal(err)
	}
	if tombstoneCount != 1 {
		t.Fatalf("ext_msg_recalls count for om_live_rec2 = %d, want 1", tombstoneCount)
	}

	// Second resolve: stale live response without View.Kind=recalled must STILL suppress om_live_rec2.
	win2, err := h.contextResolver().Resolve(t.Context(), ContextQuery{
		ConvID: conv.ID, Scope: ScopeChat, AnchorMsgID: "om_cur", AnchorAt: now, AllowLive: true, Now: now,
	})
	if err != nil {
		t.Fatalf("second Resolve failed: %v", err)
	}
	b2 := formatContextWindowBlock(win2, contextFormatOpts{})
	if !strings.Contains(b2, "正常历史消息") {
		t.Fatalf("second resolve missing normal message:\n%s", b2)
	}
	for _, leak := range []string{"发错的机密出箱内容", "实时首次发现撤回的正文"} {
		if strings.Contains(b2, leak) {
			t.Fatalf("second resolve leaked %q after recall persistence:\n%s", leak, b2)
		}
	}
}

func TestSmallModelClassifierTopicEnforces15MinBound(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	now := time.Date(2026, 12, 25, 17, 30, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return now }

	conv := InboxConv{ID: convID(larkxID, "tg_cls15"), Ext: larkxID, Chat: "tg_cls15", Name: "话题分类群", Kind: chatGroup, TopicGroup: true, On: true}
	seedContextConv(t, h, conv)
	// Seed local ext_msgs with a 24h-old root post and a 5min-old reply.
	h.store.addMsg(InboxMsg{
		ID: "root_old", Conv: conv.ID, At: now.Add(-24 * time.Hour), SenderName: "甲", Text: "24小时前的旧根帖不应进入分类器",
		LarkMessage: extproto.LarkMessage{RootID: "root_old", ThreadID: "th_cls15"},
	})
	h.store.addMsg(InboxMsg{
		ID: "reply_recent", Conv: conv.ID, At: now.Add(-5 * time.Minute), SenderName: "乙", Text: "5分钟前的近期回复应保留",
		LarkMessage: extproto.LarkMessage{RootID: "root_old", ThreadID: "th_cls15"},
	})

	var mu sync.Mutex
	var prompts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		for _, m := range req.Messages {
			if m.Role == "user" {
				if s, ok := m.Content.(string); ok {
					mu.Lock()
					prompts = append(prompts, s)
					mu.Unlock()
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"match\":true,\"reason\":\"ok\"}"}}]}`))
	}))
	defer srv.Close()

	h.mu.Lock()
	h.sets[featureSmallModel] = ExtSetting{ID: featureSmallModel, Enabled: true}
	h.mu.Unlock()
	prov, err := h.smallModel.upsertProvider(SmallModelUpsert{
		Name: "cls-topic-prov", Protocol: smallModelProtoOpenAIChat, BaseURL: srv.URL, APIKey: "k",
		Models: []string{"m-fast"}, DefaultModel: "m-fast",
	})
	if err != nil {
		t.Fatal(err)
	}
	rule := ExtWatchRule{
		ID: "w_cls_topic", Name: "话题分类", Action: watchActionSemantic,
		Semantic: sanitizeWatchSemanticMap(map[string]any{
			"provider_id":        prov.ID,
			"model":              "m-fast",
			"filter_prompt":      "判断是否需要处理",
			"reply_mode":         watchReplyModeApproval,
			"classifier_context": true,
		}),
	}
	ev := IngressEvent{
		Channel: larkxID, ConvID: conv.ID, Chat: conv.Chat, ChatName: conv.Name, ChatKind: chatGroup, ChatTopicGroup: true,
		Topic: "root_old", RootID: "root_old", ThreadID: "th_cls15",
		MsgID: "m_cur", MsgKey: conv.ID + ":m_cur", SenderName: "丙", Text: "同意", At: now,
	}

	// 1) Live topic RPC path: returns 24h-old root + 5min-old reply.
	attachTestLarkxPeer(t, h, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == extproto.MInboxLarkAction {
			return extproto.InboxLarkActionResult{
				Messages: []extproto.Message{
					{ID: "root_old", ChatID: conv.Chat, SenderName: "甲", Text: "24小时前的旧根帖不应进入分类器", At: now.Add(-24 * time.Hour).Format(time.RFC3339), LarkMessage: extproto.LarkMessage{RootID: "root_old", ThreadID: "th_cls15"}},
					{ID: "reply_recent", ChatID: conv.Chat, SenderName: "乙", Text: "5分钟前的近期回复应保留", At: now.Add(-5 * time.Minute).Format(time.RFC3339), LarkMessage: extproto.LarkMessage{RootID: "root_old", ThreadID: "th_cls15"}},
				},
			}, nil
		}
		return nil, errors.New("unexpected rpc " + method)
	})
	if _, err := h.smallModel.classify(t.Context(), rule, ev); err != nil {
		t.Fatalf("live topic classify failed: %v", err)
	}

	// 2) Local fallback path: detach live peer so Resolve reads local ext_msgs.
	h.mu.Lock()
	delete(h.runs, larkxID)
	h.mu.Unlock()
	if _, err := h.smallModel.classify(t.Context(), rule, ev); err != nil {
		t.Fatalf("local topic classify failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(prompts) != 2 {
		t.Fatalf("captured %d prompts, want 2", len(prompts))
	}
	for i, label := range []string{"live", "local"} {
		if !strings.Contains(prompts[i], "5分钟前的近期回复应保留") {
			t.Errorf("%s topic classifier prompt missing 5min reply:\n%s", label, prompts[i])
		}
		if strings.Contains(prompts[i], "24小时前的旧根帖不应进入分类器") {
			t.Errorf("%s topic classifier prompt broke 15min bound and leaked 24h root:\n%s", label, prompts[i])
		}
	}
}

func TestWatchPrefetchRespectsDeadlineOnStoppedPipeAndLocalReads(t *testing.T) {
	// On a busy computer the local read outlasts the 50 ms a deadline of 200 ms leaves
	// for it. This clock only advances while everything waits.
	synctest.Test(t, testWatchPrefetchRespectsDeadline)
}

func testWatchPrefetchRespectsDeadline(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	now := time.Now().Truncate(time.Second)
	sp.nowFn = func() time.Time { return now }

	conv := InboxConv{ID: convID(larkxID, "chat_pipe_stall"), Ext: larkxID, Chat: "chat_pipe_stall", Name: "停读会话", Kind: "dm", On: true}
	seedContextConv(t, h, conv)
	h.store.addMsg(InboxMsg{ID: "m_local1", Conv: conv.ID, At: now.Add(-2 * time.Minute), SenderName: "甲", Text: "本地消息"})

	loadBuiltinLarkxManifest(t, h)
	m := h.manifest(larkxID)
	hubConn, extConn := net.Pipe()
	t.Cleanup(func() {
		_ = hubConn.Close()
		_ = extConn.Close()
	})
	// Remote end intentionally never reads from extConn.
	peer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	serveCtx, cancelServe := context.WithCancel(context.Background())
	t.Cleanup(cancelServe)
	go peer.Serve(serveCtx)
	h.mu.Lock()
	h.runs[larkxID] = &extRun{h: h, man: m, peer: peer, proc: extProcState{State: extRunning}}
	h.mu.Unlock()

	// With persisted local messages, live timeout leaves sub-budget headroom
	// for local fallback within the 200ms total deadline.
	start := time.Now()
	win, err := h.contextResolver().Resolve(t.Context(), ContextQuery{
		ConvID: conv.ID, Scope: ScopeChat, AnchorMsgID: "m_cur", AnchorAt: now,
		Timeout: 200 * time.Millisecond, AllowLive: true, Now: now,
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Resolve on stalled pipe returned error: %v", err)
	}
	if win.Source != contextSourceLocal || len(win.Items) != 1 || win.Items[0].ID != "m_local1" {
		t.Fatalf("stalled pipe fallback = (%q, %+v), want local m_local1", win.Source, win.Items)
	}
	if elapsed > 200*time.Millisecond {
		t.Fatalf("stalled pipe Resolve took %v, want no more than 200ms", elapsed)
	}

	// With SkipLocal=true on a fresh stalled pipe, Resolve degrades to unavailable within deadline.
	hubConn2, extConn2 := net.Pipe()
	t.Cleanup(func() {
		_ = hubConn2.Close()
		_ = extConn2.Close()
	})
	peer2 := extproto.NewPeer(hubConn2, hubConn2, "h", nil, nil)
	go peer2.Serve(serveCtx)
	h.mu.Lock()
	h.runs[larkxID] = &extRun{h: h, man: m, peer: peer2, proc: extProcState{State: extRunning}}
	h.mu.Unlock()
	startSkip := time.Now()
	winSkip, err := h.contextResolver().Resolve(t.Context(), ContextQuery{
		ConvID: conv.ID, Scope: ScopeChat, AnchorMsgID: "m_cur", AnchorAt: now,
		Timeout: 200 * time.Millisecond, AllowLive: true, SkipLocal: true, Now: now,
	})
	if err != nil {
		t.Fatalf("Resolve(SkipLocal) on stalled pipe returned error: %v", err)
	}
	if winSkip.Source != contextSourceUnavailable {
		t.Fatalf("stalled pipe SkipLocal Source = %q, want unavailable", winSkip.Source)
	}
	if elapsedSkip := time.Since(startSkip); elapsedSkip > 200*time.Millisecond {
		t.Fatalf("stalled pipe SkipLocal Resolve took %v, want no more than 200ms", elapsedSkip)
	}

	// Verify canceled context also aborts local reads immediately.
	cctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := h.contextResolver().Resolve(cctx, ContextQuery{
		ConvID: conv.ID, Scope: ScopeChat, AnchorMsgID: "m_cur", AnchorAt: now, AllowLive: false, Now: now,
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled local Resolve err = %v, want context.Canceled", err)
	}
}

func TestInboxDraftMergesLocalWhenLiveReturnsEmptyPage(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	now := time.Now().Truncate(time.Second)
	sp.nowFn = func() time.Time { return now }
	s := withTestSuper(&Server{}, sp)
	s.setExt(h)

	conv := InboxConv{ID: convID(larkxID, "chat_draft_merge"), Ext: larkxID, Chat: "chat_draft_merge", Name: "草稿合并群", Kind: chatGroup, On: true}
	seedContextConv(t, h, conv)
	h.store.addMsg(InboxMsg{ID: "m_pushed", Conv: conv.ID, At: now.Add(-2 * time.Minute), SenderName: "甲", Text: "已落库推送消息"})
	if err := putOut(sp.db, &OutboxItem{
		Ref: "o_d1", Conv: conv.ID, Kind: "reply", Text: "AI 之前回过的话",
		State: extproto.DeliverySent, MessageID: "om_d1", At: now.Add(-3 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	h.store.addMsg(InboxMsg{ID: "out:o_d1", Conv: conv.ID, Ref: "o_d1", At: now.Add(-3 * time.Minute), Mine: true, Bot: true, Text: "AI 之前回过的话"})

	var returnLive atomic.Bool
	attachTestLarkxPeer(t, h, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MInboxRecent {
			return nil, errors.New("unexpected rpc " + method)
		}
		if !returnLive.Load() {
			return extproto.InboxRecentResult{Messages: nil}, nil
		}
		owner := true
		return extproto.InboxRecentResult{
			Messages: []extproto.Message{
				{ID: "om_d1", ChatID: conv.Chat, Owner: &owner, SenderName: "你", Text: "AI 之前回过的话\n\n" + h.footer(), At: now.Add(-3 * time.Minute).Format(time.RFC3339)},
				{ID: "m_live_only", ChatID: conv.Chat, SenderName: "乙", Text: "仅实时页有的消息", At: now.Add(-1 * time.Minute).Format(time.RFC3339)},
			},
		}, nil
	})

	// 1) Empty live page must still keep persisted local messages for c.On == true.
	if _, _, err := s.startInboxDraft(t.Context(), inboxDraftRequest{ID: conv.ID}); err != nil {
		t.Fatalf("startInboxDraft (empty live) failed: %v", err)
	}
	sp.mu.Lock()
	var trig1 *Trigger
	for _, tr := range sp.st.Triggers {
		if tr.Source == inboxDraftSource {
			trig1 = tr
		}
	}
	sp.mu.Unlock()
	if trig1 == nil || !strings.Contains(trig1.Text, "已落库推送消息") {
		t.Fatalf("draft with empty live page dropped persisted local message: %+v", trig1)
	}

	// 2) Non-empty live page merges local + live by ID and deduplicates out:o_d1 <-> om_d1.
	returnLive.Store(true)
	if _, _, err := s.startInboxDraft(t.Context(), inboxDraftRequest{ID: conv.ID, Hint: "第二轮"}); err != nil {
		t.Fatalf("startInboxDraft (merged live) failed: %v", err)
	}
	sp.mu.Lock()
	var trig2 *Trigger
	for _, tr := range sp.st.Triggers {
		if tr.Source == inboxDraftSource && strings.Contains(tr.Text, "第二轮") {
			trig2 = tr
		}
	}
	sp.mu.Unlock()
	if trig2 == nil {
		t.Fatal("second draft trigger not created")
	}
	for _, want := range []string{"已落库推送消息", "仅实时页有的消息", "AI 之前回过的话"} {
		if !strings.Contains(trig2.Text, want) {
			t.Errorf("merged draft missing %q:\n%s", want, trig2.Text)
		}
	}
	if strings.Count(trig2.Text, "AI 之前回过的话") != 1 {
		t.Errorf("outbox echo and live native copy were not deduplicated:\n%s", trig2.Text)
	}
}

func TestContextResolverTopicRPCFailureFallsBackPerSection(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	now := time.Date(2026, 12, 25, 17, 40, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return now }

	conv := InboxConv{ID: convID(larkxID, "tg_partial"), Ext: larkxID, Chat: "tg_partial", Name: "分段回退话题群", Kind: chatGroup, TopicGroup: true, On: true}
	seedContextConv(t, h, conv)
	h.store.addMsg(InboxMsg{
		ID: "root_loc", Conv: conv.ID, At: now.Add(-10 * time.Minute), SenderName: "甲", Text: "本地已落库话题根帖",
		LarkMessage: extproto.LarkMessage{RootID: "root_loc", ThreadID: "th_partial"},
	})
	h.store.addMsg(InboxMsg{
		ID: "tl_loc", Conv: conv.ID, At: now.Add(-6 * time.Minute), SenderName: "丁", Text: "本地同群时间线消息",
	})

	var mode atomic.Int32 // 1 = topic fails + timeline succeeds; 2 = topic succeeds + timeline fails
	attachTestLarkxPeer(t, h, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		switch method {
		case extproto.MInboxLarkAction:
			if mode.Load() == 1 {
				return nil, errors.New("topic rpc failed")
			}
			return extproto.InboxLarkActionResult{
				Messages: []extproto.Message{
					{ID: "root_loc", ChatID: conv.Chat, SenderName: "甲", Text: "实时话题根帖", At: now.Add(-10 * time.Minute).Format(time.RFC3339), LarkMessage: extproto.LarkMessage{RootID: "root_loc", ThreadID: "th_partial"}},
				},
			}, nil
		case extproto.MInboxRecent:
			if mode.Load() == 2 {
				return nil, errors.New("recent rpc failed")
			}
			return extproto.InboxRecentResult{
				Messages: []extproto.Message{
					{ID: "root_loc", ChatID: conv.Chat, SenderName: "甲", Text: "重复根帖", At: now.Add(-10 * time.Minute).Format(time.RFC3339), LarkMessage: extproto.LarkMessage{RootID: "root_loc", ThreadID: "th_partial"}},
					{ID: "tl_live", ChatID: conv.Chat, SenderName: "丙", Text: "实时同群时间线消息", At: now.Add(-4 * time.Minute).Format(time.RFC3339)},
				},
			}, nil
		}
		return nil, errors.New("unexpected rpc " + method)
	})

	// 1) Topic RPC fails, timeline RPC succeeds -> primary falls back to local root, timeline uses live, deduplicated.
	mode.Store(1)
	win1, err := h.contextResolver().Resolve(t.Context(), ContextQuery{
		ConvID: conv.ID, Scope: ScopeTopic, TopicID: "root_loc", ThreadID: "th_partial", TopicGroup: true,
		AnchorMsgID: "m_cur", AnchorAt: now, IncludeTimeline: true, AllowLive: true, Now: now,
	})
	if err != nil {
		t.Fatalf("partial fallback (mode 1) error: %v", err)
	}
	if len(win1.Items) != 1 || win1.Items[0].ID != "root_loc" || !win1.Items[0].IsRoot {
		t.Fatalf("mode 1 primary items = %+v, want local fallback root_loc", win1.Items)
	}
	if len(win1.Timeline) != 1 || win1.Timeline[0].ID != "tl_live" {
		t.Fatalf("mode 1 timeline = %+v, want live tl_live without duplicate root", win1.Timeline)
	}

	// 2) Topic RPC succeeds, timeline RPC fails -> primary uses live, timeline falls back to local.
	mode.Store(2)
	win2, err := h.contextResolver().Resolve(t.Context(), ContextQuery{
		ConvID: conv.ID, Scope: ScopeTopic, TopicID: "root_loc", ThreadID: "th_partial", TopicGroup: true,
		AnchorMsgID: "m_cur", AnchorAt: now, IncludeTimeline: true, AllowLive: true, Now: now,
	})
	if err != nil {
		t.Fatalf("partial fallback (mode 2) error: %v", err)
	}
	if len(win2.Items) != 1 || win2.Items[0].Text != "实时话题根帖" {
		t.Fatalf("mode 2 primary items = %+v, want live root_loc", win2.Items)
	}
	if len(win2.Timeline) != 1 || win2.Timeline[0].ID != "tl_loc" {
		t.Fatalf("mode 2 timeline = %+v, want local fallback tl_loc", win2.Timeline)
	}
}

func TestWatchBatchDeduplicatesExpandedQuoteIDAfterPersistRoundTrip(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	now := time.Date(2026, 12, 25, 17, 50, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return now }

	conv := InboxConv{ID: convID(larkxID, "chat_qdedup"), Ext: larkxID, Chat: "chat_qdedup", Name: "引用去重群", Kind: chatGroup, On: false}
	seedContextConv(t, h, conv)

	attachTestLarkxPeer(t, h, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MInboxRecent {
			return nil, errors.New("unexpected rpc " + method)
		}
		return extproto.InboxRecentResult{
			Messages: []extproto.Message{
				{ID: "m_other", ChatID: conv.Chat, SenderName: "甲", Text: "另一条背景消息", At: now.Add(-6 * time.Minute).Format(time.RFC3339)},
				{ID: "m_quoted", ChatID: conv.Chat, SenderName: "甲", Text: "原始报价500元", At: now.Add(-5 * time.Minute).Format(time.RFC3339)},
			},
		}, nil
	})

	batchRule := &ExtWatchRule{
		ID: "w_qdedup", Kind: watchKindRule, Name: "合批引用去重", Action: watchActionSemantic, Enabled: true,
		Filter: WatchFilter{Channel: larkxID, Scopes: []string{watchScopeGroup}, Chats: []string{conv.Chat}},
		Semantic: sanitizeWatchSemanticMap(map[string]any{
			"provider_id":   "p1",
			"filter_prompt": "需要回复",
			"reply_mode":    watchReplyModeApproval,
		}),
		WakePolicy: &WatchWakePolicy{Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet, Quiet: "30s", MaxWait: "60s"}},
	}
	sp.mu.Lock()
	sp.watches = append(sp.watches, batchRule)
	if err := writeWatchRule(sp.db, batchRule); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	// Item 1 quotes historical message m_quoted (only in unexported larkMessage.ReplyQuote before persist).
	ev1 := IngressEvent{
		Channel: larkxID, ConvID: conv.ID, Chat: conv.Chat, ChatName: conv.Name, ChatKind: chatGroup,
		Thread: conv.threadOf(""), MsgID: "m_b1", MsgKey: conv.ID + ":m_b1", SenderName: "乙",
		Text: "按这个走吗", Quote: "原始报价500元", Live: true, At: now,
		InboxHref:   "#/auto/inbox/larkx/" + conv.Chat,
		LarkReq:     newLarkRequest(conv, incomingMsg{Chat: conv.Chat, SenderName: "乙"}),
		larkMessage: extproto.LarkMessage{ReplyQuote: &extproto.LarkReplyQuote{MessageID: "m_quoted", Summary: "原始报价500元"}},
	}
	ev2 := IngressEvent{
		Channel: larkxID, ConvID: conv.ID, Chat: conv.Chat, ChatName: conv.Name, ChatKind: chatGroup,
		Thread: conv.threadOf(""), MsgID: "m_b2", MsgKey: conv.ID + ":m_b2", SenderName: "乙",
		Text: "顺便确认交付时间", Live: true, At: now.Add(5 * time.Second),
		InboxHref: "#/auto/inbox/larkx/" + conv.Chat,
		LarkReq:   newLarkRequest(conv, incomingMsg{Chat: conv.Chat, SenderName: "乙"}),
	}
	sp.finishSemanticDecision(*batchRule, ev1, IngressSemanticResult{Verdict: watchActionWake, Summary: "hit1"}, nil)
	sp.finishSemanticDecision(*batchRule, ev2, IngressSemanticResult{Verdict: watchActionWake, Summary: "hit2"}, nil)

	n, err := sp.flushDueWatchBatches(now.Add(2 * time.Minute))
	if err != nil || n != 1 {
		t.Fatalf("flushDueWatchBatches = (%d, %v), want (1, nil)", n, err)
	}
	sp.mu.Lock()
	var trig *Trigger
	for _, tr := range sp.st.Triggers {
		if tr.WatchRuleID == "w_qdedup" {
			trig = tr
		}
	}
	sp.mu.Unlock()
	if trig == nil {
		t.Fatal("batch trigger not created")
	}
	if !strings.Contains(trig.Text, "另一条背景消息") {
		t.Fatalf("batch prompt missing non-quoted history:\n%s", trig.Text)
	}
	if !strings.Contains(trig.Text, "引用：原始报价500元") {
		t.Fatalf("batch prompt missing expanded quote:\n%s", trig.Text)
	}
	// History section must NOT duplicate m_quoted; it should appear only once (in the expanded quote).
	if strings.Count(trig.Text, "原始报价500元") != 1 {
		t.Fatalf("batch prompt duplicated expanded quote in history section:\n%s", trig.Text)
	}
}

func TestWatchBatchFlushOnlySettlesSnapshottedBatchIDs(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	now := time.Date(2026, 12, 25, 18, 0, 0, 0, time.Local)
	sp.nowFn = func() time.Time { return now }

	rule := &ExtWatchRule{
		ID: "w_snap51", Kind: watchKindRule, Name: "51批边界测试", Action: watchActionSemantic, Enabled: true,
		Filter: WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
		Semantic: sanitizeWatchSemanticMap(map[string]any{
			"provider_id":   "p1",
			"filter_prompt": "需要回复",
			"reply_mode":    watchReplyModeApproval,
		}),
		WakePolicy: &WatchWakePolicy{Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet, Quiet: "10s", MaxWait: "20s"}},
	}
	sp.mu.Lock()
	sp.watches = append(sp.watches, rule)
	if err := writeWatchRule(sp.db, rule); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.mu.Unlock()

	// Pause on the first live prefetch RPC so we can settle batch #1 during the prefetch window.
	prefetchPaused := make(chan struct{}, 1)
	prefetchRelease := make(chan struct{})
	var pauseOnce sync.Once
	attachTestLarkxPeer(t, h, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != extproto.MInboxRecent {
			return nil, errors.New("unexpected rpc " + method)
		}
		var req extproto.InboxRecentRequest
		_ = json.Unmarshal(raw, &req)
		if req.ChatID == "c01" {
			pauseOnce.Do(func() {
				prefetchPaused <- struct{}{}
				<-prefetchRelease
			})
		}
		return extproto.InboxRecentResult{Messages: nil}, nil
	})

	// Seed 51 valid Feishu conversations and 51 due batches (b01..b51).
	const total = watchBatchDueLimit + 1
	batchIDs := make([]string, total)
	for i := 0; i < total; i++ {
		chat := fmt.Sprintf("c%02d", i+1)
		conv := InboxConv{ID: convID(larkxID, chat), Ext: larkxID, Chat: chat, Name: "会话" + chat, Kind: "dm", On: false}
		seedContextConv(t, h, conv)
		ev := IngressEvent{
			Channel: larkxID, ConvID: conv.ID, Chat: chat, ChatName: conv.Name, ChatKind: "dm",
			Thread: conv.threadOf(""), MsgID: "m1_" + chat, MsgKey: conv.ID + ":m1_" + chat,
			SenderName: "甲", Text: "消息 " + chat, Live: true, At: now.Add(time.Duration(i) * time.Millisecond),
			InboxHref: "#/auto/inbox/larkx/" + chat,
			LarkReq:   newLarkRequest(conv, incomingMsg{Chat: chat, SenderName: "甲"}),
		}
		bID := fmt.Sprintf("wb_snap_%02d", i+1)
		batchIDs[i] = bID
		rec := &watchBatchRecord{
			ID: bID, RuleID: rule.ID, ScopeKey: watchBatchScopeKey(rule, watchReplyModeApproval, ev),
			ConvID: conv.ID, TargetThread: mainThread, ReplyMode: watchReplyModeApproval,
			Rule: *rule, OpenedAt: now, LastAt: now, DueAt: now.Add(time.Duration(i+1) * time.Millisecond),
			Quiet: 10 * time.Second, MaxWait: 20 * time.Second, Status: watchBatchStatusCollecting, UpdatedAt: now,
		}
		tx, err := sp.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if err := insertWatchBatchTx(tx, rec); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err := insertWatchBatchItemTx(tx, bID, rule.ID, ev, "hit", nil); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}

	flushNow := now.Add(30 * time.Second)
	flushDone := make(chan struct {
		n   int
		err error
	}, 1)
	go func() {
		n, err := sp.flushDueWatchBatches(flushNow)
		flushDone <- struct {
			n   int
			err error
		}{n: n, err: err}
	}()

	select {
	case <-prefetchPaused:
	case <-time.After(3 * time.Second):
		t.Fatal("flush prefetch never entered pause")
	}

	// During the prefetch window, settle batch #1 (simulating overdue arrival flush),
	// so batch #51 would slide into an unconstrained LIMIT 50 query.
	if _, err := sp.db.Exec(`UPDATE ext_watch_batches SET status=?, flush_reason=? WHERE id=?`,
		watchBatchStatusDone, watchBatchFlushQuiet, batchIDs[0]); err != nil {
		t.Fatal(err)
	}
	close(prefetchRelease)

	res1 := <-flushDone
	if res1.err != nil {
		t.Fatalf("first flushDueWatchBatches err = %v", res1.err)
	}
	if res1.n != watchBatchDueLimit-1 {
		t.Fatalf("first flushDueWatchBatches settled %d batches, want %d (b02..b50)", res1.n, watchBatchDueLimit-1)
	}

	// Batch #51 must NOT be blocked_permission; it must remain collecting for the next round.
	var status51 string
	if err := sp.db.QueryRow(`SELECT status FROM ext_watch_batches WHERE id=?`, batchIDs[total-1]).Scan(&status51); err != nil {
		t.Fatal(err)
	}
	if status51 != watchBatchStatusCollecting {
		t.Fatalf("batch #51 status after round 1 = %q, want %q (must not be blocked_permission)", status51, watchBatchStatusCollecting)
	}

	// Round 2 settles batch #51 cleanly with its own fresh snapshot.
	n2, err := sp.flushDueWatchBatches(flushNow)
	if err != nil || n2 != 1 {
		t.Fatalf("second flushDueWatchBatches = (%d, %v), want (1, nil)", n2, err)
	}
	if err := sp.db.QueryRow(`SELECT status FROM ext_watch_batches WHERE id=?`, batchIDs[total-1]).Scan(&status51); err != nil {
		t.Fatal(err)
	}
	if status51 != watchBatchStatusDone {
		t.Fatalf("batch #51 status after round 2 = %q, want %q", status51, watchBatchStatusDone)
	}
}

func TestContextResolverObservedRecallSurvivesLockedStoreTimeout(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	now := time.Now().Truncate(time.Second)
	sp.nowFn = func() time.Time { return now }

	conv := InboxConv{ID: convID(larkxID, "chat_lock_rec"), Ext: larkxID, Chat: "chat_lock_rec", Name: "持锁撤回群", Kind: chatGroup, On: true}
	seedContextConv(t, h, conv)
	h.store.addMsg(InboxMsg{ID: "m_ok", Conv: conv.ID, At: now.Add(-4 * time.Minute), SenderName: "甲", Text: "保留正文"})
	h.store.addMsg(InboxMsg{ID: "m_rec_lock", Conv: conv.ID, At: now.Add(-3 * time.Minute), SenderName: "乙", Text: "持锁期间已撤回的机密"})

	var callNum atomic.Int32
	attachTestLarkxPeer(t, h, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MInboxRecent {
			return nil, errors.New("unexpected rpc " + method)
		}
		if callNum.Add(1) == 1 {
			return extproto.InboxRecentResult{
				Messages: []extproto.Message{
					{ID: "m_ok", ChatID: conv.Chat, SenderName: "甲", Text: "保留正文", At: now.Add(-4 * time.Minute).Format(time.RFC3339)},
					{ID: "m_rec_lock", ChatID: conv.Chat, SenderName: "乙", Text: "持锁期间已撤回的机密", At: now.Add(-3 * time.Minute).Format(time.RFC3339),
						View: &extproto.MessageView{Kind: "recalled"}},
				},
			}, nil
		}
		// Second call returns a stale live copy without View.Kind=recalled.
		return extproto.InboxRecentResult{
			Messages: []extproto.Message{
				{ID: "m_ok", ChatID: conv.Chat, SenderName: "甲", Text: "保留正文", At: now.Add(-4 * time.Minute).Format(time.RFC3339)},
				{ID: "m_rec_lock", ChatID: conv.Chat, SenderName: "乙", Text: "持锁期间已撤回的机密", At: now.Add(-3 * time.Minute).Format(time.RFC3339)},
			},
		}, nil
	})

	// Hold st.mu longer than the short 250ms prefetch deadline.
	h.store.mu.Lock()
	locked := true
	defer func() {
		if locked {
			h.store.mu.Unlock()
		}
	}()

	// 1) Resolve with Conv snapshot observes m_rec_lock as recalled while st.mu is locked;
	// must NOT block past 250ms waiting for st.mu and must record recall in memory immediately.
	start1 := time.Now()
	win1, err := h.contextResolver().Resolve(t.Context(), ContextQuery{
		ConvID: conv.ID, Conv: &conv, Scope: ScopeChat, AnchorMsgID: "m_cur", AnchorAt: now,
		Timeout: 250 * time.Millisecond, AllowLive: true, Now: now,
	})
	elapsed1 := time.Since(start1)
	if err != nil {
		t.Fatalf("first Resolve failed: %v", err)
	}
	if elapsed1 > 400*time.Millisecond {
		t.Fatalf("first Resolve blocked past deadline while st.mu locked: %v", elapsed1)
	}
	if b := formatContextWindowBlock(win1, contextFormatOpts{}); strings.Contains(b, "持锁期间已撤回的机密") {
		t.Fatalf("first Resolve leaked recalled message:\n%s", b)
	}

	// 2) Prefetch read path without Conv snapshot must also obey deadline when st.mu is locked.
	startLock := time.Now()
	winLock, err := h.contextResolver().Resolve(t.Context(), ContextQuery{
		ConvID: conv.ID, Scope: ScopeChat, AnchorMsgID: "m_cur", AnchorAt: now,
		Timeout: 100 * time.Millisecond, AllowLive: true, Now: now,
	})
	elapsedLock := time.Since(startLock)
	if err != nil {
		t.Fatalf("locked conv lookup Resolve err = %v, want nil unavailable", err)
	}
	if winLock.Source != contextSourceUnavailable {
		t.Fatalf("locked conv lookup Source = %q, want unavailable", winLock.Source)
	}
	if elapsedLock > 350*time.Millisecond {
		t.Fatalf("locked conv lookup exceeded deadline: %v", elapsedLock)
	}

	// 3) Even while st.mu is still locked (before durable SQLite commit completes),
	// watch commit tx filter MUST already suppress m_rec_lock via in-memory observedRecalls.
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	prefetched := &ContextWindow{
		Source: contextSourceLive,
		Items: []ContextItem{
			{ID: "m_ok", At: now.Add(-4 * time.Minute), SenderName: "甲", Role: "user", Text: "保留正文"},
			{ID: "m_rec_lock", At: now.Add(-3 * time.Minute), SenderName: "乙", Role: "user", Text: "持锁期间已撤回的机密"},
		},
	}
	filteredTx, err := filterWatchContextTx(tx, h.store, conv.ID, now, prefetched, nil)
	_ = tx.Rollback()
	if err != nil {
		t.Fatalf("filterWatchContextTx failed: %v", err)
	}
	if b := formatWatchContextBlock(filteredTx, false); !strings.Contains(b, "保留正文") || strings.Contains(b, "持锁期间已撤回的机密") {
		t.Fatalf("watch tx filter leaked in-memory observed recall while st.mu locked:\n%s", b)
	}

	// 4) Unlock st.mu: subsequent stale live query must STILL suppress m_rec_lock,
	// and the detached durable persistence must commit the tombstone to ext_msg_recalls.
	h.store.mu.Unlock()
	locked = false

	win2, err := h.contextResolver().Resolve(t.Context(), ContextQuery{
		ConvID: conv.ID, Scope: ScopeChat, AnchorMsgID: "m_cur", AnchorAt: now,
		Timeout: 500 * time.Millisecond, AllowLive: true, Now: now,
	})
	if err != nil {
		t.Fatalf("second Resolve failed: %v", err)
	}
	b2 := formatContextWindowBlock(win2, contextFormatOpts{})
	if !strings.Contains(b2, "保留正文") {
		t.Fatalf("second Resolve missing normal message:\n%s", b2)
	}
	if strings.Contains(b2, "持锁期间已撤回的机密") {
		t.Fatalf("second Resolve leaked recalled message after lock release:\n%s", b2)
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		var cnt int
		if err := sp.db.QueryRow(`SELECT COUNT(*) FROM ext_msg_recalls WHERE conv = ? AND id = ?`, conv.ID, "m_rec_lock").Scan(&cnt); err == nil && cnt == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("detached durable persistence did not write ext_msg_recalls after st.mu unlocked")
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestContextResolverLiveRPCTimeoutFallsBackToLocalForDraftAndTopic(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	now := time.Now().Truncate(time.Second)
	sp.nowFn = func() time.Time { return now }

	// 1) Enabled chat (draft): live MInboxRecent hangs past 150ms budget while
	// outer ctx is valid -> sub-budget leaves room to recover persisted local message.
	draftConv := InboxConv{ID: convID(larkxID, "chat_draft_to"), Ext: larkxID, Chat: "chat_draft_to", Name: "草稿超时群", Kind: chatGroup, On: true}
	seedContextConv(t, h, draftConv)
	h.store.addMsg(InboxMsg{ID: "m_draft_local", Conv: draftConv.ID, At: now.Add(-2 * time.Minute), SenderName: "甲", Text: "草稿本地兜底消息"})

	// 2) Topic group: live topic RPC hangs past 150ms budget while timeline RPC
	// succeeds immediately -> sub-budget recovers local topic root AND keeps live timeline.
	topicConv := InboxConv{ID: convID(larkxID, "tg_to"), Ext: larkxID, Chat: "tg_to", Name: "话题超时群", Kind: chatGroup, TopicGroup: true, On: true}
	seedContextConv(t, h, topicConv)
	h.store.addMsg(InboxMsg{
		ID: "root_to_loc", Conv: topicConv.ID, At: now.Add(-8 * time.Minute), SenderName: "甲", Text: "本地话题根帖兜底",
		LarkMessage: extproto.LarkMessage{RootID: "root_to_loc", ThreadID: "th_to"},
	})

	attachTestLarkxPeer(t, h, func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extproto.MInboxRecent:
			var req extproto.InboxRecentRequest
			_ = json.Unmarshal(raw, &req)
			if req.ChatID == draftConv.Chat {
				select {
				case <-time.After(600 * time.Millisecond):
					return extproto.InboxRecentResult{}, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return extproto.InboxRecentResult{
				Messages: []extproto.Message{
					{ID: "tl_to_live", ChatID: topicConv.Chat, SenderName: "丙", Text: "实时同群时间线", At: now.Add(-3 * time.Minute).Format(time.RFC3339)},
				},
			}, nil
		case extproto.MInboxLarkAction:
			select {
			case <-time.After(600 * time.Millisecond):
				return extproto.InboxLarkActionResult{}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return nil, errors.New("unexpected rpc " + method)
	})

	startDraft := time.Now()
	winDraft, err := h.contextResolver().Resolve(t.Context(), ContextQuery{
		ConvID: draftConv.ID, Conv: &draftConv, Scope: ScopeChat,
		MaxMsgs: draftContextMsgs, MaxChars: draftContextChars, RowRunes: draftContextRowRunes,
		Timeout: 150 * time.Millisecond, AllowLive: true, MergeLocal: true, SkipLocal: false, Now: now,
	})
	if err != nil {
		t.Fatalf("draft Resolve on live timeout error: %v", err)
	}
	if len(winDraft.Items) != 1 || winDraft.Items[0].ID != "m_draft_local" {
		t.Fatalf("draft live timeout dropped local message: %+v", winDraft)
	}
	if elapsed := time.Since(startDraft); elapsed > 500*time.Millisecond {
		t.Fatalf("draft Resolve exceeded timeout budget: %v", elapsed)
	}

	startTopic := time.Now()
	winTopic, err := h.contextResolver().Resolve(t.Context(), ContextQuery{
		ConvID: topicConv.ID, Conv: &topicConv, Scope: ScopeTopic,
		TopicID: "root_to_loc", ThreadID: "th_to", TopicGroup: true,
		AnchorMsgID: "m_cur", AnchorAt: now, IncludeTimeline: true,
		Timeout: 150 * time.Millisecond, AllowLive: true, Now: now,
	})
	if err != nil {
		t.Fatalf("topic Resolve on partial live timeout error: %v", err)
	}
	if len(winTopic.Items) != 1 || winTopic.Items[0].ID != "root_to_loc" || !winTopic.Items[0].IsRoot {
		t.Fatalf("topic partial timeout dropped local root fallback: %+v", winTopic.Items)
	}
	if len(winTopic.Timeline) != 1 || winTopic.Timeline[0].ID != "tl_to_live" {
		t.Fatalf("topic partial timeout dropped live timeline: %+v", winTopic.Timeline)
	}
	if elapsed := time.Since(startTopic); elapsed > 500*time.Millisecond {
		t.Fatalf("topic Resolve exceeded timeout budget: %v", elapsed)
	}

	// 3) Real Yamux + stopped-reading net.Pipe wired into extRun must abort well
	// under 2.5s (not yamux's 10s ConnectionWriteTimeout) and fall back cleanly.
	clientPipe, serverPipe := net.Pipe()
	t.Cleanup(func() {
		_ = clientPipe.Close()
		_ = serverPipe.Close()
	})
	sess, err := yamux.Client(clientPipe, nodeTunnelConfig())
	if err != nil {
		t.Fatalf("yamux.Client: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	hdrDone := make(chan error, 1)
	go func() {
		var hdr [12]byte
		_, rerr := io.ReadFull(serverPipe, hdr[:])
		hdrDone <- rerr
	}()
	stream, err := sess.Open()
	if err != nil {
		t.Fatalf("sess.Open: %v", err)
	}
	if rerr := <-hdrDone; rerr != nil {
		t.Fatalf("read yamux header: %v", rerr)
	}
	yPeer := extproto.NewPeer(stream, stream, "h", nil, nil)
	yPeer.SetWriteAbort(func() { abortStreamWrite(stream) })
	serveCtx, cancelServe := context.WithCancel(context.Background())
	t.Cleanup(cancelServe)
	go yPeer.Serve(serveCtx)
	m := h.manifest(larkxID)
	h.mu.Lock()
	h.runs[larkxID] = &extRun{h: h, man: m, peer: yPeer, proc: extProcState{State: extRunning}}
	h.mu.Unlock()

	startYamux := time.Now()
	winYamux, err := h.contextResolver().Resolve(t.Context(), ContextQuery{
		ConvID: draftConv.ID, Conv: &draftConv, Scope: ScopeChat,
		Timeout: 300 * time.Millisecond, AllowLive: true, Now: now,
	})
	elapsedYamux := time.Since(startYamux)
	if err != nil {
		t.Fatalf("Resolve on stalled yamux error: %v", err)
	}
	if len(winYamux.Items) != 1 || winYamux.Items[0].ID != "m_draft_local" {
		t.Fatalf("stalled yamux did not fall back to local message: %+v", winYamux)
	}
	if elapsedYamux > 2*time.Second {
		t.Fatalf("stalled yamux Resolve took %v, expected prompt abort well under 2.5s", elapsedYamux)
	}
	select {
	case <-sess.CloseChan():
	case <-time.After(1 * time.Second):
		t.Fatal("yamux session was not closed after Resolve write timeout")
	}
}

func TestInboxDraftMergePreservesStoredEditsAndViewOverStaleLive(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	now := time.Now().Truncate(time.Second)
	sp.nowFn = func() time.Time { return now }
	s := withTestSuper(&Server{}, sp)
	s.setExt(h)

	conv := InboxConv{ID: convID(larkxID, "chat_edit_keep"), Ext: larkxID, Chat: "chat_edit_keep", Name: "编辑合并群", Kind: chatGroup, On: true}
	seedContextConv(t, h, conv)
	// Stored edited message with updated text + card View.
	h.store.addMsg(InboxMsg{
		ID: "m_edited", Conv: conv.ID, At: now.Add(-5 * time.Minute), SenderName: "甲",
		Text: "已存库编辑后的新正文",
		View: &extproto.MessageView{Kind: "card", Nodes: []extproto.MessageNode{{Kind: "text", Text: "已存库编辑后的卡片视图"}}},
	})
	// Stored message whose readable text lives in its stored card View (Text == "").
	h.store.addMsg(InboxMsg{
		ID: "m_view_only", Conv: conv.ID, At: now.Add(-4 * time.Minute), SenderName: "乙",
		Text: "",
		View: &extproto.MessageView{Kind: "card", Nodes: []extproto.MessageNode{{Kind: "text", Text: "已存库卡片最新内容"}}},
	})
	// Stored old message that live explicitly marks Updated=true.
	h.store.addMsg(InboxMsg{
		ID: "m_live_upd", Conv: conv.ID, At: now.Add(-3 * time.Minute), SenderName: "丙",
		Text: "更新前的旧版本",
	})

	attachTestLarkxPeer(t, h, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != extproto.MInboxRecent {
			return nil, errors.New("unexpected rpc " + method)
		}
		return extproto.InboxRecentResult{
			Messages: []extproto.Message{
				// Un-updated live copies without View must NOT overwrite stored edits or View.
				{ID: "m_edited", ChatID: conv.Chat, SenderName: "甲", Text: "编辑前的过期旧正文", At: now.Add(-5 * time.Minute).Format(time.RFC3339)},
				{ID: "m_view_only", ChatID: conv.Chat, SenderName: "乙", Text: "旧卡片回退文案", At: now.Add(-4 * time.Minute).Format(time.RFC3339)},
				// Explicit Updated=true live edit must take precedence.
				{ID: "m_live_upd", ChatID: conv.Chat, SenderName: "丙", Text: "实时Updated的新正文", Updated: true, At: now.Add(-3 * time.Minute).Format(time.RFC3339)},
			},
		}, nil
	})

	if _, _, err := s.startInboxDraft(t.Context(), inboxDraftRequest{ID: conv.ID}); err != nil {
		t.Fatalf("startInboxDraft failed: %v", err)
	}
	sp.mu.Lock()
	var trig *Trigger
	for _, tr := range sp.st.Triggers {
		if tr.Source == inboxDraftSource {
			trig = tr
		}
	}
	sp.mu.Unlock()
	if trig == nil {
		t.Fatal("draft trigger not created")
	}
	for _, want := range []string{"已存库编辑后的新正文", "已存库卡片最新内容", "实时Updated的新正文"} {
		if !strings.Contains(trig.Text, want) {
			t.Errorf("draft prompt missing %q:\n%s", want, trig.Text)
		}
	}
	for _, stale := range []string{"编辑前的过期旧正文", "旧卡片回退文案", "更新前的旧版本"} {
		if strings.Contains(trig.Text, stale) {
			t.Errorf("draft prompt allowed stale copy %q to overwrite edit:\n%s", stale, trig.Text)
		}
	}
}

func TestWatchSingleAndBatchContextHintsEndToEnd(t *testing.T) {
	now := time.Date(2026, 12, 26, 2, 30, 0, 0, time.Local)

	for _, tc := range []struct {
		name            string
		rpc             func(chat string) (any, error)
		wantHasMore     bool
		wantUnavailable bool
	}{
		{
			name: "has_more_via_cursor",
			rpc: func(chat string) (any, error) {
				return extproto.InboxRecentResult{
					Messages: []extproto.Message{
						{ID: "h1", ChatID: chat, SenderName: "同事甲", Text: "刚才的上一条", At: now.Add(-3 * time.Minute).Format(time.RFC3339)},
						{ID: "h2", ChatID: chat, SenderName: "同事甲", Text: "最近一条", At: now.Add(-1 * time.Minute).Format(time.RFC3339)},
					},
					History: &extproto.InboxHistory{Next: "m:older"},
				}, nil
			},
			wantHasMore: true,
		},
		{
			name: "has_more_via_budget",
			rpc: func(chat string) (any, error) {
				msgs := make([]extproto.Message, 0, watchContextDMMaxMsgs+2)
				for i := 0; i < watchContextDMMaxMsgs+2; i++ {
					msgs = append(msgs, extproto.Message{
						ID: fmt.Sprintf("b%d", i), ChatID: chat, SenderName: "同事甲",
						Text: fmt.Sprintf("DM上文 %d", i),
						At:   now.Add(-time.Duration(watchContextDMMaxMsgs+3-i) * time.Minute).Format(time.RFC3339),
					})
				}
				return extproto.InboxRecentResult{Messages: msgs}, nil
			},
			wantHasMore: true,
		},
		{
			name: "unavailable_live_error",
			rpc: func(string) (any, error) {
				return nil, errors.New("simulated live rpc outage")
			},
			wantUnavailable: true,
		},
		{
			name: "short_complete",
			rpc: func(chat string) (any, error) {
				return extproto.InboxRecentResult{
					Messages: []extproto.Message{
						{ID: "s1", ChatID: chat, SenderName: "同事甲", Text: "简短消息1", At: now.Add(-3 * time.Minute).Format(time.RFC3339)},
						{ID: "s2", ChatID: chat, SenderName: "同事甲", Text: "简短消息2", At: now.Add(-1 * time.Minute).Format(time.RFC3339)},
					},
				}, nil
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			sp.nowFn = func() time.Time { return now }
			chat := "dm_hint_" + tc.name
			conv := InboxConv{ID: convID(larkxID, chat), Ext: larkxID, Chat: chat, Name: "同事甲", Kind: "dm", On: true}
			seedContextConv(t, h, conv)
			attachTestLarkxPeer(t, h, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
				if method != extproto.MInboxRecent {
					return nil, errors.New("unexpected rpc " + method)
				}
				return tc.rpc(chat)
			})

			singleRule := &ExtWatchRule{
				ID: "w_single_" + tc.name, Kind: watchKindRule, Name: "单条看守", Action: watchActionSemantic, Enabled: true,
				Filter: WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
				Semantic: sanitizeWatchSemanticMap(map[string]any{
					"provider_id":   "p1",
					"filter_prompt": "需要回复",
					"reply_mode":    watchReplyModeApproval,
				}),
			}
			batchRule := &ExtWatchRule{
				ID: "w_batch_" + tc.name, Kind: watchKindRule, Name: "合批看守", Action: watchActionSemantic, Enabled: true,
				Filter: WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
				Semantic: sanitizeWatchSemanticMap(map[string]any{
					"provider_id":   "p1",
					"filter_prompt": "需要回复",
					"reply_mode":    watchReplyModeApproval,
				}),
				WakePolicy: &WatchWakePolicy{Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet, Quiet: "10s", MaxWait: "20s"}},
			}
			sp.mu.Lock()
			sp.watches = append(sp.watches, singleRule, batchRule)
			if err := writeWatchRule(sp.db, singleRule); err != nil {
				sp.mu.Unlock()
				t.Fatal(err)
			}
			if err := writeWatchRule(sp.db, batchRule); err != nil {
				sp.mu.Unlock()
				t.Fatal(err)
			}
			sp.mu.Unlock()

			baseEv := IngressEvent{
				Channel: larkxID, ConvID: conv.ID, Chat: conv.Chat, ChatName: conv.Name, ChatKind: "dm",
				MsgID: "m_single", MsgKey: conv.ID + ":m_single", Thread: conv.threadOf(""),
				Sender: "u1", SenderName: "同事甲", Text: "请帮我看一下", Live: true, At: now,
				LarkReq: newLarkRequest(conv, incomingMsg{Chat: conv.Chat, Sender: "u1", SenderName: "同事甲"}),
			}
			sp.finishSemanticDecision(*singleRule, baseEv, IngressSemanticResult{Verdict: watchActionWake, Summary: "hit"}, nil)

			batchEv := baseEv
			batchEv.MsgID, batchEv.MsgKey, batchEv.Text = "m_batch", conv.ID+":m_batch", "合批消息请看一下"
			sp.finishSemanticDecision(*batchRule, batchEv, IngressSemanticResult{Verdict: watchActionWake, Summary: "hit"}, nil)
			if n, err := sp.flushDueWatchBatches(now.Add(30 * time.Second)); err != nil || n != 1 {
				t.Fatalf("flushDueWatchBatches = (%d, %v), want (1, nil)", n, err)
			}

			verifyTrigger := func(label, ruleID string) {
				t.Helper()
				sp.mu.Lock()
				var tr *Trigger
				for _, cand := range sp.st.Triggers {
					if cand.WatchRuleID == ruleID {
						tr = cand
						break
					}
				}
				sp.mu.Unlock()
				if tr == nil {
					t.Fatalf("%s: trigger not created for rule %s", label, ruleID)
				}
				if tr.ContextHasMore != tc.wantHasMore || tr.ContextUnavailable != tc.wantUnavailable {
					t.Fatalf("%s: in-memory flags = (%v, %v), want (%v, %v)",
						label, tr.ContextHasMore, tr.ContextUnavailable, tc.wantHasMore, tc.wantUnavailable)
				}
				reloaded, err := triggerByID(sp.db, tr.ID)
				if err != nil || reloaded == nil {
					t.Fatalf("%s: triggerByID(%s) = %+v, %v", label, tr.ID, reloaded, err)
				}
				if reloaded.ContextHasMore != tc.wantHasMore || reloaded.ContextUnavailable != tc.wantUnavailable {
					t.Fatalf("%s: persisted flags = (%v, %v), want (%v, %v)",
						label, reloaded.ContextHasMore, reloaded.ContextUnavailable, tc.wantHasMore, tc.wantUnavailable)
				}
				prompt := sp.deliveryPrompt(routerName, "duomu", []*Trigger{reloaded}, larkDelivery{}, false, 120)
				hasMoreLine := fmt.Sprintf("  （以上为近期上文；需查更早记录运行：`duomu context --re %s`）\n", reloaded.ID)
				unavailLine := fmt.Sprintf("  （未能自动拉取近期上文；可稍后运行：`duomu context --re %s`）\n", reloaded.ID)
				switch {
				case tc.wantHasMore:
					if strings.Count(prompt, hasMoreLine) != 1 || strings.Contains(prompt, "未能自动拉取近期上文") {
						t.Fatalf("%s: expected 1 has_more hint line in:\n%s", label, prompt)
					}
				case tc.wantUnavailable:
					if strings.Count(prompt, unavailLine) != 1 || strings.Contains(prompt, "以上为近期上文") {
						t.Fatalf("%s: expected 1 unavailable hint line in:\n%s", label, prompt)
					}
				default:
					if strings.Contains(prompt, "context --re") {
						t.Fatalf("%s: expected 0 hint lines in:\n%s", label, prompt)
					}
				}
			}

			verifyTrigger("single", singleRule.ID)
			verifyTrigger("batch", batchRule.ID)
		})
	}
}

func TestLocalOlderContextProbeRespectsTopicScope(t *testing.T) {
	now := time.Date(2026, 12, 26, 2, 50, 0, 0, time.Local)
	sp, h, _ := newExtTestHub(t)
	conv := InboxConv{
		ID: convID(larkxID, "grp_topic_probe"), Ext: larkxID, Chat: "grp_topic_probe",
		Name: "普通群", Kind: chatGroup, TopicGroup: false, On: true,
	}
	seedContextConv(t, h, conv)

	// 1) Ordinary group single-topic query (ScopeTopic, IncludeTimeline=false, MaxAge=12h):
	//    Current topic has 1 short message within 12h; OTHER topic and rootless chat have messages at -13h.
	//    Must NOT falsely set HasMore=true.
	for _, m := range []InboxMsg{
		{
			ID: "m_other_topic_old", Conv: conv.ID, At: now.Add(-13 * time.Hour),
			SenderName: "乙", Text: "其他话题 13 小时前旧消息",
			LarkMessage: extproto.LarkMessage{RootID: "topic_b", ThreadID: "omt_b"},
		},
		{
			ID: "m_chat_old", Conv: conv.ID, At: now.Add(-13 * time.Hour),
			SenderName: "丙", Text: "普通群主时间线 13 小时前旧消息",
		},
		{
			ID: "m_cur_topic_recent", Conv: conv.ID, At: now.Add(-1 * time.Hour),
			SenderName: "甲", Text: "当前话题 1 小时前消息",
			LarkMessage: extproto.LarkMessage{RootID: "topic_a", ThreadID: "omt_a"},
		},
	} {
		if _, err := putInboxMsg(h.store.db, m); err != nil {
			t.Fatal(err)
		}
	}

	q := ContextQuery{
		ConvID:          conv.ID,
		Conv:            &conv,
		Scope:           ScopeTopic,
		TopicID:         "topic_a",
		ThreadID:        "omt_a",
		TopicGroup:      false,
		AnchorMsgID:     "m_anchor",
		AnchorAt:        now,
		MaxMsgs:         watchContextGroupMaxMsgs,
		MaxChars:        watchContextMaxChars,
		RowRunes:        watchContextRowRunes,
		IncludeTimeline: false,
		MaxAge:          watchContextMaxAge,
		AllowLive:       false,
		Now:             now,
	}

	winNoSameOlder, err := h.contextResolver().Resolve(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	if winNoSameOlder.Source != contextSourceLocal || len(winNoSameOlder.Items) != 1 || winNoSameOlder.HasMore {
		t.Fatalf("cross-topic older row triggered false HasMore: %+v", winNoSameOlder)
	}
	trNeg := &Trigger{ID: "t_topic_neg", Source: watchSource, Thread: mainThread, At: now, Text: "当前话题消息"}
	applyTriggerContextWindow(trNeg, &winNoSameOlder)
	if p := sp.deliveryPrompt(routerName, "duomu", []*Trigger{trNeg}, larkDelivery{}, false, 120); strings.Contains(p, "context --re") {
		t.Fatalf("cross-topic older row emitted unexpected hint:\n%s", p)
	}

	// 2) Add an older message belonging to the SAME topic (topic_a) at -13h:
	//    Must accurately set HasMore=true and emit the 1-line L2 hint.
	if _, err := putInboxMsg(h.store.db, InboxMsg{
		ID: "m_same_topic_old", Conv: conv.ID, At: now.Add(-13 * time.Hour),
		SenderName: "甲", Text: "当前话题 13 小时前旧楼层",
		LarkMessage: extproto.LarkMessage{RootID: "topic_a", ThreadID: "omt_a"},
	}); err != nil {
		t.Fatal(err)
	}

	winSameOlder, err := h.contextResolver().Resolve(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	if winSameOlder.Source != contextSourceLocal || len(winSameOlder.Items) != 1 || !winSameOlder.HasMore {
		t.Fatalf("same-topic older row missed HasMore=true: %+v", winSameOlder)
	}
	trPos := &Trigger{ID: "t_topic_pos", Source: watchSource, Thread: mainThread, At: now, Text: "当前话题消息"}
	applyTriggerContextWindow(trPos, &winSameOlder)
	wantHint := "  （以上为近期上文；需查更早记录运行：`duomu context --re t_topic_pos`）\n"
	if p := sp.deliveryPrompt(routerName, "duomu", []*Trigger{trPos}, larkDelivery{}, false, 120); strings.Count(p, wantHint) != 1 {
		t.Fatalf("same-topic older row missing 1-line hint:\n%s", p)
	}
}
