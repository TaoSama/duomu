package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const larkQuotaDiagnostic = "API Error: 429 该会话绑定的账号当前额度不足，可于 21:02 UTC 后重试；该会话已锁定账号"
const wantLarkQuotaText = "助手额度暂时用完了，请稍后重试。"

func TestLarkQuotaNotice(t *testing.T) {
	for _, tc := range []struct {
		name           string
		watchdog, want bool
	}{
		{"confirmed", true, false}, {"unknown confirmation", false, false},
		{"stop blocked", true, false}, {"other live", true, false}, {"other live settlement", false, false}, {"no footer", true, true},
		{"drafted", false, false}, {"draft request", true, false}, {"draft worker", true, false},
		{"draft scope", true, false}, {"unsent answer", false, false}, {"chain off", true, true},
		{"settled", false, true}, {"watchdog", true, true}, {"topic", true, true},
		{"switched", true, false}, {"answered", true, false}, {"candidate", true, false},
		{"missing ref", true, false}, {"document", true, false}, {"other source", true, false},
		{"cancelled", true, false}, {"silent", true, false}, {"watch", true, false},
		{"temporary", false, false}, {"burst", false, false}, {"stale", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, pane := chatServer(t, 0, "claude")
			sp, h, _ := newExtTestHubOn(t, s)
			c, req := seedDedicatedLarkConv(t, sp, h, "oc_quota", larkOwner)
			req.Action, req.Status, req.ConvManualChannel = "respond", "delivered", true
			req.Ref = "om_question"
			msg := larkQuotaDiagnostic
			switch tc.name {
			case "confirmed", "unknown confirmation":
				req.OwnerApproved = []ownerConfirm{{ID: "o_1", Ext: larkxID, Action: "send_message", At: sp.now(), Approved: true}}
				if tc.name == "confirmed" {
					h.store.update(c.ID, func(conv *InboxConv) {
						conv.setAsk("", func(a *ConvAsk) {
							a.ConfirmStates = []ownerConfirmState{{ID: "o_1", State: ownerConfirmStateSucceeded, At: sp.now()}}
						})
					})
				}
			case "drafted":
				queueDraftFor(t, h, c.ID, "quota", req)
			case "draft request":
				req.DraftRequest = &draftRequestAnchor{ID: req.ID, Source: larkSource}
			case "draft scope":
				req.DraftAuthScope = &draftAuthScope{}
			case "unsent answer":
				req.ConvUnsentAnswer = "already written"
			case "no footer":
				h.cat[larkxID] = fakeManifest(larkxID, "receive")
				h.cat[larkxID].Contributes.Channel.NoFooter = true
			case "topic":
				req.Thread = c.threadOf("om_root")
			case "candidate":
				req.Action = "candidate"
			case "silent":
				req.LarkRequest.OtherTrigger = true
			case "watch":
				req.WatchReplyMode = watchReplyModeAuto
			case "missing ref":
				req.Ref = ""
			case "document":
				req.LarkRequest.Doc = &larkDocReplyRoute{}
			case "other source":
				req.Source = "timer"
			case "cancelled":
				req.CancelReason = "recalled"
			case "stale":
				req.Status = "queued"
			case "temporary":
				msg = "API Error: 429 Too Many Requests"
			case "burst":
				msg = "API Error: 429 quota exceeded, try again in 5 seconds"
			case "answered":
				if _, err := h.sendOut(req.Thread, "answered", extproto.KindAnswer, runInfo{}, req.ID); err != nil {
					t.Fatal(err)
				}
			}
			w := &Worker{Name: "quota", Kind: "claude", OwnerSession: true, Conv: c.convKey(topicOf(req.Thread)), Thread: req.Thread, ConvTrigger: req.ID, Status: "done"}
			sp.st.Workers[w.Name] = w
			if tc.name == "draft worker" {
				w.DraftTrigger = req.ID
			}
			if tc.name == "stop blocked" {
				w.Machine = "offline"
			}
			if strings.HasPrefix(tc.name, "other live") {
				sp.st.Workers["other"] = &Worker{Name: "other", Conv: c.ID, OwnerSession: true, Status: "working", ConvTrigger: req.ID}
			}
			if tc.name == "switched" || tc.name == "chain off" {
				req.ConvManualChannel = false
				sp.st.Settings.WorkerKind = "claude"
				sp.st.Settings.RouterFailover = defaultRouterFailoverPolicy()
				sp.st.Settings.RouterFailover.Enabled = tc.name == "switched"
				sp.st.Settings.RouterFailover.Chain = []RouterFallbackTarget{{ID: "backup1", Enabled: true, Kind: "codex", Alias: "codex-b1"}}
				proveConvTurn(sp, w, req)
			}
			if tc.watchdog {
				sp.failWorkerHardQuota(t.Context(), w, msg)
				sp.failWorkerHardQuota(t.Context(), w, msg)
			} else {
				sp.transcripts = map[string]*transcript{}
				withLog(t, sp, f.panes[pane])
				w.PaneID, w.Session = pane, "5e55-1d"
				appendLog(t, f.panes[pane].log, `{"type":"user","message":{"content":"[collie] 1 new event\n\n#`+req.ID+` · ext:larkx · 10:00\n  question"}}`+"\n")
				f.panes[pane].screen = msg + "\n❯"
				sp.workerSettled(t.Context(), w, false)
				sp.workerSettled(t.Context(), w, false)
			}
			if tc.name == "switched" && !req.ConvFallbackTried {
				t.Fatal("did not switch")
			}
			if (tc.name == "temporary" || tc.name == "burst") && w.ResumeAt.IsZero() {
				t.Fatal("lost automatic retry")
			}
			outs := h.store.outs("conv = ?", c.ID)
			if !tc.want {
				for _, o := range outs {
					if o.Kind != extproto.KindAnswer {
						t.Fatalf("unexpected notice %+v", o)
					}
				}
				return
			}
			if len(outs) != 1 {
				t.Fatalf("want one quota notice, got %d (error %q)", len(outs), w.LastError)
			}
			alerts := 0
			for _, entry := range sp.st.Entries {
				if entry.Thread == mainThread && entry.Tone == "error" && entry.RetryTrigger == req.ID {
					alerts++
				}
			}
			if alerts != 1 || !w.ResumeAt.IsZero() || w.ConvTrigger != "" {
				t.Fatalf("alerts=%d retry=%v trigger=%q", alerts, w.ResumeAt, w.ConvTrigger)
			}
			o := outs[0]
			if o.Kind != extproto.KindProgress || !o.NoAnswer || o.Trigger != req.ID || o.ReplyTo != req.Ref ||
				(o.Footer == "") != (tc.name == "no footer") || strings.TrimSuffix(o.Text, "\n\n"+o.Footer) != wantLarkQuotaText ||
				strings.Contains(o.Footer, "未知") || strings.Contains(o.Footer, "0秒") {
				t.Fatalf("bad quota notice %+v", o)
			}
			if tc.name == "topic" && o.ReplyMode != "comment" {
				t.Fatalf("lost topic: %+v", o)
			}
		})
	}
}

