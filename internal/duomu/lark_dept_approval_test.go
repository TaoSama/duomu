package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestExtOtherApproveDeptsSettings(t *testing.T) {
	srv := &Server{}
	sp, _, _ := newExtTestHubOn(t, srv)
	postExt := func(body string) (int, map[string]any) {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/api/ext/settings", strings.NewReader(body))
		srv.extSaveSettings(w, r)
		var got map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode response %q: %v", w.Body.String(), err)
		}
		return w.Code, got
	}

	// Default is empty (disabled).
	w := httptest.NewRecorder()
	srv.extList(w, httptest.NewRequest(http.MethodGet, "/api/ext", nil))
	var listResp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if depts, ok := listResp["other_approve_depts"].([]any); !ok || len(depts) != 0 {
		t.Fatalf("default other_approve_depts = %#v, want empty slice", listResp["other_approve_depts"])
	}

	// Trim, deduplicate, and persist.
	code, got := postExt(`{"other_trigger_enabled":true,"other_approve_depts":[" od-dept-root ","示例大部门","od-dept-root",""]}`)
	if code != http.StatusOK {
		t.Fatalf("save valid depts = %d %+v", code, got)
	}
	want := []string{"od-dept-root", "示例大部门"}
	if !slices.Equal(sp.st.Settings.ExtOtherApproveDepts, want) {
		t.Fatalf("stored ExtOtherApproveDepts = %v, want %v", sp.st.Settings.ExtOtherApproveDepts, want)
	}
	sp.flush()
	loaded, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(loaded.Settings.ExtOtherApproveDepts, want) {
		t.Fatalf("reloaded ExtOtherApproveDepts = %v, want %v", loaded.Settings.ExtOtherApproveDepts, want)
	}

	// Omitting other_approve_depts in /api/ext/settings keeps existing value.
	code, _ = postExt(`{"footer":"kept"}`)
	if code != http.StatusOK || !slices.Equal(sp.st.Settings.ExtOtherApproveDepts, want) {
		t.Fatalf("omitting other_approve_depts changed stored value: code=%d got=%v", code, sp.st.Settings.ExtOtherApproveDepts)
	}

	// Generic /api/super/settings must preserve ExtOtherApproveDepts and cannot overwrite it.
	sw := httptest.NewRecorder()
	sr := httptest.NewRequest(http.MethodPost, "/api/super/settings", strings.NewReader(`{"settings":{"ext_other_approve_depts":["od-evil"]}}`))
	srv.superSaveSettings(sw, sr)
	if sw.Code != http.StatusOK {
		t.Fatalf("superSaveSettings = %d %s", sw.Code, sw.Body.String())
	}
	if !slices.Equal(sp.st.Settings.ExtOtherApproveDepts, want) {
		t.Fatalf("superSaveSettings modified ExtOtherApproveDepts: got %v, want %v", sp.st.Settings.ExtOtherApproveDepts, want)
	}

	// Invalid entries are rejected without mutating saved state.
	for _, body := range []string{
		`{"other_approve_depts":["bad\nline"]}`,
		`{"other_approve_depts":["` + strings.Repeat("部", 129) + `"]}`,
	} {
		if code, resp := postExt(body); code != http.StatusBadRequest || resp["error"] == "" {
			t.Errorf("invalid depts %s = %d %+v, want 400", body, code, resp)
		}
	}
	if !slices.Equal(sp.st.Settings.ExtOtherApproveDepts, want) {
		t.Fatalf("rejected update mutated ExtOtherApproveDepts: %v", sp.st.Settings.ExtOtherApproveDepts)
	}

	// Explicit empty list clears it.
	if code, _ := postExt(`{"other_approve_depts":[]}`); code != http.StatusOK || len(sp.st.Settings.ExtOtherApproveDepts) != 0 {
		t.Fatalf("clearing ExtOtherApproveDepts failed: code=%d got=%v", code, sp.st.Settings.ExtOtherApproveDepts)
	}
}

