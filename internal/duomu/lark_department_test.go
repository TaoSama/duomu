package duomu

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestOtherTriggerRequestsKeepTheirSender(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		name, text, want string
		owner, notPerson bool
		human            *bool
		sent             string // empty is just now
	}{
		{name: "another person", text: "/aiq 问题", want: "u1"},
		{name: "confirmed human", text: "/aiq 问题", human: &yes, want: "u1"},
		{name: "not a human", text: "/aiq 问题", human: &no},
		{name: "a bot the cache takes for a person", text: "/aiq 问题", notPerson: true, human: &yes},
		{name: "anonymous", text: "/aiq 问题", notPerson: true},
		{name: "owner", text: "/ai 问题", owner: true},
		{name: "sent before the hub started", text: "/aiq 问题", sent: time.Now().Add(-time.Minute).Format(time.RFC3339)},
		{name: "sent in the future", text: "/aiq 问题", sent: time.Now().Add(time.Hour).Format(time.RFC3339)},
		{name: "no time", text: "/aiq 问题", sent: "none"},
		{name: "a broken time", text: "/aiq 问题", sent: "2026-13-41"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			m := fakeManifest(larkxID, "receive")
			m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capLarkInbox)
			h.cat[larkxID] = m
			sp.st.Settings.ExtOtherTriggerEnabled = true
			at := cmp.Or(strings.TrimPrefix(tc.sent, "none"), time.Now().Add(time.Second).Format(time.RFC3339))
			if tc.sent == "none" {
				at = ""
			}
			if err := h.received(t.Context(), &extRun{h: h, man: m}, extproto.Message{
				ChatID: "chat1", Chat: "会话", ChatKind: "dm", ID: "m1", Sender: "u1", SenderName: "同事",
				Text: tc.text, At: at, Owner: &tc.owner, NotPerson: tc.notPerson, HumanSender: tc.human,
			}); err != nil {
				t.Fatal(err)
			}
			triggers := extTriggers(sp, larkSource)
			if len(triggers) != 1 || triggers[0].LarkRequest == nil {
				t.Fatalf("triggers = %+v, want one Lark request", triggers)
			}
			if got := triggers[0].LarkRequest.Sender; got != tc.want {
				t.Errorf("Sender = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDeliveryBatchKeepsAskersApart(t *testing.T) {
	request := func(sender string, other bool) *Trigger {
		return &Trigger{LarkRequest: &larkRequest{Actor: larkMember, OtherTrigger: other, Sender: sender}}
	}
	if sameLarkActor(request("a", true), request("b", true)) {
		t.Error("two people's requests must not share a turn: only one of them may be in a named department")
	}
	if !sameLarkActor(request("a", true), request("a", true)) || !sameLarkActor(request("a", false), request("b", false)) {
		t.Error("other requests still share a turn")
	}
}

// askerInside asks with the list that is stored now.
func askerInside(h *extHost, t *Trigger) bool {
	raw, err := kbKVString(h.sp.db, askerDepartmentsKey)
	return err == nil && h.askerInDepartment(t, raw, 0)
}

// departmentHost is a host whose larkx extension answers asker_in_department
// with reply.
func departmentHost(t *testing.T, reply func(uid string) (bool, error)) (h *extHost, asked chan extproto.InboxLarkActionRequest) {
	t.Helper()
	_, h, _ = newExtTestHub(t)
	asked = make(chan extproto.InboxLarkActionRequest, 16)
	m := fakeManifest(larkxID, "receive")
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capLarkInbox)
	attachContextFakeLarkx(t, h, m, func(_ context.Context, _ string, raw json.RawMessage) (any, error) {
		var req extproto.InboxLarkActionRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		asked <- req
		in, err := reply(strings.Join(req.UserIDs, ","))
		return extproto.InboxLarkActionResult{InDepartment: in}, err
	})
	storeAskerDepartments(t, h.sp.db, askerDepartmentsKey, "1001")
	h.store.convs["larkx:11"] = &InboxConv{ID: "larkx:11", Ext: larkxID, Chat: "11", Kind: "group"}
	return h, asked
}

func departmentQuestion(id, sender string) *Trigger {
	return &Trigger{ID: id, At: time.Now(), Source: larkSource, Thread: extThreadPrefix + "larkx:11" + extTopicSep + "99",
		LarkRequest: &larkRequest{Actor: larkMember, OtherTrigger: true, Sender: sender}}
}

func TestAskerInDepartment(t *testing.T) {
	const inside, failing = "u1", "u3"
	h, asked := departmentHost(t, func(uid string) (bool, error) {
		if uid == failing {
			return true, extproto.Errorf("internal", "refused")
		}
		return uid == inside, nil
	})
	n := 0
	ask := func(change func(*Trigger)) bool {
		n++
		tr := departmentQuestion(fmt.Sprintf("t%d", n), inside)
		change(tr)
		return askerInside(h, tr)
	}
	if !ask(func(*Trigger) {}) {
		t.Fatal("someone in the department was refused")
	}
	if got := <-asked; got.Action != "asker_in_department" || got.ChatID != "11" || !slices.Equal(got.UserIDs, []string{inside}) || !slices.Equal(got.Departments, []string{"示例部门 1001"}) {
		t.Errorf("asked %+v", got)
	}
	for name, change := range map[string]func(*Trigger){
		"someone else":     func(t *Trigger) { t.LarkRequest.Sender = "u2" },
		"the lookup fails": func(t *Trigger) { t.LarkRequest.Sender = failing },
	} {
		if ask(change) {
			t.Errorf("%s: allowed", name)
		}
		<-asked
	}
	for name, change := range map[string]func(*Trigger){
		"the owner":          func(t *Trigger) { t.LarkRequest.Actor = larkOwner },
		"unknown sender":     func(t *Trigger) { t.LarkRequest.Actor = larkUnknown },
		"no sender":          func(t *Trigger) { t.LarkRequest.Sender = "" },
		"main trigger word":  func(t *Trigger) { t.LarkRequest.OtherTrigger = false },
		"a document comment": func(t *Trigger) { t.LarkRequest.Doc = &larkDocReplyRoute{} },
		"not a request":      func(t *Trigger) { t.LarkRequest = nil },
		"no id":              func(t *Trigger) { t.ID = "" },
		"unknown chat":       func(t *Trigger) { t.Thread = extThreadPrefix + "larkx:12" },
		"another extension":  func(t *Trigger) { t.Thread = extThreadPrefix + "lark-bot:11" },
		"outside a chat":     func(t *Trigger) { t.Thread = "chat:main" },
		"asked long ago": func(t *Trigger) {
			h.departments.started, t.At = time.Time{}, time.Now().Add(-larkDepartmentLife-time.Second)
		},
	} {
		if ask(change) {
			t.Errorf("%s: allowed", name)
		}
	}
	if len(asked) != 0 {
		t.Errorf("asked about a request that cannot qualify: %+v", <-asked)
	}
	h.mu.Lock()
	delete(h.runs, larkxID)
	h.mu.Unlock()
	if ask(func(*Trigger) {}) {
		t.Error("allowed without the extension")
	}
}

func TestAskerInDepartmentHoldsOneAnswerPerQuestion(t *testing.T) {
	var inside, fails atomic.Bool
	inside.Store(true)
	h, asked := departmentHost(t, func(string) (bool, error) {
		if fails.Load() {
			return false, extproto.Errorf("internal", "refused")
		}
		return inside.Load(), nil
	})
	first := departmentQuestion("t1", "u1")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if !askerInside(h, first) {
				t.Error("refused")
			}
		})
	}
	wg.Wait()
	if len(asked) != 1 {
		t.Errorf("asked %d times about one question", len(asked))
	}

	inside.Store(false) // a transfer
	if !askerInside(h, first) {
		t.Error("the answer changed within a question")
	}
	if askerInside(h, departmentQuestion("t2", "u1")) {
		t.Error("the next question still got the old answer")
	}

	inside.Store(true)
	fails.Store(true)
	failed := departmentQuestion("t3", "u1")
	if askerInside(h, failed) {
		t.Error("allowed on a failure")
	}
	fails.Store(false)
	if askerInside(h, failed) {
		t.Error("a question refused on a failure was let through later")
	}

	before := len(asked)
	h.departments.started = time.Now() // a restart
	h.departments.answers.Clear()
	if askerInside(h, first) || askerInside(h, failed) || len(asked) != before {
		t.Error("a question from before a restart was let through")
	}
	if !askerInside(h, departmentQuestion("t4", "u1")) {
		t.Error("a question after the restart was refused")
	}
}

