package duomu

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	botGroup = "app-1/oc_group"
	botDM    = "app-1/oc_dm"
	botOwner = "ou_owner"
)

type botTestFixture struct {
	sp           *Super
	h            *extHost
	terminal     *fakeHerdr
	bot, account *extproto.Peer
	run          *extRun
	binding      atomic.Pointer[extproto.ChannelBinding]
	status       atomic.Pointer[extproto.Status]
	sends        chan extproto.Send
	personalCode atomic.Pointer[string]
}

func newBotTestFixture(t *testing.T) *botTestFixture {
	t.Helper()
	f := &botTestFixture{terminal: newFakeHerdr(t), sends: make(chan extproto.Send, 8)}
	f.sp = newRouterTestSuper(t, f.terminal)
	f.h = newExtHost(f.sp.s, f.sp, f.sp.dir)
	f.sp.s.setExt(f.h)
	f.binding.Store(&extproto.ChannelBinding{ID: "app-1", Owner: botOwner})
	connect := func(id string, handler extproto.Handler) (*extproto.Peer, *extRun) {
		a, b := net.Pipe()
		t.Cleanup(func() { a.Close(); b.Close() })
		m := fakeManifest(id, "receive")
		if id == larkxID {
			m.Defaults.Conversations = "off"
			m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capLarkInbox)
		} else {
			m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, extproto.CapDecisionRespond)
		}
		set := ExtSetting{ID: id, Enabled: true, Chosen: true, Machine: "restricted-node"}
		r := &extRun{h: f.h, man: m, set: set, proc: extProcState{State: extRunning}}
		r.peer = extproto.NewPeer(a, a, "h", r.handle, nil)
		remote := extproto.NewPeer(b, b, "p", handler, nil)
		f.h.cat[id], f.h.sets[id], f.h.runs[id] = m, set, r
		go r.peer.Serve(t.Context())
		go remote.Serve(t.Context())
		return remote, r
	}
	respond := func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extproto.MStatus:
			if st := f.status.Load(); st != nil {
				return *st, nil
			}
			return extproto.Status{State: extproto.StateOK, Binding: f.binding.Load()}, nil
		case "connector.bot_dm.verify":
			var p struct{ Account, Chat, Code string }
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			code := f.personalCode.Load()
			return map[string]bool{"verified": p.Account == personalTestAccount && p.Chat == personalTestChat && code != nil && p.Code == *code}, nil
		case extproto.MChannelSend:
			var s extproto.Send
			if err := json.Unmarshal(raw, &s); err != nil {
				return nil, err
			}
			f.sends <- s
			return extproto.SendResult{MessageID: "om_" + s.Ref}, nil
		default:
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
		}
	}
	f.bot, f.run = connect(larkBotID, respond)
	f.account, _ = connect(larkxID, respond)
	return f
}

func botReceive(t *testing.T, p *extproto.Peer, m extproto.Message) {
	t.Helper()
	if m.At == "" {
		m.At = time.Now().Format(time.RFC3339Nano)
	}
	if err := p.Call(t.Context(), extproto.MChannelReceive, extproto.Receive{Message: m}, nil); err != nil {
		t.Fatal(err)
	}
}

func (f *botTestFixture) openGroup(t *testing.T) {
	t.Helper()
	botReceive(t, f.bot, extproto.Message{ChatID: botGroup, ChatKind: chatGroup, ID: "seed", Sender: botOwner})
	botReceive(t, f.account, extproto.Message{ChatID: "oc_group", ChatKind: chatGroup, ID: "seed"})
	for _, id := range []string{convID(larkBotID, botGroup), convID(larkxID, "oc_group")} {
		if _, ok, err := f.h.store.changeConv(id, func(c *InboxConv) error {
			c.On, c.Handler, c.Anyone = true, handlerAgent, c.Ext == larkxID
			return nil
		}); err != nil || !ok {
			t.Fatalf("open %s: %t %v", id, ok, err)
		}
	}
}

