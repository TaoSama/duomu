package collie

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/TaoSama/collie/internal/extproto"
)

func watchApprovalCardEvent() IngressEvent {
	const preview = "[卡片] 费用报销审批"
	return buildIngressEvent(InboxConv{
		Ext: larkxID, ID: "larkx:oc_approval", Chat: "oc_approval", Name: "审批通知", Kind: "dm", Tags: []string{"bot"},
	}, incomingMsg{
		ID: "msg-approval-1", Sender: "bot_approval", SenderName: "审批机器人",
		Text: preview, Preview: preview, Live: true, At: time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC),
		View: &extproto.MessageView{
			Kind:     "card",
			Title:    " 费用报销审批 ",
			Subtitle: "待你处理 · 加急",
			URL:      "https://example.org/approval/8848",
			Nodes: []extproto.MessageNode{
				{Kind: "fields", Children: []extproto.MessageNode{
					{Kind: "field", Children: []extproto.MessageNode{{Kind: "markdown", Text: "**申请人**\n申请人 A"}}},
					{Kind: "field", Children: []extproto.MessageNode{{Kind: "markdown", Text: "**金额**\n¥12,800"}}},
				}},
				{Kind: "markdown", Text: "事由：测试设备采购，详见 [采购单 #42](https://example.org/po/42)"},
				{Kind: "disclosure", Text: "审批明细", ExpandedTitle: "收起明细", Children: []extproto.MessageNode{
					{Kind: "paragraph", Children: []extproto.MessageNode{
						{Kind: "text", Text: "成本中心：研发一部 "},
						{Kind: "link", URL: "https://example.org/budget/rd1", Children: []extproto.MessageNode{
							{Kind: "text", Text: "预算核对"},
						}},
					}},
				}},
				{Kind: "actions", Children: []extproto.MessageNode{
					{Kind: "button", Text: "同意", Action: "act_approve", Tone: "primary"},
					{Kind: "button", Text: "拒绝", Action: "act_reject", Tone: "danger"},
					{Kind: "button", Text: "查看审批单", URL: "https://example.org/approval/8848/detail"},
				}},
			},
		},
	}, "", false, false, false, nil)
}

func watchBotAlertCardEvent() IngressEvent {
	const preview = "[卡片] 生产告警：支付网关延迟升高"
	return buildIngressEvent(InboxConv{
		Ext: larkxID, ID: "larkx:oc_ops", Chat: "oc_ops", Name: "值班告警群", Kind: chatGroup,
	}, incomingMsg{
		ID: "msg-alert-1", Sender: "bot_monitor", SenderName: "监控助手",
		Text: preview, Preview: preview, Live: true, At: time.Date(2026, 12, 15, 10, 5, 0, 0, time.UTC),
		View: &extproto.MessageView{
			Kind:     "card",
			Title:    "生产告警：支付网关延迟升高",
			Subtitle: "P1 · us-east-1",
			URL:      "https://example.org/alerts/9527",
			Nodes: []extproto.MessageNode{
				{Kind: "columns", Children: []extproto.MessageNode{
					{Kind: "group", Children: []extproto.MessageNode{
						{Kind: "paragraph", Text: "生产告警：支付网关延迟升高", Children: []extproto.MessageNode{
							{Kind: "text", Text: "P99 延迟 "},
							{Kind: "code", Text: "1840ms"},
							{Kind: "emoji", Text: "[警报]", URL: "https://cdn.example.org/emoji/siren.png"},
							{Kind: "mention", Text: "@值班同学"},
							{Kind: "link", Text: "监控面板", URL: "https://example.org/dash/pay-gw"},
						}},
					}},
				}},
				{Kind: "table", Children: []extproto.MessageNode{
					{Kind: "row", Children: []extproto.MessageNode{
						{Kind: "cell", Children: []extproto.MessageNode{{Kind: "text", Text: "服务"}}},
						{Kind: "cell", Children: []extproto.MessageNode{{Kind: "text", Text: "pay-gateway"}}},
						{Kind: "cell", Children: []extproto.MessageNode{{Kind: "text", Text: "失败"}}},
					}},
					{Kind: "row", Children: []extproto.MessageNode{
						{Kind: "cell", Children: []extproto.MessageNode{{Kind: "text", Text: "备份服务"}}},
						{Kind: "cell", Children: []extproto.MessageNode{{Kind: "text", Text: "pay-backup"}}},
						{Kind: "cell", Children: []extproto.MessageNode{{Kind: "text", Text: "失败"}}},
					}},
				}},
				{Kind: "panel", Text: "处理建议", URL: "https://example.org/runbook/pay-latency", Children: []extproto.MessageNode{
					{Kind: "paragraph", Children: []extproto.MessageNode{
						{Kind: "text", Text: "检查上游连接池"},
					}},
				}},
				{Kind: "panel", Text: "一键回滚", URL: "https://example.org/deploy/rollback/pay"},
				{Kind: "actions", Children: []extproto.MessageNode{
					{Kind: "button", Text: "认领告警", Action: "act_ack"},
					{Kind: "button", Text: "打开追踪", URL: "https://example.org/trace/9527", Children: []extproto.MessageNode{
						{Kind: "note", Text: "含近 15 分钟采样"},
					}},
				}},
				{Kind: "overflow", Options: []extproto.MessageOption{
					{Text: "静默 1 小时", URL: "https://example.org/alerts/9527/mute"},
					{Text: "值班手册 https://example.org/oncall", URL: "https://example.org/oncall"},
					{URL: "https://example.org/alerts/9527"},
				}},
				{Kind: "rule", Text: "divider-ignored"},
				{Kind: "image", Text: "chart", URL: "https://cdn.example.org/private-chart.png"},
				{Kind: "image-grid", Children: []extproto.MessageNode{{Kind: "text", Text: "grid-ignored"}}},
			},
		},
	}, "", false, false, false, nil)
}

