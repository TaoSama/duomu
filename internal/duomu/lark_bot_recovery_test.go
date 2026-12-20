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

func addBotRouterRecoveryEntry(t *testing.T, sp *Super) *Entry {
	t.Helper()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.st.Settings.RouterFailover = RouterFailoverPolicy{Enabled: true, Chain: []RouterFallbackTarget{
		{ID: "fb_1", Enabled: true, Kind: "codex", AccountMode: RouterAccountSingle},
		{ID: "fb_2", Enabled: true, Kind: "claude", Model: "haiku", AccountMode: RouterAccountSingle},
	}}
	e := sp.appendEntryLocked(&Entry{ID: sp.st.nextID("e"), Role: "event", Thread: mainThread,
		Tone: toneQuotaSwitch, Text: "主会话可用通道已耗尽", At: sp.now(),
		SwitchOptions: []RouterSwitchOption{{ID: "fb_1", Label: "切至备用 #1"}, {ID: "fb_2", Label: "切至备用 #2"}}})
	sp.routerFallback.Phase, sp.routerFallback.RecoveryEntryID = fallbackExhausted, e.ID
	sp.routerFallback.Primary = primaryRouterTarget(sp.st.Settings)
	if err := sp.flushLocked(); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestLarkRouterRecoveryDecisionRPC(t *testing.T) {
	for _, webFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "lark first", true: "web first"}[webFirst], func(t *testing.T) {
			f := newBotTestFixture(t)
			botReceive(t, f.bot, extproto.Message{ChatID: botDM, ChatKind: "dm", ID: "owner-seed", Sender: botOwner, Text: "ping"})
			e := addBotRouterRecoveryEntry(t, f.sp)
			if err := f.h.queueRouterRecoveryCard(t.Context(), e.ID); err != nil {
				t.Fatal(err)
			}
			var sent extproto.Send
			select {
			case sent = <-f.sends:
			case <-time.After(3 * time.Second):
				t.Fatal("no router recovery card sent")
			}
			if sent.Decision == nil || sent.Decision.ID != e.ID || len(sent.Decision.Options) != 2 || sent.Chat != botDM || sent.Kind != extproto.KindPush {
				t.Fatalf("unexpected recovery card: %+v", sent)
			}
			waitFor(t, "sent router recovery card", func() bool {
				o := f.h.store.out(sent.Ref)
				return o != nil && o.State == extproto.DeliverySent
			})
			req := extproto.DecisionResponse{Contribution: larkBotID, Chat: botDM, Operator: botOwner,
				MessageID: "om_" + sent.Ref, Ticket: sent.Decision.Ticket, Option: 1}
			click := func(req extproto.DecisionResponse) extproto.DecisionReceipt {
				t.Helper()
				var receipt extproto.DecisionReceipt
				if err := f.bot.Call(t.Context(), extproto.MDecisionRespond, req, &receipt); err != nil {
					t.Fatal(err)
				}
				return receipt
			}
			for _, modify := range []func(*extproto.DecisionResponse){
				func(r *extproto.DecisionResponse) { r.Operator = "ou_other" },
				func(r *extproto.DecisionResponse) { r.Chat = botGroup },
				func(r *extproto.DecisionResponse) { r.MessageID = "om_other" },
				func(r *extproto.DecisionResponse) { r.Option = 3 },
			} {
				bad := req
				modify(&bad)
				if got := click(bad); got.State != "expired" {
					t.Fatalf("invalid callback returned %+v", got)
				}
			}
			originalBinding := f.binding.Load()
			f.binding.Store(&extproto.ChannelBinding{ID: originalBinding.ID, Owner: "ou_new_owner"})
			rebound := req
			rebound.Operator = "ou_new_owner"
			if got := click(rebound); got.State != "expired" {
				t.Fatalf("replacement owner could use the old card: %+v", got)
			}
			f.binding.Store(originalBinding)
			f.sp.mu.Lock()
			f.sp.routerFallback.RecoveryEntryID = "new_recovery"
			f.sp.mu.Unlock()
			if got := click(req); got.State != "expired" {
				t.Fatalf("superseded card returned %+v", got)
			}
			f.sp.mu.Lock()
			f.sp.routerFallback.RecoveryEntryID = e.ID
			f.sp.mu.Unlock()
			want, selected := 1, "fb_1"
			if webFirst {
				want, selected = 2, "fb_2"
				f.sp.mu.Lock()
				err := f.sp.recoverRouterFromCardLocked(t.Context(), e.ID, selected)
				f.sp.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				if got := click(req); got.State != "resolved" || got.Option != want {
					t.Fatalf("resolved callback returned %+v, want option %d", got, want)
				}
			}
			var raw []byte
			if err := f.sp.db.QueryRow(`SELECT data FROM entries WHERE id = ?`, e.ID).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var saved Entry
			if err := json.Unmarshal(raw, &saved); err != nil || saved.SwitchChoice != selected {
				t.Fatalf("stored selection %q, want %q: %v", saved.SwitchChoice, selected, err)
			}
			f.sp.mu.Lock()
			intent := f.sp.routerFallback.Intent
			f.sp.mu.Unlock()
			if intent == nil || intent.TargetSlotID != selected || intent.Gen != 1 {
				t.Fatalf("duplicate or mismatched recovery: %+v", intent)
			}
		})
	}
}

func TestLarkRouterRecoveryRejectsFormerOwnerChat(t *testing.T) {
	f := newBotTestFixture(t)
	botReceive(t, f.bot, extproto.Message{ChatID: botDM, ChatKind: "dm", ID: "owner-seed", Sender: botOwner, Text: "ping"})
	e := addBotRouterRecoveryEntry(t, f.sp)
	f.binding.Store(&extproto.ChannelBinding{ID: "app-1", Owner: "ou_new_owner"})
	if err := f.h.queueRouterRecoveryCard(t.Context(), e.ID); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := f.sp.db.QueryRow(`SELECT COUNT(*) FROM ext_outbox WHERE json_extract(data, '$.decision.card.id') = ?`, e.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("former owner's chat received %d recovery cards: %v", count, err)
	}
}

func TestRouterRecoveryNoticeInQuietForeground(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	e := addBotRouterRecoveryEntry(t, sp)
	got := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var n struct{ Text string }
		if err := json.NewDecoder(r.Body).Decode(&n); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		got <- n.Text
	}))
	defer server.Close()
	sp.mu.Lock()
	sp.st.Settings.NotifyWebhook, sp.st.Settings.NotifyLevel = server.URL, "quiet"
	sp.seenAt, sp.activeAt, sp.seenURL = time.Now(), time.Now(), "https://example.test"
	sp.notifyRouterRecoveryLocked(e)
	sp.mu.Unlock()
	select {
	case text := <-got:
		if !strings.Contains(text, "https://example.test/"+routerEntryHash(e.ID)) {
			t.Fatalf("notification lacks recovery link: %q", text)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no recovery push while a page was open in quiet mode")
	}
}
