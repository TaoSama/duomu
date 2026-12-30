package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func docAIHub(t *testing.T, connector func(extproto.LarkDocRequest) (any, error)) (*Super, *extHost, *extRun, InboxConv) {
	t.Helper()
	sp, h, _ := newExtTestHub(t)
	m := fixtureLarkDoc(time.Now())
	m.Doc.Source.URL = "https://unit.feishu.cn/docx/doc_example?preview_comment_id=second"
	m.Doc.Notice.CommentID = ""
	if err := h.receiveLarkDocNotice(m); err != nil {
		t.Fatal(err)
	}
	c, _ := h.store.conv(convID(larkxID, m.ChatID))
	man := fakeManifest(larkxID, "receive")
	man.Contributes.Connector.Capabilities = append(man.Contributes.Connector.Capabilities, capLarkDoc, capLarkDocAI)
	r := &extRun{h: h, man: man, proc: extProcState{State: extRunning},
		status: extproto.Status{State: extproto.StateOK, AccountID: c.Doc.Account}}
	if connector != nil {
		local, remote := net.Pipe()
		t.Cleanup(func() { local.Close(); remote.Close() })
		r.peer = extproto.NewPeer(local, local, "hub", nil, nil)
		other := extproto.NewPeer(remote, remote, "fixture", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
			var req extproto.LarkDocRequest
			if err := json.Unmarshal(raw, &req); err != nil || method != extproto.MInboxLarkDoc {
				return nil, fmt.Errorf("unexpected call %s: %v", method, err)
			}
			return connector(req)
		}, nil)
		go r.peer.Serve(t.Context())
		go other.Serve(t.Context())
	}
	h.mu.Lock()
	h.cat[larkxID], h.runs[larkxID] = man, r
	h.sets[larkxID] = ExtSetting{ID: larkxID, Machine: "fixture-node"}
	h.mu.Unlock()
	sp.s.aliases.put("fixture-node", aliasReport{Aliases: []LauncherAlias{{Name: "fast", Kind: "codex"}}}, nil)
	return sp, h, r, c
}

func docFloor(id, author, text string, at time.Time) extproto.LarkDocReply {
	return extproto.LarkDocReply{ID: id, AuthorID: author, Author: "示例成员", Text: text, At: at.Unix()}
}

func fixtureSnapshot() extproto.LarkDocResult {
	return extproto.LarkDocResult{Status: "ok", Target: &extproto.LarkDocTarget{Type: 22, Token: "doc_example", Kind: "docx"}}
}

