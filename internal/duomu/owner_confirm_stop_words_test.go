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
		"停", "停！", "停一下", "先停一下", "快停下来", "暂停", "先别发", "先别发了", "你先别发", "别发", "别发了", "不要发了", "先不要发", "先不发了", "不用发了",
		"取消", "取消吧", "取消发送", "取消刚才那条", "都取消", "撤回", "撤销", "作废", "算了", "算了吧", "算了，不要发了", "算了别发了", "等等，先别发", "不对，先别发",
		"先别发，等我改一下", "停，我再看看", "先别发，可以吗？", "先别发🙏", "不同意",
		"stop", "Stop!", "please stop", "stop it", "stop sending", "cancel", "Cancel that.", "cancel it please", "don't send", "Don’t send it yet", "do not send it",
		"don't send it, let me check", "wait, don't send it", "never mind", "hold off", "abort", "stop，先别发",
	},
	false: {
		"等你结果", "等下看看", "等一下", "等等", "等会儿告诉我结果", "我等着", "发完等他回复", "不错", "不急", "不客气", "别忘了告诉我", "别着急", "别停", "不要取消", "不用停",
		"不用回我", "没问题，不用再问了", "发完跟我说一声，别漏了", "停车场在哪", "取消明天的会", "撤回是什么意思", "取消了吗", "停？", "要是报错，取消", "他说先别发，你怎么看", "算了，发吧", "差不多了吧", "特别好",
		"我不确定", "对了，等级怎么算",
		"wait", "wait for the result", "I'll wait", "no problem", "no rush", "can't wait", "don't worry", "don't stop", "don't cancel it", "no need to wait",
		"stop by later", "cancel tomorrow's meeting", "did you stop?", "let me know when it's done, no hurry", "there is no error", "if it fails, cancel", "how do I cancel it",
	},
}

// Only a plain word to stop calls off what is approved or already under way.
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
