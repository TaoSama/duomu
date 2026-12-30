package duomu

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/TaoSama/duomu/internal/extproto"
)

func (f *ownerConfirmFixture) add(w Worker) (*Worker, string) {
	f.t.Helper()
	w.PaneID, w.InstanceID = w.Name+":p1", uuid.NewString()
	f.sp.mu.Lock()
	f.sp.st.Workers[w.Name] = &w
	f.sp.mu.Unlock()
	return &w, issueWorkerTokenForTest(f.t, f.sp, &w)
}

func (f *ownerConfirmFixture) post(token, path string, body map[string]any) (int, string) {
	f.t.Helper()
	rec := scopedCall(f.mux, http.MethodPost, path, token, body)
	return rec.Code, rec.Body.String()
}

// report has the worker finish and returns the event the Router gets.
func (f *ownerConfirmFixture) report(worker, text string) *Trigger {
	f.t.Helper()
	if err := f.sp.Report(f.t.Context(), worker, text); err != nil {
		f.t.Fatal(err)
	}
	f.sp.mu.Lock()
	defer f.sp.mu.Unlock()
	return f.sp.st.Triggers[len(f.sp.st.Triggers)-1]
}

// topicAnswers lists what the topic was sent as answers to request.
func (f *ownerConfirmFixture) topicAnswers(request string) (texts []string) {
	for _, o := range f.h.store.outs(`conv = ?`, "larkx:group") {
		if o.Trigger == request && o.Kind == extproto.KindAnswer {
			texts = append(texts, o.Text)
		}
	}
	return texts
}

// The owner asks, the assistant says it is on it and dispatches; the result
// comes back to the same message once.
func TestOwnerFeishuDispatchedResultComesBackOnce(t *testing.T) {
	f := newOwnerConfirmFixture(t)
	f.h.store.update("larkx:group", func(c *InboxConv) { c.Handler = handlerAgent })
	asked := f.says(true, "/ai 查一下线上版本")
	if !asked.WaitForConvWorker {
		t.Fatalf("not for the conversation's assistant: %+v", asked)
	}
	mine := assistantFor(asked)
	mine.Name = "mine"
	_, token := f.add(mine)
	if _, err := f.h.sendOut(confirmThread, "已经派出去查", extproto.KindAnswer, runInfo{Worker: "mine"}, asked.ID); err != nil {
		t.Fatal(err)
	}
	// What POST /api/super/spawn starts, whatever thread the caller names.
	child, _ := f.add(Worker{Name: "child", Kind: "claude", Thread: mainThread, LarkRequestTrigger: asked.ID, CreatedAt: time.Now()})
	if code, body := f.post(token, "/api/super/send", map[string]any{"to": "child", "text": "顺便看下时间"}); code != http.StatusAccepted {
		t.Fatalf("send to its own worker = %d %s", code, body)
	}
	report := f.report(child.Name, "线上是 v9")
	if report.Source != "worker" || report.LarkRequestTrigger != asked.ID {
		t.Fatalf("report %+v", report)
	}
	reply := map[string]any{"thread": confirmThread, "re": report.ID, "text": "线上是 v9"}
	if code, body := f.post(f.h.s.token, "/api/super/reply", reply); code != http.StatusOK {
		t.Fatalf("passing the result on = %d %s", code, body)
	}
	if code, body := f.post(f.h.s.token, "/api/super/reply", reply); code == http.StatusOK {
		t.Fatalf("passed on twice: %s", body)
	}
	got := f.topicAnswers(asked.ID)
	if len(got) != 2 || !slices.ContainsFunc(got, func(s string) bool { return strings.Contains(s, "线上是 v9") }) {
		t.Fatalf("topic got %q", got)
	}
	if dup, err := hasActiveTriggerAnswerExec(f.sp.db, "larkx:group", asked.ID); err != nil || !dup {
		t.Fatalf("the assistant's own answer is no longer recorded: %t %v", dup, err)
	}
}

// A result that beats the assistant's own answer does not take its place.
func TestOwnerFeishuResultBeforeTheAnswer(t *testing.T) {
	f := newOwnerConfirmFixture(t)
	f.h.store.update("larkx:group", func(c *InboxConv) { c.Handler = handlerAgent })
	asked := f.says(true, "/ai 查一下")
	child, _ := f.add(Worker{Name: "child", Kind: "claude", Thread: mainThread, LarkRequestTrigger: asked.ID, CreatedAt: time.Now()})
	report := f.report(child.Name, "查好了")
	for _, send := range []struct{ text, re string }{{"查好了", report.ID}, {"已经派出去", asked.ID}} {
		if _, err := f.h.sendOut(confirmThread, send.text, extproto.KindAnswer, runInfo{}, send.re); err != nil {
			t.Fatalf("%s: %v", send.text, err)
		}
	}
	if got := f.topicAnswers(asked.ID); len(got) != 2 {
		t.Fatalf("topic got %q", got)
	}
}

