package duomu

import (
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestLarkBotRoutesByBinding(t *testing.T) {
	f := newBotTestFixture(t)
	primary := f.binding.Load()
	secondary := &extproto.ChannelBinding{ID: "app-2", Owner: "ou_second"}
	bots := []extproto.BotStatus{
		{ID: "default", State: extproto.StateOK, Binding: primary},
		{ID: "work", State: extproto.StateOK, Binding: secondary, Name: "工作机器人", AvatarURL: "https://sf1.feishucdn.com/bot.png"},
	}
	f.status.Store(&extproto.Status{State: extproto.StateOK, Binding: primary, Bots: bots})
	const chat = "app-2/oc_dm"
	botReceive(t, f.bot, extproto.Message{ChatID: botDM, ChatKind: "dm", ID: "first", Sender: primary.Owner})
	botReceive(t, f.bot, extproto.Message{ChatID: chat, ChatKind: "dm", ID: "second", Sender: secondary.Owner})

	c, ok := f.h.store.conv(convID(larkBotID, chat))
	if !ok || !c.Owner {
		t.Fatalf("second bot's owner conversation: %+v", c)
	}
	if got := f.h.displayConversation(c).Name; got != bots[1].Name {
		t.Errorf("conversation name = %q", got)
	}
	if f.h.convAvatarPath(c) == "" {
		t.Error("no proxy path for the bot profile image")
	}
	if got, ok := f.h.homeConv(t.Context(), larkBotID); !ok || got.Chat != botDM {
		t.Errorf("default push changed from the original bot: %+v", got)
	}
	out, err := f.h.sendInboxReply(c, "second bot test", false, runInfo{}, nil, "", "")
	if err != nil || out.State != extproto.DeliverySent {
		t.Fatalf("second bot send = %+v, %v", out, err)
	}
	select {
	case wire := <-f.sends:
		if wire.Chat != chat || wire.Ref != out.Ref {
			t.Errorf("wrong send route: %+v", wire)
		}
	case <-time.After(time.Second):
		t.Fatal("extension did not receive send")
	}

	f.status.Store(&extproto.Status{State: extproto.StateOK, Binding: primary, Bots: bots[:1]})
	out, err = f.h.sendInboxReply(c, "removed bot test", false, runInfo{}, nil, "", "")
	if err != nil || out.State != extproto.DeliveryFailed {
		t.Fatalf("removed bot send = %+v, %v", out, err)
	}
	select {
	case wire := <-f.sends:
		t.Fatalf("removed bot routed a send: %+v", wire)
	default:
	}

	f.status.Store(&extproto.Status{State: extproto.StateOK, Binding: secondary, Bots: bots[1:]})
	if got, ok := f.h.homeConv(t.Context(), larkBotID); !ok || got.Chat != chat {
		t.Fatalf("removed default did not fall back to second bot: %+v", got)
	}

	loggedOut := extproto.BotStatus{ID: "default", State: extproto.StateNotSignedIn}
	f.status.Store(&extproto.Status{State: extproto.StateOK, Binding: secondary, Bots: []extproto.BotStatus{loggedOut, bots[1]}})
	if got, ok := f.h.homeConv(t.Context(), larkBotID); !ok || got.Chat != chat {
		t.Fatalf("logged-out default did not fall back to second bot: %+v", got)
	}
	recovering := extproto.BotStatus{ID: "default", State: extproto.StateNotSignedIn, Binding: primary}
	f.status.Store(&extproto.Status{State: extproto.StateOK, Binding: secondary, Bots: []extproto.BotStatus{recovering, bots[1]}})
	if got, ok := f.h.homeConv(t.Context(), larkBotID); ok {
		t.Fatalf("recovering default should wait rather than switch recipient: %+v", got)
	}
	f.status.Store(&extproto.Status{State: extproto.ErrNotReady, Bots: []extproto.BotStatus{loggedOut, bots[1]}})
	if got, ok := f.h.homeConv(t.Context(), larkBotID); ok {
		t.Fatalf("startup status should wait for the default binding: %+v", got)
	}
}

func TestLarkBotRecoveringBindingKeepsPending(t *testing.T) {
	f := newBotTestFixture(t)
	primary := f.binding.Load()
	secondary := &extproto.ChannelBinding{ID: "app-2", Owner: "ou_second"}
	const chat = "app-2/oc_dm"
	firstBot := extproto.BotStatus{ID: "default", State: extproto.StateOK, Binding: primary}
	secondBot := extproto.BotStatus{ID: "work", State: extproto.StateOK, Binding: secondary}
	f.status.Store(&extproto.Status{State: extproto.StateOK, Binding: primary, Bots: []extproto.BotStatus{firstBot, secondBot}})
	botReceive(t, f.bot, extproto.Message{ChatID: chat, ChatKind: "dm", ID: "request", Sender: secondary.Owner, Text: "hello"})
	triggers := extTriggers(f.sp, larkBotSource)
	if len(triggers) != 1 {
		t.Fatalf("bot triggers = %v", triggers)
	}
	c, ok := f.h.store.conv(convID(larkBotID, chat))
	if !ok {
		t.Fatal("second bot conversation missing")
	}
	for _, state := range []string{extproto.StateError, extproto.StateNotSignedIn} {
		t.Run(state, func(t *testing.T) {
			recovering := extproto.BotStatus{ID: "work", State: state, Binding: &extproto.ChannelBinding{ID: secondary.ID}}
			f.status.Store(&extproto.Status{State: extproto.StateOK, Binding: primary, Bots: []extproto.BotStatus{firstBot, recovering}})
			out, err := f.h.sendInboxReply(c, "wait for this bot", false, runInfo{}, nil, "", "")
			if err != nil || out == nil || out.State != outPending {
				t.Fatalf("recovering bot send = %+v, %v", out, err)
			}
			f.sp.mu.Lock()
			_, allowed := f.sp.larkBotDeliveryLocked(triggers[0])
			f.sp.mu.Unlock()
			if !allowed || f.h.larkBindingForThread(triggers[0].Thread) != nil {
				t.Fatal("recovering bot request must wait without losing authorization")
			}
			select {
			case wire := <-f.sends:
				t.Fatalf("recovering bot sent: %+v", wire)
			default:
			}
		})
	}
}
