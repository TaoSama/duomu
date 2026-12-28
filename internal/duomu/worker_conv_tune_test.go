package duomu

import (
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestConvProgressEveryTenMinutesAnchorsOriginalTopic(t *testing.T) {
	f := newBotTestFixture(t)
	botReceive(t, f.bot, extproto.Message{ChatID: botGroup, ChatKind: chatGroup, ID: "seed", Sender: botOwner})
	conv, ok := f.h.store.conv(convID(larkBotID, botGroup))
	if !ok {
		t.Fatal("progress conversation was not created")
	}
	thread := conv.threadOf("topic-1")
	started := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	now := started.Add(convProgressInterval - time.Second)
	f.sp.nowFn = func() time.Time { return now }
	w := &Worker{Name: "larkbot-progress", Kind: "claude", Thread: thread, Conv: conv.convKey("topic-1"),
		Status: "working", BusySince: started, TurnAt: started.Add(5 * time.Minute), ConvStartedAt: started}
	f.sp.st.Workers[w.Name] = w
	request := f.sp.Ingest(larkBotSource, thread, "owner", "request", "", w.Name, "ask-1")
	request.Status = "delivered"
	request.LarkRequest = &larkRequest{Actor: larkOwner, Sender: botOwner}
	request.LarkText = "修复长任务进度提示"
	w.ConvTrigger = request.ID

	f.sp.sendConvProgress()
	if outs := f.h.store.outs("conv = ?", conv.ID); len(outs) != 0 {
		t.Fatalf("progress sent before ten minutes: %+v", outs)
	}
	now = started.Add(convProgressInterval)
	f.sp.sendConvProgress()
	outs := f.h.store.outs("conv = ?", conv.ID)
	if len(outs) != 1 {
		t.Fatalf("got %d first progress messages, want one", len(outs))
	}
	if outs[0].Kind != extproto.KindProgress || outs[0].Trigger != request.ID || outs[0].ReplyTo != request.Ref {
		t.Fatalf("first progress was not anchored to the original topic: %+v", outs[0])
	}
	for _, phrase := range []string{"已进行 10 分钟", "已完成：请求接收与前序执行", "当前：继续处理「修复长任务进度提示」"} {
		if !strings.Contains(outs[0].Text, phrase) {
			t.Errorf("progress missing %q: %s", phrase, outs[0].Text)
		}
	}
	if outs[0].Footer != "" {
		t.Fatal("progress must not carry the final-answer footer")
	}

	now = started.Add(20*time.Minute - time.Second)
	f.sp.sendConvProgress()
	now = started.Add(20 * time.Minute)
	f.sp.sendConvProgress()
	outs = f.h.store.outs("conv = ?", conv.ID)
	if len(outs) != 2 || !strings.Contains(outs[1].Text, "已进行 20 分钟") {
		t.Fatalf("second progress did not follow the ten-minute cadence: %+v", outs)
	}
	persisted, err := loadState(f.sp.db)
	if err != nil {
		t.Fatal(err)
	}
	if got := persisted.Workers[w.Name].ConvProgressAt; !got.Equal(now) {
		t.Fatalf("progress attempt was not durable: %v, want %v", got, now)
	}

	w.ResumeAt = now.Add(6 * time.Hour)
	w.BusySince = time.Time{}
	now = started.Add(30 * time.Minute)
	f.sp.sendConvProgress()
	now = started.Add(6 * time.Hour)
	f.sp.sendConvProgress()
	if outs := f.h.store.outs("conv = ?", conv.ID); len(outs) != 2 {
		t.Fatalf("long retry wait flooded the conversation: %+v", outs)
	}

	w.ResumeAt = time.Time{}
	w.BusySince = now
	w.stopping = true
	f.sp.sendConvProgress()
	if outs := f.h.store.outs("conv = ?", conv.ID); len(outs) != 2 {
		t.Fatal("a stopping worker emitted progress")
	}
	w.stopping = false
	f.sp.clearConvTrigger(w, request.ID)
	now = now.Add(10 * time.Minute)
	f.sp.sendConvProgress()
	if outs := f.h.store.outs("conv = ?", conv.ID); len(outs) != 2 || !w.ConvStartedAt.IsZero() || !w.ConvProgressAt.IsZero() {
		t.Fatalf("settled turn kept progress active: %+v, started=%v last=%v", outs, w.ConvStartedAt, w.ConvProgressAt)
	}
}

func TestNotifyConvErrorCreatesSingleCheckedPush(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	push := withPush(t, sp)
	w := &Worker{Name: "external-worker"}
	sp.st.Workers[w.Name] = w
	sp.notifyConvError(w, "专属助手暂时失败")
	if len(sp.st.Entries) != 1 {
		t.Fatalf("got %d error entries, want one", len(sp.st.Entries))
	}
	e := sp.st.Entries[0]
	if e.Role != "collie" || !e.Check || !isDecision(e) {
		t.Fatalf("error is not an actionable pending item: %+v", e)
	}
	if len(sp.notifyBuf) != 1 || !sp.notifyBuf[0].check || sp.notifyBuf[0].decision != e.ID {
		t.Fatalf("error was not queued exactly once for push: %+v", sp.notifyBuf)
	}
	sp.sendNotifications()
	notes := push.waitPush(1)
	if notes[0].Hash != "#/d/"+e.ID || !strings.Contains(notes[0].Body, "专属助手暂时失败") {
		t.Fatalf("unexpected push: %+v", notes[0])
	}
}

func TestConvWorkerTransientErrorRetriesBeforeNextRequest(t *testing.T) {
	oldRetries := convReplyRetries
	convReplyRetries = 0
	t.Cleanup(func() { convReplyRetries = oldRetries })
	for _, tc := range []struct {
		name, screen string
		resumed      int
		wantRetry    bool
	}{
		{name: "temporary", screen: "API Error: 503 service unavailable\n❯", wantRetry: true},
		{name: "permanent", screen: "⚠ Verification Required\n❯"},
		{name: "exhausted", screen: "API Error: 503 service unavailable\n❯", resumed: len(routerRetryWait)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, pane := chatServer(t, 0, "codex")
			s.home = t.TempDir()
			t.Setenv("CODEX_HOME", s.home)
			sp, h, _ := newExtTestHubOn(t, s)
			sp.transcripts = map[string]*transcript{}
			now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
			sp.nowFn = func() time.Time { return now }
			conv := larkxID + ":retry"
			thread := "ext:" + conv
			h.store.mu.Lock()
			h.store.convs[conv] = &InboxConv{ID: conv, Ext: larkxID, Chat: "retry", Name: "重试会话"}
			h.store.mu.Unlock()
			w := &Worker{Name: "larkx-retry", Kind: "codex", Thread: thread, PaneID: pane, Conv: conv,
				Status: "done", Resumed: tc.resumed}
			sp.st.Workers[w.Name] = w
			request := sp.Ingest(larkSource, thread, "owner", "request", "", w.Name, "ask")
			request.Status = "delivered"
			w.ConvTrigger = request.ID
			f.panes[pane].screen = tc.screen

			sp.workerSettled(t.Context(), w, false)
			if outs := h.store.outs("conv = ?", conv); len(outs) != 0 {
				t.Fatalf("agent error leaked an answer: %+v", outs)
			}
			if tc.wantRetry {
				sp.workerSettled(t.Context(), w, false)
				if w.Resumed != 1 {
					t.Fatalf("repeated settlement consumed another retry: %+v", w)
				}
				if w.ConvTrigger != request.ID || !w.ResumeAt.Equal(now.Add(routerRetryWait[0])) {
					t.Fatalf("temporary error lost its retry plan or anchor: %+v", w)
				}
				if len(sp.st.Entries) != 0 {
					t.Fatalf("temporary error alerted before retries were exhausted: %+v", sp.st.Entries)
				}
				next := sp.Ingest(larkSource, thread, "owner", "next request", "", w.Name, "next")
				sp.mu.Lock()
				started := sp.beginDeliveryLocked(w.Name, pane, []*Trigger{next}, false)
				sp.mu.Unlock()
				if started || w.ConvTrigger != request.ID {
					t.Fatal("a queued request replaced the retrying turn's anchor")
				}
				if !sp.resumeDueLocked(w, "done", w.ResumeAt) {
					t.Fatal("a queued request suppressed the due automatic retry")
				}
				request.Status = "queued"
				if sp.resumeDueLocked(w, "done", w.ResumeAt) {
					t.Fatal("automatic retry jumped ahead of the same request's redelivery")
				}
				sp.mu.Lock()
				started = sp.beginDeliveryLocked(w.Name, pane, []*Trigger{request}, false)
				sp.mu.Unlock()
				if !started || w.ConvTrigger != request.ID {
					t.Fatal("same-trigger delivery recovery was blocked by its own anchor")
				}
				request.Status, request.Deliveries = "delivered", nil
				sp.clearConvTrigger(w, request.ID)
				sp.mu.Lock()
				started = sp.beginDeliveryLocked(w.Name, pane, []*Trigger{next}, false)
				sp.mu.Unlock()
				if !started || w.ConvTrigger != next.ID || w.ConvStartedAt.IsZero() {
					t.Fatal("the next request did not start after the original turn settled")
				}
				return
			}
			if w.ConvTrigger != "" || !w.RuntimeError || !w.ResumeAt.IsZero() {
				t.Fatalf("terminal error retained active retry state: %+v", w)
			}
			if len(sp.st.Entries) != 1 || sp.st.Entries[0].Role != "collie" || !sp.st.Entries[0].Check {
				t.Fatalf("terminal error did not produce one checked alert: %+v", sp.st.Entries)
			}
		})
	}
}

