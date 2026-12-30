package duomu

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// echoBench drives an in-flight larkx send against live self-sent messages.
type echoBench struct {
	t  *testing.T
	sp *Super
	h  *extHost
}

func newEchoBench(t *testing.T, home string) *echoBench {
	t.Helper()
	sp, err := newSuper(nil, home)
	if err != nil {
		t.Fatal(err)
	}
	h := newExtHost(nil, sp, home)
	h.mu.Lock()
	h.runs[larkxID] = &extRun{h: h, man: h.cat[larkxID], proc: extProcState{State: extRunning}}
	h.mu.Unlock()
	return &echoBench{t, sp, h}
}

func (b *echoBench) close() {
	b.h.stopActionEchoTimers()
	_ = b.sp.db.Close()
}

// send starts one and returns what settles it: a receipt with an ID, or an error.
func (b *echoBench) send(ref, text string) func(mid string) {
	b.t.Helper()
	args := map[string]any{"chat": "group", "text": text}
	inFlight := b.h.beginActionSend(larkxID, "send_message", ref, args, "")
	if inFlight == nil {
		b.t.Fatal("the send was not registered")
	}
	return func(mid string) {
		var items []json.RawMessage
		var err error
		if mid == "" {
			err = errors.New("uncertain")
		} else {
			items = append(items, json.RawMessage(`{"message_id":"`+mid+`"}`))
		}
		b.h.finishActionSend(larkxID, "send_message", ref, args, "", inFlight, items, err)
	}
}

func (b *echoBench) receive(id, text string) {
	b.t.Helper()
	no, yes := false, true
	receiveLarkxMessage(b.t, b.h, extproto.Message{
		ChatID: "group", ChatKind: chatGroup, ID: id, Owner: &yes, Thread: "root_" + id, Text: text,
		At: time.Now().Format(time.RFC3339), OtherMention: &no, HumanSender: &yes,
	})
}

func (b *echoBench) triggered() []string {
	b.sp.mu.Lock()
	defer b.sp.mu.Unlock()
	refs := []string{}
	for _, tr := range b.sp.st.Triggers {
		refs = append(refs, tr.Ref)
	}
	return refs
}

func (b *echoBench) want(what string, refs ...string) {
	b.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !slices.Equal(b.triggered(), refs) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(30 * time.Millisecond) // nor any more after it
	if got := b.triggered(); !slices.Equal(got, refs) {
		b.t.Fatalf("%s: triggered %v, want %v", what, got, refs)
	}
}

const (
	echoSource   = "/ai **请核对预算**"
	echoRendered = "/ai 请核对预算"
)

func TestUnannouncedEchoWaitsForReceipt(t *testing.T) {
	t.Run("late notice", func(t *testing.T) {
		b := newEchoBench(t, t.TempDir())
		defer b.close()
		finish := b.send("a", echoSource)
		b.receive("900", echoRendered)
		b.h.recordActionSendingRendered(larkxID, "a", "group", echoRendered)
		b.receive("901", echoRendered)
		finish("900")
		b.want("late notice", "901")
	})
	t.Run("lost notice", func(t *testing.T) {
		b := newEchoBench(t, t.TempDir())
		defer b.close()
		finishA, finishB := b.send("a", echoSource), b.send("b", "/ai [表格](https://example.com/b)")
		b.receive("900", echoRendered)
		b.receive("910", "/ai [表格](https://example.com/b)")
		b.receive("901", echoRendered)
		finishB("910")
		finishA("900")
		b.receive("900", echoRendered) // pushed again
		b.want("lost notice", "901")
	})
}

func TestOwnMessagesWaitOnlyForPossibleEchoes(t *testing.T) {
	b := newEchoBench(t, t.TempDir())
	defer b.close()
	now := func(what string, refs ...string) {
		t.Helper()
		if got := b.triggered(); !slices.Equal(got, refs) { // no wait at all
			t.Fatalf("%s: triggered %v, want %v", what, got, refs)
		}
	}
	b.receive("1", "/ai 没有在途")
	now("nothing in flight", "1")

	finish := b.send("plain", "/ai 纯文字")
	b.receive("2", "/ai 另一件事")
	now("plain text in flight", "1", "2")
	finish("800")

	finish = b.send("markup", echoSource)
	b.receive("801", echoRendered)
	b.receive("3", "/ai 好的")
	now("other words, no notice yet", "1", "2", "3")
	b.h.recordActionSendingRendered(larkxID, "markup", "group", echoRendered)
	b.receive("4", "/ai 第四件事")
	now("markup already announced", "1", "2", "3", "4")
	finish("801")
	b.receive("5", "/ai 发完了")
	now("nothing in flight any more", "1", "2", "3", "4", "5")
}

func TestNoticeFreesNearlySameOwnMessages(t *testing.T) {
	b := newEchoBench(t, t.TempDir())
	defer b.close()
	finish := b.send("a", echoSource)
	b.receive("1", "/ai 请核对预算！")
	b.receive("2", "/ai 请核对，预算")
	b.h.recordActionSendingRendered(larkxID, "a", "group", echoRendered)
	b.want("the notice arrived, the receipt has not", "1", "2")
	finish("900")
	b.want("after the receipt", "1", "2")
}