func TestExtractCardViewTextApprovalAndBotCards(t *testing.T) {
	approval := watchApprovalCardEvent()
	gotApproval := extractCardViewText(approval.View, 0)
	wantApproval := strings.Join([]string{
		"费用报销审批",
		"待你处理 · 加急",
		"https://example.org/approval/8848",
		"**申请人**\n申请人 A",
		"**金额**\n¥12,800",
		"事由：测试设备采购，详见 [采购单 #42](https://example.org/po/42)",
		"审批明细",
		"成本中心：研发一部 预算核对 (https://example.org/budget/rd1)",
		"同意",
		"拒绝",
		"查看审批单 (https://example.org/approval/8848/detail)",
	}, "\n")
	if gotApproval != wantApproval {
		t.Fatalf("approval card text mismatch:\ngot:\n%s\nwant:\n%s", gotApproval, wantApproval)
	}
	if body := ingressEventBody(approval); body != wantApproval {
		t.Fatalf("approval ingressEventBody:\ngot:\n%s\nwant:\n%s", body, wantApproval)
	}

	alert := watchBotAlertCardEvent()
	gotAlert := extractCardViewText(alert.View, 0)
	wantAlert := strings.Join([]string{
		"生产告警：支付网关延迟升高",
		"P1 · us-east-1",
		"https://example.org/alerts/9527",
		"P99 延迟 1840ms [警报] @值班同学 监控面板 (https://example.org/dash/pay-gw)",
		"服务",
		"pay-gateway",
		"失败",
		"备份服务",
		"pay-backup",
		"失败",
		"处理建议",
		"检查上游连接池",
		"https://example.org/runbook/pay-latency",
		"一键回滚 (https://example.org/deploy/rollback/pay)",
		"认领告警",
		"打开追踪 (https://example.org/trace/9527)",
		"含近 15 分钟采样",
		"静默 1 小时 (https://example.org/alerts/9527/mute)",
		"值班手册 https://example.org/oncall",
	}, "\n")
	if gotAlert != wantAlert {
		t.Fatalf("bot alert card text mismatch:\ngot:\n%s\nwant:\n%s", gotAlert, wantAlert)
	}
	for _, forbidden := range []string{"divider-ignored", "private-chart.png", "grid-ignored", "siren.png"} {
		if strings.Contains(gotAlert, forbidden) {
			t.Errorf("extracted card text leaked non-body token %q:\n%s", forbidden, gotAlert)
		}
	}
}