func TestLarkQuotaReconnect(t *testing.T) {
	for _, state := range []string{"pending", "failed again", "answered", "retried", "cancelled", "drafted", "acted"} {
		t.Run(state, func(t *testing.T) {
			dir := t.TempDir()
			mock := &larkxProgressMock{}
			sp, h, _, closeHub := openLarkxProgressFixtureOnDir(t, dir, mock)
			defer closeHub()
			delete(h.runs, larkxID)
			c, req := seedDedicatedLarkConv(t, sp, h, "oc_reconnect", larkOwner)
			req.Action, req.Status, req.Ref = "respond", "delivered", "om_question"
			req.Thread = c.threadOf("om_root")
			sp.st.Settings.ExtFooter = "AI · {model} · {elapsed}"
			w := &Worker{Name: "quota", Kind: "claude", Status: "working", Conv: c.convKey("om_root"), Thread: req.Thread, ConvTrigger: req.ID, OwnerSession: true}
			sp.st.Workers[w.Name] = w
			// Simulate a crash after the outbox commit but before the worker state was saved.
			if err := saveState(sp.db, sp.st, nil); err != nil {
				t.Fatal(err)
			}
			sp.failWorkerHardQuota(t.Context(), w, larkQuotaDiagnostic)
			outs := h.store.outs("conv = ?", c.ID)
			if len(outs) != 1 || outs[0].State != outPending || outs[0].Footer != "AI" {
				t.Fatalf("offline notices: %+v", outs)
			}
			notice := outs[0]
			closeHub()

			sp, h, _, closeAgain := openLarkxProgressFixtureOnDir(t, dir, mock)
			defer closeAgain()
			r := h.run(larkxID)
			delete(h.runs, larkxID)
			w = sp.st.Workers[w.Name]
			req = sp.st.trigger(req.ID)
			if w == nil || req == nil || w.ConvTrigger != req.ID {
				t.Fatal("lost request on restart")
			}
			sp.failWorkerHardQuota(t.Context(), w, larkQuotaDiagnostic)
			switch state {
			case "acted":
				if _, err := recordTriggerAction(sp.db, req.ID, "larkx.send_message", sp.now()); err != nil {
					t.Fatal(err)
				}
			case "drafted":
				queueDraftFor(t, h, c.ID, "quota", req)
			case "answered":
				if _, err := h.sendOut(req.Thread, "answer", extproto.KindAnswer, runInfo{}, req.ID); err != nil {
					t.Fatal(err)
				}
			case "failed again":
				req.ConvAttempt++
				next := &Worker{Name: "retry", Kind: "claude", Status: "working", Conv: w.Conv, Thread: req.Thread, ConvTrigger: req.ID, ConvAttempt: req.ConvAttempt, OwnerSession: true}
				sp.st.Workers[next.Name] = next
				sp.failWorkerHardQuota(t.Context(), next, larkQuotaDiagnostic)
			case "retried":
				req.ConvAttempt++
			case "cancelled":
				req.CancelReason = "recalled"
			}
			h.retryPendingSends(r)
			h.retryPendingSends(r)
			sp.failWorkerHardQuota(t.Context(), w, larkQuotaDiagnostic)
			h.retryPendingSends(r)
			mock.mu.Lock()
			defer mock.mu.Unlock()
			count := 0
			for _, send := range mock.sends {
				if send.Kind != extproto.KindProgress {
					continue
				}
				count++
				if send.Ref != notice.Ref || send.ReplyTo != req.Ref || send.ReplyMode != "comment" || send.Footer != "AI" || send.Chat != c.Chat {
					t.Fatalf("wrong send %+v", send)
				}
				if send.Text != wantLarkQuotaText+"\n\n"+send.Footer {
					t.Fatalf("wrong quota notice text: %q", send.Text)
				}
			}
			want := 0
			if state == "pending" || state == "failed again" {
				want = 1
			}
			if count != want {
				t.Fatalf("got %d notices after %s, sends=%+v out=%+v", count, state, mock.sends, h.store.out(notice.Ref))
			}
		})
	}
}