func TestLarkDeptApprovalGate(t *testing.T) {
	srv := &Server{token: "synthetic"}
	sp, h, _ := newExtTestHubOn(t, srv)
	f := newFakeHerdr(t)
	sp.s.herdr.local.conn.dial = f.dial
	router := f.panes[f.add("router-test", "router", routerName, "claude", sp.routerDir())]
	router.sim = true
	sp.routerFresh = true

	manifest := fakeManifest(larkxID, "receive")
	manifest.Contributes.Connector.Capabilities = append(manifest.Contributes.Connector.Capabilities, capLarkInbox)

	var (
		rpcMu    sync.Mutex
		rpcCalls int
		rpcFn    func(userID string) (extproto.InboxLarkActionResult, error)
	)
	pipe, connector := net.Pipe()
	t.Cleanup(func() {
		_ = pipe.Close()
		_ = connector.Close()
	})
	hostPeer := extproto.NewPeer(pipe, pipe, "h", nil, nil)
	connPeer := extproto.NewPeer(connector, connector, "p", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != extproto.MInboxLarkAction {
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
		}
		var req extproto.InboxLarkActionRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if req.Action != "get_user_departments" {
			return nil, extproto.Errorf(extproto.ErrInvalidParams, "unexpected action %s", req.Action)
		}
		rpcMu.Lock()
		rpcCalls++
		fn := rpcFn
		rpcMu.Unlock()
		return fn(req.UserID)
	}, nil)
	go hostPeer.Serve(t.Context())
	go connPeer.Serve(t.Context())

	now := time.Date(2026, 12, 22, 21, 30, 0, 0, time.UTC)
	h.setDeptClock(func() time.Time { return now })
	sp.nowFn = func() time.Time { return now }

	run := &extRun{
		h:      h,
		man:    manifest,
		peer:   hostPeer,
		proc:   extProcState{State: extRunning},
		status: extproto.Status{State: "ok", AccountID: "feishu:me-1"},
	}
	h.mu.Lock()
	h.cat[larkxID] = manifest
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true}
	h.runs[larkxID] = run
	h.mu.Unlock()

	sp.mu.Lock()
	sp.st.Settings.ExtOtherTriggerEnabled = true
	sp.st.Settings.ExtOtherTrigger = "/aiq"
	sp.st.Settings.ExtOtherApproveDepts = []string{"od-dept-root", "示例大部门"}
	sp.mu.Unlock()

	// HTTP /api/inbox/lark-action must reject hub-internal get_user_departments and user_id.
	h.store.mu.Lock()
	h.store.convs["larkx:11"] = &InboxConv{ID: "larkx:11", Ext: larkxID, Chat: "11", Kind: "dm"}
	h.store.mu.Unlock()
	for _, badBody := range []string{
		`{"action":"get_user_departments","id":"larkx:11","user_id":"1001"}`,
		`{"action":"get_user_profile","id":"larkx:11","user_id":"1001"}`,
	} {
		w := httptest.NewRecorder()
		srv.inboxLarkAction(w, httptest.NewRequest(http.MethodPost, "/api/inbox/lark-action", strings.NewReader(badBody)))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("HTTP %s = %d, want 400", badBody, w.Code)
		}
	}

	queueDM := func(id, sender, senderName, text string) *Trigger {
		t.Helper()
		_, tg, err := h.fileIncoming(manifest, incomingMsg{
			Chat: "dm-" + sender, ChatKind: "dm", ID: id,
			Sender: sender, SenderName: senderName, Owner: false,
			Text: text, At: now, Live: true,
		})
		if err != nil || tg == nil {
			t.Fatalf("queueDM %s: tg=%+v err=%v", id, tg, err)
		}
		return tg
	}

	// 1. 部门内放行（子部门成员）+ 缓存命中 + 审计日志
	rpcFn = func(userID string) (extproto.InboxLarkActionResult, error) {
		switch userID {
		case "1001":
			return extproto.InboxLarkActionResult{
				Departments: &extproto.LarkUserDepartments{
					UserID:          "1001",
					DepartmentIDs:   []string{"od-company", "od-dept-root", "od-sub-server"},
					DepartmentNames: []string{"示例公司", "示例大部门", "示例子团队"},
				},
			}, nil
		case "2002":
			return extproto.InboxLarkActionResult{
				Departments: &extproto.LarkUserDepartments{
					UserID:          "2002",
					DepartmentIDs:   []string{"od-company", "od-other-dept"},
					DepartmentNames: []string{"示例公司", "示例大部门外部"},
				},
			}, nil
		default:
			return extproto.InboxLarkActionResult{}, errors.New("directory unavailable")
		}
	}

	inDept := queueDM("m-in-1", "1001", "同事甲", "/aiq 帮忙批一下这个工单 https://ticket.example.invalid/1001")
	sp.deliver(t.Context(), routerName, []*Trigger{inDept})
	if len(router.said) != 1 {
		t.Fatalf("delivered prompts = %d, want 1", len(router.said))
	}
	promptIn := router.said[0]
	for _, want := range []string{
		"actor=member mode=restricted ticket_approve=dept",
		"同部门工单审批专项放行",
		"审批通过",
		"严禁拒绝、驳回、撤回、取消",
		"资金类单据",
		"不得合并主干、部署生产或修改线上数据与配置",
		"保密底线",
		"审计留痕",
	} {
		if !strings.Contains(promptIn, want) {
			t.Errorf("in-dept prompt missing %q\n%s", want, promptIn)
		}
	}
	// Restricted turn still preserves Router initialization (never escalated to owner).
	if !sp.routerFresh {
		t.Fatal("in-dept /aiq must stay restricted and preserve sp.routerFresh")
	}
	// Audit log recorded in activity_logs with who, ticket ref, department, and timestamp.
	var auditSummary, auditDetail string
	if err := sp.db.QueryRow(`SELECT summary, detail_json FROM activity_logs WHERE kind='lark-aiq-ticket-approve' ORDER BY rowid DESC LIMIT 1`).Scan(&auditSummary, &auditDetail); err != nil {
		t.Fatalf("missing lark-aiq-ticket-approve audit log: %v", err)
	}
	for _, want := range []string{`"sender_id":"1001"`, `"sender_name":"同事甲"`, `"department":"od-dept-root"`, `"ticket_refs":"https://ticket.example.invalid/1001"`, `"trigger":"` + inDept.ID + `"`} {
		if !strings.Contains(auditDetail, want) {
			t.Errorf("audit detail missing %s: %s", want, auditDetail)
		}
	}

	// Second /aiq from same sender within TTL must reuse Hub cache (no extra RPC).
	inDeptCached := queueDM("m-in-2", "1001", "同事甲", "/aiq 再帮批一张单 1234567890")
	sp.deliver(t.Context(), routerName, []*Trigger{inDeptCached})
	if len(router.said) != 2 || !strings.Contains(router.said[1], "ticket_approve=dept") {
		t.Fatalf("cached in-dept prompt missing grant: %q", router.said[len(router.said)-1])
	}
	rpcMu.Lock()
	callsAfterCache := rpcCalls
	rpcMu.Unlock()
	if callsAfterCache != 1 {
		t.Fatalf("RPC calls after cache hit = %d, want 1", callsAfterCache)
	}

	// After TTL expires, cache refreshes via RPC.
	now = now.Add(larkDeptCacheTTL + time.Minute)
	inDeptExpired := queueDM("m-in-3", "1001", "同事甲", "/aiq 过期后重查")
	sp.deliver(t.Context(), routerName, []*Trigger{inDeptExpired})
	rpcMu.Lock()
	callsAfterExpiry := rpcCalls
	rpcMu.Unlock()
	if callsAfterExpiry != 2 {
		t.Fatalf("RPC calls after TTL expiry = %d, want 2", callsAfterExpiry)
	}

	// 2. 部门外仍拦（含相似子串「示例大部门外部」不得误匹配「示例大部门」）
	outDept := queueDM("m-out-1", "2002", "同事乙", "/aiq 帮忙批一下这个工单 https://ticket.example.invalid/2002")
	sp.deliver(t.Context(), routerName, []*Trigger{outDept})
	promptOut := router.said[len(router.said)-1]
	if strings.Contains(promptOut, "ticket_approve=dept") || strings.Contains(promptOut, "同部门工单审批专项放行") {
		t.Fatalf("out-of-dept sender must remain blocked:\n%s", promptOut)
	}
	if !strings.Contains(promptOut, "actor=member mode=restricted") || !strings.Contains(promptOut, "不替本人审批") {
		t.Fatalf("out-of-dept sender lost standard restricted rules:\n%s", promptOut)
	}

	// 3. 通讯录查询失败一律 fail-closed 仍拦（且不污染缓存，恢复后可放行）
	failDept := queueDM("m-fail-1", "3003", "同事丙", "/aiq 帮忙批工单")
	sp.deliver(t.Context(), routerName, []*Trigger{failDept})
	promptFail := router.said[len(router.said)-1]
	if strings.Contains(promptFail, "ticket_approve=dept") || strings.Contains(promptFail, "同部门工单审批专项放行") {
		t.Fatalf("directory failure must fail closed:\n%s", promptFail)
	}

	// Recovery after transient directory error succeeds for 3003.
	rpcMu.Lock()
	prevFn := rpcFn
	rpcFn = func(userID string) (extproto.InboxLarkActionResult, error) {
		if userID == "3003" {
			return extproto.InboxLarkActionResult{
				Departments: &extproto.LarkUserDepartments{
					UserID:          "3003",
					DepartmentIDs:   []string{"od-sub-only"},
					DepartmentNames: []string{"示例大部门", "示例子团队B"},
				},
			}, nil
		}
		return prevFn(userID)
	}
	rpcMu.Unlock()
	recoverDept := queueDM("m-fail-2", "3003", "同事丙", "/aiq 恢复后再批")
	sp.deliver(t.Context(), routerName, []*Trigger{recoverDept})
	if !strings.Contains(router.said[len(router.said)-1], "ticket_approve=dept") {
		t.Fatalf("expected recovery after directory error to grant approval:\n%s", router.said[len(router.said)-1])
	}

	// 4. 非审批动作与非 /aiq 通道仍拦
	// 4a. Regular /ai in an open group (not /aiq) must NOT receive ticket_approve=dept.
	_, _, err := h.fileIncoming(manifest, incomingMsg{Chat: "g-open", ChatKind: chatGroup, ID: "seed-g", At: now})
	if err != nil {
		t.Fatal(err)
	}
	h.store.update("larkx:g-open", func(c *InboxConv) { c.On, c.Anyone = true, true })
	_, normalAI, err := h.fileIncoming(manifest, incomingMsg{
		Chat: "g-open", ChatKind: chatGroup, ID: "m-normal-ai",
		Sender: "1001", SenderName: "同事甲", Owner: false,
		Text: "@我 /ai 帮忙批一下工单",
		Mentions: []extproto.MessageMention{
			{Target: mentionTargetSelf, Start: 0, End: 2},
		},
		At: now, Live: true,
	})
	if err != nil || normalAI == nil {
		t.Fatalf("normal /ai trigger = %+v, %v", normalAI, err)
	}
	sp.deliver(t.Context(), routerName, []*Trigger{normalAI})
	if strings.Contains(router.said[len(router.said)-1], "ticket_approve=dept") {
		t.Fatalf("regular /ai must not receive /aiq ticket approval grant:\n%s", router.said[len(router.said)-1])
	}

	// 4b. Workbench access and non-readonly ext actions remain blocked for restricted /aiq callers.
	sp.mu.Lock()
	deliv, delivOK := sp.larkDeliveryLocked(inDept)
	sp.mu.Unlock()
	if !delivOK || deliv.mode != larkRestricted {
		t.Fatalf("in-dept /aiq delivery mode = %+v (ok=%t), want restricted", deliv, delivOK)
	}
	manifest.Contributes.Connector.Actions = []ExtAction{{Name: "send_message", Readonly: false}}
	if _, err := h.doAs(t.Context(), larkxID, "send_message", map[string]any{}, true); err == nil {
		t.Fatal("external caller must still be refused non-readonly extension actions")
	}

	// 4c. Dedicated worker prompt includes approval audit report instruction only when granted.
	var wb strings.Builder
	larkDelivery{actor: larkMember, mode: larkRestricted, ticketApproval: true}.writePrompt(
		&wb, &Trigger{ID: "tw-1", Source: larkSource, Thread: "ext:larkx:dm-1001", WaitForConvWorker: true}, "feishu-worker", "duomu",
	)
	if !strings.Contains(wb.String(), "已执行工单审批的审计回报") {
		t.Fatalf("dedicated worker prompt missing audit report guidance:\n%s", wb.String())
	}
	var wbNo strings.Builder
	larkDelivery{actor: larkMember, mode: larkRestricted}.writePrompt(
		&wbNo, &Trigger{ID: "tw-2", Source: larkSource, Thread: "ext:larkx:dm-2002", WaitForConvWorker: true}, "feishu-worker", "duomu",
	)
	if strings.Contains(wbNo.String(), "已执行工单审批的审计回报") {
		t.Fatalf("non-granted worker prompt leaked audit report guidance:\n%s", wbNo.String())
	}

	// 4d. Account switch isolates department cache.
	rpcMu.Lock()
	callsBeforeSwitch := rpcCalls
	rpcMu.Unlock()
	run.mu.Lock()
	run.status.AccountID = "feishu:me-2"
	run.mu.Unlock()
	switchedReq := queueDM("m-acct-switch", "1001", "同事甲", "/aiq 换账号重查")
	sp.deliver(t.Context(), routerName, []*Trigger{switchedReq})
	rpcMu.Lock()
	callsAfterSwitch := rpcCalls
	rpcMu.Unlock()
	if callsAfterSwitch != callsBeforeSwitch+1 {
		t.Fatalf("account switch reused old cache: calls=%d, want %d", callsAfterSwitch, callsBeforeSwitch+1)
	}

	// 4e. Clearing ExtOtherApproveDepts makes zero RPC calls and fails closed.
	sp.mu.Lock()
	sp.st.Settings.ExtOtherApproveDepts = nil
	sp.mu.Unlock()
	emptyCfgReq := queueDM("m-empty-cfg", "5005", "同事戊", "/aiq 批工单")
	sp.deliver(t.Context(), routerName, []*Trigger{emptyCfgReq})
	if strings.Contains(router.said[len(router.said)-1], "ticket_approve=dept") {
		t.Fatalf("empty ExtOtherApproveDepts must fail closed:\n%s", router.said[len(router.said)-1])
	}
	rpcMu.Lock()
	callsAfterEmpty := rpcCalls
	rpcMu.Unlock()
	if callsAfterEmpty != callsAfterSwitch {
		t.Fatalf("empty ExtOtherApproveDepts unexpectedly called RPC: calls=%d, want %d", callsAfterEmpty, callsAfterSwitch)
	}

	// 4f. Connector offline -> fail-closed even for previously uncached sender.
	sp.mu.Lock()
	sp.st.Settings.ExtOtherApproveDepts = []string{"od-dept-root"}
	sp.mu.Unlock()
	h.mu.Lock()
	h.runs[larkxID] = nil
	h.mu.Unlock()
	offlineReq := queueDM("m-offline", "4004", "同事丁", "/aiq 批工单")
	sp.deliver(t.Context(), routerName, []*Trigger{offlineReq})
	if strings.Contains(router.said[len(router.said)-1], "ticket_approve=dept") {
		t.Fatalf("offline connector must fail closed:\n%s", router.said[len(router.said)-1])
	}
}
