package duomu

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
	"github.com/TaoSama/duomu/web"
)

type watchBatchQuotaCase struct {
	name      string
	execMode  string
	replyMode string
}

var watchBatchQuotaCases = []watchBatchQuotaCase{
	{"fixed_auto", watchExecModeFixed, watchReplyModeAuto},
	{"fixed_approval", watchExecModeFixed, watchReplyModeApproval},
	{"llm_auto", watchExecModeLLM, watchReplyModeAuto},
	{"llm_approval", watchExecModeLLM, watchReplyModeApproval},
}

type watchQuotaHarness struct {
	t         *testing.T
	sp        *Super
	h         *extHost
	man       *ExtManifest
	clockMu   sync.Mutex
	now       time.Time
	realClock bool
	rule      *ExtWatchRule
	seq       int
	// msgAt overrides the next message's send time when set.
	msgAt time.Time
}

func (x *watchQuotaHarness) currentNow() time.Time {
	x.clockMu.Lock()
	defer x.clockMu.Unlock()
	if x.realClock {
		return time.Now()
	}
	return x.now
}

func (x *watchQuotaHarness) advance(d time.Duration) time.Time {
	x.clockMu.Lock()
	defer x.clockMu.Unlock()
	x.now = x.now.Add(d)
	return x.now
}

func (x *watchQuotaHarness) useRealClock() {
	x.clockMu.Lock()
	x.realClock = true
	x.clockMu.Unlock()
}

func newWatchQuotaHarness(t *testing.T, tc watchBatchQuotaCase, policy *WatchWakePolicy) *watchQuotaHarness {
	t.Helper()
	sp, h, _ := newExtTestHub(t)
	pid := addTestSmallModelProvider(t, h)
	x := &watchQuotaHarness{t: t, sp: sp, h: h, man: h.cat["fake"], now: time.Now()}
	sp.nowFn = x.currentNow
	startExt(t, h, "fake")
	h.configure("fake", func(x *ExtSetting) { x.NoWrites = false })
	sp.SetIngressSemanticHook(func(context.Context, ExtWatchRule, IngressEvent) (IngressSemanticResult, error) {
		return IngressSemanticResult{Verdict: watchActionWake, Summary: "命中"}, nil
	})
	sem := map[string]any{
		"provider_id": pid, "model": "m1", "filter_prompt": "ask",
		"exec_mode": tc.execMode, "reply_mode": tc.replyMode, "include_ai_footer": false,
	}
	if tc.execMode == watchExecModeFixed {
		sem["fixed_reply"] = "统一答复"
	} else {
		sem["llm_prompt"] = "answer"
	}
	rule, _, err := sp.addWatch(watchCreateSpec{
		Kind: watchKindRule, Name: "quota " + tc.name, Enabled: boolPtr(true), Action: watchActionSemantic,
		Filter: WatchFilter{Channel: "fake", Scopes: []string{watchScopeDM}}, Semantic: sem, WakePolicy: policy,
	})
	if err != nil {
		t.Fatalf("add watch: %v", err)
	}
	x.rule = rule
	return x
}

// send files one matching DM message and waits for its verdict to land.
func (x *watchQuotaHarness) send() string {
	x.t.Helper()
	x.seq++
	id := fmt.Sprintf("msg_q_%d", x.seq)
	at := x.currentNow()
	if !x.msgAt.IsZero() {
		at = x.msgAt
	}
	if _, _, err := x.h.fileIncoming(x.man, incomingMsg{
		Chat: "dm_q", ChatName: "Alice", ChatKind: watchScopeDM, ID: id,
		Sender: "u_alice", SenderName: "Alice", Text: "问题 " + id, At: at, Live: true,
	}); err != nil {
		x.t.Fatal(err)
	}
	x.sp.semanticWg.Wait()
	return "fake:dm_q:" + id
}

func (x *watchQuotaHarness) flush(after time.Duration) int {
	x.t.Helper()
	now := x.advance(after)
	n, err := x.sp.flushDueWatchBatches(now)
	if err != nil {
		x.t.Fatalf("flush: %v", err)
	}
	return n
}

// actions counts every reply-producing artifact of the rule: model wakes,
// fixed drafts and fixed direct sends.
func (x *watchQuotaHarness) actions() (triggers []*Trigger, drafts []*Entry, outs []*OutboxItem) {
	triggers = watchRuleTriggers(x.sp, x.rule.ID)
	x.sp.mu.Lock()
	for _, e := range x.sp.st.Entries {
		if e.InboxReminder != nil && e.InboxReminder.WatchRuleID == x.rule.ID {
			drafts = append(drafts, e)
		}
	}
	x.sp.mu.Unlock()
	for _, o := range x.h.store.outs("conv = ?", "fake:dm_q") {
		if o.WatchRuleID == x.rule.ID {
			outs = append(outs, o)
		}
	}
	return triggers, drafts, outs
}

func (x *watchQuotaHarness) actionCount() int {
	triggers, drafts, outs := x.actions()
	return len(triggers) + len(drafts) + len(outs)
}

