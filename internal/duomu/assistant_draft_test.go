package duomu

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const assistantDraftThread = "ext:larkx:group#1001"

// assistantDraft has a group's assistant ask for a draft in its turn, which then
// ends with only a word that it is on it.
func assistantDraft(t *testing.T, f *ownerConfirmFixture, owner bool) (*Trigger, inboxDraft) {
	t.Helper()
	request := f.receives(owner, "/ai 根据群里讨论拟一条进度说明给我审核，先别发给客户", func(in *incomingMsg) { in.Topic = "1001" })
	if request == nil {
		t.Fatal("no request")
	}
	w := assistantFor(request)
	w.Thread, w.Conv, w.OwnerSession = assistantDraftThread, "larkx:group#1001", owner
	d := decodeDraftAction(t, f.do(w, larkActionDraftMessage, map[string]any{"chat": "group"}))
	if d.Status != "pending" {
		t.Fatalf("draft = %+v", d)
	}
	f.sp.mu.Lock()
	f.sp.st.Workers["w"].ConvTrigger = "" // as the end of the turn leaves it
	f.sp.mu.Unlock()
	return request, d
}

func (f *ownerConfirmFixture) mainReplies() (out []*Entry) {
	f.sp.mu.Lock()
	defer f.sp.mu.Unlock()
	for _, e := range f.sp.st.Entries {
		if e.Role == "collie" && e.Thread == mainThread {
			out = append(out, e)
		}
	}
	return out
}

func TestAssistantDraftReachesItsOwnerOnce(t *testing.T) {
	const text = "接口已联调完，明天上午提测。"
	f := newOwnerConfirmFixture(t)
	_, d := assistantDraft(t, f, true)
	fillRouterDraft(t, f.sp, d.ID, text, 200)
	fillRouterDraft(t, f.sp, d.ID, text, 404)
	f.h.advanceActionDrafts(time.Now().Add(time.Minute))

	got := f.mainReplies()
	if len(got) != 1 {
		t.Fatalf("the main chat got %d cards, want 1", len(got))
	}
	rem := got[0].InboxReminder
	if rem == nil || rem.Draft != text || rem.Href != "#/inbox/larkx/group/1001" || rem.DraftID != d.ID || !rem.DirectSend || !got[0].Check {
		t.Fatalf("card = %+v, reminder %+v", got[0], rem)
	}
	if v, ok := f.sp.s.draftView(got[0].ID); !ok || !v.Sendable || !strings.Contains(v.Footer, "AI") {
		t.Fatalf("the card cannot be sent: %+v", v)
	}
	if outs := f.h.store.outs("conv = ?", d.Conv); len(outs) != 0 || len(f.sent) != 0 {
		t.Fatalf("something went to the group: %+v %+v", outs, f.sent)
	}
	if receipts := draftReceipts(t, f.sp, d.ID); len(receipts) != 0 {
		t.Fatalf("the assistant was woken for nothing it may say: %+v", receipts)
	}
	// It is in the database with the draft, so a restart neither loses nor repeats it.
	var saved []*Entry
	if err := loadRows(f.sp.db, `SELECT data FROM entries WHERE data->'inbox_reminder'->>'draft_id'=?`, func(e *Entry) { saved = append(saved, e) }, d.ID); err != nil || len(saved) != 1 {
		t.Fatalf("saved %d cards, %v", len(saved), err)
	}
}

func TestAssistantDraftThatFailedIsSaid(t *testing.T) {
	f := newOwnerConfirmFixture(t)
	assistantDraft(t, f, true)
	f.h.advanceActionDrafts(time.Now().Add(draftTimeout + time.Second))
	f.h.advanceActionDrafts(time.Now().Add(draftTimeout + time.Minute))
	got := f.mainReplies()
	if len(got) != 1 || !strings.Contains(got[0].Text, draftExpired) || got[0].InboxReminder == nil || got[0].InboxReminder.Draft != "" {
		t.Fatalf("main chat = %+v", got)
	}
}

// What a colleague asked for is theirs: its text does not come to your chat.
func TestAssistantDraftForAColleagueStaysOut(t *testing.T) {
	f := newOwnerConfirmFixture(t)
	request, d := assistantDraft(t, f, false)
	fillRouterDraft(t, f.sp, d.ID, "同事要的草稿", 200)
	if got := f.mainReplies(); len(got) != 0 {
		t.Fatalf("main chat = %+v", got[0])
	}
	if r := draftReceipts(t, f.sp, d.ID); len(r) != 1 || r[0].DraftRequest.ID != request.ID {
		t.Fatalf("receipts = %+v", r)
	}
	if outs := f.h.store.outs("conv = ?", d.Conv); len(outs) != 0 {
		t.Fatalf("something went to the group: %+v", outs)
	}
}