func TestAskerInDepartmentLateAnswerIsNo(t *testing.T) {
	release := make(chan struct{})
	h, _ := departmentHost(t, func(string) (bool, error) { <-release; return true, nil })
	h.departments.wait = 50 * time.Millisecond
	q := departmentQuestion("t1", "u1")
	if askerInside(h, q) {
		t.Error("allowed without an answer")
	}
	close(release)
	if askerInside(h, q) {
		t.Error("the late answer counted")
	}
}

func TestAskerInDepartmentWaitsCountTowardsTheDeadline(t *testing.T) {
	for name, lock := range map[string]func(*extHost) sync.Locker{
		"conversations": func(h *extHost) sync.Locker { return &h.store.mu },
		"extensions":    func(h *extHost) sync.Locker { return &h.mu },
	} {
		h, _ := departmentHost(t, func(string) (bool, error) { return true, nil })
		h.departments.wait = 30 * time.Millisecond
		q := departmentQuestion("t1", "u1")
		held := lock(h)
		held.Lock()
		time.AfterFunc(150*time.Millisecond, held.Unlock)
		if askerInside(h, q) || askerInside(h, q) {
			t.Errorf("%s: allowed past the deadline", name)
		}
	}
}

func TestAskerInDepartmentLogsNoNames(t *testing.T) {
	for code, want := range map[string]string{"internal": "internal", "not_signed_in": "not_signed_in", "甲在示例部门": "internal"} {
		h, _ := departmentHost(t, func(string) (bool, error) { return true, extproto.Errorf(code, "甲 u1 示例部门 1001") })
		logged := captureUsageLogs(t)
		if askerInside(h, departmentQuestion("t1", "u1")) {
			t.Error("allowed on a failure")
		}
		out := logged.String()
		if !strings.HasSuffix(strings.TrimSpace(out), "unknown: "+want) || strings.ContainsAny(out, "甲示") || strings.Contains(out, "u1") || strings.Contains(out, "1001") {
			t.Errorf("logged %q", out)
		}
	}
}