// waitDelivered waits until every send of the conversation has settled.
func (x *watchQuotaHarness) waitDelivered() {
	x.t.Helper()
	waitFor(x.t, "replies delivered", func() bool {
		for _, o := range x.h.store.outs("conv = ?", "fake:dm_q") {
			if o.State == outPending {
				return false
			}
		}
		return true
	})
}

// modelSend sends the model's direct reply to a wake, as `collie reply
// --thread` does.
func (x *watchQuotaHarness) modelSend(trig *Trigger, kind string) error {
	_, _, err := x.h.sendOutMessageWithWake("ext:fake:dm_q", "合并答复", kind, runInfo{}, trig.ID, nil, nil, nil, "", 0)
	return err
}

// approveSend sends an approved draft, as the inbox send button does.
func (x *watchQuotaHarness) approveSend(msgKey string) error {
	c, ok := x.h.store.conv("fake:dm_q")
	if !ok {
		x.t.Fatal("conversation missing")
	}
	_, err := x.h.sendInboxReplyWithWatch(c, "合并答复", false, runInfo{}, nil, "", "", nil, x.rule.ID, msgKey)
	return err
}

// replyOnce sends the single reply the latest action asks for through the
// real send paths: fixed auto sends go out by themselves, model auto replies
// go to the thread, and drafts are approved from the inbox.
func (x *watchQuotaHarness) replyOnce(tc watchBatchQuotaCase) string {
	x.t.Helper()
	triggers, drafts, outs := x.actions()
	var msgKey string
	var err error
	switch {
	case tc.execMode == watchExecModeFixed && tc.replyMode == watchReplyModeAuto:
		msgKey = outs[len(outs)-1].WatchMsgKey
	case tc.execMode == watchExecModeFixed:
		msgKey = drafts[len(drafts)-1].InboxReminder.WatchMsgKey
		err = x.approveSend(msgKey)
	case tc.replyMode == watchReplyModeAuto:
		msgKey = triggers[len(triggers)-1].WatchMsgKey
		err = x.modelSend(triggers[len(triggers)-1], extproto.KindAnswer)
	default:
		msgKey = triggers[len(triggers)-1].WatchMsgKey
		err = x.approveSend(msgKey)
	}
	if err != nil {
		x.t.Fatalf("reply for %s: %v", msgKey, err)
	}
	x.waitDelivered()
	return msgKey
}

func (x *watchQuotaHarness) replies() int {
	x.t.Helper()
	_, total, err := x.sp.watchStatsByWindow([]string{x.rule.ID}, "all")
	if err != nil {
		x.t.Fatal(err)
	}
	return total.AutoReplied + total.ManualReplied
}

func (x *watchQuotaHarness) waitHitCount(want int) {
	x.t.Helper()
	waitFor(x.t, fmt.Sprintf("HitCount=%d", want), func() bool {
		x.sp.mu.Lock()
		defer x.sp.mu.Unlock()
		_, r := x.sp.watchByIDLocked(x.rule.ID)
		return r != nil && r.HitCount == want
	})
}

func (x *watchQuotaHarness) replyKind(msgKey string) (kind, summary string) {
	x.t.Helper()
	if err := x.sp.db.QueryRow(`SELECT reply_kind, summary FROM ext_watch_hits WHERE rule_id=? AND msg_key=?`,
		x.rule.ID, msgKey).Scan(&kind, &summary); err != nil {
		x.t.Fatalf("hit %s: %v", msgKey, err)
	}
	return kind, summary
}

// TestWatchBatchMergesEveryExecMode runs every execution mode through the same
// quiet batch: a burst produces exactly one reply action anchored on the
// latest message, and the rule counts one reply.
func TestWatchBatchMergesEveryExecMode(t *testing.T) {
	for _, tc := range watchBatchQuotaCases {
		t.Run(tc.name, func(t *testing.T) {
			x := newWatchQuotaHarness(t, tc, &WatchWakePolicy{Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet}})
			var last string
			for i := 0; i < 3; i++ {
				last = x.send()
				x.advance(time.Second)
			}
			if got := x.actionCount(); got != 0 {
				t.Fatalf("burst produced %d actions before the quiet deadline", got)
			}
			if n := x.flush(3 * time.Second); n != 1 {
				t.Fatalf("flush handled %d actions, want 1", n)
			}
			triggers, drafts, outs := x.actions()
			if got := len(triggers) + len(drafts) + len(outs); got != 1 {
				t.Fatalf("burst produced %d actions, want 1 (triggers=%d drafts=%d outs=%d)", got, len(triggers), len(drafts), len(outs))
			}
			switch {
			case len(triggers) == 1:
				if triggers[0].WatchMsgKey != last || len(triggers[0].WatchBatchMsgs) != 3 || triggers[0].WatchReplyMode != tc.replyMode {
					t.Fatalf("batch trigger anchor=%q items=%d mode=%q", triggers[0].WatchMsgKey, len(triggers[0].WatchBatchMsgs), triggers[0].WatchReplyMode)
				}
				if tc.replyMode == watchReplyModeAuto && !strings.Contains(triggers[0].Text, "duomu reply --thread ext:fake:dm_q") {
					t.Fatalf("auto batch prompt lacks the direct reply route:\n%s", triggers[0].Text)
				}
			case len(drafts) == 1:
				if drafts[0].InboxReminder.WatchMsgKey != last || !strings.Contains(drafts[0].Text, "连发 3 条") {
					t.Fatalf("fixed draft anchor=%q text=%q", drafts[0].InboxReminder.WatchMsgKey, drafts[0].Text)
				}
			default:
				if outs[0].WatchMsgKey != last || outs[0].ReplyTo != "msg_q_3" || outs[0].Text != "统一答复" {
					t.Fatalf("fixed send anchor=%q replyTo=%q text=%q", outs[0].WatchMsgKey, outs[0].ReplyTo, outs[0].Text)
				}
			}
			if got := x.replyOnce(tc); got != last {
				t.Fatalf("reply anchored on %q, want %q", got, last)
			}
			waitFor(t, "one recorded reply", func() bool { return x.replies() == 1 })
			x.waitHitCount(1)
		})
	}
}