func TestLarkBotGroupCoexistence(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		name, account, bot, want                                       string
		self, mention, addressed, other, app, legacy, botOff, groupOff bool
	}{
		{name: "command", account: "/ai hello", bot: "/ai hello", self: true, want: larkSource},
		{name: "self mention", account: "hello", self: true, mention: true, want: larkSource},
		{name: "command with self mention", account: "/ai hello", self: true, mention: true, want: larkSource},
		{name: "ordinary text", account: "hello", bot: "hello", self: true},
		{name: "official mention", account: "@bot hello", bot: "hello", self: true, addressed: true, other: true, want: larkBotSource},
		{name: "command before bot", account: "/ai @bot hello", bot: "/ai hello", self: true, addressed: true, other: true, want: larkBotSource},
		{name: "bot before command", account: "@bot /ai hello", bot: "/ai hello", self: true, addressed: true, other: true, want: larkBotSource},
		{name: "both mentions", account: "@bot hello", bot: "@me hello", self: true, mention: true, addressed: true, other: true, want: larkBotSource},
		{name: "typed name", account: "/ai @bot hello", bot: "/ai @bot hello", self: true, want: larkSource},
		{name: "everyone", account: "/ai @all hello", bot: "/ai @all hello", self: true, other: true},
		{name: "other person command", account: "/ai hello", bot: "/ai hello", want: larkSource},
		{name: "other person mentions both", account: "/ai @bot hello", bot: "hello", addressed: true, other: true},
		{name: "application sender", account: "/ai hello", bot: "hello", addressed: true, app: true},
		{name: "old account adapter", account: "/ai hello", self: true, legacy: true},
		{name: "bot disabled", account: "/ai @bot hello", bot: "hello", self: true, addressed: true, other: true, botOff: true, want: larkSource},
		{name: "bot group closed", account: "/ai @bot hello", bot: "hello", self: true, addressed: true, other: true, groupOff: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, reverse := range []bool{false, true} {
				label := "account first"
				if reverse {
					label = "bot first"
				}
				t.Run(label, func(t *testing.T) {
					f := newBotTestFixture(t)
					f.openGroup(t)
					if tc.botOff {
						set := f.h.sets[larkBotID]
						set.Enabled = false
						f.h.sets[larkBotID] = set
					}
					if tc.groupOff {
						if _, _, err := f.h.store.changeConv(convID(larkBotID, botGroup), func(c *InboxConv) error { c.On = false; return nil }); err != nil {
							t.Fatal(err)
						}
					}
					human := !tc.app
					a := extproto.Message{ChatID: "oc_group", ChatKind: chatGroup, ID: "same", Sender: "person", Text: tc.account,
						Owner: &tc.self, Mention: tc.mention, OtherMention: &no, HumanSender: &human, Thread: "topic"}
					if tc.other {
						a.OtherMention = &yes
					}
					if tc.legacy {
						a.OtherMention = nil
					}
					b := extproto.Message{ChatID: botGroup, ChatKind: chatGroup, ID: "same", Sender: botOwner, Text: tc.bot,
						Addressed: tc.addressed, Thread: "topic"}
					if !tc.self {
						b.Sender = "ou_other"
					}
					if tc.app {
						b.Sender = "cli_app"
					}
					if reverse {
						botReceive(t, f.bot, b)
					}
					botReceive(t, f.account, a)
					if !reverse {
						botReceive(t, f.bot, b)
					}
					got := f.sp.st.Triggers
					if tc.want == "" {
						if len(got) != 0 {
							t.Fatalf("unexpected trigger: %+v", got[0])
						}
					} else if len(got) != 1 || got[0].Source != tc.want || !strings.HasSuffix(got[0].Thread, "#topic") {
						t.Fatalf("expected one %s trigger, got %+v", tc.want, got)
					} else if tc.want == larkBotSource {
						if d, ok := f.sp.larkDeliveryLocked(got[0]); !ok || d.mode != larkOwner || f.sp.larkBotTargetLocked(got[0], routerName) {
							t.Fatalf("bot group delivery must stay on its worker: %+v, %v", d, ok)
						}
					}
					c, _ := f.h.store.conv(convID(larkBotID, botGroup))
					l, _ := f.h.store.conv(convID(larkxID, "oc_group"))
					if c.ID == l.ID || c.Ext != larkBotID || l.Ext != larkxID || c.Owner {
						t.Fatalf("conversations were not independent: %+v %+v", c, l)
					}
				})
			}
		})
	}
}

