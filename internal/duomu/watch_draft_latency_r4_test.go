package duomu

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestR4LegacyBatchPruneDropsUnattributedMedia(t *testing.T) {
	items := []watchBatchItem{
		{Event: IngressEvent{MsgKey: "batch:m1", MsgID: "m1", Text: "保留正文"}},
		{Event: IngressEvent{MsgKey: "batch:m2", MsgID: "m2", Text: "已答正文"}},
	}
	tr := Trigger{
		Status: "queued", WatchBatchID: "batch", WatchReplyMode: watchReplyModeApproval,
		Text:           formatWatchBatchWakePrompt(ExtWatchRule{ID: "w1"}, watchReplyModeApproval, items),
		WatchBatchMsgs: []WatchBatchMsgRef{{MsgKey: "batch:m1", MsgID: "m1"}, {MsgKey: "batch:m2", MsgID: "m2"}},
		LarkImages:     []string{"unattributed.png"},
		LarkFiles:      []string{"unattributed.pdf", "verified.pdf"},
		LarkMediaRefs:  []extproto.MediaRef{{MessageID: "m1", Key: "kept"}, {MessageID: "m2", Key: "removed"}},
	}
	legacy, _, pruned := pruneTriggerItems(nil, &tr, func(_, msgID, _, _ string, _ time.Time) bool { return msgID == "m2" })
	if !pruned || len(legacy.LarkImages) != 0 || len(legacy.LarkFiles) != 0 || !strings.Contains(legacy.PromptNote, "单独查看附件") {
		t.Errorf("unattributed legacy paths after pruning: images=%v files=%v note=%q", legacy.LarkImages, legacy.LarkFiles, legacy.PromptNote)
	}
	// The legacy batch has since received one attributed download on the new binary.
	recordBatchItemFetchedMedia(&tr, extproto.MediaRef{MessageID: "m1", Key: "downloaded", Kind: "file"}, "verified.pdf")
	sp, _, _ := newExtTestHub(t)
	tr.ID = "t_legacy"
	tr.Source = watchSource
	tr.WatchOriginThread = "ext:larkx:oc_legacy"
	tr.WatchOriginChatKind = chatGroup
	tr.WatchOriginAt = time.Now().Add(-time.Minute)
	sp.mu.Lock()
	sp.st.Triggers = append(sp.st.Triggers, &tr)
	if err := saveState(sp.db, sp.st, nil); err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	sp.recordSelfReplyLocked("larkx:oc_legacy", "m2", time.Now())
	pruned = sp.cancelSelfRepliedWatchTriggersLocked([]*Trigger{&tr})
	sp.mu.Unlock()
	if !pruned || tr.WatchMsgKey != "batch:m1" || len(tr.LarkImages) != 0 || !slices.Equal(tr.LarkFiles, []string{"verified.pdf"}) {
		t.Errorf("legacy partial prune = %v, anchor=%q images=%v files=%v", pruned, tr.WatchMsgKey, tr.LarkImages, tr.LarkFiles)
	}
	if len(tr.LarkMediaRefs) != 1 || tr.LarkMediaRefs[0].MessageID != "m1" || !tr.LarkMediaUnavailable {
		t.Errorf("legacy attachments left after prune: refs=%+v unavailable=%v", tr.LarkMediaRefs, tr.LarkMediaUnavailable)
	}
	if !strings.Contains(tr.Text, "保留正文") || strings.Contains(tr.Text, "已答正文") {
		t.Errorf("legacy prompt after prune = %s", tr.Text)
	}
}