// TestWatchReplyQuotaCountsRepliesAndSkipsOverLimit checks the quota for every
// execution mode, with and without batching: a batch answered once spends one
// reply, unanswered matches spend nothing, and over-limit matches are skipped
// and visible in the ledger.
func TestWatchReplyQuotaCountsRepliesAndSkipsOverLimit(t *testing.T) {
	for _, batched := range []bool{false, true} {
		for _, tc := range watchBatchQuotaCases {
			name := tc.name + "_single"
			if batched {
				name = tc.name + "_batched"
			}
			t.Run(name, func(t *testing.T) {
				policy := &WatchWakePolicy{Quota: WatchQuotaPolicy{Max: 2, Window: "1h"}}
				if batched {
					policy.Batch = WatchBatchPolicy{Mode: watchBatchModeQuiet}
				}
				x := newWatchQuotaHarness(t, tc, policy)
				round := func() []string {
					var keys []string
					n := 1
					if batched {
						n = 3
					}
					for i := 0; i < n; i++ {
						keys = append(keys, x.send())
					}
					if batched {
						x.flush(3 * time.Second)
					}
					return keys
				}

				// An answered round spends one reply, however many messages it held.
				round()
				x.replyOnce(tc)
				waitFor(t, "first reply", func() bool { return x.replies() == 1 })
				// A matched round that nobody answers spends nothing.
				if tc.execMode == watchExecModeLLM {
					round()
					if x.replies() != 1 {
						t.Fatal("unanswered match spent quota")
					}
				}
				round()
				x.replyOnce(tc)
				waitFor(t, "second reply", func() bool { return x.replies() == 2 })
				x.waitHitCount(2)

				before := x.actionCount()
				blocked := round()
				if got := x.actionCount(); got != before {
					t.Fatalf("over-quota round produced %d new actions", got-before)
				}
				for _, key := range blocked {
					kind, summary := x.replyKind(key)
					if kind != watchReplyQuotaExceeded || !strings.Contains(summary, "已达回复额度（1 小时内最多 2 次）") {
						t.Fatalf("blocked hit %s kind=%q summary=%q", key, kind, summary)
					}
				}
				if batched {
					var collecting int
					if err := x.sp.db.QueryRow(`SELECT COUNT(*) FROM ext_watch_batches WHERE rule_id=? AND status=?`,
						x.rule.ID, watchBatchStatusCollecting).Scan(&collecting); err != nil || collecting != 0 {
						t.Fatalf("over-quota messages opened a batch: collecting=%d err=%v", collecting, err)
					}
				}

				// Replies leave the rolling window and the rule answers again.
				x.advance(2 * time.Hour) // done_at uses the real clock; leave slack for slow runs
				round()
				if got := x.actionCount(); got != before+1 {
					t.Fatalf("after the window: %d new actions, want 1", got-before)
				}
			})
		}
	}
}

// TestWatchBatchQuotaReachedWhileCollecting covers a reply that spends the
// last quota while a later batch is still waiting: the flush skips it.
func TestWatchBatchQuotaReachedWhileCollecting(t *testing.T) {
	for _, tc := range watchBatchQuotaCases {
		t.Run(tc.name, func(t *testing.T) {
			x := newWatchQuotaHarness(t, tc, &WatchWakePolicy{
				Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet},
				Quota: WatchQuotaPolicy{Max: 1, Window: "1h"},
			})
			x.send()
			x.flush(3 * time.Second)
			waiting := []string{x.send(), x.send()}
			x.replyOnce(tc)
			waitFor(t, "first reply", func() bool { return x.replies() == 1 })
			before := x.actionCount()
			x.flush(3 * time.Second)
			if got := x.actionCount(); got != before {
				t.Fatalf("flush past the quota produced %d actions", got-before)
			}
			// A queued fixed send already counts, so its followers are refused
			// on arrival instead of in the flush.
			if tc.execMode != watchExecModeFixed || tc.replyMode != watchReplyModeAuto {
				var status string
				if err := x.sp.db.QueryRow(`SELECT status FROM ext_watch_batches WHERE rule_id=? ORDER BY rowid DESC LIMIT 1`,
					x.rule.ID).Scan(&status); err != nil || status != watchBatchStatusQuota {
					t.Fatalf("batch status=%q err=%v", status, err)
				}
			}
			for _, key := range waiting {
				if kind, _ := x.replyKind(key); kind != watchReplyQuotaExceeded {
					t.Fatalf("waiting hit %s kind=%q", key, kind)
				}
			}
		})
	}
}

