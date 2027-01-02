package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// convErrorCase is a dedicated session that failed one request.
type convErrorCase struct {
	sp   *Super
	h    *extHost
	conv InboxConv
	t    *Trigger
	w    *Worker
	card *Entry
	at   time.Time // when it failed
}

func newConvErrorCase(t *testing.T) *convErrorCase {
	t.Helper()
	sp, h, _ := newConvRetryTestEnv(t)
	c := &convErrorCase{sp: sp, h: h, at: time.Now().Add(-time.Hour)}
	c.conv, c.t = seedDedicatedLarkConv(t, sp, h, "oc_settle", larkOwner)
	sp.mu.Lock()
	defer sp.mu.Unlock()
	c.t.Status, c.t.At = "delivered", c.at.Add(-time.Minute)
	c.w = &Worker{
		Name: "larkx-settle-12", Kind: "agy", Thread: c.conv.threadOf(""), Conv: c.conv.ID, OwnerSession: true,
		Status: "done", RuntimeError: true, LastError: convRetryOldSessionRunningMsg, LastFailedTrigger: c.t.ID, CreatedAt: c.at.Add(-time.Hour),
	}
	sp.st.Workers[c.w.Name] = c.w
	sp.notifyConvErrorLocked(c.w, c.t.ID, "failed")
	c.card = sp.st.Entries[len(sp.st.Entries)-1]
	c.card.At = c.at
	return c
}

func (c *convErrorCase) approve(states []ownerConfirmState, waiting ...ownerConfirm) {
	c.sp.mu.Lock()
	c.t.OwnerApproved = []ownerConfirm{{ID: "o_settle", Ext: larkxID, Action: "send_message", At: c.at, Approved: true}}
	c.sp.mu.Unlock()
	c.h.store.update(c.conv.ID, func(v *InboxConv) {
		v.setAsk("", func(a *ConvAsk) { a.ConfirmStates, a.Confirms = states, waiting })
	})
}

// answer files a sent answer to another request in the given topic.
func (c *convErrorCase) answer(t *testing.T, ref, topic string, at time.Time, state string) *Trigger {
	t.Helper()
	c.sp.mu.Lock()
	next, th := c.sp.prepareTriggerLocked(larkSource, c.conv.threadOf(topic), "owner", "later", "om_"+ref, "", "")
	next.Status = "delivered"
	c.sp.publishTriggerLocked(next, th)
	c.sp.mu.Unlock()
	out := &OutboxItem{Ref: ref, Conv: c.conv.ID, Kind: extproto.KindAnswer, Text: "ok", Trigger: next.ID, State: state, At: at, DoneAt: at}
	if err := c.h.saveThreadReply(out, c.conv.threadOf(topic), true); err != nil {
		t.Fatal(err)
	}
	return next
}

func (c *convErrorCase) flush(t *testing.T) {
	t.Helper()
	c.sp.mu.Lock()
	defer c.sp.mu.Unlock()
	if err := c.sp.flushLocked(); err != nil {
		t.Fatal(err)
	}
}

// upgrade restarts the hub on the rows on file, which an earlier version wrote.
func (c *convErrorCase) upgrade(t *testing.T) {
	t.Helper()
	c.flush(t)
	st, err := loadState(c.sp.db)
	if err != nil {
		t.Fatal(err)
	}
	c.sp.mu.Lock()
	c.sp.st = st
	c.w, c.t = st.Workers[c.w.Name], st.trigger(c.t.ID)
	i := slices.IndexFunc(st.Entries, func(e *Entry) bool { return e.ID == c.card.ID })
	c.card = st.Entries[i]
	c.sp.mu.Unlock()
	if !shownAsFailing(c.w) {
		t.Fatal("the failure on file must show before it is reconciled")
	}
	c.sp.reconcileStaleConvErrors()
}

// shownAsFailing is what the page marks a session in the strip by. Its own
// status stays as recorded.
func shownAsFailing(w *Worker) bool {
	v := summarizeWorkers([]*Worker{w}, nil)[0]
	return v.Recovery == "error" || v.FailedTrigger != "" || v.DiedMidTurn
}

// sends is everything that could reach a chat: queued requests and outbox rows.
func (c *convErrorCase) sends(t *testing.T) (queued, outbox int) {
	t.Helper()
	c.sp.mu.Lock()
	for _, tr := range c.sp.st.Triggers {
		if tr.Status == "queued" {
			queued++
		}
	}
	c.sp.mu.Unlock()
	if err := c.sp.db.QueryRow(`SELECT count(*) FROM ext_outbox`).Scan(&outbox); err != nil {
		t.Fatal(err)
	}
	return queued, outbox
}