func TestLarkQuotaStopDecision(t *testing.T) {
	const done = `{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":"FINAL"}}` + "\n"
	for _, mode := range replayModes {
		for _, outcome := range []string{"switch", "late answer", "no backup"} {
			t.Run(mode+"/"+outcome, func(t *testing.T) {
				e := newReplayEnv(t, "")
				e.trig.Action, e.trig.Ref = "respond", "om_original"
				e.log(e.turn() + codexFailedLine)
				switch outcome {
				case "late answer":
					e.f.beforeClose = func() { e.log(e.turn() + codexFailedLine + codexConvAssistantLine("FINAL") + done) }
				case "no backup":
					e.sp.st.Settings.DispatchFailover.Chain = []RouterFallbackTarget{{ID: "d1", Enabled: true, Kind: "codex", Alias: "cx"}}
				}
				e.auto(mode)
				outs := e.h.store.outs("conv = ?", e.conv.ID)
				switch outcome {
				case "switch":
					if len(outs) != 0 || e.trig.ConvAttempt != 1 || e.trig.Status != "queued" {
						t.Fatalf("switch: %d sends, attempt %d, status %s", len(outs), e.trig.ConvAttempt, e.trig.Status)
					}
				case "late answer":
					if len(outs) != 1 || outs[0].Kind != extproto.KindAnswer || !strings.Contains(outs[0].Text, "FINAL") {
						t.Fatalf("want only the late answer, got %+v", outs)
					}
				case "no backup":
					if len(outs) != 1 || !outs[0].NoAnswer || outs[0].ReplyTo != e.trig.Ref {
						t.Fatalf("want one failure notice, got %+v", outs)
					}
				}
			})
		}
	}
}