func TestWatchBatchModelAcceptsOneReply(t *testing.T) {
	tc := watchBatchQuotaCase{"llm_auto", watchExecModeLLM, watchReplyModeAuto}
	x := newWatchQuotaHarness(t, tc, &WatchWakePolicy{Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet}})
	x.send()
	x.send()
	x.flush(3 * time.Second)
	trig := watchRuleTriggers(x.sp, x.rule.ID)[0]
	if err := x.modelSend(trig, extproto.KindAnswer); err != nil {
		t.Fatalf("first reply: %v", err)
	}
	for _, kind := range []string{extproto.KindAnswer, extproto.KindProgress} {
		if err := x.modelSend(trig, kind); !errors.Is(err, errWatchBatchReplied) {
			t.Fatalf("second %s send err=%v, want errWatchBatchReplied", kind, err)
		}
	}
	x.waitDelivered()
	if got := len(x.h.store.outs("conv = ?", "fake:dm_q")); got != 1 {
		t.Fatalf("batch delivered %d sends, want 1", got)
	}

	// A failed send does not use up the batch's reply.
	y := newWatchQuotaHarness(t, tc, &WatchWakePolicy{Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet}})
	y.send()
	y.flush(3 * time.Second)
	failed := watchRuleTriggers(y.sp, y.rule.ID)[0]
	if err := putOut(y.sp.db, &OutboxItem{Ref: "o_failed", Conv: "fake:dm_q", Trigger: failed.ID, State: extproto.DeliveryFailed, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := y.modelSend(failed, extproto.KindAnswer); err != nil {
		t.Fatalf("reply after a failed send: %v", err)
	}

	// A per-message wake is not a batch and keeps its existing reply rules.
	single := newWatchQuotaHarness(t, tc, nil)
	single.send()
	one := watchRuleTriggers(single.sp, single.rule.ID)[0]
	for i := 0; i < 2; i++ {
		if err := single.modelSend(one, extproto.KindAnswer); err != nil {
			t.Fatalf("per-message reply %d: %v", i, err)
		}
	}
}

// TestWatchQuotaHoldsAtSendTime covers actions created before the limit was
// reached: drafts approved one after another and model wakes that each send.
func TestWatchQuotaHoldsAtSendTime(t *testing.T) {
	for _, tc := range []watchBatchQuotaCase{
		{"fixed_approval", watchExecModeFixed, watchReplyModeApproval},
		{"llm_approval", watchExecModeLLM, watchReplyModeApproval},
		{"llm_auto", watchExecModeLLM, watchReplyModeAuto},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newWatchQuotaHarness(t, tc, &WatchWakePolicy{
				Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet},
				Quota: WatchQuotaPolicy{Max: 1, Window: "1h"},
			})
			x.send()
			x.flush(3 * time.Second)
			x.send()
			x.flush(3 * time.Second)
			triggers, drafts, _ := x.actions()
			if len(triggers)+len(drafts) != 2 {
				t.Fatalf("want two pending actions, got triggers=%d drafts=%d", len(triggers), len(drafts))
			}
			send := func(i int) error {
				switch {
				case len(drafts) == 2:
					return x.approveSend(drafts[i].InboxReminder.WatchMsgKey)
				case tc.replyMode == watchReplyModeAuto:
					return x.modelSend(triggers[i], extproto.KindAnswer)
				default:
					return x.approveSend(triggers[i].WatchMsgKey)
				}
			}
			if err := send(0); err != nil {
				t.Fatalf("first reply: %v", err)
			}
			err := send(1)
			if !watchReplyRefused(err) || !strings.Contains(err.Error(), "已达回复额度") {
				t.Fatalf("second reply err=%v, want quota refusal", err)
			}
			x.waitDelivered()
			if got := len(x.h.store.outs("conv = ?", "fake:dm_q")); got != 1 {
				t.Fatalf("delivered %d replies past a quota of 1", got)
			}
			refused := triggers
			key := ""
			if len(drafts) == 2 {
				key = drafts[1].InboxReminder.WatchMsgKey
			} else {
				key = refused[1].WatchMsgKey
			}
			if kind, summary := x.replyKind(key); kind != watchReplyQuotaExceeded || summary != "命中" {
				t.Fatalf("refused send left ledger kind=%q summary=%q", kind, summary)
			}
			// Once the window passes, the refused reply can still go out and
			// is recorded as replied.
			x.advance(2 * time.Hour) // done_at uses the real clock; leave slack for slow runs
			if err := send(1); err != nil {
				t.Fatalf("retry after the window: %v", err)
			}
			x.waitDelivered()
			waitFor(t, "retried reply recorded", func() bool {
				kind, _ := x.replyKind(key)
				return kind == watchReplyKindAuto || kind == watchReplyKindApproved
			})
			if _, summary := x.replyKind(key); summary != "命中" {
				t.Fatalf("replied hit still shows summary %q", summary)
			}
		})
	}
}

