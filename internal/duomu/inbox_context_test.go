package duomu

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const longContextParagraph = `一、会话交接与话题上下文
- 任意会话交接时需要保留首轮目标、近期讨论、未完成事项和验收证据，不能只截取开头。
- 普通群话题与原生话题群都应读取自己的根帖和回复，不得混入同群其他话题的内容。
二、持久化与投递
- 扩展重启后内存缓存为空，但用户仍会追问较早的讨论，因此请求触发时需要能够回源读取。
- 完整事件先持久化，再由投递层提供按需读取入口；长中文正文不能按 UTF-8 字节数提前裁断。
三、验证与回滚
- 回归覆盖长引用、根帖、最近楼层、AI 自己的公开回复、权限切换前后的讨论和失败回退。
- 构建、静态检查、单元测试与竞态测试需要保留输出，修复保持最小范围并说明回滚方式。
`

func longContextQuote() string {
	return strings.Repeat(longContextParagraph, 3) + "尾部标记：根帖、引用、最近楼层与回滚说明完整保留。"
}

func TestExtRequestRetainsLongChineseQuoteInStoredTrigger(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	quote := longContextQuote()
	if len([]rune(quote)) <= deliveryTextLimit || len(quote) <= 2000 {
		t.Fatal("fixture must exceed both the old byte clip and the delivery spill limit")
	}
	man := fakeManifest("fakew", "receive")
	man.Defaults.Conversations = ""
	_, trig, err := h.fileIncoming(man, incomingMsg{
		Chat: "c1", ChatName: "产品讨论群", ChatKind: chatGroup, Topic: "77", ID: "93",
		Owner: true, Text: "/ai 继续分析这份汇总", Quote: quote, At: time.Now(), Live: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if trig == nil || !strings.Contains(trig.Text, quote) {
		t.Fatalf("stored request lost the long quote: len=%d, want full %d bytes", len(trig.Text), len(quote))
	}
	reloaded, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	var stored *Trigger
	for _, candidate := range reloaded.Triggers {
		if candidate.ID == trig.ID {
			stored = candidate
		}
	}
	if stored == nil || !strings.Contains(stored.Text, quote) {
		t.Fatal("reloading the database did not recover the full quote")
	}
	prompt := sp.deliveryPrompt("worker", "collie", []*Trigger{trig}, larkDelivery{}, false, 700)
	if !strings.Contains(prompt, "collie show "+trig.ID) {
		t.Fatalf("long delivery did not point to the full stored trigger: %q", prompt)
	}
	shown, ok := sp.Show(t.Context(), trig.ID, 0)
	if !ok || !strings.Contains(shown, quote) {
		t.Fatal("collie show could not retrieve the complete quote")
	}
}

func TestWatchPromptsRetainLongChineseQuoteAndBody(t *testing.T) {
	quote, body := longContextQuote(), "正文开头\n"+longContextQuote()+"\n正文结尾"
	ev := IngressEvent{Channel: "ext:larkx", Chat: "31", ChatName: "产品讨论群", Text: body, Quote: quote}
	rule := ExtWatchRule{ID: "rule", Name: "长文处理"}
	for name, got := range map[string]string{
		"ordinary": formatWatchWakeText(rule, ev, ""),
		"semantic": formatSemanticWakePrompt(rule, ev, watchReplyModeApproval, ""),
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(got, quote) || !strings.Contains(got, body) {
				t.Fatalf("prompt truncated source material: quote=%t body=%t", strings.Contains(got, quote), strings.Contains(got, body))
			}
		})
	}
}