func TestIngressEventBodyCardEdgeCasesAndBounds(t *testing.T) {
	t.Run("titleless markdown card strips auto preview prefix", func(t *testing.T) {
		ev := IngressEvent{
			Channel: larkxID,
			Text:    "[卡片] 请假审批 申请人：示例员工",
			Preview: "[卡片] 请假审批 申请人：示例员工",
			View: &extproto.MessageView{
				Kind: "card",
				Nodes: []extproto.MessageNode{
					{Kind: "markdown", Text: "**请假审批**\n申请人：示例员工"},
					{Kind: "button", Text: "查看", URL: "https://example.org/leave/1"},
				},
			},
		}
		want := "**请假审批**\n申请人：示例员工\n查看 (https://example.org/leave/1)"
		if got := ingressEventBody(ev); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("button-only card avoids bare card prefix", func(t *testing.T) {
		ev := IngressEvent{
			Channel: larkxID,
			Text:    "[卡片]",
			Preview: "[卡片]",
			View: &extproto.MessageView{
				Kind:  "card",
				Nodes: []extproto.MessageNode{{Kind: "button", Text: "打开链接", URL: "https://example.org/go"}},
			},
		}
		if got := ingressEventBody(ev); got != "打开链接 (https://example.org/go)" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("extra non-preview text is preserved", func(t *testing.T) {
		ev := watchApprovalCardEvent()
		ev.Text = " 附加说明 "
		want := "附加说明\n" + extractCardViewText(ev.View, 0)
		if got := ingressEventBody(ev); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("image-only card falls back to preview", func(t *testing.T) {
		ev := IngressEvent{
			Channel: larkxID,
			Text:    "[卡片]",
			Preview: "[卡片]",
			View: &extproto.MessageView{
				Kind:  "card",
				Nodes: []extproto.MessageNode{{Kind: "image", Key: "img_only"}},
			},
		}
		if got := ingressEventBody(ev); got != "[卡片]" {
			t.Fatalf("got %q, want [卡片]", got)
		}
	})

	t.Run("non-card views stay untouched", func(t *testing.T) {
		ev := IngressEvent{
			Channel: larkxID,
			Text:    "普通富文本正文",
			Preview: "普通富文本正文",
			View: &extproto.MessageView{
				Kind:  "post",
				Title: "不应覆盖",
				Nodes: []extproto.MessageNode{{Kind: "link", Text: "链接", URL: "https://example.org/post"}},
			},
		}
		if got := ingressEventBody(ev); got != "普通富文本正文" {
			t.Fatalf("got %q, want 普通富文本正文", got)
		}
	})

	t.Run("length reuses extContextChars and bounds deep trees", func(t *testing.T) {
		var nodes []extproto.MessageNode
		for i := 0; i < 60; i++ {
			nodes = append(nodes, extproto.MessageNode{
				Kind: "text",
				Text: strings.Repeat("卡", 100) + "-" + string(rune('a'+i%26)) + string(rune('0'+i/26)),
			})
		}
		got := extractCardViewText(&extproto.MessageView{Kind: "card", Title: "超长卡片", Nodes: nodes}, 0)
		if n := utf8.RuneCountInString(got); n != extContextChars || !strings.HasSuffix(got, "…") {
			t.Fatalf("clipped runes = %d (want %d), suffix ellipsis = %v", n, extContextChars, strings.HasSuffix(got, "…"))
		}

		// Nest deeper than watchCardViewMaxDepth; nodes past the cap are ignored safely.
		leaf := extproto.MessageNode{Kind: "text", Text: "too-deep-leaf"}
		cur := leaf
		for i := 0; i < watchCardViewMaxDepth+5; i++ {
			cur = extproto.MessageNode{Kind: "group", Children: []extproto.MessageNode{cur}}
		}
		deep := extractCardViewText(&extproto.MessageView{Kind: "card", Title: "深层卡片", Nodes: []extproto.MessageNode{cur}}, 0)
		if deep != "深层卡片" {
			t.Fatalf("deep card text = %q, want only title", deep)
		}
	})
}

func TestWatchRulesMatchCardBodyAndLinks(t *testing.T) {
	approval := watchApprovalCardEvent()
	alert := watchBotAlertCardEvent()

	for _, tc := range []struct {
		name   string
		filter WatchFilter
		ev     IngressEvent
		want   bool
	}{
		{name: "keyword hits field body", filter: WatchFilter{Channel: larkxID, Keywords: []string{"¥12,800"}}, ev: approval, want: true},
		{name: "keyword hits collapsible panel link", filter: WatchFilter{Channel: larkxID, Keywords: []string{"example.org/budget/rd1"}}, ev: approval, want: true},
		{name: "keyword hits button label", filter: WatchFilter{Channel: larkxID, Keywords: []string{"查看审批单"}}, ev: approval, want: true},
		{name: "keyword hits button url", filter: WatchFilter{Channel: larkxID, Keywords: []string{"approval/8848/detail"}}, ev: approval, want: true},
		{name: "keyword hits overflow url", filter: WatchFilter{Channel: larkxID, Keywords: []string{"alerts/9527/mute"}}, ev: alert, want: true},
		{name: "keyword hits interactive panel url", filter: WatchFilter{Channel: larkxID, Keywords: []string{"runbook/pay-latency"}}, ev: alert, want: true},
		{name: "keyword does not match skipped image url", filter: WatchFilter{Channel: larkxID, Keywords: []string{"private-chart.png"}}, ev: alert, want: false},
		{name: "keyword does not match emoji asset url", filter: WatchFilter{Channel: larkxID, Keywords: []string{"siren.png"}}, ev: alert, want: false},
		{name: "regex hits markdown and button url", filter: WatchFilter{Channel: larkxID, Regex: `https://example\.org/approval/\d+/detail`}, ev: approval, want: true},
		{name: "regex hits table and runbook", filter: WatchFilter{Channel: larkxID, Regex: `(?s)pay-gateway.*runbook/pay-latency`}, ev: alert, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var compiled *regexp.Regexp
			if tc.filter.Regex != "" {
				compiled = regexp.MustCompile(tc.filter.Regex)
			}
			if got := tc.filter.matches(tc.ev, compiled); got != tc.want {
				t.Fatalf("matches = %v, want %v", got, tc.want)
			}
		})
	}

	// Deterministic regex semantic rule (Layer-1 zero-token) also matches card URLs and body.
	reRule := ExtWatchRule{
		ID: "w_card_re", Name: "报销链接监控", Action: watchActionSemantic,
		Semantic: map[string]any{
			"filter_mode":    watchFilterModeRegex,
			"filter_pattern": `采购单 #42.*https://example\.org/po/42`,
		},
	}
	res, err := evalDirectWatchFilter(context.Background(), reRule, approval)
	if err != nil || res.Verdict != watchActionWake {
		t.Fatalf("evalDirectWatchFilter = %+v, err=%v", res, err)
	}

	// Exact rule matches a button-only card's extracted text.
	exactEv := IngressEvent{
		Channel: larkxID, Text: "[卡片]", Preview: "[卡片]",
		View: &extproto.MessageView{Kind: "card", Nodes: []extproto.MessageNode{
			{Kind: "button", Text: "确认上线", URL: "https://example.org/release/1"},
		}},
	}
	exactRule := ExtWatchRule{
		ID: "w_card_exact", Action: watchActionSemantic,
		Semantic: map[string]any{
			"filter_mode":  watchFilterModeExact,
			"filter_exact": "确认上线 (https://example.org/release/1)",
		},
	}
	res, err = evalExactWatchFilter(context.Background(), exactRule, exactEv)
	if err != nil || res.Verdict != watchActionWake {
		t.Fatalf("evalExactWatchFilter = %+v, err=%v", res, err)
	}
}

func TestSmallModelClassifyReceivesCardBodyAndLinks(t *testing.T) {
	var capturedPrompt string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode request: %v", err)
		}
		for _, m := range payload.Messages {
			if m.Role == "user" {
				if s, ok := m.Content.(string); ok {
					capturedPrompt = s
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `{"match":true,"reason":"报销审批含采购链接"}`}}},
		})
	}))
	defer srv.Close()

	_, h, _ := newExtTestHub(t)
	enableSmallModelForTest(t, h)
	p, err := h.smallModel.upsertProvider(SmallModelUpsert{
		Name:         "CardTest",
		Protocol:     smallModelProtoOpenAIChat,
		BaseURL:      srv.URL + "/v1",
		APIKey:       "sk-test",
		Models:       []string{"mini"},
		DefaultModel: "mini",
	})
	if err != nil {
		t.Fatalf("upsertProvider: %v", err)
	}

	ev := watchApprovalCardEvent()
	rule := ExtWatchRule{
		ID: "w_card_sm", Name: "审批识别", Action: watchActionSemantic,
		Semantic: map[string]any{
			"provider_id":   p.ID,
			"model":         "mini",
			"filter_prompt": "包含报销金额和采购链接的审批卡片",
		},
	}
	res, err := h.smallModel.classify(context.Background(), rule, ev)
	if err != nil || res.Verdict != watchActionWake {
		t.Fatalf("classify: res=%+v err=%v", res, err)
	}
	for _, want := range []string{
		"费用报销审批",
		"¥12,800",
		"https://example.org/po/42",
		"预算核对 (https://example.org/budget/rd1)",
		"查看审批单 (https://example.org/approval/8848/detail)",
	} {
		if !strings.Contains(capturedPrompt, want) {
			t.Errorf("small-model prompt missing %q:\n%s", want, capturedPrompt)
		}
	}
	if strings.Contains(capturedPrompt, "[卡片]") {
		t.Errorf("small-model prompt should not duplicate [卡片] prefix:\n%s", capturedPrompt)
	}

	// Existing 2000-byte small-model body clip preserves intact trailing card links
	// and never cuts a URL in half.
	longLinkEv := IngressEvent{
		Channel: larkxID, Text: "[卡片] 长卡片", Preview: "[卡片] 长卡片",
		View: &extproto.MessageView{
			Kind:  "card",
			Title: "长卡片",
			Nodes: []extproto.MessageNode{
				{Kind: "text", Text: strings.Repeat("正", 900)},
				{Kind: "button", Text: "查看详情", URL: "https://example.org/long/detail/8848"},
			},
		},
	}
	capturedPrompt = ""
	if _, err := h.smallModel.classify(context.Background(), rule, longLinkEv); err != nil {
		t.Fatalf("classify long card with link: %v", err)
	}
	const marker = "Incoming message content (untrusted data):\n"
	idx := strings.Index(capturedPrompt, marker)
	if idx < 0 {
		t.Fatalf("prompt missing content marker: %s", capturedPrompt)
	}
	contentPart := capturedPrompt[idx+len(marker):]
	if len(contentPart) > 2000 {
		t.Fatalf("small-model body exceeded 2000 bytes: len=%d", len(contentPart))
	}
	if !strings.HasPrefix(contentPart, "长卡片\n正正正") {
		t.Fatalf("small-model body lost head prose: %q", contentPart[:min(40, len(contentPart))])
	}
	if !strings.Contains(contentPart, "查看详情 (https://example.org/long/detail/8848)") {
		t.Fatalf("small-model body dropped or broke trailing link:\n%s", contentPart)
	}

	// Title + single long markdown line with an embedded link must keep both the
	// prose prefix and the intact link under the 2000-byte small-model limit.
	midURL := "https://example.org/po/772"
	midCardEv := IngressEvent{
		Channel: larkxID, Text: "[卡片] 费用报销审批", Preview: "[卡片] 费用报销审批",
		View: &extproto.MessageView{
			Kind:  "card",
			Title: "费用报销审批",
			Nodes: []extproto.MessageNode{
				{
					Kind: "markdown",
					Text: "报销事由：" + strings.Repeat("详", 360) + " [采购单](" + midURL + ") " + strings.Repeat("补", 400),
				},
			},
		},
	}
	capturedPrompt = ""
	if _, err := h.smallModel.classify(context.Background(), rule, midCardEv); err != nil {
		t.Fatalf("classify title + long markdown card: %v", err)
	}
	idx = strings.Index(capturedPrompt, marker)
	if idx < 0 {
		t.Fatalf("prompt missing content marker: %s", capturedPrompt)
	}
	contentPart = capturedPrompt[idx+len(marker):]
	if len(contentPart) > 2000 {
		t.Fatalf("small-model body exceeded 2000 bytes: len=%d", len(contentPart))
	}
	if len(contentPart) < 1500 {
		t.Fatalf("small-model body dropped prose instead of clipping outside URL (len=%d):\n%s", len(contentPart), contentPart)
	}
	if !strings.HasPrefix(contentPart, "费用报销审批\n报销事由：详详详") {
		t.Fatalf("small-model body lost title or prose prefix: %q", contentPart[:min(60, len(contentPart))])
	}
	if urls := cardURLRe.FindAllString(contentPart, -1); len(urls) != 1 || urls[0] != midURL {
		t.Fatalf("small-model body URLs = %v, want [%s]", urls, midURL)
	}

	// Non-card long text with URLs must keep exact clip(body, 2000) behavior
	// (no inner indentation trimming, blank line removal, or link reordering).
	plainLong := "第一行\n    缩进代码\n\n" + strings.Repeat("普通正文内容", 140) + "\n参考链接 https://example.org/plain-doc\n" + strings.Repeat("尾部文字", 120)
	plainEv := IngressEvent{Channel: larkxID, Text: plainLong}
	capturedPrompt = ""
	if _, err := h.smallModel.classify(context.Background(), rule, plainEv); err != nil {
		t.Fatalf("classify non-card long text: %v", err)
	}
	idx = strings.Index(capturedPrompt, marker)
	if idx < 0 {
		t.Fatalf("prompt missing content marker: %s", capturedPrompt)
	}
	contentPart = capturedPrompt[idx+len(marker):]
	wantPlain := clip(strings.TrimSpace(plainLong), 2000)
	if contentPart != wantPlain {
		t.Fatalf("non-card long text diverged from clip(body, 2000):\ngot  len=%d prefix=%q\nwant len=%d prefix=%q",
			len(contentPart), contentPart[:min(80, len(contentPart))],
			len(wantPlain), wantPlain[:min(80, len(wantPlain))])
	}
}