// TestWatchBatchFixedReplyAnchorsOnLatestMessage feeds verdicts out of order:
// the reply must answer the message sent last, not the verdict finished last.
func TestWatchBatchFixedReplyAnchorsOnLatestMessage(t *testing.T) {
	tc := watchBatchQuotaCase{"fixed_auto", watchExecModeFixed, watchReplyModeAuto}
	x := newWatchQuotaHarness(t, tc, &WatchWakePolicy{Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet}})
	base := x.currentNow()
	x.msgAt = base.Add(2 * time.Second)
	later := x.send()
	x.msgAt = base
	x.send()
	x.flush(3 * time.Second)
	_, _, outs := x.actions()
	if len(outs) != 1 || outs[0].WatchMsgKey != later || outs[0].ReplyTo != "msg_q_1" {
		t.Fatalf("fixed reply anchored on %+v, want %s", outs, later)
	}
}

func TestWatchBatchQuotaSkipRestoresOnceRule(t *testing.T) {
	tc := watchBatchQuotaCase{"llm_approval", watchExecModeLLM, watchReplyModeApproval}
	x := newWatchQuotaHarness(t, tc, &WatchWakePolicy{
		Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet},
		Quota: WatchQuotaPolicy{Max: 1, Window: "1h"},
	})
	once := true
	if _, _, err := x.sp.updateWatch(x.rule.ID, watchUpdateSpec{Once: &once}); err != nil {
		t.Fatal(err)
	}
	enabled := func() bool {
		x.sp.mu.Lock()
		defer x.sp.mu.Unlock()
		_, cur := x.sp.watchByIDLocked(x.rule.ID)
		return cur.Enabled
	}
	x.send()
	if enabled() {
		t.Fatal("once rule was not consumed by its first hit")
	}
	// Another reply spends the quota while the batch is still waiting.
	if err := putOut(x.sp.db, &OutboxItem{Ref: "o_other", Conv: "fake:other", State: extproto.DeliverySent, At: time.Now(), DoneAt: time.Now(), WatchRuleID: x.rule.ID}); err != nil {
		t.Fatal(err)
	}
	x.flush(3 * time.Second)
	if x.actionCount() != 0 {
		t.Fatal("over-quota batch produced an action")
	}
	if !enabled() {
		t.Fatal("a once rule skipped by the quota stayed consumed")
	}
}

func TestWatchReplyCountSurvivesRestart(t *testing.T) {
	tc := watchBatchQuotaCase{"fixed_auto", watchExecModeFixed, watchReplyModeAuto}
	x := newWatchQuotaHarness(t, tc, nil)
	x.send()
	x.waitDelivered()
	x.waitHitCount(1)
	if err := x.sp.loadWatchRules(); err != nil {
		t.Fatal(err)
	}
	x.waitHitCount(1)
}

func TestWatchQuotaPolicyNormalization(t *testing.T) {
	filter := WatchFilter{Scopes: []string{watchScopeDM}}
	sem := map[string]any{"exec_mode": watchExecModeFixed, "reply_mode": watchReplyModeAuto, "filter_mode": "exact", "fixed_reply": "x"}
	p := &WatchWakePolicy{Quota: WatchQuotaPolicy{Max: 5}}
	if err := normalizeWatchWakePolicy(p, watchKindRule, watchActionSemantic, filter, sem, true); err != nil {
		t.Fatal(err)
	}
	if p.Quota.Window != "86400s" || p.Batch.Mode != watchBatchModeOff {
		t.Fatalf("defaults: %+v", p)
	}
	for _, bad := range []WatchQuotaPolicy{{Max: -1}, {Max: 1, Window: "8d"}, {Max: 1, Window: "1.5s"}, {Max: 1, Window: "soon"}} {
		if err := normalizeWatchWakePolicy(&WatchWakePolicy{Quota: bad}, watchKindRule, watchActionSemantic, filter, sem, true); err == nil {
			t.Fatalf("accepted quota %+v", bad)
		}
	}
	zero := &WatchWakePolicy{Quota: WatchQuotaPolicy{Window: "1h"}}
	if err := normalizeWatchWakePolicy(zero, watchKindRule, watchActionSemantic, filter, sem, true); err != nil || zero.Quota != (WatchQuotaPolicy{}) {
		t.Fatalf("unlimited quota kept a window: %+v err=%v", zero.Quota, err)
	}
	if err := normalizeWatchWakePolicy(&WatchWakePolicy{Quota: WatchQuotaPolicy{Max: 1}}, watchKindWatch, watchActionWake, filter, nil, true); err == nil {
		t.Fatal("non-reply rule accepted a reply quota")
	}

	quotaOnly := &ExtWatchRule{Action: watchActionSemantic, WakePolicy: &WatchWakePolicy{Quota: WatchQuotaPolicy{Max: 1, Window: "60s"}}}
	withoutQuota := &ExtWatchRule{Action: watchActionSemantic, WakePolicy: &WatchWakePolicy{}}
	if watchBatchExecutionPolicyChanged(quotaOnly, withoutQuota) {
		t.Fatal("changing only the quota cancelled waiting batches")
	}
}

