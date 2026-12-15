package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	personalTestAccount = "feishu:test-account"
	personalTestChat    = "native-bot-dm"
)

func TestLarkBotPersonalVerifiedDM(t *testing.T) {
	f := newBotTestFixture(t)
	f.status.Store(&extproto.Status{State: extproto.StateOK, Bots: []extproto.BotStatus{
		{ID: "default", State: extproto.StateOK, Binding: f.binding.Load()},
	}})
	x := f.h.runs[larkxID]
	x.man.Contributes.Connector.Capabilities = append(x.man.Contributes.Connector.Capabilities, larkBotPersonalCap)
	x.status = extproto.Status{State: extproto.StateOK, AccountID: personalTestAccount}
	botReceive(t, f.bot, extproto.Message{ChatID: botDM, ChatKind: "dm", ID: "seed", Sender: botOwner})
	botReceive(t, f.account, extproto.Message{ChatID: personalTestChat, ChatKind: "dm", ChatTags: []string{"bot"}, ID: "native-seed"})
	send := func(personal bool, id string, want int) {
		t.Helper()
		rec := httptest.NewRecorder()
		body, err := json.Marshal(map[string]any{"id": id, "text": "hello **literal**", "personal": personal})
		if err != nil {
			t.Fatal(err)
		}
		f.sp.s.inboxReply(rec, httptest.NewRequest(http.MethodPost, "/api/inbox/reply", strings.NewReader(string(body))))
		if rec.Code != want {
			t.Fatalf("send: got %d %s, want %d", rec.Code, rec.Body, want)
		}
	}
	cid := convID(larkBotID, botDM)
	send(true, cid, http.StatusConflict)

	personal := func(action, conversation string, want int) larkBotPersonalView {
		t.Helper()
		rec := httptest.NewRecorder()
		body, err := json.Marshal(map[string]string{"bot_id": "default", "action": action, "conversation": conversation})
		if err != nil {
			t.Fatal(err)
		}
		f.sp.s.larkBotPersonal(rec, httptest.NewRequest(http.MethodPost, "/api/ext/lark-bot/personal", strings.NewReader(string(body))))
		if rec.Code != want {
			t.Fatalf("%s: got %d %s, want %d", action, rec.Code, rec.Body, want)
		}
		var view larkBotPersonalView
		if want == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
				t.Fatal(err)
			}
		}
		return view
	}
	view := personal("begin", convID(larkxID, personalTestChat), http.StatusOK)
	if view.Challenge == "" || len(view.Conversations) != 1 {
		t.Fatalf("begin proof: %+v", view)
	}
	personal("verify", "", http.StatusConflict)
	proof := extproto.Message{ChatID: botDM, ChatKind: "dm", Sender: botOwner, ID: "proof", Text: view.Challenge}
	botReceive(t, f.bot, proof)
	personal("verify", "", http.StatusConflict)
	f.personalCode.Store(&view.Challenge)
	linked := personal("verify", "", http.StatusOK)
	if !linked.Linked || !linked.Enabled || linked.Challenge != "" {
		t.Fatalf("proof did not create a link: %+v", linked)
	}
	botReceive(t, f.bot, proof)
	if len(f.sp.st.Triggers) != 0 {
		t.Fatal("verification message reached the scheduler")
	}
	f.openGroup(t)
	send(true, convID(larkBotID, botGroup), http.StatusConflict)
	send(true, cid, http.StatusOK)
	req := <-f.sends
	if req.Chat != personalTestChat || req.ExpectedAccount != x.status.AccountID || req.Text != "hello **literal**" || req.Footer != "" || req.Decision != nil {
		t.Fatalf("unexpected personal route: %+v", req)
	}
	// The two Feishu protocols can expose different IDs. The bot-side event owns the
	// visible incoming text and goes through the ordinary request path once.
	echo := extproto.Message{ChatID: botDM, ChatKind: "dm", Sender: botOwner, ID: "om_owner_echo", Text: req.Text}
	botReceive(t, f.bot, echo)
	botReceive(t, f.bot, echo)
	if got := extTriggers(f.sp, larkBotSource); len(got) != 1 || got[0].Ref != echo.ID {
		t.Fatalf("expected one bot request from the app event, got %+v", got)
	}
	send(false, cid, http.StatusOK)
	req = <-f.sends
	if req.Chat != botDM || req.ExpectedAccount != "" {
		t.Fatalf("unexpected bot route: %+v", req)
	}
	f.status.Store(&extproto.Status{State: extproto.StateOK, Bots: []extproto.BotStatus{
		{ID: "default", State: extproto.StateOK, Binding: f.binding.Load(), Detail: map[string]any{"connected": false}},
	}})
	c, ok := f.h.store.conv(cid)
	if !ok {
		t.Fatal("personal conversation missing")
	}
	if got := f.h.personalRoute(c); got == nil {
		t.Fatal("personal route missing before the disconnect is observed")
	}
	out := &OutboxItem{Ref: "personal-expiry", Conv: cid, State: outPending, At: time.Now(),
		Personal: &larkBotPersonalRoute{Account: personalTestAccount, Chat: personalTestChat, BotChat: botDM}}
	if err := f.h.store.putOut(out); err != nil {
		t.Fatal(err)
	}
	if f.h.trySend(x, out) || f.h.store.out(out.Ref).State != outPending {
		t.Fatal("offline bot should defer fresh personal send")
	}
	send(true, cid, http.StatusConflict)
	out.At = time.Now().Add(-personalSendTTL - time.Second)
	if err := f.h.store.putOut(out); err != nil {
		t.Fatal(err)
	}
	if !f.h.trySend(x, out) || f.h.store.out(out.Ref).State != extproto.DeliveryExpired {
		t.Fatal("old personal send did not expire")
	}
	select {
	case wire := <-f.sends:
		t.Fatalf("disconnected bot routed a personal send: %+v", wire)
	default:
	}
	f.status.Store(&extproto.Status{State: extproto.StateOK, Bots: []extproto.BotStatus{
		{ID: "default", State: extproto.StateOK, Binding: f.binding.Load(), Detail: map[string]any{"connected": true}},
	}})
	f.run.refreshStatus(t.Context())
	x.mu.Lock()
	x.status.AccountID = "feishu:other-account"
	x.mu.Unlock()
	send(true, cid, http.StatusConflict)
	send(false, cid, http.StatusOK)
	if fallback := <-f.sends; fallback.ExpectedAccount != "" || fallback.Chat != botDM {
		t.Fatalf("unexpected fallback: %+v", fallback)
	}
}
