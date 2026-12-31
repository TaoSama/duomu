package duomu

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

type ownerDocFixture struct {
	t    *testing.T
	sp   *Super
	h    *extHost
	c    InboxConv
	mux  *http.ServeMux
	sent <-chan extproto.LarkDocRequest

	threads map[string]*extproto.LarkDocComment
	floors  int
}

func newOwnerDocFixture(t *testing.T) *ownerDocFixture {
	anyone := true
	sp, h, c, sent := docTurnFixture(t, docAISettings{Anyone: &anyone})
	h.mu.Lock()
	run := h.cat[larkxID]
	h.mu.Unlock()
	run.Contributes.Connector.Actions = loadBuiltinLarkxManifest(t, h).Contributes.Connector.Actions
	h.mu.Lock()
	h.cat[larkxID] = run
	set := h.sets[larkxID]
	set.Enabled = true
	h.sets[larkxID] = set
	h.mu.Unlock()
	f := &ownerDocFixture{t: t, sp: sp, h: h, c: c, mux: http.NewServeMux(), sent: sent, threads: map[string]*extproto.LarkDocComment{}}
	sp.s.superRoutes(f.mux)
	sp.s.extRoutes(f.mux)
	return f
}

// writes adds a floor to a comment thread and returns the request it makes.
func (f *ownerDocFixture) writes(comment string, owner bool, text string) *Trigger {
	f.t.Helper()
	f.floors++
	author := "1001"
	if !owner {
		author = "2002"
	}
	th := f.threads[comment]
	if th == nil {
		th = &extproto.LarkDocComment{ID: comment}
		f.threads[comment] = th
	}
	th.Replies = append(th.Replies, docFloor(fmt.Sprint("floor", f.floors), author, text, time.Now().Add(5*time.Second)))
	n := len(f.sp.st.Triggers)
	c, _ := f.h.store.conv(f.c.ID)
	fileDocTurns(f.t, f.h, c, *th)
	if len(f.sp.st.Triggers) == n {
		return nil
	}
	return f.sp.st.Triggers[n]
}

// assistant is who answers request, and its token.
func (f *ownerDocFixture) assistant(name string, request *Trigger) string {
	f.t.Helper()
	w := &Worker{Name: name, PaneID: name + ":p1", InstanceID: name, Thread: f.c.thread(), Conv: f.c.ID, ConvTrigger: request.ID,
		OwnerSession: servesOwner(f.c, request)}
	f.sp.mu.Lock()
	f.sp.st.Workers[name] = w
	f.sp.mu.Unlock()
	return issueWorkerTokenForTest(f.t, f.sp, w)
}

func (f *ownerDocFixture) post(token, path string, body map[string]any) (int, string) {
	rec := scopedCall(f.mux, http.MethodPost, path, token, body)
	return rec.Code, rec.Body.String()
}

func (f *ownerDocFixture) send(token string, args map[string]any) (int, string) {
	return f.post(token, "/api/super/ext/larkx/do", map[string]any{"action": "send_message", "args": args})
}

// answers replies to trigger and returns what the document got.
func (f *ownerDocFixture) answers(text, trigger string) extproto.LarkDocRequest {
	f.t.Helper()
	o, err := f.h.sendOut(f.c.thread(), text, extproto.KindAnswer, runInfo{}, trigger)
	if err != nil {
		f.t.Fatal(err)
	}
	waitFor(f.t, "document reply", func() bool { return f.h.store.out(o.Ref).State == extproto.DeliverySent })
	req := <-f.sent
	if th := f.threads[req.Comment]; th != nil {
		th.Replies = append(th.Replies, docFloor("sent-"+req.Ref, "1001", req.Text, time.Now()))
	}
	return req
}

func (f *ownerDocFixture) pending(comment string) []ownerConfirm {
	return f.h.store.mustConv(f.t, f.c.ID).askOf(comment).Confirms
}

