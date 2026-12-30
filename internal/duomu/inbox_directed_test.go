package duomu

import (
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func directedTestMention(t *testing.T, text, target, token string) extproto.MessageMention {
	t.Helper()
	i := strings.Index(text, token)
	if i < 0 {
		t.Fatalf("mention token %q is not in %q", token, text)
	}
	return extproto.MessageMention{Target: target, Start: len([]rune(text[:i])), End: len([]rune(text[:i+len(token)]))}
}

func directedMentionToken(target string) string {
	switch target {
	case mentionTargetOther:
		return "@同事"
	case mentionTargetAll:
		return "@所有人"
	default:
		return "@我"
	}
}

func TestDirectedTriggerMentionRequest(t *testing.T) {
	for _, tc := range []struct {
		name, text, request string
		mention             bool
		target              string
		triggered, byOther  bool
	}{
		{name: "mention first touching", text: "@我/ai 问题", request: "问题", mention: true, triggered: true},
		{name: "mention first spaces", text: "@我   /ai   问题", request: "问题", mention: true, triggered: true},
		{name: "mention first wide space", text: "@我　/ai　问题", request: "问题", mention: true, triggered: true},
		{name: "mention first tab newline", text: "@我\t/ai\n问题", request: "问题", mention: true, triggered: true},
		{name: "mention first colons", text: "@我：/ai 问题", request: "问题", mention: true, triggered: true},
		{name: "trigger first touching", text: "/ai@我 问题", request: "问题", mention: true, triggered: true},
		{name: "trigger first spaces", text: "/ai   @我 问题", request: "问题", mention: true, triggered: true},
		{name: "trigger first wide space", text: "/ai　@我　问题", request: "问题", mention: true, triggered: true},
		{name: "trigger first newline", text: "/ai\n@我 问题", request: "问题", mention: true, triggered: true},
		{name: "trigger first colon", text: "/ai：@我：问题", request: "问题", mention: true, triggered: true},
		{name: "other word mention first", text: "@我 /aiq 问题", request: "问题", mention: true, triggered: true, byOther: true},
		{name: "other word trigger first", text: "/aiq @我 问题", request: "问题", mention: true, triggered: true, byOther: true},
		{name: "leading image then mention", text: "[图片]@我 /aiq 这个赞是触发的自动跟赞规则吗", request: "这个赞是触发的自动跟赞规则吗", mention: true, triggered: true, byOther: true},
		{name: "leading media then trigger", text: "：[图片]：\n[视频] [图片]\n/aiq @我：问题 [图片]", request: "问题 [图片]", mention: true, triggered: true, byOther: true},
		{name: "leading image with main word", text: "[图片]@我 /ai 问题", request: "问题", mention: true, triggered: true},
		{name: "leading media before prose", text: "[图片] 随便说句 /aiq @我", mention: true},
		{name: "leading image mentioning someone else", text: "[图片]@同事 /aiq", mention: true, target: mentionTargetOther},
		{name: "leading image with typed mention", text: "[图片]@我 /aiq"},
		{name: "media after trigger separates mention", text: "[图片]/aiq [视频] @我", mention: true},
		{name: "media after mention separates trigger", text: "[图片]@我 [视频] /aiq", mention: true},
		{name: "leading image without request", text: "[图片] 哈哈"},
		{name: "empty request", text: "/ai @我", mention: true, triggered: true},
		{name: "case insensitive", text: "/AI @我 问题", request: "问题", mention: true, triggered: true},
		{name: "typed mention", text: "@我 /ai 问题"},
		{name: "everyone", text: "@所有人 /ai 问题", mention: true, target: mentionTargetAll},
		{name: "other person", text: "@同事 /ai 问题", mention: true, target: mentionTargetOther},
		{name: "mention in sentence", text: "/ai 帮我回复 @我", mention: true},
		{name: "extra text before mention", text: "/ai:补充 @我 问题", mention: true},
		{name: "unknown word", text: "/aide @我 问题", mention: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mentions []extproto.MessageMention
			if tc.mention {
				target := tc.target
				if target == "" {
					target = mentionTargetSelf
				}
				mentions = []extproto.MessageMention{directedTestMention(t, tc.text, target, directedMentionToken(target))}
			}
			request, triggered, byOther := directedMentionRequest(tc.text, mentions, "/ai", "/aiq")
			if triggered != tc.triggered || request != tc.request || byOther != tc.byOther {
				t.Fatalf("directedMentionRequest(%q) = %q, %t, %t; want %q, %t, %t", tc.text, request, triggered, byOther, tc.request, tc.triggered, tc.byOther)
			}
		})
	}
	// Direct guard against empty or equal other trigger words.
	m := []extproto.MessageMention{directedTestMention(t, "@我 /ai 问题", mentionTargetSelf, "@我")}
	for _, other := range []string{"", "/ai", "/AI", "/ai:sub"} {
		if req, ok, byOther := directedMentionRequest("@我 /ai 问题", m, "/ai", other); !ok || req != "问题" || byOther {
			t.Fatalf("directedMentionRequest(other=%q) = %q, %t, %t; want main-only match", other, req, ok, byOther)
		}
	}
}

