package duomu

import (
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// Whether what the owner says calls off what they already approved.
var stopWords = map[bool][]string{
	true: {
		"停", "停🙏", "停，我再看看", "停一下我看看", "暂停", "请停，我把人名写反了", "给我停，文件选错了", "立马停，附件里有手机号", "停住！我又选错了", "停停停我还要改个数",
		"别发", "先别，有个错字", "先别 发", "先别急着发", "不要急着发", "先别发给我爸，他现在在开会", "立马别发了", "别發給王老師，版本錯了", "别法了，我把金额填反了",
		"不要", "不要法给客户，价格不对", "麻烦不要把照片分享给其他人", "先不发了", "暂不处理", "不发了", "不用发了",
		"取消", "取消客户那条", "撤回刚才发的那条", "撤销", "作废", "算了", "算了，明天再说",
		"Stop!", "Stoppp! That's my personal email", "Stop sending the meeting notes", "cancel it please", "abort", "Don’t send it yet", "dont send", "no, don't",
		"Please don't send out that email", "Don't snd the report, wrong group", "do not send it",
		"名字写错了。先别发", "先别发，附件对吗？", "停，发错了", "发吧，不对，先别发", "stop, send it tomorrow", "特别急，先别发", "先别发好吗", "先别发，可以吗？", "don't send it ok?",
		"打住，写错了", "住手", "中止吧", "终止这次操作", "放弃吧", "收回刚才的确认", "不同意", "我反悔了", "撤掉", "撤了吧",
		"不准再转发给群主", "不许给他看", "不能给客户看", "不可以给他", "不想让他看到", "不让他们知道", "甭管了", "切勿外传", "不用通知他们了", "不必转给他", "不再给他推送",
		"never mind", "Please hold off for ten minutes", "pause it for now", "revoke it", "undo that", "halt", "scrap it", "withdraw it", "nvm", "forget it", "kill it",
		"scratch that", "hold that message", "call it off", "let's not send it", "never send it", "no need to send it", "no longer send it",
		// Not meant as one, but asking once more is cheaper than sending.
		"取消限制的方案发我看看", "别停", "不停", "如果报错就别发", "别的群也发一份", "取消明天的会", "时间不准", "don't stop",
	},
	false: {
		"等你结果", "等下看看", "等一下", "等等", "啊不对", "不错", "不急", "没问题", "不用回我", "我不确定",
		"停车场在哪", "停电了", "手机停机了", "停留多久", "特别感谢你帮我处理这件事", "特别期待你发完之后的反馈", "分别发给他们", "区别是什么", "差别不大", "个别问题", "级别够吗", "类别是什么", "性别不详", "识别结果发我", "告别信写好了",
		"别急", "先别急", "别担心", "别客气", "别忘了告诉我", "不要紧", "不要急", "不要担心", "不要忘了抄送",
		"wait", "no problem", "don't worry", "Don’t forget the attachment", "I don't mind", "nonstop work today", "the meeting was cancelled",
		"I can't wait for you to send it", "I didn't catch who sent the last email", "it won't take long",
		// Questions.
		"停？", "取消了吗", "要不要发？", "能不能先别发？", "撤回是什么意思❓", "did you stop?", "should I cancel it?",
		// Taken back.
		"算了，发吧", "算了发吧", "先别发，算了，还是发吧", "停一下，没事了，继续发", "never mind, send it", "stop, never mind, go ahead",
	},
}

// Only a command to stop calls off what is approved or already under way.
func TestOwnerConfirmStopWords(t *testing.T) {
	for _, trigger := range []string{"/ai ", ""} {
		name := "asked"
		if trigger == "" {
			name = "untriggered"
		}
		t.Run(name, func(t *testing.T) {
			f := newOwnerConfirmFixture(t)
			_, approved := f.confirming()
			approved.Approved = true
			for stops, words := range stopWords {
				for _, text := range words {
					f.setAsk(func(a *ConvAsk) {
						a.Confirms = []ownerConfirm{approved}
						a.ConfirmStates = []ownerConfirmState{{ID: "running", State: ownerConfirmStateClaimed, At: time.Now()}}
					})
					f.receives(true, trigger+text, nil)
					a := f.h.store.mustConv(t, "larkx:group").askOf("root_1")
					running, _ := findConfirmState(a.ConfirmStates, "running")
					if dropped := len(a.Confirms) == 0; dropped != stops || running.StopAt.IsZero() == stops {
						t.Errorf("%q: approved one dropped %v, running one stopped %v, want %v", text, dropped, !running.StopAt.IsZero(), stops)
					}
				}
			}
		})
	}
}

func (f *ownerConfirmFixture) setAsk(change func(*ConvAsk)) {
	f.t.Helper()
	if _, saved := f.h.store.update("larkx:group", func(c *InboxConv) { c.setAsk("root_1", change) }); !saved {
		f.t.Fatal("not saved")
	}
}

// What is not approved yet goes with anything else the owner says, as before.
func TestOwnerConfirmVagueWordsDropUnapproved(t *testing.T) {
	for _, text := range []string{"/ai 等你结果", "/ai 等下看看", "等一下", "/ai wait", "/ai 先别发"} {
		f := newOwnerConfirmFixture(t)
		f.confirming()
		f.receives(true, text, nil)
		if left := f.pending(); len(left) != 0 {
			t.Errorf("%q left %d waiting", text, len(left))
		}
	}
}

// Small talk while the approved call waits for Feishu, or is under way, does
// not keep it from going out.
func TestOwnerConfirmSmallTalkAfterApproving(t *testing.T) {
	t.Run("waiting", func(t *testing.T) {
		d := newDirectConfirm(t)
		d.asks("/ai 发给elsewhere群", sendElsewhere("一"))
		d.approves()
		d.receives(true, "等你结果", nil)
		d.h.resumeOwnerConfirms()
		if reply := d.waitReply(); !strings.Contains(reply, "已成功") || strings.Join(d.texts(), "") != "一" {
			t.Fatalf("told %q, sent %v", reply, d.texts())
		}
	})
	t.Run("under way", func(t *testing.T) {
		d := newDirectConfirm(t)
		d.asks("/ai 发给elsewhere群", sendElsewhere("一"))
		approved := d.approves()
		d.beforeRun = func() {
			d.receives(true, "等下看看", nil)
			d.refuses = extproto.Errorf(errNotConnected, "offline")
		}
		d.h.runOwnerConfirms(approved.Thread, approved.ID)
		d.refuses = nil
		d.h.run(larkxID).refreshStatus(t.Context())
		if reply := d.waitReply(); !strings.Contains(reply, "已成功") || strings.Join(d.texts(), "") != "一" {
			t.Fatalf("told %q, sent %v", reply, d.texts())
		}
	})
}