func TestOwnerDocRequestWorksLikeAChat(t *testing.T) {
	f := newOwnerDocFixture(t)
	a, b := f.writes("first", true, "/ai 查一下线上版本"), f.writes("second", true, "/ai 顺便看看这个")
	token := f.assistant("mine", a)
	if rec := scopedCall(f.mux, http.MethodGet, "/api/super/memory?meta=1", token, nil); rec.Code != http.StatusOK {
		t.Errorf("read memory = %d %s", rec.Code, rec.Body)
	}
	if code, body := f.post(token, "/api/super/spawn", map[string]any{}); code != http.StatusBadRequest {
		t.Fatalf("spawn without a task = %d %s, want it only to miss the task", code, body)
	}
	f.sp.mu.Lock()
	f.sp.st.Workers["child"] = &Worker{Name: "child", Kind: "claude", Thread: mainThread, LarkRequestTrigger: a.ID, CreatedAt: time.Now()}
	f.sp.mu.Unlock()
	if got := f.answers("已经派出去查", a.ID); got.Comment != "first" {
		t.Fatalf("answer went to %+v", got)
	}
	if err := f.sp.Report(t.Context(), "child", "线上是 v9"); err != nil {
		t.Fatal(err)
	}
	f.sp.mu.Lock()
	report := f.sp.st.Triggers[len(f.sp.st.Triggers)-1]
	f.sp.mu.Unlock()
	if report.LarkRequestTrigger != a.ID {
		t.Fatalf("report %+v", report)
	}
	for range 2 {
		if _, err := f.h.sendOut(f.c.thread(), "线上是 v9", extproto.KindAnswer, runInfo{}, report.ID); err != nil {
			t.Fatal(err)
		}
	}
	if got := <-f.sent; got.Comment != "first" || !strings.HasPrefix(got.Text, "线上是 v9") {
		t.Fatalf("result went to %+v", got)
	}
	if got := f.answers("看过了", b.ID); got.Comment != "second" || !strings.HasPrefix(got.Text, "看过了") {
		t.Fatalf("after the result came %+v", got)
	}
}

func TestOwnerDocConfirmsStayInTheirThread(t *testing.T) {
	f := newOwnerDocFixture(t)
	asked := map[string]*Trigger{}
	for _, comment := range []string{"first", "second"} {
		asked[comment] = f.writes(comment, true, "/ai 跟产品群说一声")
		token := f.assistant("mine", asked[comment])
		if code, body := f.send(token, map[string]any{confirmArg: confirmAsk, "chat": "7000000000000000001", "text": comment + " 的通知"}); code != http.StatusForbidden || !strings.Contains(body, "等本人确认") {
			t.Fatalf("send = %d %s", code, body)
		}
		// However long the answer, the owner sees all of what waits.
		if got := f.answers(strings.Repeat("长", docReplyLimit), asked[comment].ID); !strings.Contains(got.Text, comment+" 的通知") || !strings.Contains(got.Text, "确认」就执行") {
			t.Fatalf("answer hides the confirmation: %q", got.Text[len(got.Text)-300:])
		}
	}
	first, second := f.pending("first")[0], f.pending("second")[0]

	// Someone else agreeing changes nothing.
	if member := f.writes("second", false, "/ai 确认"); member == nil || len(member.OwnerApproved) != 0 {
		t.Fatalf("a member's yes: %+v", member)
	}
	agreed := f.writes("first", true, "/ai 确认")
	if agreed == nil || len(agreed.OwnerApproved) != 1 || agreed.OwnerApproved[0].ID != first.ID {
		t.Fatalf("approved %+v", agreed)
	}
	if left := f.pending("second"); len(left) != 1 || left[0].Approved {
		t.Fatalf("the other thread has %+v", left)
	}
	token := f.assistant("mine", agreed)
	if code, body := f.send(token, map[string]any{confirmArg: second.ID}); code != http.StatusForbidden {
		t.Fatalf("ran the other thread's call: %d %s", code, body)
	}
	if code, body := f.send(token, map[string]any{confirmArg: first.ID}); code == http.StatusForbidden {
		t.Fatalf("the approved call = %d %s", code, body)
	}
	if left := f.pending("first"); len(left) != 0 {
		t.Fatalf("the approved call can run again: %+v", left)
	}
	// Talking without the trigger word calls it off.
	if request := f.writes("second", true, "先别发"); request != nil {
		t.Fatalf("became a request: %+v", request)
	}
	if again := f.writes("second", true, "/ai 确认"); len(again.OwnerApproved) != 0 || len(f.pending("second")) != 0 {
		t.Fatalf("called off, then approved %+v", again.OwnerApproved)
	}
}

func TestOwnerDocConfirmMissingReceiptNote(t *testing.T) {
	f := newOwnerDocFixture(t)
	const comment = "first"
	asked := f.writes(comment, true, "/ai 给另一个会话发通知")
	token := f.assistant("mine", asked)
	if code, body := f.send(token, map[string]any{confirmArg: confirmAsk, "chat": "7000000000000000001", "text": "示例通知"}); code != http.StatusForbidden || !strings.Contains(body, "等本人确认") {
		t.Fatalf("send = %d %s", code, body)
	}
	f.answers("请确认", asked.ID)
	pending := f.pending(comment)[0]
	out := f.h.store.out(pending.Answer)
	out.State, out.MessageID, out.DoneAt = extproto.DeliveryUncertain, "", time.Time{}
	if err := f.h.store.putOut(out); err != nil {
		t.Fatal(err)
	}

	agreed := f.writes(comment, true, "/ai 确认")
	if agreed == nil || len(agreed.OwnerApproved) != 0 || !strings.Contains(agreed.PromptNote, "过一会儿再回一次") {
		t.Fatalf("missing receipt did not explain how to retry: %+v", agreed)
	}
	if left := f.pending(comment); len(left) != 1 || left[0].ID != pending.ID || left[0].Approved {
		t.Fatalf("missing receipt changed the pending confirmation: %+v", left)
	}
}