// An answer that is only queued, or handed over as a draft, has not reached the
// conversation: the failure stays until it has.
func TestConvErrorShownUntilLaterAnswerDelivered(t *testing.T) {
	for _, ended := range []bool{false, true} {
		c := newConvErrorCase(t)
		if ended {
			c.w.Ended, c.w.Status, c.w.EndedAt = true, "error", c.at
		}
		if !shownAsFailing(c.w) {
			t.Fatal("an unanswered request must show")
		}
		other := &Worker{Name: "larkx-other", Conv: c.conv.ID + "#topic", Thread: c.conv.threadOf("topic"), Status: "done", RuntimeError: true, LastFailedTrigger: "t9"}
		next := &Worker{Name: "larkx-settle-13", Conv: c.conv.ID, Thread: c.w.Thread, Status: "done"}
		c.sp.mu.Lock()
		c.sp.st.Workers[other.Name], c.sp.st.Workers[next.Name] = other, next
		c.sp.mu.Unlock()

		later := c.answer(t, "o_later", "", time.Now(), outPending)
		c.sp.clearWorkerConvSuccess(next, later.ID)
		if !shownAsFailing(c.w) {
			t.Fatalf("ended=%v: cleared by an answer still in the outbox", ended)
		}
		deliver := func(ref, trigger, kind string) {
			c.h.onOutboxSent(&OutboxItem{Ref: ref, Conv: c.conv.ID, Kind: kind, Text: "ok", Trigger: trigger, State: extproto.DeliverySent, DoneAt: time.Now()})
		}
		deliver("o_notice", later.ID, "notice")
		deliver("o_same", c.t.ID, extproto.KindAnswer)
		if !shownAsFailing(c.w) {
			t.Fatalf("ended=%v: cleared by something other than a later answer", ended)
		}
		deliver("o_later", later.ID, extproto.KindAnswer)
		if shownAsFailing(c.w) {
			t.Fatalf("ended=%v: still shown as failing after a later answer arrived", ended)
		}
		if !shownAsFailing(other) {
			t.Fatal("another topic's failure was cleared")
		}
		if c.card.RetryTrigger != c.t.ID || c.w.LastFailedTrigger != c.t.ID {
			t.Fatal("the unanswered request lost its retry card")
		}
	}
}

// An answer to an older request that only now gets out says nothing about a
// newer failure, while the hub runs or when it starts.
func TestLateAnswerToOlderRequestKeepsNewerFailure(t *testing.T) {
	for _, startup := range []bool{false, true} {
		c := newConvErrorCase(t)
		c.sp.db.SetMaxOpenConns(1)
		older := c.answer(t, "o_older", "", time.Now(), extproto.DeliverySent)
		c.sp.mu.Lock()
		older.At = c.t.At.Add(-time.Minute)
		c.sp.changed()
		c.sp.mu.Unlock()
		if startup {
			c.upgrade(t)
		} else {
			c.h.onOutboxSent(&OutboxItem{Ref: "o_older", Conv: c.conv.ID, Kind: extproto.KindAnswer, Trigger: older.ID, State: extproto.DeliverySent})
		}
		if !shownAsFailing(c.w) {
			t.Errorf("startup=%v: a late answer to an older request hid the newer failure", startup)
		}
	}
}

func TestReconcileClearsPartlyCanceledConfirm(t *testing.T) {
	c := newConvErrorCase(t)
	now := time.Now()
	c.approve([]ownerConfirmState{{ID: "o_settle", State: ownerConfirmStateSucceeded, At: now}, {ID: "o_second", State: ownerConfirmStateCanceled, At: now}})
	c.sp.mu.Lock()
	c.t.OwnerApproved = append(c.t.OwnerApproved, ownerConfirm{ID: "o_second", Ext: larkxID, Action: "send_message", At: c.at, Approved: true})
	c.sp.changed()
	c.sp.mu.Unlock()
	c.upgrade(t)
	if shownAsFailing(c.w) || c.card.RetryTrigger != "" {
		t.Fatalf("nothing is left to do, yet failing=%v card=%q", shownAsFailing(c.w), c.card.RetryTrigger)
	}
}

func TestOvertakenConvErrorShowsWhenItFailsAgain(t *testing.T) {
	for name, trigger := range map[string]string{"same request": "", "another request": "t888"} {
		c := newConvErrorCase(t)
		later := c.answer(t, "o_later", "", time.Now(), extproto.DeliverySent)
		c.h.onOutboxSent(&OutboxItem{Ref: "o_later", Conv: c.conv.ID, Kind: extproto.KindAnswer, Trigger: later.ID, State: extproto.DeliverySent})
		if shownAsFailing(c.w) {
			t.Fatal("not overtaken")
		}
		if trigger == "" {
			trigger = c.t.ID
		}
		c.sp.markWorkerConvError(c.w, "failed again", trigger)
		if !shownAsFailing(c.w) {
			t.Errorf("%s: the new failure is hidden by the old answer", name)
		}
	}
}

