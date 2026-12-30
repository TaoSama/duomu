package duomu

import (
	"strings"
	"testing"

	"github.com/TaoSama/duomu/internal/extproto"
)

// batches files one approval after another while Feishu is away.
func (d *directConfirm) batches(texts ...string) []*Trigger {
	d.t.Helper()
	var out []*Trigger
	for _, text := range texts {
		d.asks("/ai 发给elsewhere群", sendElsewhere(text))
		out = append(out, d.approves())
	}
	return out
}

func (d *directConfirm) waitReplies(n int) string {
	d.t.Helper()
	var all []string
	waitFor(d.t, "every outcome told", func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		all = nil
		for _, r := range d.replies {
			all = append(all, r.Text)
		}
		return len(all) == n
	})
	return strings.Join(all, "\n")
}

func TestOwnerConfirmKeepsTheOrderOfApprovals(t *testing.T) {
	for range 5 {
		d := newDirectConfirm(t)
		d.batches("一", "二", "三", "四")
		for range 3 { // status reports overlap
			d.h.resumeOwnerConfirms()
		}
		d.waitReplies(4)
		if got := strings.Join(d.texts(), ""); got != "一二三四" {
			t.Fatalf("ran %q", got)
		}
	}
	// One that comes in later waits for those before it.
	d := newDirectConfirm(t)
	first := d.batches("一", "二")
	d.asks("/ai 发给elsewhere群", sendElsewhere("三"))
	d.arrives("/ai 确认")
	d.waitReplies(3)
	if got := strings.Join(d.texts(), ""); got != "一二三" {
		t.Fatalf("ran %q", got)
	}
	d.waitStatus(first[1].Ref, "delivered")
}

// Nothing the owner approved to follow an unclear call goes out, in its batch
// or the next ones. What they approve after hearing of it does.
func TestOwnerConfirmStopsAfterAnUnclearOne(t *testing.T) {
	d := newDirectConfirm(t)
	d.fail["一"] = extproto.Errorf(extproto.ErrTimeout, "no answer")
	d.batches("一", "二", "三")
	d.h.resumeOwnerConfirms()
	told := d.waitReplies(3)
	if got := strings.Join(d.texts(), ""); got != "一" || strings.Count(told, "没有执行。原因：前面的发消息（elsewhere群）“一”结果不明") != 2 ||
		strings.Count(told, "请先到飞书会话“elsewhere群”核对") != 2 || len(d.pending()) != 0 {
		t.Fatalf("ran %q, told %s", got, told)
	}
	d.asks("/ai 发给elsewhere群", sendElsewhere("四"))
	d.arrives("/ai 确认")
	if reply := d.waitReply(); !strings.Contains(reply, "已成功") {
		t.Fatalf("a new approval: told %q", reply)
	}
}

// Calls the assistant runs keep their place too, on either side.
func TestOwnerConfirmKeepsItsPlaceWithTheAssistant(t *testing.T) {
	edit := directCall{"edit_message", map[string]any{"chat": "elsewhere", "message_id": "m1", "text": "改后"}}
	d := newDirectConfirm(t)
	d.batches("一")
	d.asks("/ai 改一下那条", edit)
	second := d.says(true, "/ai 确认")
	if second.Status != triggerStatusHeld {
		t.Fatalf("the assistant would run it before what came first: %+v", second)
	}
	d.asks("/ai 发给elsewhere群", sendElsewhere("三"))
	third := d.approves()
	d.h.resumeOwnerConfirms()
	for _, later := range []*Trigger{second, third} {
		got := d.waitStatus(later.Ref, "queued")
		if prompt := d.sp.deliveryPrompt("w", "duomu", []*Trigger{&got}, larkDelivery{}, false, 1); strings.Count(prompt, confirmArg+"=") != 1 {
			t.Errorf("the assistant got\n%s", prompt)
		}
	}
	if got := strings.Join(d.texts(), ""); got != "一" {
		t.Fatalf("ran %q", got)
	}
}
