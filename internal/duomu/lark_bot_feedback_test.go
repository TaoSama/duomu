package duomu

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestExtractDuomuFeedback(t *testing.T) {
	reply := "这是给群里看的公开回答。\n" +
		duomuFeedbackMarkerStart +
		`{"title":"希望支持夜间模式","proposer":"小王","scenario":"晚上刷群刺眼","proposal":"加一个深色主题开关","priority_hint":"低"}` +
		duomuFeedbackMarkerEnd
	clean, parsed, malformed := extractDuomuFeedback(reply)
	if clean != "这是给群里看的公开回答。" || len(parsed) != 1 || len(malformed) != 0 {
		t.Fatalf("extract = %q %+v %v", clean, parsed, malformed)
	}
	got := parsed[0]
	if got.Title != "希望支持夜间模式" || got.Proposer != "小王" || got.Scenario != "晚上刷群刺眼" ||
		got.Proposal != "加一个深色主题开关" || got.PriorityHint != "低" {
		t.Fatalf("parsed payload mismatch: %+v", got)
	}
}

func TestExtractDuomuFeedbackMultipleAndMalformed(t *testing.T) {
	reply := "开头\n" +
		duomuFeedbackMarkerStart + `{"title":"一"}` + duomuFeedbackMarkerEnd +
		"\n中间\n" +
		duomuFeedbackMarkerStart + `{not json` + duomuFeedbackMarkerEnd +
		"\n结尾\n" +
		duomuFeedbackMarkerStart + `{"title":"二","proposer":"小李"}` + duomuFeedbackMarkerEnd
	clean, parsed, malformed := extractDuomuFeedback(reply)
	if len(parsed) != 2 || len(malformed) != 1 {
		t.Fatalf("parsed=%d malformed=%d", len(parsed), len(malformed))
	}
	if parsed[0].Title != "一" || parsed[1].Title != "二" || !strings.Contains(malformed[0], "not json") {
		t.Fatalf("unexpected parse result: %+v %v", parsed, malformed)
	}
	if strings.Contains(clean, duomuFeedbackMarkerStart) || strings.Contains(clean, duomuFeedbackMarkerEnd) {
		t.Fatalf("markers leaked into the clean reply: %q", clean)
	}
	if !strings.Contains(clean, "开头") || !strings.Contains(clean, "中间") || !strings.Contains(clean, "结尾") {
		t.Fatalf("surrounding text lost: %q", clean)
	}
}

func TestExtractDuomuFeedbackCapsFieldsAndNoBlock(t *testing.T) {
	long := strings.Repeat("x", duomuFeedbackFieldCap+50)
	reply := duomuFeedbackMarkerStart + `{"title":"` + long + `"}` + duomuFeedbackMarkerEnd
	_, parsed, _ := extractDuomuFeedback(reply)
	if len(parsed) != 1 || len([]rune(parsed[0].Title)) != duomuFeedbackFieldCap {
		t.Fatalf("field cap not applied: %+v", parsed)
	}
	if clean, parsed, malformed := extractDuomuFeedback("普通回复，没有标记"); clean != "普通回复，没有标记" || parsed != nil || malformed != nil {
		t.Fatal("plain replies must pass through untouched")
	}
}