func TestConvErrorSettledConfirm(t *testing.T) {
	now := time.Now()
	confirm := func(at time.Time) ownerConfirm {
		return ownerConfirm{ID: "o_settle", Ext: larkxID, Action: "send_message", At: at, Approved: true}
	}
	for name, tc := range map[string]struct {
		states  []ownerConfirmState
		waiting []ownerConfirm
		clears  bool
		running bool // carried out, but the hub is up: the chat may still be owed a reply
	}{
		"succeeded": {states: []ownerConfirmState{{ID: "o_settle", State: ownerConfirmStateSucceeded, At: now}}, clears: true, running: true},
		"canceled":  {states: []ownerConfirmState{{ID: "o_settle", State: ownerConfirmStateCanceled, At: now}}, clears: true},
		"expired":   {waiting: []ownerConfirm{confirm(now.Add(-30 * 24 * time.Hour))}, clears: true},
		"waiting":   {waiting: []ownerConfirm{confirm(now)}},
		"uncertain": {states: []ownerConfirmState{{ID: "o_settle", State: ownerConfirmStateUncertain, At: now}}},
		"unknown":   {},
	} {
		for _, startup := range []bool{false, true} {
			c := newConvErrorCase(t)
			c.approve(tc.states, tc.waiting...)
			c.flush(t)
			q, o := c.sends(t)
			if startup {
				c.upgrade(t)
			} else {
				c.sp.mu.Lock()
				c.sp.settleConvErrorsLocked(now)
				c.sp.mu.Unlock()
			}
			clears := tc.clears && (startup || !tc.running)
			if shownAsFailing(c.w) == clears || (c.card.RetryTrigger == "") != clears {
				t.Errorf("%s startup=%v: failing=%v card=%q", name, startup, shownAsFailing(c.w), c.card.RetryTrigger)
			}
			if q2, o2 := c.sends(t); q2 != q || o2 != o {
				t.Errorf("%s startup=%v: something was sent again: queued %d→%d, outbox %d→%d", name, startup, q, q2, o, o2)
			}
		}
	}
}

// Failures saved by an earlier version go away on the first start, from the
// answers already on file.
func TestReconcileOvertakenConvErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		topic  string
		after  time.Duration
		state  string
		clears bool
	}{
		"answered later":          {after: 10 * time.Minute, state: extproto.DeliverySent, clears: true},
		"answered before it fell": {after: -10 * time.Second, state: extproto.DeliverySent},
		"answer not out":          {after: 10 * time.Minute, state: extproto.DeliveryFailed},
		"another topic":           {topic: "omt_other", after: 10 * time.Minute, state: extproto.DeliverySent},
	} {
		t.Run(name, func(t *testing.T) {
			c := newConvErrorCase(t)
			c.sp.db.SetMaxOpenConns(1)
			c.answer(t, "o_later", tc.topic, c.at.Add(tc.after), tc.state)
			q, o := c.sends(t)
			c.upgrade(t)
			if shownAsFailing(c.w) == tc.clears {
				t.Fatalf("failing=%v, want cleared=%v", shownAsFailing(c.w), tc.clears)
			}
			if c.card.RetryTrigger != c.t.ID {
				t.Fatal("the unanswered request lost its retry card")
			}
			if q2, o2 := c.sends(t); q2 != q || o2 != o {
				t.Fatalf("something was sent again: queued %d→%d, outbox %d→%d", q, q2, o, o2)
			}
			var raw string
			if err := c.sp.db.QueryRow(`SELECT data FROM workers WHERE name = ?`, c.w.Name).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var saved Worker
			if err := json.Unmarshal([]byte(raw), &saved); err != nil {
				t.Fatal(err)
			}
			if shownAsFailing(&saved) == tc.clears {
				t.Fatalf("saved state still differs: %s", raw)
			}
		})
	}
}