func TestR4QueuedBatchPruneUsesAcceptedRule(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	base := time.Now()
	sp.nowFn = func() time.Time { return base }
	rule := newWatchBatchTestRule(t, sp, watchBatchModeQuiet, mainThread, watchReplyModeApproval)
	const accepted = "已接纳的说明\n【回复方式约束】\n- 当前规则的示例\n【用户配置的处理指令】\n说明续行"
	const updated = "更新后的规则说明"
	semantic := maps.Clone(rule.Semantic)
	semantic["llm_prompt"] = accepted
	if _, _, err := sp.updateWatch(rule.ID, watchUpdateSpec{Semantic: semantic}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2; i++ {
		ev := watchBatchTestEvent("oc_snapshot", i, base.Add(time.Duration(i)*time.Millisecond))
		ev.ChatKind = chatGroup
		ev.ConvID = "fakew:oc_snapshot"
		finishWatchBatchTestEvent(t, sp, rule.ID, ev)
	}
	if n, err := sp.flushDueWatchBatches(base.Add(4 * time.Second)); err != nil || n != 1 {
		t.Fatalf("flush: %d, %v", n, err)
	}
	changed := maps.Clone(semantic)
	changed["llm_prompt"] = updated
	if _, _, err := sp.updateWatch(rule.ID, watchUpdateSpec{Semantic: changed}); err != nil {
		t.Fatal(err)
	}
	tr := watchRuleTriggers(sp, rule.ID)[0]
	sp.mu.Lock()
	sp.recordSelfReplyLocked("fakew:oc_snapshot", "m2", base.Add(5*time.Second))
	// The same settled batch can be read by an older hub that wrote only
	// its formatted prompt and the rule snapshot in ext_watch_batches.
	legacy := *tr
	legacy.WatchPrompt = nil
	legacyPruned, _, legacyChanged := sp.pruneTriggerAgainstStoreLocked(sp.db, &legacy, "fakew:oc_snapshot")
	pruned := sp.cancelSelfRepliedWatchTriggersLocked([]*Trigger{tr})
	sp.mu.Unlock()
	if !legacyChanged || !strings.Contains(legacyPruned.Text, accepted) || strings.Contains(legacyPruned.Text, updated) {
		t.Errorf("old trigger did not reuse the durable batch rule: %s", legacyPruned.Text)
	}
	var raw string
	if err := sp.db.QueryRow("SELECT data FROM triggers WHERE id=?", tr.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var stored Trigger
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		t.Fatal(err)
	}
	if !pruned || len(stored.WatchBatchMsgs) != 1 || !strings.Contains(stored.Text, accepted) || strings.Contains(stored.Text, updated) {
		t.Fatalf("pruned = %v, persisted prompt = %s", pruned, stored.Text)
	}
}

func TestR4OutboxPreparationIsNotAnEchoAttempt(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	started := make(chan struct{})
	release := make(chan struct{})
	m, r := attachFakeLarkxPeer(t, h, func(method string, _ json.RawMessage) (any, error) {
		if method == extproto.MChannelSend {
			close(started)
			<-release
			return extproto.SendResult{Deferred: true}, nil
		}
		return nil, nil
	})
	if _, _, err := h.fileIncoming(m, incomingMsg{
		Chat: "oc_echo", ID: "m1", Sender: "peer", Text: "question", At: time.Now(), ChatKind: watchScopeDM,
	}); err != nil {
		t.Fatal(err)
	}
	o := &OutboxItem{Ref: "out_echo", Conv: convID(larkxID, "oc_echo"), Text: "收到", State: outPending, At: time.Now().Add(-time.Minute)}
	if err := h.store.putOut(o); err != nil {
		t.Fatal(err)
	}
	check := func(label string, at time.Time, want bool) {
		t.Helper()
		got, err := h.oursAt(o.Conv, "incoming", o.Text, "", at)
		if err != nil || got != want {
			t.Errorf("%s: echo=%v err=%v, want %v", label, got, err, want)
		}
	}
	h.sending.Store(o.Ref, true)
	check("preparing", time.Now(), false)
	h.sending.Delete(o.Ref)
	done := make(chan bool, 1)
	go func() { done <- h.trySend(r, o) }()
	t.Cleanup(func() {
		close(release)
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("send did not exit")
		}
	})
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("send RPC did not start")
	}
	check("before actual attempt", time.Now().Add(-time.Minute), false)
	check("awaiting connector acknowledgment", time.Now(), true)
}

func TestR4CompactSinglePromptUsesPersistedSourceKey(t *testing.T) {
	ev := watchBatchTestEvent("oc_preview", 1, time.Now())
	ev.Text = "[1] msg_key=sample\n示例编号内容\n" + strings.Repeat("详细问题", 250)
	tr := &Trigger{ID: "t_single", WatchMsgKey: ev.MsgKey, WatchReplyMode: watchReplyModeApproval}
	prompt := formatSemanticWakePrompt(ExtWatchRule{ID: "w1"}, ev, tr.WatchReplyMode, "")
	for _, structured := range []bool{false, true} {
		if structured {
			tr.WatchPrompt = &watchPromptSnapshot{Source: "测试来源", Body: ev.Text}
		}
		got := formatCompactWatchDeliveryText(tr, "duomu", prompt, deliveryTextLimit)
		if !strings.Contains(got, "\nmsg_key="+ev.MsgKey) || !strings.Contains(got, "示例编号内容") {
			t.Errorf("structured=%v: compact single prompt has incorrect source or preview: %s", structured, got)
		}
	}
}

func TestR4CompactLarkPromptSanitizesStructuredSources(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	const bidi = '\u202e'
	tr := &Trigger{
		ID: "t_compact_lark", Source: watchSource, WatchReplyMode: watchReplyModeApproval,
		Text: "[消息回复规则命中]\n" + strings.Repeat("正文", 900),
		WatchBatchMsgs: []WatchBatchMsgRef{
			{Channel: larkxID, MsgKey: "larkx:chat:m1", SenderName: "p\u202eer", Body: "第一条\u202e可读"},
			{Channel: larkxID, MsgKey: "larkx:chat:m2", Body: "第二条\x1b可读"},
		},
	}
	got := sp.deliveryPrompt(routerName, "duomu", []*Trigger{tr}, larkDelivery{mode: larkRestricted}, false, 100)
	if strings.ContainsRune(got, bidi) || strings.ContainsRune(got, '\x1b') ||
		!strings.Contains(got, "第一条可读") || !strings.Contains(got, "第二条可读") {
		t.Fatalf("rendered Lark prompt contains raw controls or lost preview: %q", got)
	}
}

type watchPlanQuerier struct {
	*sql.DB
	t     *testing.T
	plans map[string]int
}