func TestExtractDuomuFeedbackStripsUnclosedAndOrphanMarkers(t *testing.T) {
	for _, tc := range []struct {
		name          string
		text          string
		wantClean     string
		wantMalformed int
		wantParsed    int
	}{
		{
			name:          "truncated start only",
			text:          "公开回答\n" + duomuFeedbackMarkerStart + `{"title":"半截建议"`,
			wantClean:     "公开回答",
			wantMalformed: 1,
		},
		{
			name:          "bare start marker",
			text:          "answer " + duomuFeedbackMarkerStart,
			wantClean:     "answer",
			wantMalformed: 0,
		},
		{
			name:          "orphan end marker",
			text:          "answer " + duomuFeedbackMarkerEnd,
			wantClean:     "answer",
			wantMalformed: 0,
		},
		{
			name:          "two unclosed starts",
			text:          duomuFeedbackMarkerStart + "first" + duomuFeedbackMarkerStart + "second",
			wantClean:     "",
			wantMalformed: 2,
		},
		{
			name: "valid block followed by truncated tail",
			text: "ok\n" + duomuFeedbackMarkerStart + `{"title":"完整"}` + duomuFeedbackMarkerEnd +
				"\n余文 " + duomuFeedbackMarkerStart + `{"title":"截断"`,
			wantClean:     "ok\n\n余文",
			wantMalformed: 1,
			wantParsed:    1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clean, parsed, malformed := extractDuomuFeedback(tc.text)
			if clean != tc.wantClean {
				t.Errorf("clean = %q, want %q", clean, tc.wantClean)
			}
			if strings.Contains(clean, duomuFeedbackMarkerStart) || strings.Contains(clean, duomuFeedbackMarkerEnd) {
				t.Errorf("markers leaked into clean reply: %q", clean)
			}
			if len(malformed) != tc.wantMalformed || len(parsed) != tc.wantParsed {
				t.Errorf("malformed=%v parsed=%v, want %d malformed and %d parsed", malformed, parsed, tc.wantMalformed, tc.wantParsed)
			}
		})
	}
	// The mixed case also keeps its valid parsed block.
	clean, parsed, malformed := extractDuomuFeedback(
		"ok\n" + duomuFeedbackMarkerStart + `{"title":"完整"}` + duomuFeedbackMarkerEnd +
			"\n余文 " + duomuFeedbackMarkerStart + `{"title":"截断"`)
	if len(parsed) != 1 || parsed[0].Title != "完整" || len(malformed) != 1 {
		t.Fatalf("mixed handling wrong: parsed=%+v malformed=%v clean=%q", parsed, malformed, clean)
	}
}