func TestLarkDirectedRequestSettingsAndOwnerYield(t *testing.T) {
	for _, tc := range []struct {
		name, text, kind, request       string
		enabled, owner, mention, selfAt bool
		target                          string
		triggered                       bool
	}{
		{name: "legacy other main", text: "/ai 问题", kind: "dm", request: "问题", triggered: true},
		{name: "legacy group bare main", text: "/ai 问题", kind: chatGroup, request: "问题", triggered: true},
		{name: "legacy owner other mention", text: "/ai @同事 问题", kind: chatGroup, owner: true, mention: true, target: mentionTargetOther, request: "@同事 问题", triggered: true},
		{name: "owner main with leading image", text: "[图片] /ai 问题", kind: chatGroup, enabled: true, owner: true, request: "问题", triggered: true},
		{name: "legacy owner main with leading image", text: "[图片] /ai 问题", kind: "dm", owner: true, request: "问题", triggered: true},
		{name: "owner with leading image yields to immediate other", text: "[图片] /ai @同事 问题", kind: chatGroup, enabled: true, owner: true, mention: true, target: mentionTargetOther},
		{name: "dm with leading image", text: "[图片] /aiq", kind: "dm", enabled: true, triggered: true},
		{name: "dm with leading image before prose", text: "[图片] 随便说句 /aiq", kind: "dm", enabled: true},
		{name: "dm with leading image without request", text: "[图片] 哈哈", kind: "dm", enabled: true},
		{name: "leading colon without media", text: "：/ai 问题", kind: "dm", owner: true},
		{name: "owner main", text: "/ai 问题", kind: chatGroup, enabled: true, owner: true, request: "问题", triggered: true},
		{name: "owner self mention", text: "看看", kind: chatGroup, enabled: true, owner: true, selfAt: true, request: "看看", triggered: true},
		{name: "owner yields to immediate other", text: "/ai   @同事 问题", kind: chatGroup, enabled: true, owner: true, mention: true, target: mentionTargetOther},
		{name: "owner yields without space", text: "/ai@同事 问题", kind: chatGroup, enabled: true, owner: true, mention: true, target: mentionTargetOther},
		{name: "owner yields with newline", text: "/ai\n@同事 问题", kind: chatGroup, enabled: true, owner: true, mention: true, target: mentionTargetOther},
		{name: "owner keeps mention in sentence", text: "/ai 帮我回复 @同事", kind: chatGroup, enabled: true, owner: true, mention: true, target: mentionTargetOther, request: "帮我回复 @同事", triggered: true},
		{name: "owner keeps everyone mention", text: "/ai @所有人 问题", kind: chatGroup, enabled: true, owner: true, mention: true, target: mentionTargetAll, request: "@所有人 问题", triggered: true},
		{name: "dm other word", text: "/aiq 问题", kind: "dm", enabled: true, request: "问题", triggered: true},
		{name: "dm bare main", text: "/ai 问题", kind: "dm", enabled: true},
		{name: "group bare main", text: "/ai 问题", kind: chatGroup, enabled: true},
		{name: "group bare other", text: "/aiq 问题", kind: chatGroup, enabled: true},
		{name: "group directed main", text: "@我 /ai 问题", kind: chatGroup, enabled: true, mention: true, request: "问题", triggered: true},
		{name: "group directed other", text: "/aiq @我 问题", kind: chatGroup, enabled: true, mention: true, request: "问题", triggered: true},
		{name: "group typed mention", text: "@我 /ai 问题", kind: chatGroup, enabled: true},
		{name: "group everyone", text: "@所有人 /ai 问题", kind: chatGroup, enabled: true, mention: true, target: mentionTargetAll},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := incomingMsg{ChatKind: tc.kind, Text: tc.text, Owner: tc.owner, Mention: tc.selfAt}
			if tc.mention {
				target := tc.target
				if target == "" {
					target = mentionTargetSelf
				}
				in.Mentions = []extproto.MessageMention{directedTestMention(t, tc.text, target, directedMentionToken(target))}
			}
			set := Settings{ExtOtherTriggerEnabled: tc.enabled}
			request, triggered, _ := in.requestWithSettings(larkxID, set)
			if triggered != tc.triggered || request != tc.request {
				t.Fatalf("requestWithSettings(%q) = %q, %t; want %q, %t", tc.text, request, triggered, tc.request, tc.triggered)
			}
		})
	}
}