func TestLarkDocAIBaselineReplayAndThreadRouting(t *testing.T) {
	sp, h, run, c := docAIHub(t, nil)
	now := time.Now()
	snapshot := fixtureSnapshot()
	snapshot.Comments = []extproto.LarkDocComment{{ID: "first", Quote: "批注原文甲", Replies: []extproto.LarkDocReply{
		docFloor("old", "1001", "/ai 旧问题", now.Add(-time.Minute)),
		docFloor("edited", "1001", "普通楼层", now.Add(-time.Minute)),
	}}}
	partial := snapshot
	partial.Status = "partial"
	if err := h.fileDocSnapshot(c, partial, now, "", true); !extproto.IsCode(err, "partial") {
		t.Fatalf("partial baseline: %v", err)
	}
	if err := h.fileDocSnapshot(c, snapshot, now, "", true); err != nil {
		t.Fatal(err)
	}
	c, _ = h.store.conv(c.ID)
	if c.DocAI == nil || c.Handler != handlerAgent || len(sp.st.Triggers) != 0 {
		t.Fatal("baseline triggered historical comments")
	}
	if got := h.store.larkDocNotice(c.ID, fixtureDocNotice); got.CommentID != "second" {
		t.Fatalf("preview anchor = %+v", got)
	}

	// A live wake is coalesced by document. Reconciliation notices stay passive.
	push := fixtureLarkDoc(now)
	push.Doc.Source.URL = strings.Replace(c.Doc.URL, "second", "first", 1)
	push.Doc.Notice.CommentID = "second"
	push.Doc.Live = true
	for range 3 {
		if err := h.receiveLarkDocNotice(push); err != nil {
			t.Fatal(err)
		}
	}
	next, wake := h.store.nextDocWatch(c.Doc.Account, now, func(_ InboxConv, wake bool) (time.Time, bool) { return now.Add(time.Hour), wake })
	if next.ID != c.ID || wake.hint != "second" {
		t.Fatalf("wake = %q %+v", next.ID, wake)
	}
	next, _ = h.store.nextDocWatch(c.Doc.Account, now, func(_ InboxConv, wake bool) (time.Time, bool) { return now.Add(time.Hour), wake })
	if next.ID != "" {
		t.Fatal("duplicate wakes were retained")
	}

	next, _ = h.store.nextDocWatch(c.Doc.Account, now, func(_ InboxConv, _ bool) (time.Time, bool) { return now, false })
	if next.ID != c.ID {
		t.Fatal("a followed document should be due without a push")
	}

	sp.st.Settings.ExtTrigger = "/ask"
	fresh := now.Add(2 * time.Second)
	first := &snapshot.Comments[0]
	first.Replies[1].Text = "/ask 修改后的普通楼层"
	first.Replies[1].At = fresh.Unix()
	first.Replies = append(first.Replies,
		docFloor("unknown", "", "/ask 不认识的作者", fresh),
		docFloor("foreign", "2002", "/ask 其他协作者", fresh),
		docFloor("old-online", "1001", "/ask 启动前已有", now.Add(-time.Second)),
		docFloor("echo", "1001", "/ask 代答\n\n🤖 AI 代答，仅供参考 · Codex", fresh),
		docFloor("new", "1001", " /ASK：fast 核对阈值", fresh),
		docFloor("followup", "1001", "/ask", fresh.Add(time.Second)),
	)
	first.Replies[2].Mine = true // UI identity aliases cannot authorize automation.
	snapshot.Comments = append(snapshot.Comments, extproto.LarkDocComment{ID: "second", Quote: "批注原文乙",
		Replies: []extproto.LarkDocReply{docFloor("new", "1001", "/ask 独立问题", fresh)}})
	var replay sync.WaitGroup
	for range 3 {
		replay.Go(func() {
			if err := h.fileDocSnapshot(c, snapshot, now, wake.hint, false); err != nil {
				t.Error(err)
			}
		})
	}
	replay.Wait()
	ts := sp.st.Triggers
	if len(ts) != 3 || ts[0].Thread != c.thread() || ts[1].Thread != c.thread() ||
		ts[2].Thread != ts[1].Thread || ts[1].Alias != "fast" || ts[1].LarkText != "核对阈值" ||
		ts[2].Alias != "" || strings.Contains(ts[2].Text, "preview_comment_id") || !strings.Contains(ts[2].Text, "批注原文甲") || !strings.Contains(ts[2].Text, "fast 核对阈值") {
		t.Fatalf("routed document tasks = %+v", ts)
	}
	reopened := newExtStore(h.store.db)
	if saved, _ := reopened.conv(c.ID); saved.DocAI == nil || !saved.DocAI.matches(*c.DocAI) {
		t.Fatal("watch did not survive reopen")
	}
	freshStore, err := loadState(h.store.db)
	if err != nil {
		t.Fatal(err)
	}
	if len(freshStore.Triggers) != 3 || len(freshStore.Threads[c.thread()].Triggers) != 3 {
		t.Fatal("tasks and document history did not commit together")
	}

	h.mu.Lock()
	sp.mu.Lock()
	_, granted := sp.larkDeliveryLocked(ts[0])
	sp.mu.Unlock()
	h.mu.Unlock()
	if !granted {
		t.Fatal("followed document should be authorized for its owner")
	}

	run.mu.Lock()
	run.status.AccountID = "feishu:2002"
	run.mu.Unlock()
	if _, ok, _, _ := sp.prepareDelivery("fixture-worker", "fixture-pane", ts[:1]); ok {
		t.Fatal("old account could still deliver a request")
	}
}