func TestLarkQuotaAfterSendTool(t *testing.T) {
	for _, mode := range replayModes {
		for _, result := range []string{"failed", "succeeded", "uncertain"} {
			t.Run(mode+"/"+result, func(t *testing.T) {
				e := newReplayEnv(t, "")
				e.trig.Action, e.trig.Ref, e.w.InstanceID = "respond", "om_original", "inst"
				var actions, notices atomic.Int32
				attachContextFakeLarkx(t, e.h, loadBuiltinLarkxManifest(t, e.h), func(_ context.Context, method string, raw json.RawMessage) (any, error) {
					switch method {
					case extproto.MActionsDo:
						actions.Add(1)
						switch result {
						case "failed":
							return nil, extproto.Errorf(extproto.ErrCannotSend, "无法连接主站")
						case "uncertain":
							return nil, extproto.Errorf(extproto.ErrInternal, "结果不明")
						}
						return extproto.ActionResult{Text: "ok"}, nil
					case extproto.MChannelSend:
						notices.Add(1)
						var send extproto.Send
						if err := json.Unmarshal(raw, &send); err != nil || send.Chat != e.conv.Chat || send.ReplyTo != e.trig.Ref || send.Kind != extproto.KindProgress {
							t.Errorf("unexpected send %s: %v", raw, err)
						}
						return extproto.SendResult{MessageID: "om_notice"}, nil
					}
					return nil, extproto.Errorf(extproto.ErrInternal, "unexpected %s", method)
				})
				mux := http.NewServeMux()
				e.srv.superRoutes(mux)
				e.srv.extRoutes(mux)
				token := issueWorkerTokenForTest(t, e.sp, e.w)
				resp := scopedCall(mux, http.MethodPost, "/api/super/ext/larkx/do", token, map[string]any{"action": "send_message", "args": map[string]any{"chat": e.conv.Chat, "text": "hello"}})
				if actions.Load() != 1 || (resp.Code == http.StatusOK) != (result == "succeeded") {
					t.Fatalf("send_message: %d calls, HTTP %d %s", actions.Load(), resp.Code, resp.Body)
				}
				e.h.mu.Lock()
				r := e.h.runs[larkxID]
				delete(e.h.runs, larkxID)
				e.h.mu.Unlock()
				tool := codexToolCallLine("c1", "shell", map[string]any{"command": []string{"duomu", "ext", "larkx", "send_message"}})
				e.log(e.turn() + tool + codexFailedLine)
				e.auto(mode)
				e.wantStay(result)
				e.h.mu.Lock()
				e.h.runs[larkxID] = r
				e.h.mu.Unlock()
				e.h.retryPendingSends(r)
				e.h.retryPendingSends(r)
				var want int32
				if result == "failed" {
					want = 1
				}
				if actions.Load() != 1 || notices.Load() != want {
					t.Fatalf("send_message calls=%d, notices=%d, want 1 and %d", actions.Load(), notices.Load(), want)
				}
			})
		}
	}
}