// A turn that said nothing but has a draft being written did not fail.
func TestNoAnswerNoticeWaitsForADraft(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		notice      bool
	}{{"no draft", "", true}, {"being written", "pending", false}, {"written already", "done", false}, {"draft failed", "error", false}} {
		t.Run(tc.name, func(t *testing.T) {
			s, fake, pane := chatServer(t, 0, "claude")
			sp, h, _ := newExtTestHubOn(t, s)
			sp.transcripts = map[string]*transcript{}
			withLog(t, sp, fake.panes[pane])
			request := larkNoAnswerRequest(t, sp, h, "worker")
			w := &Worker{Name: "worker", Kind: "claude", Thread: request.Thread, PaneID: pane, Conv: "larkx:example", Status: "done", Session: "5e55-1d", ConvTrigger: request.ID}
			sp.st.Workers[w.Name] = w
			appendLog(t, fake.panes[pane].log, `{"type":"user","message":{"content":"[collie] 1 new event\n\n#`+request.ID+` · ext:larkx · 10:00\n  question"}}`+"\n"+
				`{"type":"assistant","message":{"stop_reason":"refusal","content":[]}}`+"\n")
			fake.panes[pane].screen = "❯"
			if tc.state != "" {
				c := &draftContinuation{Target: w.Name, Thread: request.Thread, Request: &draftRequestAnchor{request.ID, request.Source}}
				d, err := h.queueActionDraft(w.Conv, "Duomu", routerName, "起草", c, nil, "")
				if err != nil {
					t.Fatal(err)
				}
				switch tc.state {
				case "done":
					h.completeDraft(d.ID, "草稿", "")
				case "error":
					h.completeDraft(d.ID, "", "起草失败")
				}
			}
			sp.workerSettled(t.Context(), w, false)
			outs := h.store.outs("conv = ?", w.Conv)
			if tc.notice {
				checkLarkNoAnswer(t, outs, request)
			} else if len(outs) != 0 || w.RuntimeError {
				t.Fatalf("told that nothing was answered: %+v, error %q", outs, w.LastError)
			}
			if w.ConvTrigger != "" {
				t.Fatalf("the turn is still open: %q", w.ConvTrigger)
			}
		})
	}
}