func TestOwnerFeishuTimerGoesThroughTheMainChat(t *testing.T) {
	f := newOwnerConfirmFixture(t)
	asked := f.says(true, "/ai 一小时后提醒我")
	theirs, _ := f.add(Worker{Name: "theirs", Thread: confirmThread, Conv: "larkx:group#root_1", Status: "idle"})
	mine := assistantFor(asked)
	mine.Name = "mine"
	_, token := f.add(mine)
	f.sp.mu.Lock()
	f.sp.threadLocked(confirmThread).Subscribers = []string{theirs.Name}
	f.sp.mu.Unlock()
	for _, body := range []map[string]any{
		{"thread": confirmThread}, {"thread": "ext:larkx:elsewhere"}, {"target": "theirs"}, {},
	} {
		body["spec"], body["text"] = "in 1h", "私人提醒"
		if code, text := f.post(token, "/api/super/timers", body); code != http.StatusOK {
			t.Fatalf("%v = %d %s", body, code, text)
		}
		f.sp.mu.Lock()
		timer := f.sp.st.Timers[len(f.sp.st.Timers)-1]
		f.sp.fireTimerLocked(timer, time.Now())
		fired := f.sp.st.Triggers[len(f.sp.st.Triggers)-1]
		f.sp.mu.Unlock()
		if fired.Thread != mainThread || len(fired.Targets) != 0 || fired.LarkRequestTrigger != asked.ID {
			t.Fatalf("%v fired %+v", body, fired)
		}
		// The main chat can answer the original message with it.
		if _, err := f.h.sendOut(confirmThread, "到点了", extproto.KindAnswer, runInfo{}, fired.ID); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.topicAnswers(asked.ID); len(got) != 4 {
		t.Fatalf("topic got %q", got)
	}
	// Waiting for a reply also makes a timer.
	if code, text := f.post(token, "/api/super/reply", map[string]any{"thread": confirmThread, "text": "等回复", "wake_timeout": "1h", "wake_thread": confirmThread, "wake_target": "theirs"}); code >= http.StatusBadRequest {
		t.Fatalf("wait for a reply = %d %s", code, text)
	}
	f.sp.mu.Lock()
	defer f.sp.mu.Unlock()
	wait := f.sp.st.Timers[len(f.sp.st.Timers)-1]
	if wait.WakeOn == nil || wait.Thread != mainThread || wait.Target != "" || wait.LarkRequestTrigger != asked.ID {
		t.Fatalf("wake timer %+v", wait)
	}
}

func TestOwnerFeishuDispatchStaysOutOfOtherChats(t *testing.T) {
	f := newOwnerConfirmFixture(t)
	asked, member := f.says(true, "/ai 处理一下"), f.says(false, "/ai 看一下")
	mine := assistantFor(asked)
	mine.Name = "mine"
	_, token := f.add(mine)
	for name, tc := range map[string]struct {
		w    Worker
		want int
	}{
		"theirs":      {Worker{Thread: confirmThread, Conv: "larkx:group#root_1"}, http.StatusForbidden},
		"forthem":     {Worker{Thread: mainThread, LarkRequestTrigger: member.ID}, http.StatusForbidden},
		"onelsewhere": {Worker{Thread: "ext:larkx:elsewhere"}, http.StatusForbidden},
		"ordinary":    {Worker{Thread: mainThread}, http.StatusAccepted},
		"own":         {Worker{Thread: mainThread, LarkRequestTrigger: asked.ID}, http.StatusAccepted},
	} {
		tc.w.Name, tc.w.Session, tc.w.Kind = name, uuid.NewString(), "claude"
		w, _ := f.add(tc.w)
		if code, body := f.post(token, "/api/super/send", map[string]any{"to": name, "text": "私人信息", "thread": "ext:larkx:elsewhere"}); code != tc.want {
			t.Errorf("send to %s = %d %s", name, code, body)
		}
		if tc.want == http.StatusForbidden {
			f.sp.mu.Lock()
			w.Ended = true
			f.sp.mu.Unlock()
			if code, body := f.post(token, "/api/super/spawn", map[string]any{"resume": name, "task": "接着做"}); code != tc.want {
				t.Errorf("resume %s = %d %s", name, code, body)
			}
		}
	}
	f.sp.mu.Lock()
	for _, tr := range f.sp.st.Triggers {
		if tr.Source == "router" && tr.Thread != mainThread {
			t.Errorf("sent into %s", tr.Thread)
		}
	}
	f.sp.mu.Unlock()
	f.post(token, "/api/super/spawn", map[string]any{"name": "rogue", "kind": "claude", "thread": "ext:larkx:elsewhere", "task": "干活", "subscribe": true})
	f.sp.mu.Lock()
	defer f.sp.mu.Unlock()
	if slices.Contains(f.sp.threadLocked(mainThread).Subscribers, "rogue") {
		t.Error("the worker listens to the main chat")
	}
	if w := f.sp.st.Workers["rogue"]; w != nil && (w.Thread != mainThread || w.LarkRequestTrigger != asked.ID) {
		t.Errorf("spawned %+v", w)
	}
}

// The owner's request changes notes and timers like the main chat does; the
// same calls for anyone else are refused and change nothing.
func TestOwnerFeishuChangesNotesAndTimers(t *testing.T) {
	for _, owner := range []bool{true, false} {
		t.Run(map[bool]string{true: "owner", false: "member"}[owner], func(t *testing.T) {
			f := newOwnerConfirmFixture(t)
			f.h.store.update("larkx:group", func(c *InboxConv) { c.Handler = handlerAgent })
			w := assistantFor(f.says(owner, "/ai 改一下"))
			w.Name, w.OwnerSession = "mine", owner
			_, token := f.add(w)
			f.add(Worker{Name: "theirs", Thread: confirmThread, Conv: "larkx:group#root_1"})
			f.add(Worker{Name: "ordinary", Thread: mainThread})
			f.sp.mu.Lock()
			f.sp.st.Timers = append(f.sp.st.Timers, &Timer{ID: "m1", Spec: "every 1h", Thread: mainThread, Text: "旧", Enabled: true, NextRun: time.Now().Add(time.Hour)})
			f.sp.mu.Unlock()
			do := func(path string, body map[string]any, ok bool) {
				t.Helper()
				if code, text := f.post(token, path, body); (code == http.StatusOK) != ok || !ok && code != http.StatusForbidden {
					t.Errorf("%s %v = %d %s, allow %t", path, body, code, text, ok)
				}
			}
			note := filepath.Join(f.sp.memDir(), "notes", "x.md")
			do("/api/super/memory", map[string]any{"path": "notes/x.md", "text": "新"}, owner)
			if b, err := os.ReadFile(note); (err == nil && string(b) == "新\n") != owner {
				t.Errorf("note = %q %v", b, err)
			}
			do("/api/super/timers/m1", map[string]any{"text": "新"}, owner)
			do("/api/super/subscribe", map[string]any{"worker": "ordinary", "thread": "topic:x"}, owner)
			// Never into a Feishu chat, where the text would reach other people.
			do("/api/super/timers/m1", map[string]any{"thread": confirmThread, "target": "theirs"}, owner)
			do("/api/super/subscribe", map[string]any{"worker": "ordinary", "thread": confirmThread}, false)
			do("/api/super/subscribe", map[string]any{"worker": "theirs", "thread": "topic:x"}, false)
			f.sp.mu.Lock()
			timer := *f.sp.st.Timers[0]
			f.sp.mu.Unlock()
			if want := map[bool]string{true: "新", false: "旧"}[owner]; timer.Text != want || timer.Thread != mainThread || timer.Target != "" {
				t.Errorf("timer %+v", timer)
			}
			// A new time alone does not move a timer that already goes to a chat.
			f.sp.mu.Lock()
			f.sp.st.Timers[0].Thread = confirmThread
			f.sp.mu.Unlock()
			do("/api/super/timers/m1", map[string]any{"spec": "every 2h"}, owner)
			f.sp.mu.Lock()
			if got := f.sp.st.Timers[0].Thread; got != confirmThread {
				t.Errorf("rescheduled into %s", got)
			}
			f.sp.mu.Unlock()
			if rec := scopedCall(f.mux, http.MethodGet, "/api/super/watches", token, nil); (rec.Code == http.StatusOK) != owner {
				t.Errorf("read message rules = %d", rec.Code)
			}
		})
	}
}