func TestLarkQuotaRetriesExhausted(t *testing.T) {
	for _, msg := range []string{"429 Too Many Requests", "429 rate_limit_error: This request would exceed your account's rate limit", "429 All credentials for model claude-opus are cooling down", "429 RESOURCE_EXHAUSTED: Resource has been exhausted (e.g. check quota)."} {
		t.Run(msg, func(t *testing.T) {
			e := newReplayEnv(t, "")
			e.trig.Action, e.trig.Ref, e.trig.ConvManualChannel = "respond", "om_original", true
			e.f.mu.Lock()
			e.f.panes[e.pane].screen = "API Error: " + msg + "\n❯"
			e.f.mu.Unlock()
			e.log(e.turn())
			for i := range 3 {
				e.sp.workerSettled(t.Context(), e.w, false)
				if e.w.ResumeAt.IsZero() || len(e.h.store.outs("conv = ?", e.conv.ID)) != 0 {
					t.Fatalf("expected silent retry %d", i+1)
				}
				e.w.ResumeAt = time.Time{}
			}
			e.sp.workerSettled(t.Context(), e.w, false)
			e.wantQuotaNotice()
		})
	}
}

func (e *replayEnv) wantQuotaNotice() {
	e.t.Helper()
	outs := e.h.store.outs("conv = ?", e.conv.ID)
	if len(outs) != 1 || !outs[0].NoAnswer || outs[0].ReplyTo != e.trig.Ref || e.retryCards() != 1 {
		e.t.Fatalf("want one notice and one card, got %d notices, %d cards", len(outs), e.retryCards())
	}
}

func TestLarkQuotaBackupLaunchFails(t *testing.T) {
	for _, mode := range append([]string{"model"}, replayModes...) {
		t.Run(mode, func(t *testing.T) {
			e := newReplayEnv(t, "")
			e.trig.Action, e.trig.Ref = "respond", "om_original"
			e.sp.st.Settings.DispatchFailover.Chain = []RouterFallbackTarget{{ID: "d2", Enabled: true, Kind: "codex", Alias: "cx2"}}
			e.log(e.turn() + codexFailedLine)
			if mode == "model" {
				if !e.sp.tryAutoFallbackConv(e.w, e.trig, "API Error: unsupported model") {
					t.Fatal("model error did not switch")
				}
			} else {
				e.auto(mode)
			}
			if !e.queued() || len(e.h.store.outs("conv = ?", e.conv.ID)) != 0 {
				t.Fatal("expected silent switch")
			}
			e.f.mu.Lock()
			e.f.createError = &HerdrError{Code: "internal", Message: "cannot create"}
			e.f.startError = &HerdrError{Code: "internal", Message: "cannot start"}
			e.f.mu.Unlock()
			e.launch()
			if e.trig.Status != "failed" {
				t.Fatalf("status %s", e.trig.Status)
			}
			if mode == "model" {
				if len(e.h.store.outs("conv = ?", e.conv.ID)) != 0 {
					t.Fatal("model failure sent a quota notice")
				}
				return
			}
			e.wantQuotaNotice()
		})
	}
}