func TestLarkDocAISnapshotOnlyInsertsNewFloors(t *testing.T) {
	sp, h, _, c := docAIHub(t, nil)
	db := h.store.db
	snapshot := fixtureSnapshot()
	snapshot.Comments = []extproto.LarkDocComment{{ID: "thread"}}
	comment := &snapshot.Comments[0]
	at := time.Now().Add(time.Minute)
	for i := range 100 {
		comment.Replies = append(comment.Replies, docFloor(fmt.Sprintf("known-%d", i), "1001", "/ai known", at))
	}
	if err := h.fileDocSnapshot(c, snapshot, time.Time{}, "", true); err != nil {
		t.Fatal(err)
	}
	c, _ = h.store.conv(c.ID)
	// A BEFORE INSERT trigger also catches attempts that ON CONFLICT would ignore.
	if _, err := db.Exec(`CREATE TRIGGER require_new_floor BEFORE INSERT ON lark_doc_floors
		WHEN EXISTS (SELECT 1 FROM lark_doc_floors WHERE doc=new.doc AND comment=new.comment AND reply=new.reply)
		BEGIN SELECT RAISE(ABORT, 'duplicate floor insert'); END;
		CREATE TRIGGER reject_task BEFORE INSERT ON triggers BEGIN SELECT RAISE(ABORT, 'test rollback'); END;`); err != nil {
		t.Fatal(err)
	}
	if err := h.fileDocSnapshot(c, snapshot, time.Time{}, "", false); err != nil {
		t.Fatalf("known floors should not reach INSERT: %v", err)
	}
	request := docFloor("request", "1001", "/ai new request", at)
	plain := docFloor("plain", "1001", "new plain floor", at)
	comment.Replies = append(comment.Replies, request, plain, request, plain)
	snapshot.Comments = append(snapshot.Comments, extproto.LarkDocComment{ID: "other-thread", Replies: []extproto.LarkDocReply{request}})
	if err := h.fileDocSnapshot(c, snapshot, time.Time{}, "", false); err == nil || !strings.Contains(err.Error(), "test rollback") {
		t.Fatalf("expected task write failure, got %v", err)
	}
	check := func(floors, tasks int) {
		t.Helper()
		var count, withTask int
		if err := db.QueryRow(`SELECT count(*), count(*) FILTER (WHERE trigger!='') FROM lark_doc_floors WHERE doc=?`,
			c.DocAI.key(c.Doc.Account)).Scan(&count, &withTask); err != nil {
			t.Fatal(err)
		}
		if count != floors || withTask != tasks || len(sp.st.Triggers) != tasks {
			t.Fatalf("floors=%d, linked tasks=%d, published tasks=%d", count, withTask, len(sp.st.Triggers))
		}
	}
	check(100, 0)
	if _, err := db.Exec("DROP TRIGGER reject_task"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := h.fileDocSnapshot(c, snapshot, time.Time{}, "", false); err != nil {
			t.Fatal(err)
		}
		check(103, 2)
	}
}

func TestLarkDocAIOutboxSendsOncePerFloor(t *testing.T) {
	received := make(chan extproto.LarkDocRequest, 8)
	sp, h, r, c := docAIHub(t, func(req extproto.LarkDocRequest) (any, error) {
		received <- req
		switch req.Comment {
		case "read_only":
			return nil, extproto.Errorf("permission", "只读评论")
		case "limited":
			return nil, extproto.Errorf("rate_limited", "评论请求过于频繁")
		case "csrf":
			return nil, extproto.Errorf("web_unavailable", "扫码会话缺少评论写入凭据")
		case "uncertain":
			return nil, extproto.Errorf(extproto.ErrUncertain, "暂无服务端回执")
		}
		return extproto.LarkDocResult{Reply: &extproto.LarkDocReply{ID: "sent_" + req.Comment}}, nil
	})
	snapshot := fixtureSnapshot()
	if err := h.fileDocSnapshot(c, snapshot, time.Now(), "", true); err != nil {
		t.Fatal(err)
	}
	c, _ = h.store.conv(c.ID)
	for _, comment := range []string{"first", "second", "read_only", "limited", "csrf", "uncertain", "credential"} {
		snapshot.Comments = append(snapshot.Comments, extproto.LarkDocComment{ID: comment,
			Replies: []extproto.LarkDocReply{docFloor("floor", "1001", "/ai 回复", time.Now().Add(3*time.Second))}})
	}
	if err := h.fileDocSnapshot(c, snapshot, time.Now(), "", false); err != nil {
		t.Fatal(err)
	}
	var writes sync.WaitGroup
	for _, task := range sp.st.Triggers {
		for range 2 {
			writes.Go(func() {
				answer := "示例回答"
				switch task.LarkRequest.Doc.Comment {
				case "first":
					answer = strings.Repeat("答", 4500)
				case "credential":
					answer = "Authorization: Bearer fixture123456789abcdefgh"
				}
				_, err := h.sendOut(task.Thread, answer, extproto.KindAnswer, runInfo{Agent: "Codex", Model: "Test"}, task.ID)
				if err != nil && err != errLarkCredential {
					t.Error(err)
				}
			})
		}
	}
	writes.Wait()
	waitFor(t, "document reply receipts", func() bool {
		for _, task := range sp.st.Triggers {
			if o := h.store.out("doc-" + task.ID); o == nil || o.State == outPending {
				return false
			}
		}
		return true
	})
	h.retrySends(r)
	seen := map[string]int{}
	for len(received) > 0 {
		req := <-received
		seen[req.Comment]++
		if req.Action != "auto_reply" || req.Source != *c.Doc || req.Target == nil || *req.Target != *snapshot.Target ||
			len([]rune(req.Text)) > docReplyLimit || !strings.Contains(req.Text, "AI 代答，仅供参考 · Codex · Test") {
			t.Fatalf("document write lost target, cap or footer: %+v", req)
		}
	}
	if len(seen) != 6 || seen["first"] != 1 || seen["second"] != 1 || seen["uncertain"] != 1 || seen["credential"] != 0 {
		t.Fatalf("remote writes per thread = %+v", seen)
	}
	var seenEcho int
	if err := h.store.db.QueryRow(`SELECT count(*) FROM lark_doc_floors WHERE reply='sent_first' AND comment='first'`).Scan(&seenEcho); err != nil || seenEcho != 1 {
		t.Fatalf("sent reply identity %d: %v", seenEcho, err)
	}
	view, err := h.docAIView(c, true)
	if err != nil || len(view.Threads["first"]) != 1 || view.Threads["first"][0].State != "sent" ||
		view.Threads["read_only"][0].Reason != "只读评论" || view.Threads["limited"][0].State != "failed" ||
		view.Threads["csrf"][0].State != "failed" || view.Threads["uncertain"][0].State != "uncertain" || view.Threads["credential"][0].Text != "" {
		t.Fatalf("unexpected doc statuses: %+v, %v", view, err)
	}
}

