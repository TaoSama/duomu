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
		"停", "停！", "停🙏", "停，我再看看", "停 我再看看", "停一下我看看", "快停下来", "停停停", "马上停", "暂停", "不要", "先别，有个错字",
		"别发", "先不发了", "不用发了", "先别 发", "别现在发", "先别急着发", "别把它发给老板", "先不要给客户发", "不用通知他们了", "先别删", "先别send",
		"取消", "取消客户那条", "撤回刚才发的那条", "算了", "算了，明天再说", "不同意",
		"stop", "Stop!", "cancel it please", "Don’t send it yet", "wait, don't send it", "no, don't", "never mind", "hold off until I check", "let's not send it",
		// Neither whom it is about, nor why, nor what comes first matters.
		"先别发给我爸，他现在在开会", "立马别发了", "Please don't send out that email", "Stop sending the meeting notes", "don't send me that", "stop the meeting invite",
		"名字打错了，先别发", "名字写错了。先别发", "先别发，附件对吗？", "先别发，等我改完再发", "停，发错了", "发吧，不对，先别发", "stop, send it tomorrow",
		"先别发好吗", "先别发，可以吗？", "先别发行不行？", "don't send it ok?",
		"别把这份季度总结报告的草稿发出去", "先别急着转", "停掉", "先别改", "wait don't", "don't let the bot's reply go out",
		// Not meant as one, but asking once more is cheaper than sending.
		"取消限制的方案发我看看", "分别发给他们", "不要取消", "如果报错就别发", "老板说别发给客户", "取消明天的会", "don't stop",
	},
	false: {
		"等你结果", "等下看看", "等一下", "先等一下", "等等", "啊不对", "不错", "不急", "先别急", "不客气", "没问题", "不用回我", "别忘了告诉我", "别着急", "我不确定",
		"不要紧", "停车场在哪", "停电了", "发完跟我说一声，别漏了",
		"wait", "no problem", "no rush", "don't worry", "don't forget", "nonstop work today", "the meeting was cancelled",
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