func TestLarkDirectedIncomingAuthorizationAndThreads(t *testing.T) {
	for _, tc := range []struct {
		name, text                                string
		on, anyone, directed, structured, coexist bool
		otherMention                              *bool
		want                                      int
	}{
		{name: "closed chat", text: "@我 /ai 问题", directed: true, structured: true},
		{name: "only me", text: "@我 /ai 问题", on: true, directed: true, structured: true},
		{name: "directed", text: "@我 /ai 问题", on: true, anyone: true, directed: true, structured: true, want: 1},
		{name: "legacy when off", text: "/ai 问题", on: true, anyone: true, want: 1},
		{name: "bare main blocked", text: "/ai 问题", on: true, anyone: true, directed: true},
		{name: "bare other blocked", text: "/aiq 问题", on: true, anyone: true, directed: true},
		{name: "typed mention blocked", text: "@我 /ai 问题", on: true, anyone: true, directed: true},
		{name: "bot coexistence yields", text: "@我 /ai 问题", on: true, anyone: true, directed: true, structured: true, coexist: true, otherMention: boolPtr(true)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			sp.st.Settings.ExtOtherTriggerEnabled = tc.directed
			m := fakeManifest(larkxID, "archive")
			seed := incomingMsg{Chat: "g", ChatName: "项目群", ChatKind: chatGroup, ID: "seed", Text: "背景", At: time.Now(), Live: true}
			if err := h.incoming(m, seed); err != nil {
				t.Fatal(err)
			}
			if _, _, err := h.store.changeConv(convID(larkxID, "g"), func(c *InboxConv) error {
				c.On, c.Anyone = tc.on, tc.anyone
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if tc.coexist {
				set := h.setting(larkBotID)
				set.Enabled = true
				putTestSetting(h, set)
			}
			in := incomingMsg{Chat: "g", ChatName: "项目群", ChatKind: chatGroup, ID: "m1", Sender: "ou_other", SenderName: "同事", Text: tc.text, Topic: "root", At: time.Now(), Live: true, OtherMention: tc.otherMention}
			if tc.structured {
				in.Mentions = []extproto.MessageMention{directedTestMention(t, tc.text, mentionTargetSelf, "@我")}
			}
			if err := h.incoming(m, in); err != nil {
				t.Fatal(err)
			}
			triggers := extTriggers(sp, larkSource)
			if len(triggers) != tc.want {
				t.Fatalf("got %d triggers, want %d", len(triggers), tc.want)
			}
			if tc.want == 0 {
				return
			}
			if !strings.HasSuffix(triggers[0].Thread, "#root") {
				t.Fatalf("directed request left its original topic: %+v", triggers[0])
			}
			if tc.directed && triggers[0].LarkText != "问题" {
				t.Fatalf("request text = %q", triggers[0].LarkText)
			}
			sp.mu.Lock()
			delivery, ok := sp.larkDeliveryLocked(triggers[0])
			sp.mu.Unlock()
			if tc.directed && (!ok || delivery.mode != larkRestricted) {
				t.Fatalf("other sender did not keep restricted delivery: %+v, %t", delivery, ok)
			}
		})
	}
}

func TestLarkDirectedTopicFollowupRequiresTrigger(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	sp.st.Settings.ExtOtherTriggerEnabled = true
	m := fakeManifest(larkxID, "archive")
	seed := incomingMsg{Chat: "g", ChatKind: chatGroup, ID: "seed", Text: "背景", At: time.Now(), Live: true}
	if err := h.incoming(m, seed); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.store.changeConv(convID(larkxID, "g"), func(c *InboxConv) error {
		c.On, c.Anyone = true, true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, in := range []incomingMsg{
		{Chat: "g", ChatKind: chatGroup, ID: "first", Sender: "ou_other", Text: "@我 /ai 第一问", Topic: "root", At: time.Now(), Live: true},
		{Chat: "g", ChatKind: chatGroup, ID: "plain", Sender: "ou_other", Text: "不带词的讨论", Topic: "root", At: time.Now(), Live: true},
		{Chat: "g", ChatKind: chatGroup, ID: "second", Sender: "ou_other", Text: "/aiq@我 追问", Topic: "root", At: time.Now(), Live: true},
	} {
		if strings.Contains(in.Text, "@我") {
			in.Mentions = []extproto.MessageMention{directedTestMention(t, in.Text, mentionTargetSelf, "@我")}
		}
		if err := h.incoming(m, in); err != nil {
			t.Fatal(err)
		}
	}
	triggers := extTriggers(sp, larkSource)
	if len(triggers) != 2 || triggers[0].Thread != triggers[1].Thread || triggers[0].LarkText != "第一问" || triggers[1].LarkText != "追问" {
		t.Fatalf("topic follow-up routing = %+v", triggers)
	}
}

func TestLarkDirectedOwnerAlwaysWorks(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	sp.st.Settings.ExtOtherTriggerEnabled = true
	m := fakeManifest(larkxID, "archive")
	for i, in := range []incomingMsg{
		{Chat: "g", ChatKind: chatGroup, ID: "main", Owner: true, Text: "/ai 问题", At: time.Now(), Live: true},
		{Chat: "d", ChatKind: "dm", ID: "mention", Owner: true, Mention: true, Text: "看看", At: time.Now(), Live: true},
	} {
		if err := h.incoming(m, in); err != nil {
			t.Fatalf("message %d: %v", i, err)
		}
	}
	if got := len(extTriggers(sp, larkSource)); got != 2 {
		t.Fatalf("owner triggers = %d, want 2", got)
	}
}

func TestLarkOtherWakeNoPermMatrixAndOutboxReply(t *testing.T) {
	cases := []struct {
		name             string
		kind             string
		text             string
		on, anyone       bool
		enabled          bool
		mainWord         string
		otherWord        string
		structured       bool
		coexist          bool
		human            *bool
		otherMention     *bool
		wantTriggered    bool
		wantOtherTrigger bool
		wantRequest      string
	}{
		// Group: closed (On=false, Anyone=false)
		{name: "group closed @me /aiq", kind: chatGroup, text: "@我 /aiq 问题", enabled: true, structured: true, wantTriggered: true, wantOtherTrigger: true, wantRequest: "问题"},
		{name: "group closed /aiq @me", kind: chatGroup, text: "/aiq @我 问题", enabled: true, structured: true, wantTriggered: true, wantOtherTrigger: true, wantRequest: "问题"},
		{name: "group closed /aiq:@me touching", kind: chatGroup, text: "/aiq：@我：问题", enabled: true, structured: true, wantTriggered: true, wantOtherTrigger: true, wantRequest: "问题"},
		{name: "group on-only @me /aiq", kind: chatGroup, text: "@我 /aiq 问题", on: true, enabled: true, structured: true, wantTriggered: true, wantOtherTrigger: true, wantRequest: "问题"},
		{name: "group closed bare /aiq blocked", kind: chatGroup, text: "/aiq 问题", enabled: true},
		{name: "group closed typed @me /aiq blocked", kind: chatGroup, text: "@我 /aiq 问题", enabled: true},
		{name: "group closed @me /ai blocked", kind: chatGroup, text: "@我 /ai 问题", enabled: true, structured: true},
		{name: "group closed /ai @me blocked", kind: chatGroup, text: "/ai @我 问题", enabled: true, structured: true},
		{name: "group on-only @me /ai blocked", kind: chatGroup, text: "@我 /ai 问题", on: true, enabled: true, structured: true},
		{name: "group closed @me /aiq bot coexist yields", kind: chatGroup, text: "@我 /aiq 问题", enabled: true, structured: true, coexist: true, otherMention: boolPtr(true)},
		{name: "group closed @me /aiq bot coexist", kind: chatGroup, text: "@我 /aiq 问题", enabled: true, structured: true, coexist: true, otherMention: boolPtr(false), human: boolPtr(true), wantTriggered: true, wantOtherTrigger: true, wantRequest: "问题"},
		{name: "group closed /aiq @me bot coexist", kind: chatGroup, text: "/aiq @我 问题", enabled: true, structured: true, coexist: true, otherMention: boolPtr(false), human: boolPtr(true), wantTriggered: true, wantOtherTrigger: true, wantRequest: "问题"},

		// Group: open (On=true, Anyone=true)
		{name: "group open @me /ai", kind: chatGroup, text: "@我 /ai 问题", on: true, anyone: true, enabled: true, structured: true, wantTriggered: true, wantRequest: "问题"},
		{name: "group open /ai @me", kind: chatGroup, text: "/ai @我 问题", on: true, anyone: true, enabled: true, structured: true, wantTriggered: true, wantRequest: "问题"},
		{name: "group open @me /aiq", kind: chatGroup, text: "@我 /aiq 问题", on: true, anyone: true, enabled: true, structured: true, wantTriggered: true, wantOtherTrigger: true, wantRequest: "问题"},
		{name: "group open /aiq @me", kind: chatGroup, text: "/aiq @我 问题", on: true, anyone: true, enabled: true, structured: true, wantTriggered: true, wantOtherTrigger: true, wantRequest: "问题"},

		// DM: closed (On=false, Anyone=false)
		{name: "dm closed /aiq", kind: "dm", text: "/aiq 私聊问题", enabled: true, wantTriggered: true, wantOtherTrigger: true, wantRequest: "私聊问题"},
		{name: "dm closed /ai blocked", kind: "dm", text: "/ai 私聊问题", enabled: true},
		{name: "dm open /ai blocked when directed on", kind: "dm", text: "/ai 私聊问题", on: true, anyone: true, enabled: true},
		{name: "dm open /ai allowed when directed off", kind: "dm", text: "/ai 私聊问题", on: true, anyone: true, enabled: false, wantTriggered: true, wantRequest: "私聊问题"},

		// Boundary guards: switch off, OtherTrigger == "", OtherTrigger == Trigger
		{name: "switch off group @me /aiq blocked", kind: chatGroup, text: "@我 /aiq 问题", enabled: false, structured: true},
		{name: "switch off dm /aiq blocked", kind: "dm", text: "/aiq 问题", enabled: false},
		{name: "other empty conflict with main /aiq group blocked", kind: chatGroup, text: "@我 /aiq 问题", enabled: true, mainWord: "/aiq", otherWord: "", structured: true},
		{name: "other empty conflict with main /aiq dm blocked", kind: "dm", text: "/aiq 问题", enabled: true, mainWord: "/aiq", otherWord: ""},
		{name: "other equals main group blocked", kind: chatGroup, text: "@我 /ai 问题", enabled: true, mainWord: "/ai", otherWord: "/ai", structured: true},
		{name: "other equals main case-insensitive group blocked", kind: chatGroup, text: "@我 /ai 问题", enabled: true, mainWord: "/ai", otherWord: "/AI", structured: true},
		{name: "other equals main dm blocked", kind: "dm", text: "/ai 问题", enabled: true, mainWord: "/ai", otherWord: "/ai"},
		{name: "other swallowed by main colon group blocked", kind: chatGroup, text: "@我 /ai:q 问题", enabled: true, mainWord: "/ai", otherWord: "/ai:q", structured: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sp, h, dir := newExtTestHub(t)
			m := fakeManifest(larkxID, "receive")
			m.Defaults.Conversations = "off"
			m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capLarkInbox)
			putTestManifest(h, m)
			t.Cleanup(func() {
				if _, err := h.configure(larkxID, func(s *ExtSetting) { s.Enabled = false }); err != nil {
					t.Error(err)
				}
			})
			login(t, startExt(t, h, larkxID))

			sp.mu.Lock()
			sp.st.Settings.ExtOtherTriggerEnabled = tc.enabled
			sp.st.Settings.ExtTrigger = tc.mainWord
			sp.st.Settings.ExtOtherTrigger = tc.otherWord
			sp.mu.Unlock()

			seed := incomingMsg{Chat: "chat1", ChatName: "会话", ChatKind: tc.kind, ID: "seed", Text: "背景", At: time.Now(), Live: true}
			if err := h.incoming(m, seed); err != nil {
				t.Fatal(err)
			}
			if tc.on || tc.anyone {
				if _, _, err := h.store.changeConv(convID(larkxID, "chat1"), func(c *InboxConv) error {
					c.On, c.Anyone = tc.on, tc.anyone
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.coexist {
				set := h.setting(larkBotID)
				set.Enabled = true
				putTestSetting(h, set)
			}

			in := incomingMsg{
				Chat: "chat1", ChatName: "会话", ChatKind: tc.kind, ID: "m1",
				Sender: "ou_other", SenderName: "同事", Text: tc.text, At: time.Now(), SentAt: time.Now(), Live: true,
				OtherMention: tc.otherMention, HumanSender: tc.human,
			}
			if tc.structured {
				in.Mentions = []extproto.MessageMention{directedTestMention(t, tc.text, mentionTargetSelf, "@我")}
			}
			if err := h.incoming(m, in); err != nil {
				t.Fatal(err)
			}
			triggers := extTriggers(sp, larkSource)
			if !tc.wantTriggered {
				if len(triggers) != 0 {
					t.Fatalf("got %d triggers, want 0: %+v", len(triggers), triggers)
				}
				return
			}
			if len(triggers) != 1 {
				t.Fatalf("got %d triggers, want 1", len(triggers))
			}
			tg := triggers[0]
			if tg.LarkText != tc.wantRequest {
				t.Fatalf("LarkText = %q, want %q", tg.LarkText, tc.wantRequest)
			}
			if tg.LarkRequest == nil || tg.LarkRequest.Actor != larkMember || tg.LarkRequest.Grant != 0 || tg.LarkRequest.OtherTrigger != tc.wantOtherTrigger {
				t.Fatalf("LarkRequest = %+v, want member/grant=0/other=%t", tg.LarkRequest, tc.wantOtherTrigger)
			}
			// Only an other-trigger request is ever looked up by who asked.
			if asker := tg.LarkRequest.Sender; (asker == in.Sender) != tc.wantOtherTrigger || asker != "" && asker != in.Sender {
				t.Fatalf("asker = %q", asker)
			}

			// Verify lark_guard keeps non-owner restricted mode and never escalates to owner.
			sp.mu.Lock()
			delivery, ok := sp.larkDeliveryLocked(tg)
			isOwner := sp.ownerLarkRequestLocked(tg)
			sp.mu.Unlock()
			if !ok || delivery.actor != larkMember || delivery.mode != larkRestricted || delivery.grant != 0 {
				t.Fatalf("larkDeliveryLocked = %+v, %t; want member/restricted/grant=0/true", delivery, ok)
			}
			if isOwner {
				t.Fatal("other sender must never satisfy ownerLarkRequestLocked")
			}
			var prompt strings.Builder
			delivery.writePrompt(&prompt, tg, routerName, "collie")
			if !strings.Contains(prompt.String(), "actor=member mode=restricted") ||
				!strings.Contains(prompt.String(), "This request is restricted") ||
				strings.Contains(prompt.String(), larkOwnerRequestRules) ||
				strings.Contains(prompt.String(), "Use their usual permissions") {
				t.Fatalf("prompt lost non-owner restriction: %q", prompt.String())
			}

			// Verify ext_outbox_send -> larkxReplyAllowed succeeds and delivers back to the chat.
			out, err := h.sendOut(tg.Thread, "回复正文", extproto.KindAnswer, runInfo{Agent: "Codex", Model: "Test"}, tg.ID)
			if err != nil {
				t.Fatalf("sendOut failed: %v", err)
			}
			waitFor(t, "outbox delivery", func() bool {
				cur := h.store.out(out.Ref)
				return cur != nil && cur.State != outPending
			})
			cur := h.store.out(out.Ref)
			if cur.State != extproto.DeliverySent {
				t.Fatalf("outbox state = %q (%q), want sent", cur.State, cur.Reason)
			}
			if sent := sentLines(dir, larkxID); len(sent) != 1 {
				t.Fatalf("extension received %d sends, want 1", len(sent))
			}

			// Disabling global switch revokes in-flight other-trigger delivery/reply when chat isn't public.
			if tc.wantOtherTrigger && !(tc.on && tc.anyone) {
				sp.mu.Lock()
				sp.st.Settings.ExtOtherTriggerEnabled = false
				_, okAfterDisable := sp.larkDeliveryLocked(tg)
				sp.mu.Unlock()
				if okAfterDisable {
					t.Fatal("disabling ExtOtherTriggerEnabled must revoke non-public other-trigger delivery")
				}
				allowed, err := h.larkxReplyAllowed(&OutboxItem{Trigger: tg.ID})
				if err != nil || allowed {
					t.Fatalf("larkxReplyAllowed after disable = %t, %v; want false, nil", allowed, err)
				}
			}
		})
	}
}

func TestLarkOtherWakeReusesOrdinaryWorkerLaunch(t *testing.T) {
	for _, tc := range []struct {
		name      string
		kind      string
		otherText string
		mention   bool
	}{
		{name: "group closed owner and other /aiq", kind: chatGroup, otherText: "@我 /aiq fast 受限请求", mention: true},
		{name: "dm closed owner and other /aiq", kind: "dm", otherText: "/aiq fast 受限请求"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			node := docTurnNode(t, sp, h)
			node.aliases["fast"] = "claude"
			sp.s.aliases.put("fixture-node", aliasReport{Aliases: []LauncherAlias{{Name: "fast", Kind: "claude"}}}, nil)

			m := fakeManifest(larkxID, "receive")
			m.Defaults.Handler = handlerAgent
			m.Defaults.Conversations = "off"
			m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capLarkInbox)
			h.mu.Lock()
			h.cat[larkxID] = m
			h.sets[larkxID] = ExtSetting{ID: larkxID, Machine: "fixture-node"}
			h.mu.Unlock()

			sp.mu.Lock()
			sp.st.Settings.ExtOtherTriggerEnabled = true
			sp.st.Settings.WorkerKind = "claude"
			sp.st.Settings.WorkerAlias = "fast"
			sp.mu.Unlock()

			route := func(tg *Trigger) *Worker {
				t.Helper()
				waitFor(t, "conversation worker routing", func() bool {
					sp.mu.Lock()
					defer sp.mu.Unlock()
					return sp.routeExtensionLocked(tg, node.liveMap(), nil, false)
				})
				sp.mu.Lock()
				defer sp.mu.Unlock()
				if len(tg.Targets) != 1 {
					t.Fatalf("targets = %v", tg.Targets)
				}
				return sp.st.Workers[tg.Targets[0]]
			}

			topic := ""
			var context []extproto.ContextMessage
			if tc.kind == chatGroup {
				topic = "77"
				context = []extproto.ContextMessage{
					{ID: "77", SenderName: "同事", Text: "公开根帖：权限轮换前后都应保留。"},
					{ID: "91", Owner: true, Text: longContextQuote()},
				}
			}
			assertContext := func(trig *Trigger) {
				t.Helper()
				if tc.kind == chatGroup && (!strings.Contains(trig.Text, "公开根帖：权限轮换前后都应保留。") || !strings.Contains(trig.Text, longContextQuote())) {
					t.Fatalf("permission rotation lost supplied public topic context: %q", trig.Text)
				}
			}

			// 1. Non-owner /aiq starts through the ordinary worker launch (keeps
			// default alias, bypass chain, and ordinary cwd; no ext-sandbox),
			// while still refusing alias override from message text and keeping
			// prompt-level restricted rules.
			otherMsg := incomingMsg{
				Chat: "closed-chat", ChatName: "未开权限会话", ChatKind: tc.kind,
				Topic: topic, Context: context,
				ID: "m1", Sender: "ou_other", SenderName: "同事",
				Text: tc.otherText, At: time.Now(), Live: true,
			}
			if tc.mention {
				otherMsg.Mentions = []extproto.MessageMention{directedTestMention(t, tc.otherText, mentionTargetSelf, "@我")}
			}
			c, first, err := h.fileIncoming(m, otherMsg)
			if err != nil || first == nil || c.On || c.Anyone {
				t.Fatalf("other ingest = %+v %+v %v", c, first, err)
			}
			assertContext(first)
			if first.Alias != "" || first.LarkText != "fast 受限请求" {
				t.Fatalf("other wake must not consume launcher alias: alias=%q text=%q", first.Alias, first.LarkText)
			}
			w := route(first)
			sp.mu.Lock()
			bypasses := sp.workerBypassesLocked(w)
			sp.mu.Unlock()
			if w.Restricted || w.RestrictedLaunch || w.AskPermissions || !bypasses || workerAlias(w) != "fast" {
				t.Fatalf("other /aiq worker did not reuse ordinary launch: %+v bypass=%t", w, bypasses)
			}
			if strings.Contains(w.Cwd, "ext-sandbox") {
				t.Fatalf("other /aiq worker unexpectedly used ext-sandbox cwd: %q", w.Cwd)
			}
			if line := node.lastTyped(); !strings.Contains(line, "--dangerously-skip-permissions") ||
				strings.Contains(line, "--permission-mode") || strings.Contains(line, "--disallowedTools") {
				t.Fatalf("unexpected launch line for ordinary larkx worker: %q", line)
			}
			d1, _, _, ok := sp.prepareDelivery(w.Name, w.PaneID, []*Trigger{first})
			if !ok || d1.actor != larkMember || d1.mode != larkRestricted || d1.grant != 0 {
				t.Fatalf("other prepareDelivery = %+v, %t", d1, ok)
			}
			sp.workerSettled(t.Context(), w, false)

			// 2. Owner /ai in the same conversation gets a session of its own.
			_, second, err := h.fileIncoming(m, incomingMsg{
				Chat: "closed-chat", ChatName: "未开权限会话", ChatKind: tc.kind,
				Topic: topic, Context: context,
				ID: "m2", Sender: "ou_owner", SenderName: "本人", Owner: true,
				Text: "/ai fast 本人请求", At: time.Now(), Live: true,
			})
			if err != nil || second == nil {
				t.Fatalf("owner ingest = %+v %v", second, err)
			}
			assertContext(second)
			own := route(second)
			if own == w || !own.OwnerSession || own.Session != "" || w.OwnerSession || w.Ended || w.BotAgentRetiring {
				t.Fatalf("owner turn must start beside the others' worker: got %+v, others %+v", own, w)
			}
			if _, _, _, ok := sp.prepareDelivery(own.Name, own.PaneID, []*Trigger{first}); ok {
				t.Fatal("the owner's session accepted someone else's request")
			}
			d2, _, _, ok := sp.prepareDelivery(own.Name, own.PaneID, []*Trigger{second})
			if !ok || d2.mode != larkOwner {
				t.Fatalf("owner prepareDelivery = %+v, %t", d2, ok)
			}
			sp.workerSettled(t.Context(), own, false)

			// 3. A pre-upgrade legacy restricted sandbox worker must be rejected
			// at both routing and submission boundaries and replaced cleanly.
			sp.mu.Lock()
			w.Restricted = true
			w.RestrictedLaunch = true
			w.Session = "legacy-restricted-session"
			sp.mu.Unlock()

			otherMsg2 := incomingMsg{
				Chat: "closed-chat", ChatName: "未开权限会话", ChatKind: tc.kind,
				Topic: topic, Context: context,
				ID: "m3", Sender: "ou_other", SenderName: "同事",
				Text: tc.otherText, At: time.Now(), Live: true,
			}
			if tc.mention {
				otherMsg2.Mentions = []extproto.MessageMention{directedTestMention(t, tc.otherText, mentionTargetSelf, "@我")}
			}
			_, third, err := h.fileIncoming(m, otherMsg2)
			if err != nil || third == nil {
				t.Fatalf("third ingest = %+v %v", third, err)
			}
			assertContext(third)
			third.Targets = []string{w.Name}
			if _, _, _, ok := sp.prepareDelivery(w.Name, w.PaneID, []*Trigger{third}); ok {
				t.Fatal("legacy restricted worker was accepted by prepareDelivery")
			}
			fresh := route(third)
			if fresh == w || fresh.Restricted || fresh.Session != "" || !w.BotAgentRetiring {
				t.Fatalf("legacy restricted worker was not replaced cleanly: fresh=%+v old=%+v", fresh, w)
			}
		})
	}
}