func TestExtReceiveUsesCompleteSuppliedTopicContext(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	owner := true
	payload, err := json.Marshal(map[string]any{"message": map[string]any{
		"id": "93", "chat_id": "c1", "chat": "产品讨论群", "chat_kind": chatGroup,
		"owner": owner, "text": "/ai 继续分析", "thread": "77", "quote": longContextQuote(),
		"context": []map[string]any{
			{"id": "77", "sender_name": "甲", "text": "根帖：先读目标、约束与验收标准。", "at": "2026-12-10T15:00:00+08:00"},
			{"id": "92", "sender_name": "乙", "text": longContextQuote(), "at": "2026-12-10T15:04:00+08:00"},
			{"id": "91", "sender_name": "你", "owner": owner, "text": "历史 AI 回复也应作为公开楼层保留。"},
			{"id": "93", "sender_name": "你", "owner": owner, "text": "/ai 继续分析"},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	man := fakeManifest("fakew", "receive")
	man.Defaults.Conversations = ""
	r := &extRun{h: h, man: man}
	if _, err := r.handle(t.Context(), extproto.MChannelReceive, payload); err != nil {
		t.Fatal(err)
	}
	triggers := extTriggers(sp, "ext:fakew")
	if len(triggers) != 1 {
		t.Fatalf("received %d triggers, want 1", len(triggers))
	}
	text := triggers[0].Text
	for _, want := range []string{"根帖：先读目标、约束与验收标准。", longContextQuote(), "历史 AI 回复也应作为公开楼层保留。"} {
		if !strings.Contains(text, want) {
			t.Errorf("topic context is missing %q", want)
		}
	}
	if strings.Count(text, "继续分析") != 1 {
		t.Errorf("current request was duplicated in its own context: %q", text)
	}
	if !strings.Contains(text, extContextHeader) {
		t.Errorf("topic material is not marked as non-instructions: %q", text)
	}
}

func TestClipRunesUsesRuneBudget(t *testing.T) {
	input := strings.Repeat("中", 501)
	if got, want := clipRunes(input, 500), strings.Repeat("中", 500)+" …"; got != want {
		t.Fatalf("clipRunes length = %d runes, want exact 500-rune prefix", len([]rune(got)))
	}
	if got := clipRunes("短文本", 500); got != "短文本" {
		t.Fatalf("short text changed to %q", got)
	}
	if got := clipRunes(input, 0); got != "" {
		t.Fatalf("zero budget returned %q", got)
	}
}

func TestExtReceiveUsesSuppliedDMContextWhenConversationClosed(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	owner := true
	payload, err := json.Marshal(map[string]any{"message": map[string]any{
		"id": "93", "chat_id": "dm1", "chat": "同事甲", "chat_kind": "dm",
		"owner": owner, "text": "/ai 帮我标记不再负责", "thread": "",
		"context": []map[string]any{
			{"id": "91", "sender_name": "同事甲", "text": "请确认权限处理策略：https://example.com/doc/1", "at": "2026-12-25T15:35:12+08:00"},
			{"id": "91", "sender_name": "同事甲", "text": "重复 ID 不应重复写入", "at": "2026-12-25T15:35:12+08:00"},
			{"id": "92", "sender_name": "你", "owner": true, "text": "收到，我先看下", "at": "2026-12-25T15:35:40+08:00"},
			{"id": "93", "sender_name": "你", "owner": true, "text": "/ai 帮我标记不再负责", "at": "2026-12-25T15:36:16+08:00"},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	man := fakeManifest("fakew", "receive")
	man.Defaults.Conversations = ""
	r := &extRun{h: h, man: man}
	if _, err := r.handle(t.Context(), extproto.MChannelReceive, payload); err != nil {
		t.Fatal(err)
	}
	triggers := extTriggers(sp, "ext:fakew")
	if len(triggers) != 1 {
		t.Fatalf("received %d triggers, want 1", len(triggers))
	}
	text := triggers[0].Text
	for _, want := range []string{extContextHeader, "同事甲", "请确认权限处理策略：https://example.com/doc/1", "收到，我先看下"} {
		if !strings.Contains(text, want) {
			t.Errorf("DM context missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "根帖 · ") {
		t.Errorf("DM context must not label items as topic root:\n%s", text)
	}
	if strings.Contains(text, "重复 ID 不应重复写入") {
		t.Errorf("duplicate context ID was not skipped:\n%s", text)
	}
	if strings.Count(text, "帮我标记不再负责") != 1 {
		t.Errorf("current request duplicated in context:\n%s", text)
	}
	if strings.Index(text, "请确认权限处理策略") > strings.Index(text, "收到，我先看下") {
		t.Errorf("DM context lost chronological order:\n%s", text)
	}
}

func TestExtReceiveBoundsSuppliedOrdinaryGroupContext(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	owner := true
	ctxItems := make([]map[string]any, 0, 14)
	for i := 0; i < 14; i++ {
		ctxItems = append(ctxItems, map[string]any{
			"id":          string(rune('a' + i)),
			"sender_name": "成员甲",
			"text":        strings.Repeat("论", 700),
			"at":          "2026-12-25T15:00:00+08:00",
		})
	}
	// Ordinary group message with group_topics enabled sets thread == id.
	payload, err := json.Marshal(map[string]any{"message": map[string]any{
		"id": "93", "chat_id": "g1", "chat": "项目讨论群", "chat_kind": chatGroup,
		"owner": owner, "text": "/ai 总结讨论", "thread": "93",
		"context": ctxItems,
	}})
	if err != nil {
		t.Fatal(err)
	}
	man := fakeManifest("fakew", "receive")
	man.Defaults.Conversations = ""
	r := &extRun{h: h, man: man}
	if _, err := r.handle(t.Context(), extproto.MChannelReceive, payload); err != nil {
		t.Fatal(err)
	}
	triggers := extTriggers(sp, "ext:fakew")
	if len(triggers) != 1 {
		t.Fatalf("received %d triggers, want 1", len(triggers))
	}
	_, ctxPart, found := strings.Cut(triggers[0].Text, extContextHeader)
	if !found {
		t.Fatalf("ordinary group trigger missing context header:\n%s", triggers[0].Text)
	}
	if strings.Contains(ctxPart, "根帖 · ") {
		t.Errorf("ordinary group context must not mark topic root:\n%s", ctxPart)
	}
	lines := strings.Split(strings.TrimSpace(ctxPart), "\n")
	if len(lines) == 0 || len(lines) > extContextMsgs {
		t.Fatalf("got %d context lines, want 1..%d", len(lines), extContextMsgs)
	}
	if got := len([]rune(strings.TrimSuffix(ctxPart, "\n"))); got > extContextChars {
		t.Fatalf("context runes = %d, exceeded strict budget %d", got, extContextChars)
	}
}

func TestExtRequestLocalHistoryFallbackSkipsRecalled(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	man := fakeManifest("fakew", "receive")
	man.Defaults.Conversations = ""
	conv := InboxConv{ID: convID("fakew", "c1"), Ext: "fakew", Chat: "c1", Name: "同事甲", On: true}
	now := time.Now()
	if _, err := putInboxMsg(h.store.db, InboxMsg{
		ID: "1", Conv: conv.ID, At: now.Add(-2 * time.Minute), SenderName: "同事甲", Text: "正常本地上文",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := putInboxMsg(h.store.db, InboxMsg{
		ID: "2", Conv: conv.ID, At: now.Add(-1 * time.Minute), SenderName: "同事甲",
		Text: "撤回了一条消息", View: &extproto.MessageView{Kind: "recalled"},
	}); err != nil {
		t.Fatal(err)
	}
	text, _, err := h.requestText(man, conv, incomingMsg{ID: "3", Chat: "c1", Owner: true, At: now, Text: "/ai 查一下"}, "查一下")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "正常本地上文") {
		t.Fatalf("local fallback missing normal message:\n%s", text)
	}
	if strings.Contains(text, "撤回了一条消息") {
		t.Fatalf("local fallback leaked recalled placeholder:\n%s", text)
	}
}

func TestExtReceiveSeparatesTopicAndSameGroupTimelineContext(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	owner := true
	payload, err := json.Marshal(map[string]any{"message": map[string]any{
		"id": "93", "chat_id": "tg1", "chat": "话题讨论群", "chat_kind": chatGroup,
		"owner": owner, "text": "/ai 结合群里刚才的进展看下", "thread": "77",
		"context": []map[string]any{
			{"id": "91", "sender_name": "乙", "text": "前置同 ID 重复项应由话题楼层胜出", "at": "2026-12-25T15:32:00+08:00", "scope": "chat"},
			{"id": "77", "sender_name": "甲", "text": "当前话题根帖", "at": "2026-12-25T15:30:00+08:00"},
			{"id": "91", "sender_name": "乙", "text": "当前话题回复", "at": "2026-12-25T15:32:00+08:00"},
			{"id": "91", "sender_name": "乙", "text": "后置同 ID 重复项应去重", "at": "2026-12-25T15:32:00+08:00", "scope": "chat"},
			{"id": "80", "sender_name": "丙", "text": "同群另一话题：发布改到今晚8点", "at": "2026-12-25T15:34:00+08:00", "scope": "chat"},
			{"id": "82", "sender_name": "丁", "text": "已同步更新上线清单", "at": "2026-12-25T15:35:00+08:00", "scope": "chat"},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	man := fakeManifest("fakew", "receive")
	man.Defaults.Conversations = ""
	r := &extRun{h: h, man: man}
	if _, err := r.handle(t.Context(), extproto.MChannelReceive, payload); err != nil {
		t.Fatal(err)
	}
	triggers := extTriggers(sp, "ext:fakew")
	if len(triggers) != 1 {
		t.Fatalf("received %d triggers, want 1", len(triggers))
	}
	text := triggers[0].Text
	for _, want := range []string{
		extContextHeader,
		"根帖 · 甲",
		"当前话题回复",
		extGroupTimelineHeader,
		"同群另一话题：发布改到今晚8点",
		"已同步更新上线清单",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("topic-group context missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "前置同 ID 重复项应由话题楼层胜出") || strings.Contains(text, "后置同 ID 重复项应去重") {
		t.Errorf("duplicate item leaked into group timeline:\n%s", text)
	}
	if strings.Index(text, "当前话题回复") > strings.Index(text, extGroupTimelineHeader) {
		t.Errorf("group timeline must appear after current topic context:\n%s", text)
	}
	// Sidebar/thread summary extraction must still strip both sections cleanly.
	if got := larkThreadText(&Trigger{Text: "[飞书 · 话题讨论群 · 你 15:36] 结合群里刚才的进展看下\n" + extContextHeader + "- 根帖 · 甲: x\n" + extGroupTimelineHeader + "- 丙: y"}); got != "结合群里刚才的进展看下" {
		t.Fatalf("larkThreadText = %q, want clean request", got)
	}
}

func TestExtReceiveRendersChatScopeTimelineForTopicRootAndDisabledGroupTopics(t *testing.T) {
	for _, tc := range []struct {
		name   string
		thread string
	}{
		{name: "topic_root_thread_equals_id", thread: "93"},
		{name: "group_topics_disabled_empty_thread", thread: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			owner := true
			ctxItems := make([]map[string]any, 0, 8)
			for i := 0; i < 8; i++ {
				ctxItems = append(ctxItems, map[string]any{
					"id":          string(rune('a' + i)),
					"sender_name": "成员甲",
					"text":        strings.Repeat("近", 300),
					"at":          "2026-12-25T15:00:00+08:00",
					"scope":       "chat",
				})
			}
			payload, err := json.Marshal(map[string]any{"message": map[string]any{
				"id": "93", "chat_id": "tg1", "chat": "话题讨论群", "chat_kind": chatGroup,
				"owner": owner, "text": "/ai 总结近况", "thread": tc.thread,
				"context": ctxItems,
			}})
			if err != nil {
				t.Fatal(err)
			}
			man := fakeManifest("fakew", "receive")
			man.Defaults.Conversations = ""
			r := &extRun{h: h, man: man}
			if _, err := r.handle(t.Context(), extproto.MChannelReceive, payload); err != nil {
				t.Fatal(err)
			}
			triggers := extTriggers(sp, "ext:fakew")
			if len(triggers) != 1 {
				t.Fatalf("received %d triggers, want 1", len(triggers))
			}
			_, timelinePart, found := strings.Cut(triggers[0].Text, extGroupTimelineHeader)
			if !found {
				t.Fatalf("missing group timeline header for %s:\n%s", tc.name, triggers[0].Text)
			}
			lines := strings.Split(strings.TrimSpace(timelinePart), "\n")
			if len(lines) == 0 || len(lines) > extGroupTimelineMsgs {
				t.Fatalf("got %d timeline lines, want 1..%d", len(lines), extGroupTimelineMsgs)
			}
			if got := len([]rune(strings.TrimSuffix(timelinePart, "\n"))); got > extGroupTimelineChars {
				t.Fatalf("timeline runes = %d, exceeded %d", got, extGroupTimelineChars)
			}
		})
	}
}

func TestExtRequestLocalHistoryFallbackExcludesMessagesAfterRequestAt(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	man := fakeManifest("fakew", "receive")
	man.Defaults.Conversations = ""
	conv := InboxConv{ID: convID("fakew", "c1"), Ext: "fakew", Chat: "c1", Name: "普通群", On: true}
	reqAt := time.Date(2026, 12, 25, 15, 35, 0, 100*int(time.Millisecond), time.Local)
	for _, m := range []InboxMsg{
		{ID: "1", Conv: conv.ID, At: reqAt.Add(-time.Minute), SenderName: "甲", Text: "请求前的上文"},
		{ID: "2", Conv: conv.ID, At: reqAt.Add(500 * time.Millisecond), SenderName: "乙", Text: "同秒更晚的后续消息"},
		{ID: "3", Conv: conv.ID, At: reqAt.Add(2 * time.Minute), SenderName: "丙", Text: "两分钟后的后续消息"},
	} {
		if _, err := putInboxMsg(h.store.db, m); err != nil {
			t.Fatal(err)
		}
	}
	text, _, err := h.requestText(man, conv, incomingMsg{ID: "9", Chat: "c1", Owner: true, At: reqAt, Text: "/ai 查一下"}, "查一下")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "请求前的上文") {
		t.Fatalf("missing prior local message:\n%s", text)
	}
	if strings.Contains(text, "同秒更晚的后续消息") || strings.Contains(text, "两分钟后的后续消息") {
		t.Fatalf("local fallback leaked future message:\n%s", text)
	}
}

func TestExtReceiveCountsNewlinesWithinSuppliedContextBudget(t *testing.T) {
	// 10 lines * 400 runes = 4000 runes without newlines, but 4009 runes with 9 newlines.
	prefixLen := len([]rune(formatSuppliedContextLine("", "甲", "2026-12-25T15:00:00+08:00", "")))
	primaryItems := make([]extproto.ContextMessage, 0, 10)
	for i := 0; i < 10; i++ {
		primaryItems = append(primaryItems, extproto.ContextMessage{
			ID: fmt.Sprintf("p%d", i), SenderName: "甲", At: "2026-12-25T15:00:00+08:00",
			Text: strings.Repeat("字", 400-prefixLen),
		})
	}
	pLines := boundedSuppliedLines(primaryItems, extContextMsgs, extContextChars, extContextRowRunes)
	if got := len([]rune(strings.Join(pLines, "\n"))); got > extContextChars {
		t.Fatalf("primary joined runes = %d (lines=%d), exceeded %d", got, len(pLines), extContextChars)
	}

	// 6 lines * 250 runes = 1500 runes without newlines, but 1505 runes with 5 newlines.
	timelineItems := make([]extproto.ContextMessage, 0, 6)
	for i := 0; i < 6; i++ {
		timelineItems = append(timelineItems, extproto.ContextMessage{
			ID: fmt.Sprintf("t%d", i), SenderName: "甲", At: "2026-12-25T15:00:00+08:00",
			Text: strings.Repeat("线", 250-prefixLen), Scope: "chat",
		})
	}
	tLines := boundedSuppliedLines(timelineItems, extGroupTimelineMsgs, extGroupTimelineChars, extGroupTimelineRow)
	if got := len([]rune(strings.Join(tLines, "\n"))); got > extGroupTimelineChars {
		t.Fatalf("timeline joined runes = %d (lines=%d), exceeded %d", got, len(tLines), extGroupTimelineChars)
	}
}

func TestExtReceiveRecallTombstoneBeforeOriginalDropsLateMessageAndTrigger(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	man := fakeManifest("fakew", "receive")
	man.Defaults.Conversations = ""
	r := &extRun{h: h, man: man}

	// An old recall can arrive after the entire local window has advanced.
	at := time.Now().UTC()
	conv := convID("fakew", "dm_race")
	for i := range inboxKeepMsgs + 1 {
		if _, err := putInboxMsg(h.store.db, InboxMsg{
			ID: fmt.Sprintf("new%d", i), Conv: conv, At: at.Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
	}

	// 1) Recall placeholder arrives first for the old message.
	recallPayload, err := json.Marshal(map[string]any{"message": map[string]any{
		"id": "93", "chat_id": "dm_race", "chat": "同事甲", "chat_kind": "dm",
		"owner": true, "updated": true, "text": "撤回了一条消息", "at": at.Add(-time.Hour),
		"view": map[string]any{"kind": "recalled", "nodes": []map[string]any{{"kind": "text", "text": "撤回了一条消息"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.handle(t.Context(), extproto.MChannelReceive, recallPayload); err != nil {
		t.Fatal(err)
	}

	// 2) Late original /ai message arrives afterward.
	origPayload, err := json.Marshal(map[string]any{"message": map[string]any{
		"id": "93", "chat_id": "dm_race", "chat": "同事甲", "chat_kind": "dm",
		"owner": true, "text": "/ai 迟到的撤回原文绝不能入库或触发",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.handle(t.Context(), extproto.MChannelReceive, origPayload); err != nil {
		t.Fatal(err)
	}

	if triggers := extTriggers(sp, "ext:fakew"); len(triggers) != 0 {
		t.Fatalf("late original after recall fired %d trigger(s): %+v", len(triggers), triggers)
	}
	msgs, err := h.store.readMsgs(convID("fakew", "dm_race"), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if strings.Contains(m.Text, "迟到的撤回原文") {
			t.Fatalf("late original leaked into ext_msgs: %+v", m)
		}
	}
}

func TestExtRequestLocalFallbackForTopicGroupRootEnforcesGroupTimelineBudget(t *testing.T) {
	for _, tc := range []struct {
		name  string
		topic string
	}{
		{name: "topic_equals_id", topic: "93"},
		{name: "topic_empty", topic: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, h, _ := newExtTestHub(t)
			man := fakeManifest("fakew", "receive")
			man.Defaults.Conversations = ""
			conv := InboxConv{ID: convID("fakew", "tg_fb"), Ext: "fakew", Chat: "tg_fb", Name: "话题讨论群", Kind: chatGroup, TopicGroup: true, On: true}
			reqAt := time.Date(2026, 12, 25, 16, 0, 0, 0, time.Local)
			// One message older than 24h plus 8 recent messages of ~220 runes each.
			if _, err := putInboxMsg(h.store.db, InboxMsg{
				ID: "old", Conv: conv.ID, At: reqAt.Add(-30 * time.Hour), SenderName: "甲", Text: "超过24小时的旧话题",
			}); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 8; i++ {
				if _, err := putInboxMsg(h.store.db, InboxMsg{
					ID: fmt.Sprintf("m%d", i), Conv: conv.ID, At: reqAt.Add(-time.Duration(10-i) * time.Minute),
					SenderName: "甲", Text: strings.Repeat("题", 220),
				}); err != nil {
					t.Fatal(err)
				}
			}
			topicGroup := true
			text, _, err := h.requestText(man, conv, incomingMsg{
				ID: "93", Chat: "tg_fb", ChatKind: chatGroup, TopicGroup: &topicGroup,
				Topic: tc.topic, RootID: "93", Owner: true, At: reqAt, Text: "/ai 梳理近况",
			}, "梳理近况")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(text, "超过24小时的旧话题") {
				t.Fatalf("local fallback leaked >24h message:\n%s", text)
			}
			_, timelinePart, found := strings.Cut(text, extGroupTimelineHeader)
			if !found {
				t.Fatalf("missing group timeline header in local fallback:\n%s", text)
			}
			lines := strings.Split(strings.TrimSpace(timelinePart), "\n")
			if len(lines) == 0 || len(lines) > extGroupTimelineMsgs {
				t.Fatalf("got %d timeline lines, want 1..%d", len(lines), extGroupTimelineMsgs)
			}
			if got := len([]rune(strings.TrimSuffix(timelinePart, "\n"))); got > extGroupTimelineChars {
				t.Fatalf("timeline runes = %d, exceeded %d", got, extGroupTimelineChars)
			}
		})
	}
}

func TestInboxIngestPersistsContextWindowFlags(t *testing.T) {
	now := time.Now()
	man := fakeManifest("fakew", "receive")
	man.Defaults.Conversations = ""

	makeSupplied := func(n int) []extproto.ContextMessage {
		out := make([]extproto.ContextMessage, 0, n)
		for i := 0; i < n; i++ {
			out = append(out, extproto.ContextMessage{
				ID:         fmt.Sprintf("sup_%d", i),
				SenderName: "同事甲",
				Text:       fmt.Sprintf("历史消息 %d", i),
				At:         now.Add(-time.Duration(n-i+1) * time.Minute).Format(time.RFC3339),
			})
		}
		return out
	}

	for _, tc := range []struct {
		name            string
		seedLocal       func(t *testing.T, h *extHost, convID string)
		supplied        []extproto.ContextMessage
		wantHasMore     bool
		wantUnavailable bool
	}{
		{
			name:        "supplied_exceeds_msg_budget",
			supplied:    makeSupplied(extContextMsgs + 2),
			wantHasMore: true,
		},
		{
			name: "local_exceeds_msg_budget",
			seedLocal: func(t *testing.T, h *extHost, cid string) {
				for i := 0; i < extContextMsgs+2; i++ {
					if _, err := putInboxMsg(h.store.db, InboxMsg{
						ID: fmt.Sprintf("loc_%d", i), Conv: cid,
						At:         now.Add(-time.Duration(extContextMsgs+3-i) * time.Minute),
						SenderName: "同事甲", Text: fmt.Sprintf("本地消息 %d", i),
					}); err != nil {
						t.Fatal(err)
					}
				}
			},
			wantHasMore: true,
		},
		{
			name: "local_older_than_24h_cutoff",
			seedLocal: func(t *testing.T, h *extHost, cid string) {
				for _, m := range []InboxMsg{
					{ID: "old_30h", Conv: cid, At: now.Add(-30 * time.Hour), SenderName: "同事甲", Text: "两天前的有效历史"},
					{ID: "recent_5m", Conv: cid, At: now.Add(-5 * time.Minute), SenderName: "同事甲", Text: "刚才的短消息"},
				} {
					if _, err := putInboxMsg(h.store.db, m); err != nil {
						t.Fatal(err)
					}
				}
			},
			wantHasMore: true,
		},
		{
			name:     "short_supplied_complete",
			supplied: makeSupplied(2),
		},
		{
			name: "short_local_complete_ignores_recalled_older",
			seedLocal: func(t *testing.T, h *extHost, cid string) {
				for _, m := range []InboxMsg{
					{ID: "old_recalled", Conv: cid, At: now.Add(-30 * time.Hour), SenderName: "同事甲", Text: "撤回了一条消息", View: &extproto.MessageView{Kind: "recalled"}},
					{ID: "recent_1", Conv: cid, At: now.Add(-5 * time.Minute), SenderName: "同事甲", Text: "第一条"},
					{ID: "recent_2", Conv: cid, At: now.Add(-2 * time.Minute), SenderName: "同事甲", Text: "第二条"},
				} {
					if _, err := putInboxMsg(h.store.db, m); err != nil {
						t.Fatal(err)
					}
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			chat := "chat-" + tc.name
			cid := convID(man.ID, chat)
			if tc.seedLocal != nil {
				tc.seedLocal(t, h, cid)
			}
			in := incomingMsg{
				ID:       "msg-" + tc.name,
				Chat:     chat,
				ChatKind: "dm",
				Owner:    true,
				Live:     true,
				At:       now,
				Text:     "/ai 检查上文状态",
				Context:  tc.supplied,
			}
			_, tr, err := h.fileIncoming(man, in)
			if err != nil || tr == nil {
				t.Fatalf("real fileIncoming failed: tr=%+v err=%v", tr, err)
			}
			if tr.ContextHasMore != tc.wantHasMore || tr.ContextUnavailable != tc.wantUnavailable {
				t.Fatalf("in-memory trigger flags = (%v, %v), want (%v, %v)",
					tr.ContextHasMore, tr.ContextUnavailable, tc.wantHasMore, tc.wantUnavailable)
			}

			raw, err := json.Marshal(tr)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(string(raw), `"context_has_more":true`); got != tc.wantHasMore {
				t.Fatalf("json context_has_more presence = %v, want %v; raw=%s", got, tc.wantHasMore, raw)
			}
			if got := strings.Contains(string(raw), `"context_unavailable":true`); got != tc.wantUnavailable {
				t.Fatalf("json context_unavailable presence = %v, want %v; raw=%s", got, tc.wantUnavailable, raw)
			}
			var decoded Trigger
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatal(err)
			}
			if decoded.ContextHasMore != tc.wantHasMore || decoded.ContextUnavailable != tc.wantUnavailable {
				t.Fatalf("json round-trip flags = (%v, %v), want (%v, %v)",
					decoded.ContextHasMore, decoded.ContextUnavailable, tc.wantHasMore, tc.wantUnavailable)
			}

			reloaded, err := triggerByID(sp.db, tr.ID)
			if err != nil || reloaded == nil {
				t.Fatalf("triggerByID(%s) = %+v, %v", tr.ID, reloaded, err)
			}
			if reloaded.ContextHasMore != tc.wantHasMore || reloaded.ContextUnavailable != tc.wantUnavailable {
				t.Fatalf("db persisted trigger flags = (%v, %v), want (%v, %v)",
					reloaded.ContextHasMore, reloaded.ContextUnavailable, tc.wantHasMore, tc.wantUnavailable)
			}

			prompt := sp.deliveryPrompt(routerName, "duomu", []*Trigger{reloaded}, larkDelivery{}, false, 120)
			wantHint := fmt.Sprintf("  （以上为近期上文；需查更早记录运行：`duomu context --re %s`）\n", reloaded.ID)
			if tc.wantHasMore {
				if strings.Count(prompt, wantHint) != 1 {
					t.Fatalf("expected 1 has_more hint in delivery prompt:\n%s", prompt)
				}
			} else if strings.Contains(prompt, "context --re") {
				t.Fatalf("unexpected context hint in complete-history delivery prompt:\n%s", prompt)
			}
		})
	}
}

func TestExtReceivePropagatesAdapterContextHasMoreAndUnavailable(t *testing.T) {
	now := time.Now()
	makeCtx := func(n int) []map[string]any {
		out := make([]map[string]any, 0, n)
		for i := 0; i < n; i++ {
			out = append(out, map[string]any{
				"id":          fmt.Sprintf("ad_%d", i),
				"sender_name": "同事甲",
				"text":        fmt.Sprintf("适配器历史 %d", i),
				"at":          now.Add(-time.Duration(n-i+1) * time.Minute).Format(time.RFC3339),
			})
		}
		return out
	}

	for _, tc := range []struct {
		name               string
		context            []map[string]any
		contextHasMore     bool
		contextUnavailable bool
		seedLocal          bool
		wantHasMore        bool
		wantUnavailable    bool
	}{
		{
			name:           "adapter_capped_10_items_with_has_more",
			context:        makeCtx(extContextMsgs),
			contextHasMore: true,
			wantHasMore:    true,
		},
		{
			name:               "adapter_unavailable_no_local_fallback",
			contextUnavailable: true,
			wantUnavailable:    true,
		},
		{
			name:               "adapter_unavailable_rescued_by_local_fallback",
			contextUnavailable: true,
			seedLocal:          true,
		},
		{
			name: "normal_empty_history",
		},
		{
			name:    "normal_short_complete_history",
			context: makeCtx(2),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			man := fakeManifest("fakew", "receive")
			man.Defaults.Conversations = ""
			chat := "ad_chat_" + tc.name
			if tc.seedLocal {
				if _, err := putInboxMsg(h.store.db, InboxMsg{
					ID: "loc_rescue", Conv: convID(man.ID, chat),
					At: now.Add(-2 * time.Minute), SenderName: "同事甲", Text: "本地兜底上文",
				}); err != nil {
					t.Fatal(err)
				}
			}
			msg := map[string]any{
				"id":        "req_" + tc.name,
				"chat_id":   chat,
				"chat":      "测试私聊",
				"chat_kind": "dm",
				"owner":     true,
				"at":        now.Format(time.RFC3339),
				"text":      "/ai 帮我核对上文",
			}
			if len(tc.context) > 0 {
				msg["context"] = tc.context
			}
			if tc.contextHasMore {
				msg["context_has_more"] = true
			}
			if tc.contextUnavailable {
				msg["context_unavailable"] = true
			}
			payload, err := json.Marshal(map[string]any{"message": msg})
			if err != nil {
				t.Fatal(err)
			}
			r := &extRun{h: h, man: man}
			if _, err := r.handle(t.Context(), extproto.MChannelReceive, payload); err != nil {
				t.Fatal(err)
			}
			triggers := extTriggers(sp, "ext:fakew")
			if len(triggers) != 1 {
				t.Fatalf("received %d triggers, want 1", len(triggers))
			}
			tr := triggers[0]
			if tr.ContextHasMore != tc.wantHasMore || tr.ContextUnavailable != tc.wantUnavailable {
				t.Fatalf("trigger flags = (%v, %v), want (%v, %v)",
					tr.ContextHasMore, tr.ContextUnavailable, tc.wantHasMore, tc.wantUnavailable)
			}
			reloaded, err := triggerByID(sp.db, tr.ID)
			if err != nil || reloaded == nil {
				t.Fatalf("triggerByID(%s) = %+v, %v", tr.ID, reloaded, err)
			}
			if reloaded.ContextHasMore != tc.wantHasMore || reloaded.ContextUnavailable != tc.wantUnavailable {
				t.Fatalf("reloaded flags = (%v, %v), want (%v, %v)",
					reloaded.ContextHasMore, reloaded.ContextUnavailable, tc.wantHasMore, tc.wantUnavailable)
			}
			if tc.seedLocal && !strings.Contains(reloaded.Text, "本地兜底上文") {
				t.Fatalf("local fallback rescue missing prior message:\n%s", reloaded.Text)
			}

			prompt := sp.deliveryPrompt(routerName, "duomu", []*Trigger{reloaded}, larkDelivery{}, false, 120)
			hasMoreLine := fmt.Sprintf("  （以上为近期上文；需查更早记录运行：`duomu context --re %s`）\n", reloaded.ID)
			unavailLine := fmt.Sprintf("  （未能自动拉取近期上文；可稍后运行：`duomu context --re %s`）\n", reloaded.ID)
			switch {
			case tc.wantHasMore:
				if strings.Count(prompt, hasMoreLine) != 1 || strings.Contains(prompt, "未能自动拉取近期上文") {
					t.Fatalf("expected 1 has_more hint line:\n%s", prompt)
				}
			case tc.wantUnavailable:
				if strings.Count(prompt, unavailLine) != 1 || strings.Contains(prompt, "以上为近期上文") {
					t.Fatalf("expected 1 unavailable hint line:\n%s", prompt)
				}
			default:
				if strings.Contains(prompt, "context --re") {
					t.Fatalf("expected 0 hint lines:\n%s", prompt)
				}
			}
		})
	}
}