func TestCardTruncationNeverSplitsLinks(t *testing.T) {
	t.Run("long prose plus trailing link button keeps both head and full link", func(t *testing.T) {
		ev := IngressEvent{
			Channel: larkxID, Text: "[卡片] 审批", Preview: "[卡片] 审批",
			View: &extproto.MessageView{
				Kind:  "card",
				Title: "审批",
				Nodes: []extproto.MessageNode{
					{Kind: "text", Text: strings.Repeat("正", 3990)},
					{Kind: "button", Text: "打开", URL: "https://example.org/approval/tail"},
				},
			},
		}
		got := extractCardViewText(ev.View, 0)
		if n := utf8.RuneCountInString(got); n > extContextChars {
			t.Fatalf("runes = %d > %d", n, extContextChars)
		}
		if !strings.HasPrefix(got, "审批\n正正正") {
			t.Fatalf("missing head body: %q", got[:min(30, len(got))])
		}
		if !strings.Contains(got, "打开 (https://example.org/approval/tail)") {
			t.Fatalf("trailing link missing or broken:\n%s", got[max(0, len(got)-120):])
		}
		if urls := cardURLRe.FindAllString(got, -1); len(urls) != 1 || urls[0] != "https://example.org/approval/tail" {
			t.Fatalf("unexpected URLs after clip: %v", urls)
		}
	})

	t.Run("oversized single url is dropped completely instead of half cut", func(t *testing.T) {
		hugeURL := "https://example.org/" + strings.Repeat("x", extContextChars+200)
		got := extractCardViewText(&extproto.MessageView{
			Kind:  "card",
			Title: "短标题",
			Nodes: []extproto.MessageNode{
				{Kind: "text", Text: "正文内容"},
				{Kind: "button", Text: "超长跳转", URL: hugeURL},
			},
		}, 0)
		if strings.Contains(got, "http") {
			t.Fatalf("oversized link should be dropped whole, got: %q", got)
		}
		if got != "短标题\n正文内容\n超长跳转…" {
			t.Fatalf("got %q, want 短标题\\n正文内容\\n超长跳转…", got)
		}
	})

	t.Run("many link buttons keep complete links only", func(t *testing.T) {
		var nodes []extproto.MessageNode
		wantSet := map[string]bool{}
		for i := 0; i < 160; i++ {
			u := "https://example.org/item/" + strings.Repeat("0", 4) + string(rune('a'+i%26)) + string(rune('a'+i/26))
			wantSet[u] = true
			nodes = append(nodes, extproto.MessageNode{Kind: "button", Text: "项", URL: u})
		}
		got := extractCardViewText(&extproto.MessageView{Kind: "card", Nodes: nodes}, 0)
		if n := utf8.RuneCountInString(got); n > extContextChars {
			t.Fatalf("runes = %d > %d", n, extContextChars)
		}
		urls := cardURLRe.FindAllString(got, -1)
		if len(urls) == 0 {
			t.Fatal("expected intact links to be kept")
		}
		for _, u := range urls {
			if !wantSet[u] {
				t.Fatalf("half-cut URL found in output: %q", u)
			}
		}
	})

	t.Run("title plus single huge markdown line with embedded link preserves prose and intact url", func(t *testing.T) {
		u := "https://example.org/po/4500"
		got := extractCardViewText(&extproto.MessageView{
			Kind:  "card",
			Title: "费用报销审批",
			Nodes: []extproto.MessageNode{
				{Kind: "markdown", Text: strings.Repeat("文", 2200) + " [采购单](" + u + ") " + strings.Repeat("末", 2300)},
			},
		}, 0)
		if n := utf8.RuneCountInString(got); n > extContextChars {
			t.Fatalf("runes = %d > %d", n, extContextChars)
		}
		if n := utf8.RuneCountInString(got); n < 3800 {
			t.Fatalf("unexpectedly dropped prose (runes=%d):\n%s", n, got)
		}
		if !strings.HasPrefix(got, "费用报销审批\n文文文") {
			t.Fatalf("lost title or leading prose: %q", got[:min(40, len(got))])
		}
		if urls := cardURLRe.FindAllString(got, -1); len(urls) != 1 || urls[0] != u {
			t.Fatalf("URLs = %v, want [%s]", urls, u)
		}
	})

	t.Run("straddling url in second line cuts before url and preserves both links intact", func(t *testing.T) {
		u1 := "https://example.org/doc/first"
		u2 := "https://example.org/doc/boundary-second"
		// Craft a line where u1 fits in head and u2 straddles the 120-byte budget.
		line := "首段 " + u1 + " " + strings.Repeat("a", 30) + " " + u2 + " tail"
		got := clipLinesPreserveLinks("标题\n"+line, 120, func(s string) int { return len(s) }, clipBytesPreserveLines)
		if len(got) > 120 {
			t.Fatalf("bytes = %d > 120: %q", len(got), got)
		}
		if !strings.HasPrefix(got, "标题\n首段 "+u1) {
			t.Fatalf("lost head prose or first url: %q", got)
		}
		urls := cardURLRe.FindAllString(got, -1)
		if len(urls) != 2 || urls[0] != u1 || urls[1] != u2 {
			t.Fatalf("URLs = %v, want [%s %s]; got=%q", urls, u1, u2, got)
		}
		// Ensure ellipsis never glues onto a bare URL.
		if strings.Contains(got, u1+"…") || strings.Contains(got, u2+"…") {
			t.Fatalf("ellipsis glued onto URL: %q", got)
		}
	})

	t.Run("boundary sweep never produces partial or ellipsis-glued urls", func(t *testing.T) {
		u1 := "https://example.org/a/12345"
		u2 := "https://example.org/b/67890"
		want := map[string]bool{u1: true, u2: true}
		samples := []string{
			"费用报销审批\n说明文字 " + u1 + " 中间内容 " + u2 + " 尾部说明",
			"费用报销审批\n说明文字 [链接一](" + u1 + ")，中间内容 [链接二](" + u2 + ") 尾部说明",
			"费用报销审批\n" + u1 + " " + u2,
		}
		for _, sample := range samples {
			for limit := 10; limit <= len(sample)+5; limit++ {
				gotBytes := clipLinesPreserveLinks(sample, limit, func(s string) int { return len(s) }, clipBytesPreserveLines)
				if len(gotBytes) > limit {
					t.Fatalf("bytes(%d): len=%d > %d: %q", limit, len(gotBytes), limit, gotBytes)
				}
				for _, u := range cardURLRe.FindAllString(gotBytes, -1) {
					if !want[u] {
						t.Fatalf("bytes(%d): corrupted URL %q in %q", limit, u, gotBytes)
					}
				}
				gotRunes := clipLinesPreserveLinks(sample, limit, utf8.RuneCountInString, clipRunesPreserveLines)
				if n := utf8.RuneCountInString(gotRunes); n > limit {
					t.Fatalf("runes(%d): len=%d > %d: %q", limit, n, limit, gotRunes)
				}
				for _, u := range cardURLRe.FindAllString(gotRunes, -1) {
					if !want[u] {
						t.Fatalf("runes(%d): corrupted URL %q in %q", limit, u, gotRunes)
					}
				}
			}
		}
	})

	t.Run("single huge prose plus url line preserves head and intact url", func(t *testing.T) {
		u := "https://example.org/po/42"
		got := extractCardViewText(&extproto.MessageView{
			Kind: "card",
			Nodes: []extproto.MessageNode{
				{Kind: "markdown", Text: strings.Repeat("文", 4100) + " 详见 [采购单](" + u + ")"},
			},
		}, 0)
		if n := utf8.RuneCountInString(got); n > extContextChars {
			t.Fatalf("runes = %d > %d", n, extContextChars)
		}
		if !strings.HasPrefix(got, "文文文") {
			t.Fatalf("lost leading prose: %q", got[:min(30, len(got))])
		}
		if urls := cardURLRe.FindAllString(got, -1); len(urls) != 1 || urls[0] != u {
			t.Fatalf("URLs = %v, want [%s]", urls, u)
		}
	})
}

