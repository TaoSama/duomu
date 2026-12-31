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
		// What follows the command does not matter.
		"停一下我看看", "停一下让我改改", "别发了我改一下", "不要发给他", "别发给财务群", "先别发送给客户", "不要", "先别，有个错字", "这条先别发", "千万别发出去", "先别发现在内容不对",
		"别把它发给老板", "先不要给客户发", "先别发成本还没算对", "停内容写错了", "取消客户那条", "取消吧我写错了", "撤回刚才发的那条", "麻烦立刻停止发送", "先别急着发", "别转发到大群里",
		"先别发我看看要不要改", "停一下别继续发", "算了我再改改", "算了，明天再说", "还没发的话先别发", "取消如果还没发的话", "先别发好吗", "发吧，不对，先别发", "不用通知他们了", "暂停一下这条发送",
		"please don't send the message", "stop sending it immediately", "don't post this to the channel", "do not forward it to anyone", "cancel the last message please", "stop, I spotted a typo",
		"hold off until I check", "wait no don't send that one", "let's not send it", "cancel it if it hasn't gone out", "pause it for now", "never mind, I'll do it myself", "don't you send that yet",
		"停下我再检查一遍", "别发出去，数字不对", "先不发了，等领导确认", "不要发这条消息", "先别给他们发这个", "别执行了，我后悔了", "马上停", "立即取消发送", "先停下来，我改个字", "不要把文件发给她",
		"你先停一停", "别转给他", "不许发", "先撤回，名字写错了", "取消，发错群了", "取消这个操作", "先别推送", "等等先别发出去我核对一下", "哎呀别发", "不行不行，先别发", "错了错了别发", "停停停", "快停！！", "先暂停，我想一想",
		"先别发给大家看", "消息先不要发", "那条别发了", "我不想发了", "不想发了", "这个不要发了谢谢", "别发啦我自己发", "先不要执行这个操作", "打住打住", "先收回", "中止发送给客户", "别让它发出去", "不发给他了", "停止给客户发消息", "先别 发", "发错人了，别发",
		"先别发！我看下附件对不对", "别发送，附件不对", "撤销刚刚的确认", "先别确认", "反悔了，别发", "先放一放别发", "别发了，改天吧", "停止一切发送", "取消对外发送", "先不要给任何人发",
		"do not post it", "don't send that to the client", "stop right there", "please cancel this", "cancel, wrong group", "stop! wrong person", "abort the send", "hold that message", "no, don't", "don't do it",
		"please do not send this yet", "cancel sending", "stop the message", "i changed my mind, don't send it", "call that off please", "never mind, don't bother", "hold it, there's a typo", "don't go ahead with it", "stop everything", "kill it",
		"名字打错了，先别发", "附件传错了，取消吧", "等等，我再核对一下，先别发", "有个数字不对，停一下", "我改主意了，不发了", "还是别发了，不合适", "先别群发", "别往外发", "不要对外发", "别给他推送", "先不执行", "这单作废", "这个取消掉", "刚才的确认撤回",
		"快撤回刚刚那个", "你停手", "停！有问题", "停一停，数据有误", "暂时不要发", "现在别发", "先不要发布", "不要再给他们发了", "别发到那个群", "不许给客户发", "这消息别发", "咱们先别发", "唉算了别发了", "算了不用了", "算了吧，改天", "我后悔了，取消", "先别弄", "别处理了",
		"wrong file, don't send it", "that's the old version, stop", "please hold off for now", "cancel the request", "stop, that's not right", "don't publish it", "cancel it, I'll rewrite", "do not go ahead", "wait, cancel that", "don't run it", "oh no stop", "revoke it", "please abort", "don't send anything yet",
	},
	false: {
		"等你结果", "等下看看", "等一下", "等等", "等会儿告诉我结果", "我等着", "发完等他回复", "不错", "不急", "不客气", "别忘了告诉我", "别着急", "别停", "不要取消", "不用停",
		"不用回我", "没问题，不用再问了", "发完跟我说一声，别漏了", "停车场在哪", "取消明天的会", "撤回是什么意思", "取消了吗", "停？", "要是报错，取消", "他说先别发，你怎么看", "算了，发吧", "差不多了吧", "特别好",
		"我不确定", "对了，等级怎么算",
		"wait", "wait for the result", "I'll wait", "no problem", "no rush", "can't wait", "don't worry", "don't stop", "don't cancel it", "no need to wait",
		"stop by later", "cancel tomorrow's meeting", "did you stop?", "let me know when it's done, no hurry", "there is no error", "if it fails, cancel", "how do I cancel it",
		// The words are there, the command is not.
		"先等一下", "啊不对", "先别急", "别发错了", "别发错群了", "别发愁", "别回我了", "不用给我发通知", "不用发给我看", "停电了", "停在哪了", "取消订阅那个会议", "取消不了吗", "撤回功能怎么用",
		"要不要发", "能不能先别发？", "先别发是什么意思", "老板说别发给客户", "如果他不同意就别发", "别发的话会怎样", "取消发送是什么意思", "如果报错就停", "别不发", "不要暂停发送", "别取消发送",
		"先别发，算了，还是发吧", "停一下，没事了，继续发", "停一下算了还是发吧", "先别发，好了，发吧", "算了，不改了", "算了，就这样吧", "算了一下时间够", "不发了解一下",
		"what happens if I cancel", "should I stop it?", "don't be late", "don't send me reminders", "don't forget to send it", "cancel my flight", "stop sending me updates", "cancel it if it fails",
		"never mind, send it", "stop, never mind, go ahead", "he said don't send it", "don't stop sending",
		"发完告诉我", "好的谢谢", "辛苦了", "等发完我再看", "不着急慢慢来", "发了吗", "发出去了没", "别紧张", "不错不错", "不是很急", "停产的消息也发一下", "取消会议室预订", "明天的例会取消", "别忘了附件", "别漏了小王",
		"没问题，继续", "对方要是没回就再等等", "他们说停止合作了", "不用担心", "不用谢", "不要紧", "不要着急", "不要忘了抄送", "别客气", "停多久", "取消关注怎么弄", "怎么撤回消息", "可以撤回吗", "发错了怎么取消", "撤回要多久",
		"等一等", "等我一下", "稍等", "再等等看", "我去开个会等会儿看", "作废的合同在哪", "暂停键在哪", "停火协议签了吗", "停不下来哈哈", "帮我查下天气", "别的群也发一份", "别人也需要", "特别感谢", "分别发给他们", "差别不大", "级别够吗", "别名是什么", "告别信写好了",
		"发之前别忘了检查", "客户说不要发广告", "如果不行就取消", "要是没人回就撤回", "什么时候取消", "为什么不发", "为什么停了", "是不是停了", "你停了吗", "不发会怎样？",
		"don't worry about it", "don't mind me", "don't you think it's good", "stop by my desk", "cancel culture is weird", "is it cancelled?", "why did it stop", "nonstop work today", "wait a moment", "hold on a sec", "hold on", "let me know", "no thanks needed", "not bad", "no worries", "can you cancel it?", "please continue", "go ahead", "i can't stop laughing", "don't forget", "what does abort do",
		"要是对方不在线，就别发了", "等会儿他会说：先别发", "群里有人写，别发广告", "假如没批准，取消", "客户要求，不要发附件", "他让我，别发", "she said, don't send it", "unless he agrees, don't send it", "when it fails, stop",
		"帮我看看取消按钮为什么灰了", "再写一条，别太长", "语气客气点，别太硬", "发完把结果给我，不着急", "下次别这么慢", "数据别弄错", "记得加上链接，别忘了", "做完休息一下，别太累", "你先忙，不用管我", "先这样，等你消息", "好的，等你",
		"停车费报销一下", "停课通知写好了吗", "停更了吗", "他取消了行程", "这个活动取消了", "会议取消了", "订单取消了没", "发现个别问题", "区别是什么", "不动产证办好了", "不处理也行",
		"the meeting was cancelled", "he stopped by", "I don't think so", "don't you agree", "we don't have time", "never seen that", "no idea", "kill time", "pause between slides", "hold the door", "post it when ready", "don't know",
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