// queueDraft has the fixture's assistant ask for a draft in its open turn.
func (f *settleFixture) queueDraft(t *testing.T) *inboxDraft {
	t.Helper()
	c := &draftContinuation{Target: f.w.Name, Thread: f.request.Thread, Request: &draftRequestAnchor{f.request.ID, f.request.Source}}
	d, err := f.h.queueActionDraft(f.w.Conv, "Duomu", routerName, "起草", c, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func (f *settleFixture) chatKind(kind string) {
	f.h.store.mu.Lock()
	f.h.store.convs[f.w.Conv].Kind = kind
	f.h.store.mu.Unlock()
}

// Where others read the chat, a request with a draft gets nothing else there,
// however its turn ends. Your chat with yourself still gets the words, and so
// does every chat when no draft was asked for.
func TestDraftRequestSaysNothingToOthers(t *testing.T) {
	const words = "正在起草，稍后给你看。"
	silent := `{"type":"assistant","message":{"stop_reason":"refusal","content":[]}}` + "\n"
	settle := func(t *testing.T, f *settleFixture) { f.settle(t) }
	exit := func(t *testing.T, f *settleFixture) {
		f.pane.kind = ""
		f.w.Cwd = "/tmp"
		f.w.markEnded(time.Now())
		f.w.Status, f.w.CompletionSeq = "failed", 1
		f.sp.workerDead(t.Context(), f.w)
	}
	for _, end := range []struct {
		name, turn, failed, want string
		by                       func(*testing.T, *settleFixture)
	}{
		{"words", ended("claude", words), "", words, settle},
		{"words after the draft failed", ended("claude", words), "起草失败", words, settle},
		{"exit", ended("claude", words), "", words, exit},
		{"nothing after the draft failed", silent, "起草失败", "这次模型没有回答", settle},
	} {
		for _, chat := range []struct {
			kind   string
			others bool
		}{{chatGroup, true}, {"p2p", true}, {chatSelf, false}} {
			for _, drafted := range []bool{true, false} {
				name := end.name + "/" + chat.kind
				if !drafted {
					name += "/no draft"
				}
				t.Run(name, func(t *testing.T) {
					f := newSettleFixture(t, "claude", false)
					f.chatKind(chat.kind)
					if drafted {
						if d := f.queueDraft(t); end.failed != "" {
							f.h.completeDraft(d.ID, "", end.failed)
						}
					}
					f.write(end.turn)
					end.by(t, f)
					outs := f.h.store.outs("conv = ?", f.w.Conv)
					if drafted && chat.others {
						if len(outs) != 0 {
							t.Fatalf("the chat got %q", outs[0].Text)
						}
					} else if len(outs) != 1 || !strings.HasPrefix(outs[0].Text, end.want) {
						t.Fatalf("the chat got %+v, want %q", outs, end.want)
					}
					if f.w.ConvTrigger != "" || drafted && chat.others && f.w.RuntimeError {
						t.Fatalf("turn %q open, error %q", f.w.ConvTrigger, f.w.LastError)
					}
				})
			}
		}
	}
}

// Nor do its own replies or the "still working" note get through; a retry of the
// request, which may answer without a draft, starts over.
func TestDraftRequestReplyAndRetry(t *testing.T) {
	f := newSettleFixture(t, "claude", false)
	f.chatKind(chatGroup)
	d := f.queueDraft(t)
	if _, err := f.h.sendOutMessage(f.request.Thread, "先说一声", "answer", runInfo{}, f.request.ID, nil, nil); err == nil {
		t.Fatal("the assistant's reply went to the group")
	}
	now := f.sp.now()
	f.sp.mu.Lock()
	f.request.Status = "delivered"
	f.w.Status, f.w.BusySince, f.w.ConvStartedAt = "working", now.Add(-time.Hour), now.Add(-time.Hour)
	f.sp.mu.Unlock()
	f.sp.sendConvProgress()
	if outs := f.h.store.outs("conv = ?", f.w.Conv); len(outs) != 0 {
		t.Fatalf("the group got %+v", outs[0])
	}
	f.h.completeDraft(d.ID, "草稿", "")
	saved, err := triggerByID(f.sp.db, f.request.ID)
	if err != nil || saved == nil || !saved.DraftToMain {
		t.Fatalf("a restart would forget it: %+v, %v", saved, err)
	}
	f.sp.mu.Lock()
	ok := f.sp.requeueConvTriggerLocked(f.request, convChannelTarget{}, false)
	f.sp.mu.Unlock()
	if !ok || f.request.DraftToMain {
		t.Fatal("a retry cannot start over")
	}
}

// You answered while the draft was being written: the card says so, and sending
// it asks once more.
func TestAssistantDraftSeesYourAnswerMeanwhile(t *testing.T) {
	for _, tc := range []struct {
		name string
		at   time.Duration // from when the drafting started
		want bool
	}{{"meanwhile", time.Second, true}, {"before it", -time.Second, false}} {
		t.Run(tc.name, func(t *testing.T) {
			x := newDraftEnv(t)
			started := time.Now().Add(-10 * time.Second).UTC().Round(0)
			if _, _, err := x.h.fileIncoming(x.h.cat[larkxID], incomingMsg{Chat: "g1", ChatName: "发布值班群", ChatKind: chatGroup, ID: "mine",
				Mine: true, Text: "我来盯", At: started.Add(tc.at), Live: true}); err != nil {
				t.Fatal(err)
			}
			e, _, err := x.sp.reply(mainThread, "回复草稿", "", nil, true, &inboxReminder{Href: "#/inbox/larkx/g1", Draft: "今晚我盯", DraftID: "d1", DirectSend: true,
				Run: runInfo{Agent: "Codex", StartedAt: started}}, nil, "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			if v := x.view(e.ID); v.Replied != tc.want {
				t.Fatalf("the card says replied %v, want %v", v.Replied, tc.want)
			}
			rec := x.reply(map[string]any{"id": x.conv, "text": "今晚我盯", "reminder_entry_id": e.ID, "draft_direct": true})
			if refused := rec.Code == http.StatusConflict && strings.Contains(rec.Body.String(), "draft_replied"); refused != tc.want || x.sentCount("今晚我盯") != map[bool]int{true: 0, false: 1}[tc.want] {
				t.Fatalf("send: %d %s, sent %q", rec.Code, rec.Body, x.sentTexts())
			}
		})
	}
}

// Each browser gets the card's line in the language its page shows; the prefix
// every decision has stays as it is.
func TestAssistantDraftPushFollowsTheLanguage(t *testing.T) {
	for _, tc := range []struct{ name, failed, zh, en string }{
		{"written", "", "回复草稿", "Reply draft"},
		{"failed", draftAuthCanceled, "你要的回复草稿没写成：" + draftAuthCanceled, "Couldn't write the reply draft you asked for: Access to this conversation changed, so the draft was cancelled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOwnerConfirmFixture(t)
			ps := newPushService(t)
			wp, err := newWebPush(f.sp.db)
			if err != nil {
				t.Fatal(err)
			}
			wp.client = ps.srv.Client()
			f.sp.push = wp
			for _, lang := range []string{"", "zh", "en"} {
				sub := ps.sub("/"+lang, "")
				body := `{"endpoint":"` + sub.Endpoint + `","keys":{"p256dh":"` + sub.P256dh + `","auth":"` + sub.Auth + `"},"lang":"` + lang + `"}`
				rec := httptest.NewRecorder()
				f.sp.s.pushSubscribe(rec, httptest.NewRequest("POST", "/api/push/subscribe", strings.NewReader(body)))
				if rec.Code != 200 {
					t.Fatalf("subscribe: %d %s", rec.Code, rec.Body)
				}
			}
			_, d := assistantDraft(t, f, true)
			f.h.completeDraft(d.ID, "草稿", tc.failed)
			flushTestNotifications(f.sp)
			got := map[string]int{}
			for _, n := range ps.waitPush(3) {
				if strings.HasPrefix(n.Body, "Duomu ") {
					_, line, _ := strings.Cut(n.Body, "\n")
					got[line]++
				}
			}
			if len(got) != 2 || got[tc.zh] != 2 || got[tc.en] != 1 {
				t.Fatalf("pushed %v", got)
			}
		})
	}
}