func TestMemberDocRequestStaysRestricted(t *testing.T) {
	f := newOwnerDocFixture(t)
	mine, theirs := f.writes("first", true, "/ai 看一下"), f.writes("first", false, "/ai 看一下")
	if theirs == nil || servesOwner(f.c, theirs) || !servesOwner(f.c, mine) {
		t.Fatalf("mine %+v theirs %+v", mine, theirs)
	}
	token := f.assistant("theirs", theirs)
	for path, body := range map[string]map[string]any{
		"/api/super/spawn": {"task": "x"}, "/api/super/send": {"to": "x", "text": "x"}, "/api/super/memory": {"path": "a.md", "text": "x"},
	} {
		if code, text := f.post(token, path, body); code != http.StatusForbidden {
			t.Errorf("%s = %d %s", path, code, text)
		}
	}
	if rec := scopedCall(f.mux, http.MethodGet, "/api/super/memory?meta=1", token, nil); rec.Code != http.StatusForbidden {
		t.Errorf("read memory = %d", rec.Code)
	}
	if code, body := f.send(token, map[string]any{"chat": "product", "text": "x"}); code == http.StatusOK || strings.Contains(body, "等本人确认") {
		t.Errorf("send = %d %s", code, body)
	}
	// The owner's session never takes someone else's request.
	f.assistant("mine", mine)
	f.sp.mu.Lock()
	f.sp.st.Workers["mine"].ConvTrigger = ""
	f.sp.mu.Unlock()
	if _, _, _, ok := f.sp.prepareDelivery("mine", "mine:p1", []*Trigger{theirs}); ok {
		t.Error("the owner's assistant took a member's request")
	}
}

func TestWaitingConfirmOutlivesOlderTopics(t *testing.T) {
	start := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	c := &InboxConv{Kind: "doc"}
	for i := range topicsMost {
		c.setAsk(fmt.Sprint("old", i), func(a *ConvAsk) { a.AskAt = start.Add(time.Duration(i) * time.Minute) })
	}
	c.setAsk("waiting", func(a *ConvAsk) { a.Confirms = []ownerConfirm{{ID: "x", At: start.Add(time.Hour)}} })
	if len(c.Topics) != topicsMost || len(c.askOf("waiting").Confirms) != 1 || c.Topics["old0"] != nil {
		t.Fatalf("kept %d topics, waiting %+v", len(c.Topics), c.askOf("waiting"))
	}
}

func TestOwnerDocResultReportsAGoneComment(t *testing.T) {
	f := newOwnerDocFixture(t)
	asked := f.writes(docGoneComment, true, "/ai 查一下线上版本")
	f.sp.mu.Lock()
	f.sp.st.Workers["child"] = &Worker{Name: "child", Kind: "claude", Thread: mainThread, LarkRequestTrigger: asked.ID, CreatedAt: time.Now()}
	f.sp.mu.Unlock()
	if err := f.sp.Report(t.Context(), "child", "线上是 v9"); err != nil {
		t.Fatal(err)
	}
	f.sp.mu.Lock()
	report := f.sp.st.Triggers[len(f.sp.st.Triggers)-1]
	timer := &Timer{ID: "tm-doc", Thread: mainThread, Text: "再看一眼", LarkRequestTrigger: asked.ID, NextRun: time.Now()}
	f.sp.fireTimerLocked(timer, time.Now())
	fired := f.sp.st.Triggers[len(f.sp.st.Triggers)-1]
	f.sp.mu.Unlock()
	for _, result := range []*Trigger{report, fired} {
		code, body := postJSON(t, f.sp.s.superReply, "/api/super/reply", map[string]string{"thread": f.c.thread(), "re": result.ID, "text": "线上是 v9"})
		if code != http.StatusBadGateway || !strings.Contains(string(body), "原评论已删除") {
			t.Errorf("%s: the main chat got %d %s", result.Source, code, body)
		}
	}
	var status string
	if err := f.sp.db.QueryRow(`SELECT status FROM timer_runs WHERE trigger_id=?`, fired.ID).Scan(&status); err != nil || status != timerRunStatusFailed {
		t.Errorf("timer run = %q, %v", status, err)
	}
}