func (q *watchPlanQuerier) Query(query string, args ...any) (*sql.Rows, error) {
	q.checkPlan(query, args...)
	return q.DB.Query(query, args...)
}

func (q *watchPlanQuerier) QueryRow(query string, args ...any) *sql.Row {
	q.checkPlan(query, args...)
	return q.DB.QueryRow(query, args...)
}

func (q *watchPlanQuerier) checkPlan(query string, args ...any) {
	q.t.Helper()
	var index string
	switch {
	case strings.Contains(query, "FROM triggers"):
		index = "triggers_watch_delivery_group"
	case strings.Contains(query, "FROM entries") && strings.Contains(query, "inbox_reminder.watch_batch_id"):
		index = "entries_watch_batch"
	case strings.Contains(query, "FROM entries") && strings.Contains(query, "inbox_reminder.watch_delivery_group"):
		index = "entries_watch_delivery_group"
	default:
		return
	}
	rows, err := q.DB.Query("EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		q.t.Fatal(err)
	}
	defer rows.Close()
	var details []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			q.t.Fatal(err)
		}
		details = append(details, detail)
	}
	if err := rows.Err(); err != nil {
		q.t.Fatal(err)
	}
	q.plans[index]++
	got := strings.Join(details, "\n")
	q.t.Logf("%s: %s", index, got)
	if !strings.HasPrefix(got, "SEARCH ") || !strings.Contains(got, " USING INDEX "+index+" (") {
		q.t.Errorf("expected indexed search using %s, got %s", index, got)
	}
}

func TestR4WatchDraftHotQueriesUsePartialIndexes(t *testing.T) {
	sp, _, _ := newExtTestHub(t)
	const group, batch = "watch-group", "watch-batch"
	tr := &Trigger{ID: "t_index", WatchBatchID: batch, WatchDeliveryGroup: group}
	sp.st.Triggers = append(sp.st.Triggers, tr)
	if err := saveState(sp.db, sp.st, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.db.Exec(`INSERT INTO triggers(id, n, at, status, source, thread, data)
		VALUES('t_invalid', 0, 0, 'ignored', 'watch', 'chat:main', 'invalid JSON')`); err != nil {
		t.Fatal(err)
	}
	q := &watchPlanQuerier{DB: sp.db, t: t, plans: make(map[string]int)}
	if members, err := sp.watchDeliveryGroupTriggersLocked(q, group); err != nil || len(members) != 1 {
		t.Fatalf("group lookup: %v, %v", members, err)
	}
	if err := sp.watchBatchRepliedLocked(q, batch); err != nil {
		t.Fatal(err)
	}
	if err := sp.watchDeliveryGroupRepliedLocked(q, group); err != nil {
		t.Fatal(err)
	}
	for index, want := range map[string]int{
		"triggers_watch_delivery_group": 2, "entries_watch_batch": 2, "entries_watch_delivery_group": 1,
	} {
		if q.plans[index] != want {
			t.Errorf("%s: verified %d queries, want %d", index, q.plans[index], want)
		}
	}
}

func TestR4DraftRequiresConcreteMatchingBatchSource(t *testing.T) {
	for _, tc := range []struct {
		name, source, target string
		origin               string
		status               int
	}{
		{"list fallback", "#/auto/inbox", "#/inbox/larkx/unrelated", "", http.StatusBadRequest},
		{"missing", "", "#/inbox/larkx/unrelated", "", http.StatusBadRequest},
		{"other conversation", "#/inbox/larkx/source", "#/inbox/larkx/unrelated", "", http.StatusBadRequest},
		{"other topic", "#/inbox/larkx/source/m1", "#/inbox/larkx/source/m2", "", http.StatusBadRequest},
		{"same conversation", "#/inbox/larkx/source", "#/inbox/larkx/source", "", http.StatusOK},
		{"legacy default anchor", "", "#/inbox/larkx/source", "ext:larkx:source", http.StatusOK},
		{"legacy unrelated target", "", "#/inbox/larkx/unrelated", "ext:larkx:source", http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, _, _ := newExtTestHub(t)
			tr := sp.Ingest(watchSource, mainThread, "w1", "question", "", routerName, "w1")
			sp.mu.Lock()
			tr.WatchRuleID, tr.WatchBatchID, tr.WatchReplyMode, tr.WatchMsgKey = "w1", "batch", watchReplyModeApproval, "source:m1"
			tr.WatchOriginThread = tc.origin
			if tc.origin == "" {
				tr.WatchBatchMsgs = []WatchBatchMsgRef{{MsgKey: tr.WatchMsgKey, InboxHref: tc.source}}
			}
			sp.mu.Unlock()
			rec := httptest.NewRecorder()
			payload := fmt.Sprintf(`{"text":"已起草","re":%q,"inbox":%q,"draft":"示例草稿"}`, "#"+tr.ID, tc.target)
			sp.s.superReply(rec, httptest.NewRequest(http.MethodPost, "/api/super/reply", strings.NewReader(payload)))
			if rec.Code != tc.status {
				t.Fatalf("draft HTTP status = %d, want %d", rec.Code, tc.status)
			}
		})
	}
}
