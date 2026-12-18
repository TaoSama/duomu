package duomu

import (
	"sync"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func directedDocFixture(t *testing.T, full bool) (*Super, *extHost, InboxConv) {
	t.Helper()
	sp, h, _, c := docAIHub(t, nil)
	if err := h.fileDocSnapshot(c, fixtureSnapshot(), time.Now(), "", true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.store.changeConv(c.ID, func(current *InboxConv) error {
		current.Anyone, current.DocAIAll = true, full
		current.AllowDangerous = full
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	c, _ = h.store.conv(c.ID)
	sp.st.Settings.ExtOtherTriggerEnabled = true
	return sp, h, c
}

func directedDocFloor(id, author, before, shown, target, after string, at time.Time) extproto.LarkDocReply {
	parts := make([]extproto.LarkDocReplyPart, 0, 3)
	for _, part := range []extproto.LarkDocReplyPart{{Text: before}, {Text: shown, Mention: target}, {Text: after}} {
		if part.Text != "" {
			parts = append(parts, part)
		}
	}
	return extproto.LarkDocReply{ID: id, AuthorID: author, Author: "示例成员", Text: before + shown + after, Parts: parts, At: at.Unix()}
}

func docSnapshotWithFloors(floors ...extproto.LarkDocReply) extproto.LarkDocResult {
	result := fixtureSnapshot()
	result.Comments = []extproto.LarkDocComment{{ID: "thread", Quote: "批注原文", Replies: floors}}
	return result
}

func TestLarkDocDirectedTriggerRules(t *testing.T) {
	sp, h, c := directedDocFixture(t, false)
	at := time.Now().Add(2 * time.Second)
	floors := []extproto.LarkDocReply{
		directedDocFloor("main-first", "2002", "", "@我", "self", " /ai 问题", at),
		directedDocFloor("main-reverse", "2002", "/ai　", "@我", "self", "\n问题", at),
		directedDocFloor("other-first", "2002", "", "@我", "self", "：/aiq 别人词", at),
		directedDocFloor("other-reverse", "2002", "/aiq", "@我", "self", " 别人词", at),
		docFloor("bare-main", "2002", "/ai 不应触发", at),
		docFloor("bare-other", "2002", "/aiq 不应触发", at),
		docFloor("typed", "2002", "@我 /ai 手打", at),
		directedDocFloor("everyone", "2002", "", "@所有人", "all", " /ai 不应触发", at),
		docFloor("plain", "2002", "普通评论", at),
		docFloor("owner", "1001", "[图片] /ai 自己", at),
		directedDocFloor("media-directed", "2002", "[图片]\n[视频]：", "@我", "self", " /aiq 有图", at),
		directedDocFloor("media-other-person", "2002", "[图片]", "@同事", "person", " /aiq", at),
		docFloor("media-prose", "1001", "[图片] 随便说句 /ai", at),
		directedDocFloor("owner-yield", "1001", "/ai ", "@同事", "person", " 问题", at),
		directedDocFloor("owner-mid", "1001", "/ai 帮我回 ", "@同事", "person", "", at),
	}
	if err := h.fileDocSnapshot(c, docSnapshotWithFloors(floors...), time.Time{}, "", false); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"main-first": "问题", "main-reverse": "问题", "other-first": "别人词", "other-reverse": "别人词",
		"owner": "自己", "owner-mid": "帮我回 @同事", "media-directed": "有图",
	}
	if len(sp.st.Triggers) != len(want) {
		t.Fatalf("got %d document triggers, want %d: %+v", len(sp.st.Triggers), len(want), sp.st.Triggers)
	}
	for _, trigger := range sp.st.Triggers {
		id := trigger.LarkRequest.Doc.Reply
		request, ok := want[id]
		if !ok || trigger.LarkText != request {
			t.Errorf("unexpected document trigger %s with request %q", id, trigger.LarkText)
			continue
		}
		if trigger.LarkRequest.Actor == larkMember {
			if delivery, ok := sp.larkDeliveryLocked(trigger); !ok || delivery.mode != larkRestricted {
				t.Errorf("member delivery = %+v, %t", delivery, ok)
			}
		}
	}
}

func TestLarkDocFullTriggerKeepsPriority(t *testing.T) {
	sp, h, c := directedDocFixture(t, true)
	at := time.Now().Add(2 * time.Second)
	floors := []extproto.LarkDocReply{
		docFloor("plain", "2002", "成员原样交办", at),
		docFloor("bare-main", "2002", "/ai 问题", at),
		docFloor("bare-other", "2002", "/aiq 全量原文", at),
		docFloor("typed", "2002", "@我 /ai 手打也全量", at),
		docFloor("member-alias", "2002", "/ai fast 全量任务", at),
		directedDocFloor("owner-other", "1001", "/ai ", "@同事", "person", " 全量不让路", at),
	}
	if err := h.fileDocSnapshot(c, docSnapshotWithFloors(floors...), time.Time{}, "", false); err != nil {
		t.Fatal(err)
	}
	if len(sp.st.Triggers) != len(floors) {
		t.Fatalf("full mode created %d tasks, want %d", len(sp.st.Triggers), len(floors))
	}
	for _, trigger := range sp.st.Triggers {
		switch trigger.LarkRequest.Doc.Reply {
		case "plain":
			if trigger.LarkText != "成员原样交办" {
				t.Errorf("plain full request = %q", trigger.LarkText)
			}
		case "member-alias":
			if trigger.Alias != "fast" || trigger.LarkText != "全量任务" {
				t.Errorf("full mode alias regressed: %+v", trigger)
			}
		case "owner-other":
			if trigger.LarkText != "@同事 全量不让路" {
				t.Errorf("full mode must precede owner yield: %q", trigger.LarkText)
			}
		}
	}
}

func TestLarkDocDirectedRejectsMismatchedParts(t *testing.T) {
	reply := directedDocFloor("bad", "2002", "", "@我", "self", " /ai 问题", time.Now())
	reply.Text = "被改过 /ai 问题"
	if mentions := docReplyMentions(reply); mentions != nil {
		t.Fatalf("mismatched parts produced trusted mentions: %+v", mentions)
	}
}

func TestLarkDocOtherWakeWithoutDocAIOrAnyone(t *testing.T) {
	writes := make(chan extproto.LarkDocRequest, 8)
	sp, h, _, c := docAIHub(t, func(req extproto.LarkDocRequest) (any, error) {
		if req.Action == "auto_reply" {
			writes <- req
			return extproto.LarkDocResult{Reply: &extproto.LarkDocReply{ID: "reply-" + req.Ref}}, nil
		}
		return fixtureSnapshot(), nil
	})
	sp.mu.Lock()
	sp.st.Settings.ExtOtherTriggerEnabled = true
	sp.mu.Unlock()

	if c.DocAI != nil || c.Anyone {
		t.Fatalf("fixture should start with DocAI=nil and Anyone=false: %+v", c)
	}

	// Non-DocAI doc is NOT polled periodically, only woken by a live push notice.
	now := time.Now()
	if next, _ := h.store.nextDocWatch(c.Doc.Account, now, func(_ InboxConv, _ bool) (time.Time, bool) { return now, false }); next.ID != "" {
		t.Fatalf("unwoken non-DocAI doc should not be polled: %+v", next)
	}
	live := fixtureLarkDoc(now)
	live.Doc.Source.URL = c.Doc.URL
	live.Doc.Live = true
	live.Doc.Notice.CommentID = "thread"
	if err := h.receiveLarkDocNotice(live); err != nil {
		t.Fatal(err)
	}
	c, _ = h.store.conv(c.ID)
	next, wake := h.store.nextDocWatch(c.Doc.Account, now, func(_ InboxConv, wake bool) (time.Time, bool) { return now.Add(time.Hour), wake })
	if next.ID != c.ID || wake.hint != "thread" || wake.at.IsZero() {
		t.Fatalf("live notice wake for non-DocAI doc = %q %+v, want %q thread with anchor", next.ID, wake, c.ID)
	}
	if again, _ := h.store.nextDocWatch(c.Doc.Account, now, func(_ InboxConv, _ bool) (time.Time, bool) { return now, false }); again.ID != "" {
		t.Fatalf("wake should be consumed once: %+v", again)
	}

	fresh := now.Add(2 * time.Second)
	stale := now.Add(-extFresh - time.Minute)
	floors := []extproto.LarkDocReply{
		directedDocFloor("stale-other", "2002", "", "@我", "self", " /aiq 历史旧评论", stale),
		directedDocFloor("other-first", "2002", "", "@我", "self", " /aiq 先艾特问题", fresh),
		directedDocFloor("other-reverse", "2002", "/aiq ", "@我", "self", " 后艾特问题", fresh),
		directedDocFloor("main-first", "2002", "", "@我", "self", " /ai 普通词拦截", fresh),
		directedDocFloor("main-reverse", "2002", "/ai ", "@我", "self", " 普通词拦截", fresh),
		docFloor("bare-other", "2002", "/aiq 裸发拦截", fresh),
		docFloor("typed-other", "2002", "@我 /aiq 手打拦截", fresh),
		docFloor("owner-main", "1001", "/ai 未开DocAI不触发本人", fresh),
	}
	if err := h.fileDocSnapshot(c, docSnapshotWithFloors(floors...), time.Time{}, wake.hint, false); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"other-first":   "先艾特问题",
		"other-reverse": "后艾特问题",
	}
	if len(sp.st.Triggers) != len(want) {
		t.Fatalf("got %d triggers, want %d: %+v", len(sp.st.Triggers), len(want), sp.st.Triggers)
	}
	for _, tg := range sp.st.Triggers {
		id := tg.LarkRequest.Doc.Reply
		if tg.LarkText != want[id] {
			t.Fatalf("trigger %s text = %q, want %q", id, tg.LarkText, want[id])
		}
		if tg.LarkRequest.Actor != larkMember || tg.LarkRequest.Grant != 0 || !tg.LarkRequest.OtherTrigger {
			t.Fatalf("trigger %s request = %+v", id, tg.LarkRequest)
		}
		sp.mu.Lock()
		d, ok := sp.larkDeliveryLocked(tg)
		isOwner := sp.ownerLarkRequestLocked(tg)
		sp.mu.Unlock()
		if !ok || d.actor != larkMember || d.mode != larkRestricted || d.grant != 0 || isOwner {
			t.Fatalf("trigger %s delivery = %+v ok=%t owner=%t", id, d, ok, isOwner)
		}
		if _, err := h.sendOut(tg.Thread, "文档回复 "+id, extproto.KindAnswer, runInfo{Agent: "Codex", Model: "Test"}, tg.ID); err != nil {
			t.Fatalf("sendOut %s: %v", id, err)
		}
		select {
		case req := <-writes:
			if req.Action != "auto_reply" || req.Comment != "thread" || req.Source != *c.Doc {
				t.Fatalf("unexpected doc reply request: %+v", req)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("doc reply for %s did not reach connector", id)
		}
	}

	// Disabling global switch revokes in-flight doc other-trigger delivery/reply.
	sp.mu.Lock()
	sp.st.Settings.ExtOtherTriggerEnabled = false
	_, okAfterDisable := sp.larkDeliveryLocked(sp.st.Triggers[0])
	sp.mu.Unlock()
	if okAfterDisable {
		t.Fatal("disabling ExtOtherTriggerEnabled must revoke non-DocAI doc trigger")
	}
}

func TestLarkDocOtherWakeWithDocAIEnabledAndAnyoneOff(t *testing.T) {
	sp, h, _, c := docAIHub(t, nil)
	if err := h.fileDocSnapshot(c, fixtureSnapshot(), time.Now(), "", true); err != nil {
		t.Fatal(err)
	}
	c, _ = h.store.conv(c.ID) // DocAI != nil, Anyone == false
	sp.mu.Lock()
	sp.st.Settings.ExtOtherTriggerEnabled = true
	sp.mu.Unlock()

	at := time.Now().Add(2 * time.Second)
	floors := []extproto.LarkDocReply{
		directedDocFloor("other-first", "2002", "", "@我", "self", " /aiq 问题", at),
		directedDocFloor("other-reverse", "2002", "/aiq ", "@我", "self", " 问题", at),
		directedDocFloor("main-blocked", "2002", "", "@我", "self", " /ai 需Anyone", at),
		docFloor("owner-main", "1001", "/ai 本人正常触发", at),
	}
	if err := h.fileDocSnapshot(c, docSnapshotWithFloors(floors...), time.Time{}, "", false); err != nil {
		t.Fatal(err)
	}
	if len(sp.st.Triggers) != 3 {
		t.Fatalf("got %d triggers, want 3: %+v", len(sp.st.Triggers), sp.st.Triggers)
	}
	for _, tg := range sp.st.Triggers {
		sp.mu.Lock()
		d, ok := sp.larkDeliveryLocked(tg)
		sp.mu.Unlock()
		switch tg.LarkRequest.Doc.Reply {
		case "other-first", "other-reverse":
			if !ok || d.actor != larkMember || d.mode != larkRestricted || !tg.LarkRequest.OtherTrigger {
				t.Fatalf("other wake delivery = %+v ok=%t req=%+v", d, ok, tg.LarkRequest)
			}
		case "owner-main":
			if !ok || d.actor != larkOwner || d.mode != larkOwner || tg.LarkRequest.OtherTrigger {
				t.Fatalf("owner delivery = %+v ok=%t req=%+v", d, ok, tg.LarkRequest)
			}
		default:
			t.Fatalf("unexpected trigger %+v", tg)
		}
	}
}

func TestLarkDocOtherWakeBoundaryProtection(t *testing.T) {
	for _, tc := range []struct {
		name      string
		enabled   bool
		mainWord  string
		otherWord string
	}{
		{name: "switch off", enabled: false, mainWord: "/ai", otherWord: "/aiq"},
		{name: "other equals main", enabled: true, mainWord: "/ai", otherWord: "/ai"},
		{name: "empty other conflicts with main", enabled: true, mainWord: "/aiq", otherWord: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, h, _, c := docAIHub(t, nil)
			sp.mu.Lock()
			sp.st.Settings.ExtOtherTriggerEnabled = tc.enabled
			sp.st.Settings.ExtTrigger = tc.mainWord
			sp.st.Settings.ExtOtherTrigger = tc.otherWord
			sp.mu.Unlock()
			at := time.Now().Add(2 * time.Second)
			floors := []extproto.LarkDocReply{
				directedDocFloor("m1", "2002", "", "@我", "self", " "+tc.mainWord+" 问题", at),
				directedDocFloor("m2", "2002", "", "@我", "self", " /aiq 问题", at),
			}
			if err := h.fileDocSnapshot(c, docSnapshotWithFloors(floors...), time.Time{}, "", false); err != nil {
				t.Fatal(err)
			}
			if len(sp.st.Triggers) != 0 {
				t.Fatalf("boundary case %q unexpectedly triggered: %+v", tc.name, sp.st.Triggers)
			}
		})
	}
}

func TestLarkDocOtherWakeRetriesAfterSnapshotFailure(t *testing.T) {
	var attempts int
	writes := make(chan extproto.LarkDocRequest, 4)
	// Anchor t0 > extFresh in the past so even real time.Now() has passed the
	// 10-minute window by attempt 4 (>= 630s), proving the anchored wake cutoff
	// rather than a sliding time.Now() cutoff is used.
	t0 := time.Now().Add(-extFresh - time.Minute)
	fresh := t0.Add(2 * time.Second)
	stale := t0.Add(-extFresh - time.Minute)
	var clkMu sync.Mutex
	clk := t0
	setClk := func(at time.Time) time.Time {
		clkMu.Lock()
		clk = at
		clkMu.Unlock()
		return at
	}
	sp, h, _, c := docAIHub(t, func(req extproto.LarkDocRequest) (any, error) {
		if req.Action == "auto_reply" {
			writes <- req
			return extproto.LarkDocResult{Reply: &extproto.LarkDocReply{ID: "reply-" + req.Ref}}, nil
		}
		attempts++
		switch attempts {
		case 1:
			return nil, extproto.Errorf("timeout", "transient snapshot timeout")
		case 2:
			partial := fixtureSnapshot()
			partial.Status = "partial"
			return partial, nil
		case 3:
			return nil, extproto.Errorf("timeout", "third snapshot timeout")
		default:
			return docSnapshotWithFloors(
				directedDocFloor("stale-other", "2002", "", "@我", "self", " /aiq 历史旧评论仍拦截", stale),
				directedDocFloor("other-retry", "2002", "", "@我", "self", " /aiq 重试恢复问题", fresh),
				directedDocFloor("main-blocked", "2002", "", "@我", "self", " /ai 普通词仍拦截", fresh),
			), nil
		}
	})
	sp.mu.Lock()
	sp.nowFn = func() time.Time {
		clkMu.Lock()
		defer clkMu.Unlock()
		return clk
	}
	sp.st.Settings.ExtOtherTriggerEnabled = true
	sp.mu.Unlock()

	live := fixtureLarkDoc(t0)
	live.Doc.Source.URL = c.Doc.URL
	live.Doc.Live = true
	live.Doc.Notice.CommentID = "thread"
	if err := h.receiveLarkDocNotice(live); err != nil {
		t.Fatal(err)
	}
	schedules := map[string]docSchedule{}

	// 1. First attempt fails (RPC timeout): wake must be restored with backoff.
	if !h.stepDocAI(t.Context(), t0, time.Time{}, schedules) {
		t.Fatal("first step did not attempt woken non-DocAI document")
	}
	if attempts != 1 || schedules[c.ID].failures != 1 {
		t.Fatalf("after first failure: attempts=%d schedule=%+v", attempts, schedules[c.ID])
	}

	// 2. Before backoff elapses, document is skipped and wake stays intact.
	if h.stepDocAI(t.Context(), setClk(t0.Add(30*time.Second)), time.Time{}, schedules) {
		t.Fatal("document retried before backoff expired")
	}
	if attempts != 1 {
		t.Fatalf("attempts during backoff = %d, want 1", attempts)
	}

	// 3. After first backoff (90s), second attempt runs without any new live notice
	// and fails at fileDocSnapshot (partial): wake must still be restored.
	retry1 := setClk(schedules[c.ID].due.Add(time.Second))
	if !h.stepDocAI(t.Context(), retry1, time.Time{}, schedules) {
		t.Fatal("second retry did not run after backoff")
	}
	if attempts != 2 || schedules[c.ID].failures != 2 || len(sp.st.Triggers) != 0 {
		t.Fatalf("after second failure: attempts=%d schedule=%+v triggers=%d", attempts, schedules[c.ID], len(sp.st.Triggers))
	}

	// A later live notice during backoff must not advance the original wake anchor.
	later := fixtureLarkDoc(setClk(retry1.Add(10 * time.Second)))
	later.Doc.Source.URL = c.Doc.URL
	later.Doc.Live = true
	later.Doc.Notice.CommentID = "thread"
	if err := h.receiveLarkDocNotice(later); err != nil {
		t.Fatal(err)
	}

	// 4. After second backoff (180s), third attempt fails (RPC timeout): wake restored.
	retry2 := setClk(schedules[c.ID].due.Add(time.Second))
	if !h.stepDocAI(t.Context(), retry2, time.Time{}, schedules) {
		t.Fatal("third retry did not run after second backoff")
	}
	if attempts != 3 || schedules[c.ID].failures != 3 || len(sp.st.Triggers) != 0 {
		t.Fatalf("after third failure: attempts=%d schedule=%+v triggers=%d", attempts, schedules[c.ID], len(sp.st.Triggers))
	}

	// 5. After third backoff (360s; total >= 630s > extFresh=600s), fourth attempt
	// succeeds using the anchored t0 cutoff, creates the restricted trigger, replies
	// to the thread, filters historical floors, and clears the wake.
	retry3 := setClk(schedules[c.ID].due.Add(time.Second))
	if retry3.Sub(t0) <= extFresh {
		t.Fatalf("fourth attempt elapsed = %v, want > extFresh (%v)", retry3.Sub(t0), extFresh)
	}
	if !h.stepDocAI(t.Context(), retry3, time.Time{}, schedules) {
		t.Fatal("fourth retry did not run after third backoff")
	}
	if attempts != docWakeMaxFailures || schedules[c.ID].failures != 0 {
		t.Fatalf("after recovery: attempts=%d schedule=%+v", attempts, schedules[c.ID])
	}
	if len(sp.st.Triggers) != 1 || sp.st.Triggers[0].LarkText != "重试恢复问题" || !sp.st.Triggers[0].LarkRequest.OtherTrigger {
		t.Fatalf("recovered triggers = %+v", sp.st.Triggers)
	}
	tg := sp.st.Triggers[0]
	if _, err := h.sendOut(tg.Thread, "重试恢复回评", extproto.KindAnswer, runInfo{Agent: "Codex", Model: "Test"}, tg.ID); err != nil {
		t.Fatalf("sendOut after retry recovery: %v", err)
	}
	select {
	case req := <-writes:
		if req.Action != "auto_reply" || req.Comment != "thread" {
			t.Fatalf("unexpected doc reply: %+v", req)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("doc reply after retry recovery did not reach connector")
	}

	// 6. After success, wake stays consumed (no background polling for non-DocAI doc).
	if h.stepDocAI(t.Context(), setClk(retry3.Add(10*time.Minute)), time.Time{}, schedules) || attempts != docWakeMaxFailures {
		t.Fatalf("non-DocAI doc kept polling after success: attempts=%d", attempts)
	}

	// 7. Permanent failure stops restoring wake after reaching docWakeMaxFailures.
	var permAttempts int
	sp2, h2, _, c2 := docAIHub(t, func(req extproto.LarkDocRequest) (any, error) {
		permAttempts++
		return nil, extproto.Errorf("permission", "无权访问")
	})
	sp2.mu.Lock()
	sp2.st.Settings.ExtOtherTriggerEnabled = true
	sp2.mu.Unlock()
	now := time.Now()
	live2 := fixtureLarkDoc(now)
	live2.Doc.Source.URL = c2.Doc.URL
	live2.Doc.Live = true
	if err := h2.receiveLarkDocNotice(live2); err != nil {
		t.Fatal(err)
	}
	sched2 := map[string]docSchedule{}
	tAt := now
	for i := range docWakeMaxFailures {
		if !h2.stepDocAI(t.Context(), tAt, time.Time{}, sched2) {
			t.Fatalf("attempt %d did not run", i+1)
		}
		tAt = sched2[c2.ID].due.Add(time.Second)
	}
	if permAttempts != docWakeMaxFailures || sched2[c2.ID].failures != docWakeMaxFailures {
		t.Fatalf("permanent failure attempts=%d schedule=%+v", permAttempts, sched2[c2.ID])
	}
	if h2.stepDocAI(t.Context(), tAt.Add(time.Hour), time.Time{}, sched2) || permAttempts != docWakeMaxFailures {
		t.Fatalf("non-DocAI doc retried past failure cap: attempts=%d", permAttempts)
	}
}
