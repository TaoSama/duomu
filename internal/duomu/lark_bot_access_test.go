package duomu

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// setConv posts an inbox conversation settings change through the real API.
func setBotConv(t *testing.T, sp *Super, id, fields string) int {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/inbox/conv", strings.NewReader(`{"id":"`+id+`",`+fields+`}`))
	sp.s.inboxSetConv(w, r)
	return w.Code
}

func TestLarkBotGroupAnyoneToggle(t *testing.T) {
	f := newBotTestFixture(t)
	f.openGroup(t)
	cid := convID(larkBotID, botGroup)
	c, _ := f.h.store.conv(cid)
	if c.Anyone {
		t.Fatal("the fixture starts with owner-only groups")
	}
	if code := setBotConv(t, f.sp, cid, `"anyone":true,"allow_dangerous":true`); code != http.StatusBadRequest {
		t.Fatalf("dangerous operations on a bot group = %d, want 400", code)
	}
	if code := setBotConv(t, f.sp, cid, `"anyone":true`); code != http.StatusOK {
		t.Fatalf("enable anyone = %d", code)
	}
	c, _ = f.h.store.conv(cid)
	if !c.Anyone || c.AllowDangerous {
		t.Fatalf("group access = anyone:%t dangerous:%t", c.Anyone, c.AllowDangerous)
	}
	epoch := c.LarkPublicEpoch
	if epoch == 0 {
		t.Fatal("opening anyone must rotate the public epoch")
	}
	if code := setBotConv(t, f.sp, cid, `"anyone":false`); code != http.StatusOK {
		t.Fatalf("disable anyone = %d", code)
	}
	c, _ = f.h.store.conv(cid)
	if c.Anyone || c.LarkPublicEpoch == epoch {
		t.Fatal("revoking anyone must reset the flag and rotate the epoch")
	}

	// Direct chats can never be opened to anyone.
	botReceive(t, f.bot, extproto.Message{ChatID: botDM, ChatKind: "dm", ID: "dm1", Sender: botOwner, Text: "hi"})
	dmID := convID(larkBotID, botDM)
	if code := setBotConv(t, f.sp, dmID, `"anyone":true`); code != http.StatusOK {
		t.Fatalf("dm settings = %d", code)
	}
	if dm, _ := f.h.store.conv(dmID); dm.Anyone {
		t.Fatal("a direct chat must stay owner-only")
	}
}

func TestLarkBotGroupMembersTriggerOnlyWhenAnyoneOpen(t *testing.T) {
	f := newBotTestFixture(t)
	f.openGroup(t)
	cid := convID(larkBotID, botGroup)

	memberMsg := func(id string) {
		botReceive(t, f.bot, extproto.Message{ChatID: botGroup, ChatKind: chatGroup, ID: id,
			Sender: "ou_member", SenderName: "小王", Text: "hello", Addressed: true})
	}
	memberMsg("closed-1")
	if len(f.sp.st.Triggers) != 0 {
		t.Fatal("members are rejected while the group is owner-only")
	}

	if code := setBotConv(t, f.sp, cid, `"anyone":true`); code != http.StatusOK {
		t.Fatalf("enable anyone = %d", code)
	}
	memberMsg("open-1")
	if len(f.sp.st.Triggers) != 1 {
		t.Fatal("an addressed member message must queue once the group is open")
	}
	tg := f.sp.st.Triggers[0]
	if tg.LarkRequest == nil || tg.LarkRequest.Actor != larkMember {
		t.Fatalf("member request actor = %+v", tg.LarkRequest)
	}
	d, ok := f.sp.larkDeliveryLocked(tg)
	if !ok || d.actor != larkMember || d.mode != larkRestricted {
		t.Fatalf("member delivery = %+v %t", d, ok)
	}

	// Unaddressed group messages never trigger, even for members.
	botReceive(t, f.bot, extproto.Message{ChatID: botGroup, ChatKind: chatGroup, ID: "open-2",
		Sender: "ou_member", Text: "ordinary chatter"})
	if len(f.sp.st.Triggers) != 1 {
		t.Fatal("a message without a bot mention must be ignored")
	}

	// Revoking access immediately invalidates the queued member request.
	if code := setBotConv(t, f.sp, cid, `"anyone":false`); code != http.StatusOK {
		t.Fatalf("disable anyone = %d", code)
	}
	if _, ok := f.sp.larkDeliveryLocked(tg); ok {
		t.Fatal("a member request stays deliverable after anyone was revoked")
	}
	memberMsg("closed-2")
	if len(f.sp.st.Triggers) != 1 {
		t.Fatal("new member messages are rejected again after revoking")
	}
}