func TestWatchQuotaCountsSendsStillInFlight(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	rule := &ExtWatchRule{ID: "w_inflight", WakePolicy: &WatchWakePolicy{Quota: WatchQuotaPolicy{Max: 1, Window: "3600s"}}}
	check := func() string {
		tx, err := sp.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		note, err := watchQuotaExceededTx(tx, rule, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return note
	}
	if check() != "" {
		t.Fatal("empty ledger reported over quota")
	}
	if err := putOut(sp.db, &OutboxItem{Ref: "o_inflight", Conv: "fake:dm", State: outPending, At: time.Now(), WatchRuleID: rule.ID}); err != nil {
		t.Fatal(err)
	}
	if check() == "" {
		t.Fatal("a queued direct send did not count against the quota")
	}
}

func TestWatchQuotaReleasesFailedSends(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	rule := &ExtWatchRule{ID: "w_failed", WakePolicy: &WatchWakePolicy{Quota: WatchQuotaPolicy{Max: 1, Window: "3600s"}}}
	for _, state := range []string{extproto.DeliveryFailed, extproto.DeliveryExpired} {
		if err := putOut(sp.db, &OutboxItem{Ref: "o_" + state, Conv: "fake:dm", State: state, At: time.Now(), WatchRuleID: rule.ID}); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if note, err := watchQuotaExceededTx(tx, rule, time.Now()); err != nil || note != "" {
		t.Fatalf("failed sends spent quota: note=%q err=%v", note, err)
	}
}

// TestWatchQuotaShortWindowCountsDeliveryTime uses a window shorter than the
// quiet wait: a fixed send prepared at the first hit still holds the quota
// right after it is delivered.
func TestWatchQuotaShortWindowCountsDeliveryTime(t *testing.T) {
	tc := watchBatchQuotaCase{"fixed_auto", watchExecModeFixed, watchReplyModeAuto}
	x := newWatchQuotaHarness(t, tc, &WatchWakePolicy{
		Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet, Quiet: "3s", MaxWait: "3s"},
		Quota: WatchQuotaPolicy{Max: 1, Window: "2s"},
	})
	x.useRealClock()
	x.send()
	time.Sleep(3100 * time.Millisecond)
	if n, err := x.sp.flushDueWatchBatches(time.Now()); err != nil || n != 1 {
		t.Fatalf("flush n=%d err=%v", n, err)
	}
	x.waitDelivered()
	key := x.send()
	if kind, _ := x.replyKind(key); kind != watchReplyQuotaExceeded {
		t.Fatalf("hit right after delivery kind=%q, want quota_exceeded", kind)
	}
}

func TestWatchQuotaKeepsStaleInFlightSends(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	rule := &ExtWatchRule{ID: "w_stale", WakePolicy: &WatchWakePolicy{Quota: WatchQuotaPolicy{Max: 1, Window: "60s"}}}
	old := time.Now().Add(-time.Hour)
	if err := putOut(sp.db, &OutboxItem{Ref: "o_deferred", Conv: "fake:dm", State: extproto.DeliveryDeferred, At: old, WatchRuleID: rule.ID}); err != nil {
		t.Fatal(err)
	}
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if note, err := watchQuotaExceededTx(tx, rule, time.Now()); err != nil || note == "" {
		t.Fatalf("an old deferred send stopped counting: note=%q err=%v", note, err)
	}
}

// TestWatchQuotaSurvivesOutboxTrim keeps watch replies the quota still
// counts, a deferred one and one created long ago that only just finished,
// while other sends keep the plain retention.
func TestWatchQuotaSurvivesOutboxTrim(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	now := time.Now()
	old := now.Add(-outboxKeep - 24*time.Hour)
	for _, o := range []*OutboxItem{
		{Ref: "o_late_sent", State: extproto.DeliverySent, At: old, DoneAt: now, WatchRuleID: "w_sent"},
		{Ref: "o_old_deferred", State: extproto.DeliveryDeferred, At: old, WatchRuleID: "w_deferred"},
		{Ref: "o_old_done", State: extproto.DeliverySent, At: old, DoneAt: old, WatchRuleID: "w_done"},
		// Sends outside watch rules keep the plain retention by creation time.
		{Ref: "o_plain_deferred", State: extproto.DeliveryDeferred, At: old},
		{Ref: "o_plain_late_sent", State: extproto.DeliverySent, At: old, DoneAt: now},
	} {
		o.Conv = "fake:dm"
		if err := putOut(sp.db, o); err != nil {
			t.Fatal(err)
		}
	}
	h.store.trimOutbox(now)
	for id, want := range map[string]bool{"w_sent": true, "w_deferred": true, "w_done": false} {
		rule := &ExtWatchRule{ID: id, WakePolicy: &WatchWakePolicy{Quota: WatchQuotaPolicy{Max: 1, Window: "3600s"}}}
		tx, err := sp.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		note, err := watchQuotaExceededTx(tx, rule, now)
		tx.Rollback()
		if err != nil {
			t.Fatal(err)
		}
		if got := note != ""; got != want {
			t.Fatalf("%s after trim: over quota=%v, want %v", id, got, want)
		}
	}
	if left := len(h.store.outs("conv = ?", "fake:dm")); left != 2 {
		t.Fatalf("trim left %d sends, want the two still counted", left)
	}
}

// TestWatchQuotaReleasesAbandonedDeferred gives up a rule reply the extension
// deferred and never settled: it stops holding the quota.
func TestWatchQuotaReleasesAbandonedDeferred(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	rule := &ExtWatchRule{ID: "w_abandoned", WakePolicy: &WatchWakePolicy{Quota: WatchQuotaPolicy{Max: 1, Window: "3600s"}}}
	if err := putOut(sp.db, &OutboxItem{Ref: "o_abandoned", Conv: "fake:dm", State: extproto.DeliveryDeferred,
		At: time.Now().Add(-365 * 24 * time.Hour), WatchRuleID: rule.ID}); err != nil {
		t.Fatal(err)
	}
	h.housekeep()
	if o := h.store.out("o_abandoned"); o == nil || o.State != extproto.DeliveryExpired {
		t.Fatalf("abandoned deferred reply = %+v, want expired", o)
	}
	tx, err := sp.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if note, err := watchQuotaExceededTx(tx, rule, time.Now()); err != nil || note != "" {
		t.Fatalf("abandoned deferred reply still holds the quota: note=%q err=%v", note, err)
	}
}

// TestWatchLateDeliveryAfterGiveUpCountsOnce delivers a deferred approved
// reply around the hub giving up on it, in both orders: the reply counts
// once, and approving the same draft again is refused.
func TestWatchLateDeliveryAfterGiveUpCountsOnce(t *testing.T) {
	for _, tc := range []struct {
		name        string
		expireFirst bool
	}{{"expire_then_sent", true}, {"sent_then_expire", false}} {
		t.Run(tc.name, func(t *testing.T) {
			x := newWatchQuotaHarness(t, watchBatchQuotaCase{"fixed_approval", watchExecModeFixed, watchReplyModeApproval},
				&WatchWakePolicy{Quota: WatchQuotaPolicy{Max: 1, Window: "1h"}})
			key := x.send()
			o := &OutboxItem{Ref: "o_late", Conv: "fake:dm_q", Kind: extproto.KindAnswer, Text: "统一答复",
				State: extproto.DeliveryDeferred, At: time.Now().Add(-watchDeferredGiveUp - time.Hour),
				WatchRuleID: x.rule.ID, WatchMsgKey: key, WatchReplyKind: watchReplyKindApproved}
			if err := putOut(x.sp.db, o); err != nil {
				t.Fatal(err)
			}
			r := &extRun{h: x.h, man: &ExtManifest{ID: "fake"}}
			sent := func() {
				for i := 0; i < 2; i++ {
					if err := x.h.delivered(r, extproto.Delivery{Ref: o.Ref, State: extproto.DeliverySent, MessageID: "late"}); err != nil {
						t.Fatal(err)
					}
				}
			}
			if tc.expireFirst {
				x.h.housekeep()
				if got := x.h.store.out(o.Ref); got.State != extproto.DeliveryExpired {
					t.Fatalf("given-up reply state=%s, want expired", got.State)
				}
				sent()
			} else {
				sent()
				x.h.housekeep()
			}
			if got := x.h.store.out(o.Ref); got.State != extproto.DeliverySent {
				t.Fatalf("late delivered reply state=%s, want sent", got.State)
			}
			x.waitHitCount(1)
			if n := x.replies(); n != 1 {
				t.Fatalf("late delivery counted %d replies", n)
			}
			if kind, _ := x.replyKind(key); kind != watchReplyKindApproved {
				t.Fatalf("late delivery ledger kind=%q", kind)
			}
			if err := x.approveSend(key); !errors.Is(err, errWatchReplyApproved) {
				t.Fatalf("re-approval after the late delivery err=%v", err)
			}
			if got := len(x.h.store.outs("conv = ?", "fake:dm_q")); got != 1 {
				t.Fatalf("draft went out %d times", got)
			}
		})
	}
}

// TestPlainDeferredSendsKeepWeeklyRetention files one never-settled send a
// day outside any watch rule: only the last week survives a trim, and the
// trimmed sends' attachments go with them.
func TestPlainDeferredSendsKeepWeeklyRetention(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	dir := t.TempDir()
	now := time.Now()
	for day := 1; day <= 30; day++ {
		path := fmt.Sprintf("%s/day%d", dir, day)
		if err := os.WriteFile(path, []byte("attachment"), 0o600); err != nil {
			t.Fatal(err)
		}
		h.store.putOut(&OutboxItem{Ref: fmt.Sprintf("o_day%d", day), Conv: "fake:dm", State: extproto.DeliveryDeferred,
			At: now.Add(-time.Duration(day)*24*time.Hour + time.Minute), Files: []OutFile{{Path: path}}})
	}
	h.store.trimOutbox(now)
	if left := len(h.store.outs("conv = ?", "fake:dm")); left != 7 {
		t.Fatalf("trim kept %d plain deferred sends, want the last 7 days", left)
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 7 {
		t.Fatalf("trim kept %d attachments, want 7", len(files))
	}
}

// TestWatchReplyCountRecoversSendWithoutCallback covers a hub that stopped
// after a send turned sent but before its ledger update ran.
func TestWatchReplyCountRecoversSendWithoutCallback(t *testing.T) {
	tc := watchBatchQuotaCase{"llm_approval", watchExecModeLLM, watchReplyModeApproval}
	x := newWatchQuotaHarness(t, tc, nil)
	x.send()
	trig := watchRuleTriggers(x.sp, x.rule.ID)[0]
	if err := putOut(x.sp.db, &OutboxItem{
		Ref: "o_sent", Conv: "fake:dm_q", State: extproto.DeliverySent, At: time.Now(), DoneAt: time.Now(),
		WatchRuleID: x.rule.ID, WatchMsgKey: trig.WatchMsgKey, WatchReplyKind: watchReplyKindApproved,
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := x.sp.loadWatchRules(); err != nil {
			t.Fatal(err)
		}
		x.waitHitCount(1)
	}
	if kind, _ := x.replyKind(trig.WatchMsgKey); kind != watchReplyKindApproved {
		t.Fatalf("recovered ledger kind=%q", kind)
	}
}

func TestWatchApprovedReplySendsOnce(t *testing.T) {
	tc := watchBatchQuotaCase{"fixed_approval", watchExecModeFixed, watchReplyModeApproval}
	x := newWatchQuotaHarness(t, tc, &WatchWakePolicy{Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet}})
	x.send()
	x.send()
	x.flush(3 * time.Second)
	_, drafts, _ := x.actions()
	key := drafts[0].InboxReminder.WatchMsgKey
	if err := x.approveSend(key); err != nil {
		t.Fatalf("first approval: %v", err)
	}
	if err := x.approveSend(key); !errors.Is(err, errWatchReplyApproved) {
		t.Fatalf("second approval err=%v, want errWatchReplyApproved", err)
	}
	x.waitDelivered()
	if got := len(x.h.store.outs("conv = ?", "fake:dm_q")); got != 1 {
		t.Fatalf("approval sent %d times", got)
	}
}

// TestWatchApprovedDraftOwnsItsMessage approves one merged draft through the
// inbox API: the draft answers its own message, so naming another message of
// the batch cannot send it a second time.
func TestWatchApprovedDraftOwnsItsMessage(t *testing.T) {
	tc := watchBatchQuotaCase{"fixed_approval", watchExecModeFixed, watchReplyModeApproval}
	x := newWatchQuotaHarness(t, tc, &WatchWakePolicy{Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet}})
	first := x.send()
	second := x.send()
	x.flush(3 * time.Second)
	_, drafts, _ := x.actions()
	if len(drafts) != 1 || drafts[0].InboxReminder.WatchMsgKey != second {
		t.Fatalf("want one draft on %s, got %d", second, len(drafts))
	}
	x.sp.s.web = web.FS
	x.sp.s.auths = newAuth(x.sp.db, "master")
	mux := http.NewServeMux()
	x.sp.s.extRoutes(mux)
	post := func(key string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/inbox/reply", strings.NewReader(fmt.Sprintf(
			`{"id":"fake:dm_q","text":"合并答复","reminder_entry_id":%q,"watch_msg_key":%q}`, drafts[0].ID, key)))
		req.Header.Set("Authorization", "Bearer master")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code
	}
	for i, step := range []struct {
		key  string
		want int
	}{{second, http.StatusOK}, {second, http.StatusConflict}, {first, http.StatusConflict}, {"", http.StatusConflict}} {
		if got := post(step.key); got != step.want {
			t.Fatalf("step %d key=%q status=%d, want %d", i, step.key, got, step.want)
		}
	}
	x.waitDelivered()
	if got := len(x.h.store.outs("conv = ?", "fake:dm_q")); got != 1 {
		t.Fatalf("one draft sent %d times", got)
	}
}