func TestLarkBotOwnerAnchorsAndRevocation(t *testing.T) {
	f := newBotTestFixture(t)
	owner := true
	send := func(id, sender string) {
		botReceive(t, f.bot, extproto.Message{ChatID: botDM, ChatKind: "dm", ID: id, Sender: sender, Owner: &owner, Text: "hello"})
	}
	send("forged", "ou_other") // the hub verifies the sender, even when Owner is set
	if len(f.sp.st.Triggers) != 0 {
		t.Fatal("unverified owner was allowed")
	}
	// The first owner message in a new direct conversation enables it.
	const ownedDM = "app-1/oc_owned"
	for _, id := range []string{"first", "second"} {
		botReceive(t, f.bot, extproto.Message{ChatID: ownedDM, ChatKind: "dm", ID: id, Sender: botOwner, Text: "hello"})
	}
	first, second := f.sp.st.Triggers[0], f.sp.st.Triggers[1]
	if first.Ref != "first" || second.Ref != "second" {
		t.Fatal("lost request anchors")
	}
	o, err := f.h.sendOut(first.Thread, "older response", extproto.KindAnswer, runInfo{}, first.ID)
	if err != nil || o.ReplyTo != "first" {
		t.Fatalf("old reply = %+v, %v", o, err)
	}
	select {
	case s := <-f.sends:
		if s.ReplyTo != "first" || s.Chat != ownedDM {
			t.Fatalf("sent %+v", s)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("reply was not sent")
	}
	waitFor(t, "reply persisted", func() bool { o := f.h.store.out(o.Ref); return o != nil && o.State == extproto.DeliverySent })
	if _, err := f.h.sendOut(larkBotSource+":"+botDM, "wrong chat", extproto.KindAnswer, runInfo{}, first.ID); err == nil {
		t.Fatal("cross-chat reply accepted")
	}
	if _, _, err := f.h.store.changeConv(convID(larkBotID, ownedDM), func(c *InboxConv) error {
		before := *c
		c.On = false
		return c.setLarkAccess(before, nil)
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.sp.larkDeliveryLocked(first); ok {
		t.Fatal("closed DM still routes pending work")
	}
}

func TestLarkBotDecisionRPC(t *testing.T) {
	for _, scenario := range []string{"concurrent", "browser first", "expired", "cross chat", "wrong card", "wrong operator", "binding replaced", "dialog replaced", "uncertain", "worker retiring"} {
		t.Run(scenario, func(t *testing.T) {
			f := newBotTestFixture(t)
			f.sp.st.Settings.AutoApproveCommand = false
			f.run.man.Defaults.Handler = handlerAgent
			botReceive(t, f.bot, extproto.Message{ChatID: botDM, ChatKind: "dm", ID: "ask", Sender: botOwner, Text: "hello"})
			tg := f.sp.st.Triggers[0]
			pane := f.terminal.add("w1", "dm", "bot-dm", "claude", "/")
			screen := strings.Replace(testDialog, "No, and tell Claude what to do differently (esc)", "No (esc)", 1)
			f.terminal.panes[pane].screen, f.terminal.panes[pane].status = screen, "blocked"
			started, release := make(chan struct{}), make(chan struct{})
			if scenario == "browser first" {
				node := (&Server{herdr: f.sp.s.herdr, node: true}).NodeRoutes()
				handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if strings.HasSuffix(r.URL.Path, "/decide") {
						close(started)
						select {
						case <-release:
						case <-r.Context().Done():
							return
						}
					}
					node.ServeHTTP(w, r)
				})
				f.sp.s.herdr, _ = remoteNode(t, f.terminal, handler, true)
				pane += "@mac"
			}
			f.sp.mu.Lock()
			worker := &Worker{Name: "bot-dm", Kind: "claude", Thread: tg.Thread, PaneID: pane, Status: "blocked",
				Machine: f.run.set.Machine, Conv: convID(larkBotID, botDM), ConvTrigger: tg.ID}
			f.sp.st.Workers[worker.Name] = worker
			tg.Status = "delivered"
			f.sp.mu.Unlock()
			f.sp.workerSettled(t.Context(), worker, true)
			var s extproto.Send
			select {
			case s = <-f.sends:
			case <-time.After(3 * time.Second):
				t.Fatal("no decision card sent")
			}
			if s.Decision == nil || s.ReplyTo != "ask" || s.Kind != extproto.KindPush || s.Chat != botDM || len(s.Decision.Options) != 2 {
				t.Fatalf("bad card %+v", s)
			}
			waitFor(t, "sent card", func() bool {
				o := f.h.store.out(s.Ref)
				return o != nil && o.State == extproto.DeliverySent
			})
			req := extproto.DecisionResponse{Contribution: larkBotID, Chat: botDM, Operator: botOwner,
				MessageID: "om_" + s.Ref, Ticket: s.Decision.Ticket, Option: 1}
			want := "expired"
			switch scenario {
			case "worker retiring":
				f.sp.mu.Lock()
				worker.BotAgentRetiring = true
				f.sp.mu.Unlock()
				want = "resolved"
			case "expired", "uncertain":
				o := f.h.store.out(s.Ref)
				if scenario == "expired" {
					o.Decision.Card.ExpiresAt = time.Now().Add(-time.Second)
				} else {
					o.Decision.State = "applying" // persisted before a restart or lost terminal response
					want = "uncertain"
				}
				if err := f.h.store.putOutIf(o, extproto.DeliverySent); err != nil {
					t.Fatal(err)
				}
			case "cross chat":
				req.Chat = "app-1/oc_elsewhere"
			case "wrong card":
				req.MessageID = "om_other"
			case "wrong operator":
				req.Operator = "ou_other"
			case "binding replaced":
				f.binding.Store(&extproto.ChannelBinding{ID: "app-2", Owner: botOwner})
			case "dialog replaced":
				f.terminal.mu.Lock()
				f.terminal.panes[pane].screen = strings.Replace(screen, "git push origin main", "git status", 1)
				f.terminal.mu.Unlock()
			}
			type result struct {
				value extproto.DecisionReceipt
				err   error
			}
			click := func() result {
				var got extproto.DecisionReceipt
				err := f.bot.Call(t.Context(), extproto.MDecisionRespond, req, &got)
				return result{got, err}
			}
			if scenario == "browser first" {
				browser := make(chan int, 1)
				go func() {
					code, _ := decide(t, f.sp, map[string]any{"id": s.Decision.ID, "choice": s.Decision.Options[1]})
					browser <- code
				}()
				select {
				case <-started:
				case <-time.After(3 * time.Second):
					close(release)
					t.Fatal("browser did not enter the remote submit route")
				}
				inFlight := click()
				close(release)
				if code := <-browser; code != http.StatusOK {
					t.Fatalf("browser status %d", code)
				}
				if inFlight.err != nil || inFlight.value.State != "applying" {
					t.Fatalf("during browser submit: %+v", inFlight)
				}
				settled := click()
				if settled.err != nil || settled.value.State != "resolved" || settled.value.Option != 2 {
					t.Fatalf("after browser submit: %+v", settled)
				}
				if got := f.terminal.count("pane.send_keys"); got != 1 {
					t.Fatalf("wrote %d times", got)
				}
				return
			}
			if scenario != "concurrent" {
				for range 2 {
					r := click()
					if r.err != nil || r.value.State != want {
						t.Fatalf("decision response %+v, %v, want %s", r.value, r.err, want)
					}
				}
				writes := 0
				if want == "resolved" {
					writes = 1
				}
				if got := f.terminal.count("pane.send_keys"); got != writes {
					t.Fatalf("card wrote %d times, want %d", got, writes)
				}
				return
			}

			start := make(chan struct{})
			replies := make(chan result, 2)
			for range 2 {
				go func() { <-start; replies <- click() }()
			}
			browser := make(chan int, 1)
			go func() {
				<-start
				code, _ := decide(t, f.sp, map[string]any{"id": s.Decision.ID, "choice": s.Decision.Options[1]})
				browser <- code
			}()
			close(start)
			for range 2 {
				r := <-replies
				if r.err != nil || (r.value.State != "resolved" && r.value.State != "applying") {
					t.Fatalf("concurrent response = %+v, %v", r.value, r.err)
				}
			}
			if code := <-browser; code != http.StatusOK && code != http.StatusConflict {
				t.Fatalf("browser %d", code)
			}
			duplicate := click()
			if duplicate.err != nil || duplicate.value.State != "resolved" || duplicate.value.Option < 1 {
				t.Fatalf("duplicate response = %+v, %v", duplicate.value, duplicate.err)
			}
			if got := f.terminal.count("pane.send_keys"); got != 1 {
				t.Fatalf("concurrent callbacks wrote %d times", got)
			}
			d := decisionOf(t, f.sp, "id="+s.Decision.ID)
			if d.Status != decisionDone || d.Answer.Choice != s.Decision.Options[duplicate.value.Option-1] {
				t.Fatalf("browser decision differs from the receipt: %+v %+v", d, duplicate.value)
			}
		})
	}
}

func TestLarkBotGroupDeliveryStaysOnItsWorker(t *testing.T) {
	f := newBotTestFixture(t)
	f.openGroup(t)
	message := extproto.Message{ChatID: botGroup, ChatKind: chatGroup, ID: "request", Sender: botOwner, Text: "hello", Addressed: true}
	botReceive(t, f.bot, message)
	botReceive(t, f.bot, message)
	if len(f.sp.st.Triggers) != 1 {
		t.Fatal("duplicate request was queued")
	}
	tg := f.sp.st.Triggers[0]
	worker := &Worker{Name: "bot", Machine: f.run.set.Machine, Thread: tg.Thread, Conv: convID(larkBotID, botGroup),
		PaneID: "pane@" + f.run.set.Machine, Cwd: "/work/group"}
	f.sp.st.Workers[worker.Name] = worker
	for _, target := range []struct{ name, pane string }{{routerName, "any"}, {worker.Name, "pane@another-node"}} {
		if _, _, _, ok := f.sp.prepareDelivery(target.name, target.pane, []*Trigger{tg}); ok {
			t.Fatalf("group delivered to %s at %s", target.name, target.pane)
		}
	}
	d, _, _, ok := f.sp.prepareDelivery(worker.Name, worker.PaneID, []*Trigger{tg})
	if !ok || d.mode != larkOwner || worker.ConvTrigger != tg.ID {
		t.Fatalf("group delivery failed: %+v %t trigger=%s", d, ok, worker.ConvTrigger)
	}
	persisted, err := loadState(f.sp.db)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.Workers[worker.Name].ConvTrigger != tg.ID {
		t.Fatal("reply anchor did not survive reload")
	}
}

func TestLarkBotRejectsReplayBeforeGroupWasReopened(t *testing.T) {
	f := newBotTestFixture(t)
	f.openGroup(t)
	beforeClose := time.Now().Add(-time.Second)
	for _, on := range []bool{false, true} {
		if _, _, err := f.h.store.changeConv(convID(larkBotID, botGroup), func(c *InboxConv) error {
			previous := *c
			c.On = on
			return c.setLarkAccess(previous, nil)
		}); err != nil {
			t.Fatal(err)
		}
	}
	botReceive(t, f.bot, extproto.Message{ChatID: botGroup, ChatKind: chatGroup, ID: "old", Sender: botOwner,
		Text: "hello", Addressed: true, At: beforeClose.Format(time.RFC3339Nano)})
	if len(f.sp.st.Triggers) != 0 {
		t.Fatal("reopened group accepted prior request")
	}
	botReceive(t, f.bot, extproto.Message{ChatID: botGroup, ChatKind: chatGroup, ID: "unread", Sender: "other", Text: "hello"})
	c, _ := f.h.store.conv(convID(larkBotID, botGroup))
	account, _ := f.h.store.conv(convID(larkxID, "oc_group"))
	if c.Unread != 1 || account.Unread != 1 {
		t.Fatalf("unread counts %d and %d", c.Unread, account.Unread)
	}
}

func TestLarkBotDisablingDoesNotReplayToAccount(t *testing.T) {
	f := newBotTestFixture(t)
	owner, other := true, true
	message := extproto.Message{ChatID: "gor", ChatKind: chatGroup, ID: "old", Owner: &owner, OtherMention: &other,
		Text: "/ai @bot hello", At: time.Now().Format(time.RFC3339Nano)}
	botReceive(t, f.account, message)
	set := f.h.sets[larkBotID]
	set.Enabled, set.EnabledAt = false, time.Now()
	f.h.sets[larkBotID] = set
	botReceive(t, f.account, message)
	if len(f.sp.st.Triggers) != 0 {
		t.Fatal("disabling the bot replayed the old request")
	}
	message.ID, message.At = "new", ""
	botReceive(t, f.account, message)
	if len(f.sp.st.Triggers) != 1 || f.sp.st.Triggers[0].Ref != "new" {
		t.Fatal("account routing did not resume")
	}
}
