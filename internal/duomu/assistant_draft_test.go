package duomu

import (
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
	if rem == nil || rem.Draft != text || rem.Href != "#/inbox/larkx/group/1001" || rem.DraftID != d.ID || !got[0].Check {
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
	}{{"no draft", "", true}, {"being written", "pending", false}, {"written already", "done", false}, {"draft failed", "error", true}} {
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