func TestWatchBatchDraftAfterDirectSendIsRefused(t *testing.T) {
	tc := watchBatchQuotaCase{"llm_auto", watchExecModeLLM, watchReplyModeAuto}
	x := newWatchQuotaHarness(t, tc, &WatchWakePolicy{Batch: WatchBatchPolicy{Mode: watchBatchModeQuiet}})
	x.send()
	x.flush(3 * time.Second)
	trig := watchRuleTriggers(x.sp, x.rule.ID)[0]
	// Give this draft-dedup fixture a concrete inbox source.
	const inbox = "#/inbox/larkx/dm_q"
	x.sp.mu.Lock()
	trig.WatchBatchMsgs[0].InboxHref = inbox
	x.sp.mu.Unlock()
	if err := x.modelSend(trig, extproto.KindAnswer); err != nil {
		t.Fatal(err)
	}
	for _, re := range []string{trig.ID, "#" + trig.ID} {
		reminder := &inboxReminder{Href: inbox, Draft: "草稿", WatchRuleID: x.rule.ID, WatchMsgKey: trig.WatchMsgKey, WatchBatchID: trig.WatchBatchID}
		if _, _, err := x.sp.replyWithAutoPick(mainThread, "草稿", re, nil, false, reminder, nil, "", "", "", nil); !errors.Is(err, errWatchBatchReplied) {
			t.Fatalf("draft with re=%q after a direct send err=%v", re, err)
		}
	}
}