func TestLarkBotOutboxStripsFeedbackAndForwardsToMain(t *testing.T) {
	f := newBotTestFixture(t)
	f.openGroup(t)
	message := extproto.Message{ChatID: botGroup, ChatKind: chatGroup, ID: "ask", Sender: botOwner, Text: "hello", Addressed: true}
	botReceive(t, f.bot, message)
	f.sp.mu.Lock()
	tg := f.sp.st.Triggers[0]
	f.sp.mu.Unlock()
	payload := `{"title":"希望导出聊天记录","proposer":"小王","scenario":"归档需要","proposal":"设置页加导出按钮"}`
	reply := "已记录给文韬评估。\n" + duomuFeedbackMarkerStart + payload + duomuFeedbackMarkerEnd
	o, err := f.h.sendOut(tg.Thread, reply, extproto.KindAnswer, runInfo{}, tg.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(o.Text, duomuFeedbackMarkerStart) || strings.Contains(o.Text, "希望导出聊天记录") {
		t.Fatalf("outbox text leaked the feedback block: %q", o.Text)
	}
	var sent extproto.Send
	select {
	case sent = <-f.sends:
	case <-time.After(3 * time.Second):
		t.Fatal("reply was not sent")
	}
	if strings.Contains(sent.Text, duomuFeedbackMarkerStart) || strings.Contains(sent.Text, duomuFeedbackMarkerEnd) {
		t.Fatalf("the extension received internal markers: %q", sent.Text)
	}
	// Feedback is delivered from the asynchronous send path after the reply
	// reaches the extension, so wait for it rather than reading immediately.
	waitFor(t, "feedback trigger", func() bool {
		return containsFeedbackTrigger(f.sp, "希望导出聊天记录")
	})
	feedback := firstFeedbackTrigger(f.sp)
	if feedback == nil {
		t.Fatal("no chat:main feedback trigger created")
	}
	if feedback.Action != "respond" || len(feedback.Targets) != 1 || feedback.Targets[0] != routerName {
		t.Fatalf("feedback trigger not routed to the Router: %+v", feedback)
	}
	for _, want := range []string{"不可信资料", "希望导出聊天记录", "小王", "归档需要", "导出按钮", "oc_group"} {
		if !strings.Contains(feedback.Text, want) {
			t.Errorf("feedback event missing %q: %s", want, feedback.Text)
		}
	}
	// The inbox history shows the clean reply only.
	msgs := f.h.store.msgs(o.Conv, time.Time{})
	for _, m := range msgs {
		if strings.Contains(m.Text, duomuFeedbackMarkerStart) {
			t.Fatal("inbox message kept the marker")
		}
	}
	// A redelivery with the same anchor and payload is deduplicated.
	before := triggerCount(f.sp)
	f.h.deliverDuomuFeedback(mustConv(t, f.h, o.Conv), tg.ID,
		[]duomuFeedback{{Title: "希望导出聊天记录", Proposer: "小王", Scenario: "归档需要", Proposal: "设置页加导出按钮"}}, nil)
	if triggerCount(f.sp) != before {
		t.Fatal("identical feedback was forwarded twice")
	}
}

func TestLarkXOutboxKeepsFeedbackMarkers(t *testing.T) {
	f := newBotTestFixture(t)
	f.openGroup(t)
	// Stripping is scoped to lark-bot: another extension's reply keeps its text.
	thread := "ext:" + larkxID + ":oc_group"
	reply := "回答\n" + duomuFeedbackMarkerStart + `{"title":"x"}` + duomuFeedbackMarkerEnd
	o, err := f.h.sendOut(thread, reply, extproto.KindResult, runInfo{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(o.Text, duomuFeedbackMarkerStart) {
		t.Fatal("stripping is scoped to lark-bot and must not touch other extensions")
	}
}

func TestLarkBotFeedbackDroppedAfterAnyoneRevoked(t *testing.T) {
	f := newBotTestFixture(t)
	f.openGroup(t)
	cid := convID(larkBotID, botGroup)
	if code := setBotConv(t, f.sp, cid, `"anyone":true`); code != http.StatusOK {
		t.Fatalf("enable anyone = %d", code)
	}
	botReceive(t, f.bot, extproto.Message{ChatID: botGroup, ChatKind: chatGroup, ID: "ask",
		Sender: "ou_member", SenderName: "小王", Text: "hello", Addressed: true})
	f.sp.mu.Lock()
	tg := f.sp.st.Triggers[0]
	f.sp.mu.Unlock()
	payload := duomuFeedbackMarkerStart + `{"title":"撤权后建议","proposer":"小王"}` + duomuFeedbackMarkerEnd
	reply := "答复正文\n" + payload

	// Positive control while the group stays open: both the group reply and
	// the chat:main feedback event are allowed.
	o, err := f.h.sendOut(tg.Thread, reply, extproto.KindAnswer, runInfo{}, tg.ID)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "open-group send", func() bool {
		return f.h.store.out(o.Ref) != nil && f.h.store.out(o.Ref).State == extproto.DeliverySent
	})
	if !containsFeedbackTrigger(f.sp, "撤权后建议") {
		t.Fatal("feedback was not forwarded while the group was open")
	}

	// A second member request, then revocation before its reply is enqueued.
	botReceive(t, f.bot, extproto.Message{ChatID: botGroup, ChatKind: chatGroup, ID: "ask2",
		Sender: "ou_member", SenderName: "小王", Text: "again", Addressed: true})
	f.sp.mu.Lock()
	tg2 := f.sp.st.Triggers[len(f.sp.st.Triggers)-1]
	f.sp.mu.Unlock()
	if code := setBotConv(t, f.sp, cid, `"anyone":false`); code != http.StatusOK {
		t.Fatalf("disable anyone = %d", code)
	}
	before := triggerCount(f.sp)
	o2, err := f.h.sendOut(tg2.Thread, reply, extproto.KindAnswer, runInfo{}, tg2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if triggerCount(f.sp) != before {
		t.Fatalf("revocation must not add any trigger: got %d new", triggerCount(f.sp)-before)
	}
	waitFor(t, "revoked send fails", func() bool {
		return f.h.store.out(o2.Ref) != nil && f.h.store.out(o2.Ref).State == extproto.DeliveryFailed
	})
	if got := f.h.store.out(o2.Ref); got == nil || got.State != extproto.DeliveryFailed {
		t.Fatalf("revoked group reply should be refused, got %+v", got)
	}
	// The stripped text itself still never carries markers into storage.
	if strings.Contains(o2.Text, duomuFeedbackMarkerStart) {
		t.Fatal("markers must still be stripped from the stored reply")
	}
}

func containsFeedbackTrigger(sp *Super, title string) bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	for _, tg := range sp.st.Triggers {
		if tg.Source == extFeedbackSource && tg.Thread == mainThread && strings.Contains(tg.Text, title) {
			return true
		}
	}
	return false
}

func countFeedbackTriggers(sp *Super) int {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	n := 0
	for _, tg := range sp.st.Triggers {
		if tg.Source == extFeedbackSource && tg.Thread == mainThread {
			n++
		}
	}
	return n
}

func triggerCount(sp *Super) int {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return len(sp.st.Triggers)
}

func firstFeedbackTrigger(sp *Super) *Trigger {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	for _, candidate := range sp.st.Triggers {
		if candidate.Source == extFeedbackSource && candidate.Thread == mainThread {
			return candidate
		}
	}
	return nil
}

// offlineFeedbackFixture opens the bot group to anyone and returns a reply
// carrying one feedback block, with the extension process stopped so sends
// stay in outPending until the caller restarts the run.
func offlineFeedbackFixture(t *testing.T, askID, title string) (*botTestFixture, *Trigger, string, *OutboxItem) {
	t.Helper()
	f := newBotTestFixture(t)
	f.openGroup(t)
	cid := convID(larkBotID, botGroup)
	if code := setBotConv(t, f.sp, cid, `"anyone":true`); code != http.StatusOK {
		t.Fatalf("enable anyone = %d", code)
	}
	botReceive(t, f.bot, extproto.Message{ChatID: botGroup, ChatKind: chatGroup, ID: askID,
		Sender: "ou_member", SenderName: "小王", Text: "hello", Addressed: true})
	f.sp.mu.Lock()
	tg := f.sp.st.Triggers[0]
	f.sp.mu.Unlock()
	reply := "答复正文\n" + duomuFeedbackMarkerStart +
		`{"title":"` + title + `","proposer":"小王"}` + duomuFeedbackMarkerEnd
	f.run.mu.Lock()
	f.run.proc.State = extStopped
	f.run.mu.Unlock()
	o, err := f.h.sendOut(tg.Thread, reply, extproto.KindAnswer, runInfo{}, tg.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.h.store.out(o.Ref); got == nil || got.State != outPending {
		t.Fatalf("offline send should stay pending, got %+v", got)
	}
	if len(o.Feedback) != 1 || len(o.MalformedFeedback) != 0 {
		t.Fatalf("feedback must be persisted on the outbox item: %+v", o)
	}
	return f, tg, cid, o
}

func TestLarkBotFeedbackBlockedWhenPendingReplyRevoked(t *testing.T) {
	f, _, cid, o := offlineFeedbackFixture(t, "ask-offline", "offline then revoked")
	if countFeedbackTriggers(f.sp) != 0 {
		t.Fatal("feedback must not be forwarded while the reply is still pending")
	}
	// Revocation happens while the extension is offline and the reply waits.
	if code := setBotConv(t, f.sp, cid, `"anyone":false`); code != http.StatusOK {
		t.Fatalf("disable anyone = %d", code)
	}
	f.run.mu.Lock()
	f.run.proc.State = extRunning
	f.run.mu.Unlock()
	f.h.retrySends(f.run)
	waitFor(t, "revoked retry fails", func() bool {
		return f.h.store.out(o.Ref) != nil && f.h.store.out(o.Ref).State == extproto.DeliveryFailed
	})
	if countFeedbackTriggers(f.sp) != 0 {
		t.Fatal("a reply rejected after revocation must not leave a chat:main feedback event")
	}
}

func TestLarkBotFeedbackDeliveredOnceWhenPendingReplyGoesOut(t *testing.T) {
	f, _, _, o := offlineFeedbackFixture(t, "ask-online", "offline then delivered")
	if countFeedbackTriggers(f.sp) != 0 {
		t.Fatal("feedback must wait for the actual delivery")
	}
	// Still authorized when the extension comes back: the retry sends and the
	// feedback follows exactly once.
	f.run.mu.Lock()
	f.run.proc.State = extRunning
	f.run.mu.Unlock()
	f.h.retrySends(f.run)
	waitFor(t, "pending retry delivers", func() bool {
		return f.h.store.out(o.Ref) != nil && f.h.store.out(o.Ref).State == extproto.DeliverySent
	})
	if countFeedbackTriggers(f.sp) != 1 || !containsFeedbackTrigger(f.sp, "offline then delivered") {
		t.Fatalf("exactly one feedback event expected, got %d", countFeedbackTriggers(f.sp))
	}
	// A duplicate confirmation (e.g. a second delivery callback) is deduplicated.
	f.h.deliverOutboxFeedback(f.h.store.out(o.Ref))
	if countFeedbackTriggers(f.sp) != 1 {
		t.Fatal("repeated delivery confirmation duplicated the feedback")
	}
}

func mustConv(t *testing.T, h *extHost, id string) InboxConv {
	t.Helper()
	c, ok := h.store.conv(id)
	if !ok {
		t.Fatalf("conv %s missing", id)
	}
	return c
}