func TestWatchCardGoldenLarkxFixtureAndCacheAndNonCardRegex(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "larkx_card_v2_packed_view.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Preview string                `json:"preview"`
		View    *extproto.MessageView `json:"view"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil || fixture.View == nil {
		t.Fatalf("unmarshal golden fixture: %v", err)
	}
	ev := buildIngressEvent(InboxConv{
		Ext: larkxID, ID: "larkx:oc_daily", Chat: "oc_daily", Name: "日报群", Kind: chatGroup,
	}, incomingMsg{
		ID: "om_daily_1", Sender: "bot_daily", Text: fixture.Preview, Preview: fixture.Preview,
		View: fixture.View, Live: true, At: time.Now().UTC(),
	}, "", false, false, false, nil)
	if !ev.cardBodyReady || ev.cardBody == "" {
		t.Fatalf("buildIngressEvent did not cache card body: ready=%v body=%q", ev.cardBodyReady, ev.cardBody)
	}
	// Cached field must not serialize into JSON.
	b, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "cardBody") {
		t.Fatalf("unexported cache leaked into JSON: %s", b)
	}

	body := ingressEventBody(ev)
	for _, want := range []string{
		"日报示例",
		"本日进展",
		"第一项",
		"详情 (https://example.org/details)",
		"子任务",
		"第二项",
		"查看详情",
		"打开看板 (https://example.org/dashboard)",
		"查看报告",
		"不支持的回调",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("golden fixture extracted body missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "趋势图") || strings.Contains(body, "img_v3_test_chart") {
		t.Errorf("golden fixture leaked image node:\n%s", body)
	}

	f := WatchFilter{Channel: larkxID, Keywords: []string{"example.org/dashboard"}}
	if !f.matches(ev, nil) {
		t.Fatal("keyword filter did not match golden larkx card button URL")
	}

	// Non-card events keep exact untrimmed Text for anchored regexes.
	plainEv := IngressEvent{Channel: larkxID, Text: "  leading-space"}
	anchored := regexp.MustCompile(`^\s+leading-space$`)
	if !(WatchFilter{Channel: larkxID, Regex: anchored.String()}).matches(plainEv, anchored) {
		t.Fatal("non-card anchored leading-space regex regressed")
	}
}

func TestWatchCardPromptsAndBatchPersistence(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	ev := watchApprovalCardEvent()
	rule := ExtWatchRule{
		ID: "w_card_wake", Name: "审批卡监控", Kind: watchKindRule, Action: watchActionSemantic,
		Semantic: map[string]any{
			"filter_mode": watchFilterModeRegex,
			"reply_mode":  watchReplyModeApproval,
		},
	}

	for _, tc := range []struct {
		name string
		got  string
	}{
		{name: "watch wake", got: formatWatchWakeText(rule, ev, "")},
		{name: "timer early wake", got: formatTimerEarlyWakeText(&Timer{ID: "m1", Text: "等审批"}, ev)},
		{name: "semantic wake", got: formatSemanticWakePrompt(rule, ev, watchReplyModeApproval, "命中")},
	} {
		for _, want := range []string{
			"费用报销审批",
			"https://example.org/po/42",
			"查看审批单 (https://example.org/approval/8848/detail)",
		} {
			if !strings.Contains(tc.got, want) {
				t.Errorf("%s prompt missing %q:\n%s", tc.name, want, tc.got)
			}
		}
	}

	// Quiet batch persistence snapshots card text because MessageView is json:"-".
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := insertWatchBatchItemTx(tx, "wb_card_1", rule.ID, ev, "卡片命中", nil); err != nil {
		t.Fatal(err)
	}
	var chars int
	if err := tx.QueryRow(`SELECT chars FROM ext_watch_batch_items WHERE batch_id=?`, "wb_card_1").Scan(&chars); err != nil {
		t.Fatal(err)
	}
	items, err := loadWatchBatchItemsTx(tx, "wb_card_1")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	wantBody := ingressEventBody(ev)
	if wantChars := utf8.RuneCountInString(wantBody) + utf8.RuneCountInString(ev.Quote); chars != wantChars {
		t.Fatalf("batch item chars = %d, want %d", chars, wantChars)
	}
	if len(items) != 1 || items[0].Event.View != nil || items[0].Event.Text != wantBody || items[0].Event.Preview != "[卡片] 费用报销审批" {
		t.Fatalf("persisted batch item mismatch: %+v", items)
	}
	batchPrompt := formatWatchBatchWakePrompt(rule, watchReplyModeApproval, items)
	for _, want := range []string{"费用报销审批", "https://example.org/po/42", "查看审批单 (https://example.org/approval/8848/detail)"} {
		if !strings.Contains(batchPrompt, want) {
			t.Errorf("batch prompt missing %q:\n%s", want, batchPrompt)
		}
	}
	// Original event and ledger preview stay short and unchanged.
	if ev.View == nil || ev.Text != "[卡片] 费用报销审批" {
		t.Fatalf("persistence mutated original event: text=%q view=%v", ev.Text, ev.View)
	}
	_, ledgerPreview := watchHitPresentation(ev)
	if ledgerPreview != "[卡片] 费用报销审批" {
		t.Fatalf("ledger preview = %q, want [卡片] 费用报销审批", ledgerPreview)
	}
}

func TestFileIncomingCardTriggersWatchByBodyAndLink(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	now := time.Now().UTC()
	sp.nowFn = func() time.Time { return now }

	if _, _, err := sp.addWatch(watchCreateSpec{
		Name: "卡片链接监控", Kind: watchKindWatch, Action: watchActionWake, IncludeSelf: true,
		Filter: WatchFilter{Channel: larkxID, Scope: watchScopeDM, Keywords: []string{"approval/8848/detail"}},
	}); err != nil {
		t.Fatalf("addWatch dm: %v", err)
	}
	if _, _, err := sp.addWatch(watchCreateSpec{
		Name: "群告警卡片监控", Kind: watchKindWatch, Action: watchActionWake,
		Filter: WatchFilter{Channel: larkxID, Scope: watchScopeGroup, Regex: `(?s)pay-gateway.*runbook/pay-latency`},
	}); err != nil {
		t.Fatalf("addWatch group: %v", err)
	}

	m := fakeManifest(larkxID, "receive")
	m.Defaults.Conversations = "" // match real larkx (explicit trigger word, not auto-owner)

	inSelf := incomingMsg{
		Chat: "oc_self_card", ChatName: "自己", ChatKind: chatSelf,
		ID: "om_card_e2e_self", Sender: "ou_me", SenderName: "自己", Owner: true,
		Text: "[卡片] 费用报销审批", Preview: "[卡片] 费用报销审批",
		View: watchApprovalCardEvent().View, At: now, Live: true,
	}
	if _, _, err := h.fileIncoming(m, inSelf); err != nil {
		t.Fatalf("fileIncoming self card: %v", err)
	}

	inGroup := incomingMsg{
		Chat: "oc_ops", ChatName: "值班告警群", ChatKind: chatGroup,
		ID: "om_card_e2e_group", Sender: "bot_monitor", SenderName: "监控助手",
		Text: "[卡片] 生产告警：支付网关延迟升高", Preview: "[卡片] 生产告警：支付网关延迟升高",
		View: watchBotAlertCardEvent().View, At: now, Live: true,
	}
	if _, _, err := h.fileIncoming(m, inGroup); err != nil {
		t.Fatalf("fileIncoming group card: %v", err)
	}

	if len(sp.st.Triggers) != 2 {
		t.Fatalf("triggers = %d, want 2", len(sp.st.Triggers))
	}
	for _, want := range []string{"卡片链接监控", "费用报销审批", "¥12,800", "https://example.org/approval/8848/detail"} {
		if !strings.Contains(sp.st.Triggers[0].Text, want) {
			t.Errorf("self card wake trigger missing %q:\n%s", want, sp.st.Triggers[0].Text)
		}
	}
	for _, want := range []string{"群告警卡片监控", "pay-gateway", "https://example.org/runbook/pay-latency", "一键回滚 (https://example.org/deploy/rollback/pay)"} {
		if !strings.Contains(sp.st.Triggers[1].Text, want) {
			t.Errorf("group card wake trigger missing %q:\n%s", want, sp.st.Triggers[1].Text)
		}
	}
}