func TestConvWorkerExhaustedResumeSendClearsAnchorAndAlerts(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	now := time.Now()
	w := &Worker{Name: "external-retry", Kind: "claude", Conv: "larkx:chat", Thread: "ext:larkx:chat",
		PaneID: "missing-pane", Status: "done", CreatedAt: now, ConvTrigger: "t-original",
		Resumed: len(routerRetryWait), ResumeAt: now.Add(-time.Second)}
	sp.st.Workers[w.Name] = w
	sp.resumeWorker(t.Context(), w)
	if w.ConvTrigger != "" || !w.ConvStartedAt.IsZero() || !w.ConvProgressAt.IsZero() || !w.RuntimeError || !w.ResumeAt.IsZero() {
		t.Fatalf("exhausted resume send retained active turn state: %+v", w)
	}
	if len(sp.st.Entries) != 1 || sp.st.Entries[0].Role != "collie" || !sp.st.Entries[0].Check ||
		!strings.Contains(sp.st.Entries[0].Text, "自动续跑失败") {
		t.Fatalf("exhausted resume send did not alert the owner: %+v", sp.st.Entries)
	}
}

func TestLarkBotDialogFallbackByConversationKind(t *testing.T) {
	for _, kind := range []string{"dm", chatGroup} {
		t.Run(kind, func(t *testing.T) {
			f := newBotTestFixture(t)
			chat := botDM
			if kind == chatGroup {
				chat = botGroup
			}
			conv := &InboxConv{ID: convID(larkBotID, chat), Ext: larkBotID, Chat: chat, Kind: kind, On: true}
			f.h.store.mu.Lock()
			f.h.store.convs[conv.ID] = conv
			f.h.store.mu.Unlock()
			f.sp.st.Settings.AutoApproveCommand = false
			thread := larkBotSource + ":" + chat
			pane := f.terminal.add("workspace-"+kind, "bot-"+kind, "bot-"+kind, "claude", "/")
			f.terminal.panes[pane].screen = routineContinueMenu
			f.terminal.panes[pane].status = "blocked"
			w := &Worker{Name: "bot-" + kind, Kind: "claude", Machine: "mac", Thread: thread, PaneID: pane,
				Conv: conv.ID, Status: "blocked", Cwd: "/"}
			f.sp.st.Workers[w.Name] = w
			request := f.sp.Ingest(larkBotSource, thread, "owner", "request", "", w.Name, "ask")
			request.Status, request.WaitForConvWorker = "delivered", true
			request.LarkRequest = &larkRequest{Actor: larkOwner, Sender: botOwner}
			w.ConvTrigger = request.ID

			f.sp.workerDialog(t.Context(), w)
			ask := f.sp.lastAskLocked(pane)
			if ask == nil {
				t.Fatal("dialog was not recorded")
			}
			if kind == "dm" {
				if ask.quietAsk() || len(f.sp.st.Triggers) != 1 {
					t.Fatalf("DM dialog left its direct card path: ask=%+v triggers=%+v", ask, f.sp.st.Triggers)
				}
				waitFor(t, "DM decision card", func() bool {
					outs := f.h.store.outs("conv = ?", conv.ID)
					return len(outs) == 1 && outs[0].Decision != nil
				})
				return
			}
			if !ask.quietAsk() || ask.Ask.GraceUntil.IsZero() {
				t.Fatalf("group dialog did not get the ordinary quiet grace: %+v", ask)
			}
			if len(f.sp.st.Triggers) != 2 || f.sp.st.Triggers[1].Source != "worker" ||
				!strings.Contains(f.sp.st.Triggers[1].Text, "answer "+w.Name) {
				t.Fatalf("group dialog did not reach Router fallback: %+v", f.sp.st.Triggers)
			}
			if outs := f.h.store.outs("conv = ?", conv.ID); len(outs) != 0 {
				t.Fatalf("group dialog leaked a direct card instead of Router fallback: %+v", outs)
			}
		})
	}
}