func TestAskerInDepartmentChecksEachCallersDeadline(t *testing.T) {
	h, _ := departmentHost(t, func(string) (bool, error) { return true, nil })
	q := departmentQuestion("t1", "u1")
	if !askerInside(h, q) {
		t.Fatal("refused")
	}
	h.departments.wait = time.Nanosecond
	if askerInside(h, q) {
		t.Error("a known answer was given past the deadline")
	}
	h.departments.wait = 0
	if askerInside(h, q) {
		t.Error("let through after a no")
	}
}

// lateContext is past its deadline without having told anyone who waits on it.
type lateContext struct {
	context.Context
	late atomic.Bool
}

func (c *lateContext) Err() error {
	if c.late.Load() {
		return context.DeadlineExceeded
	}
	return c.Context.Err()
}

// The first caller's time can be up when the answer arrives, before that caller
// has said no. Someone with time left who waits for the same answer must not
// get it.
func TestAskerInDepartmentDropsAnAnswerAfterTheDeadline(t *testing.T) {
	ctx := &lateContext{Context: t.Context()}
	h, _ := departmentHost(t, func(string) (bool, error) { ctx.late.Store(true); return true, nil })
	if inside, err := h.lookUpDepartment(ctx, "larkx:11", "u1", askerDepartmentList{}); inside || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a late answer counted: %t, %v", inside, err)
	}
}

func TestAskerInDepartmentIgnoresAReplacedExtension(t *testing.T) {
	for name, replace := range map[string]func(*extHost, *extRun){
		"removed":   func(h *extHost, _ *extRun) { h.mu.Lock(); delete(h.runs, larkxID); h.mu.Unlock() },
		"replaced":  func(h *extHost, r *extRun) { h.mu.Lock(); h.runs[larkxID] = &extRun{h: h, man: r.man}; h.mu.Unlock() },
		"restarted": func(_ *extHost, r *extRun) { r.mu.Lock(); r.proc.Generation = "2"; r.mu.Unlock() },
		"reconnected": func(_ *extHost, r *extRun) {
			r.mu.Lock()
			r.peer = extproto.NewPeer(strings.NewReader(""), io.Discard, "x", nil, nil)
			r.mu.Unlock()
		},
		"stopped": func(_ *extHost, r *extRun) { r.mu.Lock(); r.proc.State = extStopped; r.mu.Unlock() },
	} {
		var h *extHost
		var run *extRun
		h, _ = departmentHost(t, func(string) (bool, error) { replace(h, run); return true, nil })
		run = h.run(larkxID)
		if askerInside(h, departmentQuestion("t1", "u1")) {
			t.Errorf("%s: the old connection's answer counted", name)
		}
	}
}

func TestAskerInDepartmentForgetsOldAnswers(t *testing.T) {
	h, asked := departmentHost(t, func(string) (bool, error) { return true, nil })
	h.departments.started = time.Time{}
	old := departmentQuestion("t1", "u1")
	if !askerInside(h, old) {
		t.Fatal("refused")
	}
	<-asked
	kept := func(id string) (answer *larkDepartmentAnswer) {
		h.departments.answers.Range(func(q, a any) bool {
			if q.(larkDepartmentQuestion).trigger == id {
				answer = a.(*larkDepartmentAnswer)
			}
			return true
		})
		return answer
	}
	past := time.Now().Add(-larkDepartmentLife - time.Second)
	old.At, kept("t1").asked = past, past
	if !askerInside(h, departmentQuestion("t2", "u1")) {
		t.Fatal("refused")
	}
	<-asked
	if kept("t1") != nil {
		t.Error("the old answer is still kept")
	}
	if askerInside(h, old) || len(asked) != 0 {
		t.Error("an old question was looked up again")
	}
}