func TestLarkDocAISettingUsesStoredTarget(t *testing.T) {
	calls := make(chan extproto.LarkDocRequest, 2)
	sp, _, _, c := docAIHub(t, func(req extproto.LarkDocRequest) (any, error) { calls <- req; return fixtureSnapshot(), nil })
	post := func(action string) docAIView {
		t.Helper()
		data := fmt.Sprintf(`{"id":%q,"action":%q,"source":{"account":"injected"}}`, c.ID, action)
		w := httptest.NewRecorder()
		sp.s.inboxLarkDoc(w, httptest.NewRequest(http.MethodPost, "/api/inbox/lark-doc", strings.NewReader(data)))
		var view docAIView
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &view) != nil {
			t.Fatalf("setting response %d: %s", w.Code, w.Body)
		}
		return view
	}
	if view := post("ai_enable"); !view.Enabled || !view.Available {
		t.Fatalf("enable = %+v", view)
	}
	if req := <-calls; req.Action != "snapshot" || req.Source != *c.Doc {
		t.Fatalf("incorrect baseline target %+v", req)
	}
	if view := post("ai_disable"); view.Enabled || len(calls) != 0 {
		t.Fatalf("disable = %+v", view)
	}
}

func TestLarkDocAIFullPublicSettings(t *testing.T) {
	var mu sync.Mutex
	base := fixtureSnapshot()
	writes := make(chan extproto.LarkDocRequest, 2)
	sp, h, _, c := docAIHub(t, func(req extproto.LarkDocRequest) (any, error) {
		if req.Action == "auto_reply" {
			writes <- req
			return extproto.LarkDocResult{Reply: &extproto.LarkDocReply{ID: "router-reply"}}, nil
		}
		mu.Lock()
		defer mu.Unlock()
		return base, nil
	})
	post := func(settings string) (InboxConv, docAIView) {
		t.Helper()
		data := fmt.Sprintf(`{"id":%q,"action":"ai_settings","settings":%s}`, c.ID, settings)
		rec := httptest.NewRecorder()
		sp.s.inboxLarkDoc(rec, httptest.NewRequest(http.MethodPost, "/api/inbox/lark-doc", strings.NewReader(data)))
		var view docAIView
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &view) != nil {
			t.Fatalf("settings %s: %d %s", settings, rec.Code, rec.Body)
		}
		cur, _ := h.store.conv(c.ID)
		return cur, view
	}
	_, view := post(`{"on":true}`)
	if !view.Enabled || view.All || view.Anyone || view.AllowDangerous || view.Handler != handlerAgent {
		t.Fatalf("defaults = %+v", view)
	}
	floorTime := time.Now().Add(15 * time.Second)
	before := []extproto.LarkDocReply{
		docFloor("old-plain", "1001", "历史普通评论", floorTime),
		docFloor("old-other", "2002", "/ai 历史其他作者", floorTime),
	}
	snapshot := func(floors ...extproto.LarkDocReply) extproto.LarkDocResult {
		out := fixtureSnapshot()
		out.Comments = []extproto.LarkDocComment{{ID: "thread", Replies: floors}}
		return out
	}
	mu.Lock()
	base = snapshot(before...)
	mu.Unlock()
	current, view := post(`{"all":true}`)
	if !view.All || view.Anyone {
		t.Fatalf("full mode = %+v", view)
	}
	// A stale poll can't commit an old settings snapshot after a change.
	beforeChange := current
	current, view = post(`{"anyone":true}`)
	if !view.Anyone || view.AllowDangerous {
		t.Fatalf("public setting = %+v", view)
	}
	if err := h.fileDocSnapshot(beforeChange,
		snapshot(docFloor("stale-poll", "1001", "旧轮询结果", floorTime)), time.Time{}, "", false); err != nil {
		t.Fatal(err)
	}
	full := append(before,
		docFloor("owner-plain", "1001", "原样交办", floorTime),
		docFloor("owner-alias", "1001", "/AI：fast 指定执行", floorTime),
		docFloor("member", "2002", "成员评论", floorTime),
		docFloor("unknown", "", "作者未知", floorTime),
		docFloor("echo", "1001", "助手回评\n\n自定义尾标\n🤖 AI 代答", floorTime),
		docFloor("action-echo", "1001", "动作回评\n\nAI 代发（Collie）", floorTime))
	if err := h.fileDocSnapshot(current, snapshot(full...), time.Time{}, "", false); err != nil {
		t.Fatal(err)
	}
	if len(sp.st.Triggers) != 4 {
		t.Fatalf("created %d tasks, want four", len(sp.st.Triggers))
	}
	plain, alias, member, unknown := sp.st.Triggers[0], sp.st.Triggers[1], sp.st.Triggers[2], sp.st.Triggers[3]
	if plain.LarkText != "原样交办" || plain.Alias != "" || alias.LarkText != "指定执行" || alias.Alias != "fast" ||
		!plain.WaitForConvWorker || member.LarkRequest.Actor != larkMember || unknown.LarkRequest.Actor != larkUnknown {
		t.Fatal("full mode changed the request, alias or actor")
	}
	for _, task := range []*Trigger{member, unknown} {
		if d, ok := sp.larkDeliveryLocked(task); !ok || d.mode != larkRestricted {
			t.Fatalf("public delivery = %+v (%v)", d, ok)
		}
	}

	current, view = post(`{"allow_dangerous":true,"handler":"collie"}`)
	if !view.AllowDangerous || view.Handler != handlerCollie {
		t.Fatalf("router setting = %+v", view)
	}
	if d, _ := sp.larkDeliveryLocked(member); d.mode != larkRestricted {
		t.Fatalf("enabling dangerous access retroactively granted old request: %+v", d)
	}
	n := len(sp.st.Triggers)
	full = append(full, docFloor("allowed", "2002", "交给 Collie", floorTime), docFloor("still-unknown", "", "未知也交给 Collie", floorTime))
	if err := h.fileDocSnapshot(current, snapshot(full...), time.Time{}, "", false); err != nil {
		t.Fatal(err)
	}
	router, unclear := sp.st.Triggers[n], sp.st.Triggers[n+1]
	if router.WaitForConvWorker || len(router.Targets) != 1 || router.Targets[0] != routerName {
		t.Fatalf("router delivery = %+v", router)
	}
	if d, ok := sp.larkDeliveryLocked(router); !ok || d.mode != larkAllowed {
		t.Fatalf("granted delivery = %+v (%v)", d, ok)
	}
	if d, ok := sp.larkDeliveryLocked(unclear); !ok || d.mode != larkRestricted {
		t.Fatalf("unknown delivery = %+v (%v)", d, ok)
	}
	var prompt strings.Builder
	d, _ := sp.larkDeliveryLocked(router)
	d.writePrompt(&prompt, router, routerName, "collie")
	if !strings.Contains(prompt.String(), "the original Feishu document comment thread") || !strings.Contains(prompt.String(), router.ID) {
		t.Fatal("router prompt lacks original reply destination")
	}
	if _, err := h.sendOut(router.Thread, "路由回评", extproto.KindAnswer, runInfo{}, router.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case out := <-writes:
		if out.Comment != "thread" || out.Source.Account != current.Doc.Account {
			t.Fatalf("router reply target = %+v", out)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Router reply did not reach the connector")
	}
	_, view = post(`{"anyone":false}`)
	if view.AllowDangerous || !view.All || view.Handler != handlerCollie {
		t.Fatalf("narrowing resets grants only: %+v", view)
	}
	if _, ok := sp.larkDeliveryLocked(router); ok {
		t.Fatal("public request survived revocation")
	}
	reopened := newExtStore(h.store.db)
	saved, _ := reopened.conv(c.ID)
	if !saved.DocAIAll || saved.Anyone || saved.AllowDangerous || saved.Handler != handlerCollie {
		t.Fatalf("settings did not survive reopen: %+v", saved)
	}
}