func TestExitedWorkerFailureNeedsWorkUnderWay(t *testing.T) {
	for name, tc := range map[string]struct {
		set  func(*Worker)
		died bool
	}{
		"idle":              {set: func(w *Worker) { w.Status = "idle" }},
		"done after report": {set: func(w *Worker) { w.Status, w.ReportAt = "done", time.Now() }},
		"idle after quota":  {set: func(w *Worker) { w.Status, w.RuntimeError, w.LastError = "idle", true, "quota limit reached" }},
		"working":           {set: func(w *Worker) { w.Status = "working" }, died: true},
		"asking":            {set: func(w *Worker) { w.Status = "blocked" }, died: true},
		"closed by you":     {set: func(w *Worker) { w.Status, w.ExitKnown = "working", true }},
		"waiting to resume": {set: func(w *Worker) { w.Status, w.ResumeAt = "idle", time.Now().Add(time.Hour) }, died: true},
	} {
		t.Run(name, func(t *testing.T) {
			sp, _, srv := newConvRetryTestEnv(t)
			srv.setSuper(sp)
			w := &Worker{Name: "task", Kind: "agy", Thread: mainThread, PaneID: "w1:p1", CompletionSeq: 1, CreatedAt: time.Now().Add(-time.Hour)}
			tc.set(w)
			tick := func(live map[string]liveAgent) {
				sp.mu.Lock()
				defer sp.mu.Unlock()
				sp.tickWorkersLocked(time.Now(), false, map[string]*Worker{w.Name: w}, live, nil, nil, nil)
			}
			gone := func() {
				for range workerMissThreshold {
					tick(nil)
				}
				if !w.Ended || w.Status != "gone" {
					t.Fatalf("worker did not exit: %+v", w)
				}
			}
			sp.mu.Lock()
			sp.st.Workers[w.Name] = w
			sp.mu.Unlock()
			gone()
			if v := summarizeWorkers([]*Worker{w}, nil)[0]; v.DiedMidTurn != tc.died || v.Status != "gone" {
				t.Fatalf("died=%v status=%q, want died=%v and its own status", v.DiedMidTurn, v.Status, tc.died)
			}
			if !tc.died {
				return
			}
			tick(map[string]liveAgent{w.Name: {Pane: "w1:p1", Kind: "agy", Status: "working"}})
			if w.Ended || shownAsFailing(w) {
				t.Fatalf("restored worker still shown as failing: %+v", w)
			}
			gone()
			at := w.CreatedAt.Format(time.RFC3339Nano)
			for _, body := range []string{
				`{"pane":"w1:p1"}`, // the pane ID may be another session's by now
				`{"worker":"other","created_at":"` + at + `"}`,
				`{"worker":"task","created_at":"` + w.CreatedAt.Add(-time.Hour).Format(time.RFC3339Nano) + `"}`,
			} {
				seen(t, srv, body)
				if !shownAsFailing(w) {
					t.Fatalf("%s cleared it", body)
				}
			}
			seen(t, srv, `{"worker":"task","created_at":"`+at+`"}`)
			if v := summarizeWorkers([]*Worker{w}, nil)[0]; v.Status != "gone" {
				t.Fatalf("status in the dispatch record = %q", v.Status)
			}
			if shownAsFailing(w) {
				t.Fatal("still shown as failing after its record was opened")
			}
		})
	}
}

func seen(t *testing.T, srv *Server, body string) {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.seenPane(rec, httptest.NewRequest(http.MethodPost, "/api/seen", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/seen = %d: %s", rec.Code, rec.Body)
	}
}

func TestPageCloseIsNoFailure(t *testing.T) {
	for name, tc := range map[string]struct {
		path   string
		code   int
		closed bool
	}{
		"pane":              {path: "/api/panes/w1:p1@box/close", code: 200, closed: true},
		"workspace":         {path: "/api/workspaces/w1@box/close", code: 200, closed: true},
		"refused":           {path: "/api/panes/w1:p1@box/close", code: 409},
		"another workspace": {path: "/api/workspaces/w2@box/close", code: 200},
	} {
		t.Run(name, func(t *testing.T) {
			sp, _, srv := newConvRetryTestEnv(t)
			srv.setSuper(sp)
			w := &Worker{Name: "task", Kind: "agy", Thread: mainThread, Status: "working", PaneID: "w1:p1@box", WorkspaceID: "w1@box"}
			sp.mu.Lock()
			sp.st.Workers[w.Name] = w
			sp.mu.Unlock()
			mux := http.NewServeMux()
			// A pane on another computer: the hub rewrites the path and forwards it.
			srv.machineRoutes(mux, func(http.HandlerFunc) http.Handler {
				return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
					r.SetPathValue("id", "forwarded")
					rw.WriteHeader(tc.code)
				})
			})
			mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, tc.path, nil))
			if w.ExitKnown != tc.closed || w.midTurn() == tc.closed {
				t.Fatalf("closed=%v midTurn=%v, want closed=%v", w.ExitKnown, w.midTurn(), tc.closed)
			}
		})
	}
}
