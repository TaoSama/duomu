package duomu

import (
	"errors"
	"strings"
	"testing"

	"github.com/TaoSama/duomu/internal/extproto"
)

// An error's own words stay out of the chat and the prompt unless they are
// plain prose.
func TestOwnerConfirmTellsNoInternals(t *testing.T) {
	for _, tc := range []struct{ code, message, want string }{
		{extproto.ErrInternal, "backend at /srv/example: trace=demo", "结果不明，可能已经执行，不会自动重试，请到飞书核对。原因：没有得到明确结果"},
		{extproto.ErrInternal, "内部错误", "原因：没有得到明确结果"},
		{extproto.ErrUncertain, "发送时出错，可能已经发出：HTTPSConnectionPool(host='example.invalid')", "原因：没有得到明确结果"},
		{extproto.ErrUncertain, "没收到飞书的答复，可能已经发出", "原因：没收到飞书的答复，可能已经发出"},
		{extproto.ErrTimeout, "context deadline exceeded", "原因：等飞书答复超时"},
		{extproto.ErrCannotSend, "Traceback (most recent call last):\n  File \"/srv/a.py\"", "没有执行。原因：飞书没有接受"},
		{extproto.ErrCannotSend, "对方已离职", "没有执行。原因：对方已离职"},
		{extproto.ErrInvalidParams, "文件无法读取：/home/someone/report.pdf", "没有执行。原因：内容或参数不符合要求"},
		{extproto.ErrInvalidParams, "消息 7000000000000000012 无效", "没有执行。原因：内容或参数不符合要求"},
		{"forbidden", "token=t-example", "没有执行。原因：没有权限或已被拦下"},
		{"never_heard_of", "密钥", "原因：没有得到明确结果"},
	} {
		d := newDirectConfirm(t)
		d.fail["一"] = extproto.Errorf(tc.code, "%s", tc.message)
		d.asks("/ai 发给另一个群，然后收尾", sendElsewhere("一"))
		got := d.waitStatus(d.arrives("/ai 确认"), "queued")
		reply := d.waitReply()
		prompt := d.sp.deliveryPrompt("w", "duomu", []*Trigger{&got}, larkDelivery{}, false, 1)
		if !strings.Contains(reply, tc.want) || !strings.Contains(prompt, tc.want) {
			t.Errorf("%s %q: told %q", tc.code, tc.message, reply)
		}
		if !strings.Contains(tc.want, tc.message) && (strings.Contains(reply, tc.message) || strings.Contains(prompt, tc.message)) {
			t.Errorf("%s %q got out: %q", tc.code, tc.message, reply)
		}
	}
	if got := confirmReason(errors.New("dial unix /run/example.sock")); got != "没能执行" {
		t.Errorf("a plain error reads %q", got)
	}
}

func TestConfirmAnswerNamesWhatComesNext(t *testing.T) {
	for answer, goesOn := range map[string]bool{
		"准备好了":            false,
		"内容如下，请确认":        false,
		"确认后我会盯着他们的回复":    true,
		"明天十点再催他们交表":      true,
		"发出后还要更新文档，先请你确认": true,
	} {
		d := newDirectConfirm(t)
		asked := d.says(true, "/ai 发给另一个群")
		d.do(assistantFor(asked), "send_message", sendElsewhere("一").args)
		d.answers(asked, answer, runInfo{})
		if got := d.approves(); got.OwnerGoesOn != goesOn {
			t.Errorf("%q: goes on %v", answer, got.OwnerGoesOn)
		}
	}
}