func TestLarkQuotaReminderDraft(t *testing.T) {
	for _, mode := range replayModes {
		t.Run(mode, func(t *testing.T) {
			e := newReplayEnv(t, "")
			e.trig.Action, e.trig.Ref, e.w.InstanceID = "respond", "om_original", "inst"
			mux := http.NewServeMux()
			e.srv.superRoutes(mux)
			token := issueWorkerTokenForTest(t, e.sp, e.w)
			resp := scopedCall(mux, http.MethodPost, "/api/super/reply", token, map[string]any{"thread": mainThread, "text": "draft ready", "inbox": inboxHrefForThread(e.trig.Thread), "draft": "hello"})
			if resp.Code != http.StatusOK {
				t.Fatalf("draft: %d %s", resp.Code, resp.Body)
			}
			entries := e.sp.st.Entries
			if len(entries) == 0 || entries[len(entries)-1].InboxReminder == nil || entries[len(entries)-1].InboxReminder.DraftFor != e.trig.ID {
				t.Fatal("direct draft lost its request")
			}
			e.log(e.turn() + codexToolCallLine("c1", "shell", map[string]any{"command": []string{"duomu", "reply"}}) + codexFailedLine)
			e.auto(mode)
			if outs := e.h.store.outs("conv = ?", e.conv.ID); len(outs) != 0 {
				t.Fatalf("got %d notices after draft", len(outs))
			}
		})
	}
}

// The hub sends the approved message before handing the remaining work to
// the assistant. Its receipt must survive a later quota error unchanged.
func TestLarkQuotaAfterDirectConfirm(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		mixed   bool
		notices int
	}{
		{"succeeded", nil, false, 0},
		{"uncertain", extproto.Errorf(extproto.ErrInternal, "结果不明"), false, 0},
		{"failed", extproto.Errorf(extproto.ErrCannotSend, "飞书拒收"), false, 1},
		{"partial success", extproto.Errorf(extproto.ErrCannotSend, "飞书拒收"), true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDirectConfirm(t)
			wantCalls := []string{"part one"}
			calls := []directCall{sendElsewhere("part one")}
			if tc.mixed {
				wantCalls = append(wantCalls, "part two")
				calls = append(calls, sendElsewhere("part two"))
			}
			d.fail[wantCalls[len(wantCalls)-1]] = tc.err
			d.asks("/ai 整理一下，发给elsewhere群", calls...)
			id := d.arrives("/ai 确认")
			request := d.waitStatus(id, "queued")
			d.waitReply()
			waitFor(t, "receipt saved", func() bool { return d.request(id).OwnerTold != "" })
			receipt := d.h.store.out(d.request(id).OwnerTold)
			if receipt == nil || receipt.Kind != extproto.KindProgress || receipt.ReplyTo != id || receipt.ReplyMode != "comment" ||
				receipt.Footer == "" || !strings.HasSuffix(receipt.Text, receipt.Footer) {
				t.Fatalf("wrong confirmation receipt: %+v", receipt)
			}

			d.sp.mu.Lock()
			req := d.sp.triggerInMemoryLocked(request.ID)
			req.Status, req.WaitForConvWorker, req.ConvManualChannel = "delivered", false, true
			w := d.sp.st.Workers["w"] // the assistant that requested confirmation
			w.PaneID, w.Kind, w.Status, w.ConvTrigger = "", "claude", "working", req.ID
			d.sp.mu.Unlock()
			d.sp.failWorkerHardQuota(t.Context(), w, larkQuotaDiagnostic)
			d.sp.failWorkerHardQuota(t.Context(), w, larkQuotaDiagnostic)
			if got := d.texts(); !slices.Equal(got, wantCalls) {
				t.Fatalf("confirmed actions must run once, got %q, want %q", got, wantCalls)
			}
			notices := 0
			for _, o := range d.h.store.outs("conv = ?", receipt.Conv) {
				if o.Trigger == request.ID && o.Ref != receipt.Ref {
					if !o.NoAnswer || o.ReplyTo != id || o.ReplyMode != "comment" {
						t.Fatalf("unexpected reply: %+v", o)
					}
					waitFor(t, "quota notice sent", func() bool {
						delivered := d.h.store.out(o.Ref)
						return delivered != nil && delivered.State == extproto.DeliverySent
					})
					notices++
				}
			}
			if notices != tc.notices {
				t.Fatalf("got %d quota notices, want %d", notices, tc.notices)
			}
		})
	}
}
