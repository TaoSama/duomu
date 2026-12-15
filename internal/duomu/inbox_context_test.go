package duomu

import (
	"encoding/json"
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
