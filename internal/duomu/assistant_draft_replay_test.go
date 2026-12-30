package duomu

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
)

// The replay gate itself holds back a request whose draft is written or on its
// way, whoever asks it.
func TestDraftedRequestIsHeldByTheReplayGate(t *testing.T) {
	for name, draft := range map[string]func(*draftEnv, *Trigger){
		"being written": func(x *draftEnv, r *Trigger) { x.queueFor(r) },
		"written":       func(x *draftEnv, r *Trigger) { x.writes(r, "进度说明") },
	} {
		t.Run(name, func(t *testing.T) {
			x, request, _ := newDraftRetryEnv(t)
			blocked := func() bool {
				x.sp.mu.Lock()
				defer x.sp.mu.Unlock()
				return x.sp.convAutoReplayBlockedLocked(request)
			}
			if blocked() {
				t.Fatal("held back before it had a draft")
			}
			if draft(x, request); !blocked() {
				t.Fatal("it may run again")
			}
		})
	}
}

// Words its turn left unsent may not go out either: a retry by hand runs the
// request again, every time, instead of failing to send them.
func TestDraftRetriedByHandLeavesOldWordsUnsent(t *testing.T) {
	x, request, w := newDraftRetryEnv(t)
	x.writes(request, "进度说明")
	for range 2 {
		x.sp.mu.Lock()
		request.Status, request.ConvChannel, request.ConvUnsentAnswer = "failed", nil, "旧答案"
		delete(x.sp.st.Workers, w.Name)
		x.sp.mu.Unlock()
		rec := httptest.NewRecorder()
		x.sp.s.superConvRetryChannel(rec, httptest.NewRequest("POST", "/api/super/conv/retry-channel",
			strings.NewReader(fmt.Sprintf(`{"trigger_id":%q,"channel_id":"backup1"}`, request.ID))))
		if rec.Code != 202 || strings.Contains(rec.Body.String(), "answer_sent") || request.Status != "queued" {
			t.Fatalf("retry: %d %s, the request is %q", rec.Code, rec.Body, request.Status)
		}
	}
	x.staysSilent(request)
}

// A retry that writes no new draft may not speak in the group, so its owner gets
// what it said in the main chat, and can try again from there.
func TestDraftRetryWithoutANewDraftTellsItsOwner(t *testing.T) {
	const words = "上次那份就可以，不用再写。"
	for _, tc := range []struct {
		name, turn string
		drafts     bool
		want, en   string
	}{
		{"words", ended("claude", words), false, "这次没有写出新草稿。助手说：\n\n" + words, "No new draft was written this time. The assistant said: " + words},
		{"nothing", silentTurn, false, "这次没有写出新草稿。", "No new draft was written this time."},
		{"a new draft", ended("claude", words), true, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSettleFixture(t, "claude", false)
			f.chatKind(chatGroup)
			f.h.completeDraft(f.queueDraft(t).ID, "进度说明", "")
			f.sp.mu.Lock()
			f.sp.st.Settings.WorkerKind = "claude"
			f.sp.requeueConvTriggerLocked(f.request, convChannelTarget{Manual: true}, false, false)
			f.request.Status, f.request.ConvChannel = "delivered", nil
			f.w.ConvTrigger, f.w.ConvAttempt = f.request.ID, f.request.ConvAttempt
			f.sp.mu.Unlock()
			if tc.drafts {
				f.queueDraft(t)
			}
			f.write(tc.turn)
			f.settle(t)
			f.sp.mu.Lock()
			said := filterEntries(f.sp.st.Entries, func(e *Entry) bool { return e.Thread == mainThread && e.Tone == "error" })
			f.sp.mu.Unlock()
			if outs := f.h.store.outs("conv = ?", f.w.Conv); len(outs) != 0 {
				t.Fatalf("the group got %q", outs[0].Text)
			}
			if tc.want == "" {
				if len(said) != 0 {
					t.Fatalf("the main chat got %q", said[0].Text)
				}
				return
			}
			if len(said) != 1 || said[0].Text != tc.want || said[0].RetryTrigger != f.request.ID || assistantDraftEnglish(said[0]) != tc.en {
				t.Fatalf("the main chat got %d cards: %+v", len(said), said)
			}
			rec := httptest.NewRecorder()
			f.sp.s.superConvRetryChannel(rec, httptest.NewRequest("POST", "/api/super/conv/retry-channel",
				strings.NewReader(fmt.Sprintf(`{"trigger_id":%q,"worker":%q,"channel_id":"default"}`, f.request.ID, f.w.Name))))
			if rec.Code != 202 {
				t.Fatalf("trying again: %d %s", rec.Code, rec.Body)
			}
		})
	}
}