func TestLarkBotOwnerStillWorksAndDMStaysOwnerOnly(t *testing.T) {
	f := newBotTestFixture(t)
	f.openGroup(t)
	setBinding := func(owner string) {
		f.binding.Store(&extproto.ChannelBinding{ID: "app-1", Owner: owner})
		f.run.mu.Lock()
		f.run.status = extproto.Status{State: extproto.StateOK, Binding: &extproto.ChannelBinding{ID: "app-1", Owner: owner}}
		f.run.mu.Unlock()
	}
	setBinding(botOwner)
	cid := convID(larkBotID, botGroup)
	if code := setBotConv(t, f.sp, cid, `"anyone":true`); code != http.StatusOK {
		t.Fatalf("enable anyone = %d", code)
	}
	botReceive(t, f.bot, extproto.Message{ChatID: botGroup, ChatKind: chatGroup, ID: "owner-1",
		Sender: botOwner, Text: "hello", Addressed: true})
	if len(f.sp.st.Triggers) != 1 {
		t.Fatal("the owner must keep working in an open group")
	}
	if d, ok := f.sp.larkDeliveryLocked(f.sp.st.Triggers[0]); !ok || d.actor != larkOwner || d.mode != larkOwner {
		t.Fatalf("owner group delivery = %+v %t", d, ok)
	}
	setBinding("ou_new_owner")
	if _, ok := f.sp.larkDeliveryLocked(f.sp.st.Triggers[0]); ok {
		t.Fatal("a group request from the previous binding owner regained owner mode")
	}
	setBinding(botOwner)

	// A stranger in the direct chat is rejected regardless of group settings.
	botReceive(t, f.bot, extproto.Message{ChatID: botDM, ChatKind: "dm", ID: "dm-stranger",
		Sender: "ou_stranger", Text: "hello"})
	for _, tg := range f.sp.st.Triggers {
		if tg.Thread == "ext:"+larkBotID+":"+botDM {
			t.Fatalf("a non-owner DM message was queued: %+v", tg)
		}
	}
}

func TestLarkBotMemberReplyRevokesWithAnyone(t *testing.T) {
	f := newBotTestFixture(t)
	f.openGroup(t)
	cid := convID(larkBotID, botGroup)
	if code := setBotConv(t, f.sp, cid, `"anyone":true`); code != http.StatusOK {
		t.Fatalf("enable anyone = %d", code)
	}
	botReceive(t, f.bot, extproto.Message{ChatID: botGroup, ChatKind: chatGroup, ID: "ask",
		Sender: "ou_member", SenderName: "小王", Text: "hello", Addressed: true})
	tg := f.sp.st.Triggers[0]
	o, err := f.h.sendOut(tg.Thread, "成员问题的答复", extproto.KindAnswer, runInfo{}, tg.ID)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-f.sends:
	case <-time.After(3 * time.Second):
		t.Fatal("member reply was not sent while anyone is open")
	}

	setBotConv(t, f.sp, cid, `"anyone":false`)
	// A queued retry after revocation must be refused by the current reply check.
	binding := extproto.ChannelBinding{ID: "app-1", Owner: botOwner}
	if f.h.currentLarkReply(o, binding) {
		t.Fatal("a member reply stayed sendable after anyone was revoked")
	}
}