func TestHeldOwnMessagesKeepOrderAndRunOnce(t *testing.T) {
	if actionEchoHoldTimeout > 5*time.Second {
		t.Fatalf("a held message may wait %v", actionEchoHoldTimeout)
	}
	b := newEchoBench(t, t.TempDir())
	defer b.close()
	b.h.actionHoldTimeout = 300 * time.Millisecond
	finish := b.send("a", echoSource)
	refs := []string{"5", "3", "9", "1", "7"}
	began := time.Now()
	for i := range 2 { // every one is pushed twice
		for _, ref := range refs {
			b.receive(ref, echoRendered)
		}
		if i == 0 && len(b.triggered()) != 0 {
			t.Fatalf("ran before the receipt: %v", b.triggered())
		}
	}
	b.want("the receipt never came", refs...)
	if took := time.Since(began); took > 2*time.Second {
		t.Fatalf("released after %v", took)
	}
	finish("")
	b.want("after the send failed", refs...)
}

// Typed by hand with the reply's own words: only the receipt can tell, so it
// runs late, after what followed, but it runs, and once.
func TestOwnMessageWithSameWordsRunsLateButOnce(t *testing.T) {
	b := newEchoBench(t, t.TempDir())
	defer b.close()
	finish := b.send("a", echoSource)
	b.receive("1", echoRendered)
	b.receive("2", "/ai 接着做")
	b.receive("900", echoRendered)
	b.want("before the receipt", "2")
	finish("900")
	b.receive("1", echoRendered) // pushed again
	b.want("after the receipt", "2", "1")
}

func TestRestartKeepsHeldOwnMessages(t *testing.T) {
	home := t.TempDir()
	b := newEchoBench(t, home)
	b.send("a", echoSource)
	refs := []string{"5", "3", "9"}
	for _, ref := range refs {
		b.receive(ref, echoRendered)
	}
	if got := b.triggered(); len(got) != 0 {
		t.Fatalf("not held: %v", got)
	}
	b.close()

	b = newEchoBench(t, home)
	defer b.close()
	b.want("after the restart", refs...)
	for _, ref := range refs {
		b.receive(ref, echoRendered)
	}
	b.want("pushed again", refs...)
}

func TestEditOfHeldOwnMessageIsKept(t *testing.T) {
	b := newEchoBench(t, t.TempDir())
	defer b.close()
	no, yes := false, true
	finish := b.send("a", echoSource)
	b.receive("1", "/ai 请核对，预算")
	receiveLarkxMessage(t, b.h, extproto.Message{
		ChatID: "group", ChatKind: chatGroup, ID: "1", Owner: &yes, Thread: "root_1", Text: "/ai 改过的",
		At: time.Now().Format(time.RFC3339), OtherMention: &no, HumanSender: &yes, Updated: true,
	})
	finish("900")
	b.want("after the receipt", "1")
	msgs := b.h.store.msgs(convID(larkxID, "group"), time.Time{})
	if len(msgs) != 1 || msgs[0].Text != "/ai 改过的" {
		t.Fatalf("the edit was lost: %+v", msgs)
	}
}

// What larkx's richtext.build and to_text make of each source, footer included.
func TestEchoWordsMatchRenderedMarkup(t *testing.T) {
	for _, tc := range [][2]string{
		{"# 标题\n\n正文 *斜* ~~删~~ __粗__", "标题\n \n正文 斜 删 粗"},
		{"/ai 看[表](https://example.com/a_b)", "/ai 看[表](https://example.com/a_b)"},
		{"/ai [https://example.com/b](https://example.com/b)", "/ai https://example.com/b"},
		{"/ai 看 https://example.com/a_b。", "/ai 看 https://example.com/a_b。"},
		{"- 一\n- [x] 二\n* [ ] 三\n  + 四\n1. 五", "• 一\n☑ 二\n☐ 三\n  • 四\n1. 五"},
		{"/ai `go test ./...` 好", "/ai `go test ./...` 好"},
		{"```go\nfmt.Println(a[0])\n```\n完", "```\nfmt.Println(a[0])\n```\n完"},
		{"~~~\nx\n~~~", "```\nx\n```"},
		{"> 引用 **粗**\n回复", "> 引用 粗\n回复"},
		{`/ai <at user_id="123">张三</at> 看下`, "/ai @张三 看下"},
		{`/ai <at user_id="123">张三</at> 看下`, "/ai @张三（出差） 看下"},
		{`/ai <at user_id="123">本人</at> 看下`, "/ai  看下"},
		{`<at user_id="123">A&amp;B</at>`, "@A&B"},
		{`    <at user_id="1">x</at>`, `<at user_id="1">x</at>`},
		{"/ai [OK] 收到[赞]", "/ai [表情] 收到[Like]"},
		{"前\n---\n后", "前\n────────\n后"},
		{"/ai ```code``` 后", "/ai `code` 后"},
		{"```x```\n后", "```\n后\n```"},
	} {
		words := echoWordsRE(tc[0] + "\n\nCodex 为你代答")
		if !words.MatchString(echoWords(tc[1] + "\n> Codex 为你代答")) {
			t.Errorf("%q does not match its rendering %q", tc[0], tc[1])
		}
		for _, other := range []string{"/ai 好的", "好的", tc[1] + " 再加一句"} {
			if words.MatchString(echoWords(other)) {
				t.Errorf("%q would hold %q", tc[0], other)
			}
		}
	}
}
