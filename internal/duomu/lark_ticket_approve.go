package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

type ticketApproveAuditMeta struct {
	execID       string
	triggerID    string
	thread       string
	caller       string
	senderID     string
	departmentID string
	approverID   string
	ticketSystem string
	instanceID   string
	taskID       string
	executedAt   string
}

func (m ticketApproveAuditMeta) buildLog(now time.Time, outcome, severity, reason string) ActivityLogInput {
	detail := map[string]string{
		"action":      "approve",
		"outcome":     outcome,
		"reason":      reason,
		"observed_at": now.UTC().Format(time.RFC3339Nano),
	}
	if m.triggerID != "" {
		detail["trigger"] = m.triggerID
	}
	if m.caller != "" {
		detail["caller"] = m.caller
	}
	if m.senderID != "" {
		detail["sender_id"] = m.senderID
	}
	if m.departmentID != "" {
		detail["department_id"] = m.departmentID
	}
	if m.approverID != "" {
		detail["approver_id"] = m.approverID
	}
	if m.ticketSystem != "" {
		detail["ticket_system"] = m.ticketSystem
	}
	target := "未核验单据"
	if outcome == "approved" || outcome == "already_approved" {
		detail["instance_id"] = m.instanceID
		detail["task_id"] = m.taskID
		detail["executed_at"] = m.executedAt
		target = m.instanceID
	}
	var summary string
	switch outcome {
	case "pending":
		summary = fmt.Sprintf("开始执行工单审批（%s）", target)
	case "approved":
		summary = fmt.Sprintf("已审批通过工单 %s", target)
	case "already_approved":
		summary = fmt.Sprintf("工单 %s 此前已审批通过（幂等跳过）", target)
	case "refused":
		summary = fmt.Sprintf("已拒绝工单审批请求（%s）", reason)
	case "uncertain":
		summary = fmt.Sprintf("工单审批结果不确定（%s），请到飞书核实", target)
	default:
		summary = fmt.Sprintf("工单审批执行失败（%s）", reason)
	}
	return ActivityLogInput{
		At:       now,
		Category: "auto",
		Kind:     "lark-aiq-ticket-exec",
		Severity: severity,
		Machine:  "hub",
		Session:  m.thread,
		Summary:  summary,
		Surfaced: "仅留痕（工单审批执行审计）",
		RefID:    "lark-aiq-exec:" + m.execID,
		Detail:   detail,
	}
}

type larkRunBinding struct {
	run          *extRun
	peer         *extproto.Peer
	runID        uint64
	sessionGen   uint64
	bindingEpoch uint64
	accountID    string
	approverID   string
}

type verifiedTicketReceipt struct {
	Verified     bool   `json:"verified"`
	Status       string `json:"status"`
	TicketSystem string `json:"ticket_system"`
	InstanceID   string `json:"instance_id"`
	TaskID       string `json:"task_id"`
	ApproverID   string `json:"approver_id"`
	Action       string `json:"action"`
	ExecutedAt   string `json:"executed_at"`
}

// resolveApproveTicketTriggerLocked resolves the active, genuinely delivered
// trigger for an external caller pane. Historical persistent anchors such as
// Worker.LarkRequestTrigger are never accepted as active turns.
func (sp *Super) resolveApproveTicketTriggerLocked(caller approveTicketCaller, re string) (*Trigger, string, error) {
	re = strings.TrimPrefix(strings.TrimSpace(re), "#")
	if caller.kind != approveCallerExternal || caller.who == "" || caller.pane == "" || caller.deliveryID != re || !sp.hasTicketApprovalGrantLocked(caller) {
		return nil, "unknown-caller", extproto.Errorf(errRefused, "无法核实调用会话，拒绝执行工单审批")
	}
	var candidates []string
	switch caller.who {
	case routerName:
		turn := sp.routerTurn
		if turn == nil || sp.privateAskPane == turn.Pane ||
			turn.Pane != caller.pane || turn.Failed {
			return nil, "no-active-turn", extproto.Errorf(errRefused, "当前回合没有活跃的待处理 /aiq 触发事件，拒绝执行工单审批")
		}
		candidates = turn.Triggers
	default:
		w := sp.st.Workers[caller.who]
		if w == nil || w.Ended || w.Stopped || w.stopping || w.Restricted || w.PaneID != caller.pane {
			return nil, "inactive-worker", extproto.Errorf(errRefused, "调用会话已结束或受限，拒绝执行工单审批")
		}
		// Only active conversation turns (ConvTrigger) are eligible; persistent
		// LarkRequestTrigger anchors outlive a turn and must never authorize writes.
		if w.ConvTrigger != "" {
			candidates = append(candidates, w.ConvTrigger)
		}
	}
	if len(candidates) == 0 {
		return nil, "no-active-trigger", extproto.Errorf(errRefused, "当前回合没有有效的待处理 /aiq 触发事件，拒绝执行工单审批")
	}
	if re != "" {
		if !slices.Contains(candidates, re) {
			return nil, "trigger-not-active", extproto.Errorf(errRefused, "--re 必须指向当前回合正在处理的触发事件")
		}
	} else {
		if len(candidates) > 1 {
			return nil, "ambiguous-trigger", extproto.Errorf(errRefused, "当前回合有多个事件，请用 --re 指定对应的 /aiq 事件")
		}
		re = candidates[0]
	}

	t, err := sp.deliveryTriggerLocked(re)
	if err != nil {
		return nil, "trigger-read-error", extproto.Errorf(errRefused, "无法读取触发事件，已按安全策略拒绝")
	}
	if t == nil {
		return nil, "trigger-missing", extproto.Errorf(errRefused, "找不到对应的触发事件，拒绝执行工单审批")
	}
	if t.Status != "delivered" {
		return nil, "trigger-not-delivered", extproto.Errorf(errRefused, "触发事件尚未完成投递或已失效，拒绝执行工单审批")
	}
	if caller.who != routerName {
		w := sp.st.Workers[caller.who]
		if w == nil || t.effectiveExtThread() != w.Thread {
			return nil, "trigger-thread-mismatch", extproto.Errorf(errRefused, "触发事件不属于当前专属会话，拒绝执行工单审批")
		}
	}
	if t.LarkRequestTrigger != "" {
		orig, err := sp.deliveryTriggerLocked(t.LarkRequestTrigger)
		if err != nil {
			return nil, "trigger-read-error", extproto.Errorf(errRefused, "无法读取原飞书请求，已按安全策略拒绝")
		}
		if orig == nil {
			return nil, "trigger-missing", extproto.Errorf(errRefused, "找不到对应的原飞书触发事件，拒绝执行工单审批")
		}
		if orig.Status != "delivered" {
			return nil, "trigger-not-delivered", extproto.Errorf(errRefused, "原飞书触发事件未处于已投递状态，拒绝执行工单审批")
		}
		t = orig
	}
	policy, err := sp.draftPolicyTriggerLocked(t)
	if err != nil {
		return nil, "trigger-read-error", extproto.Errorf(errRefused, "无法核实原飞书触发事件，已按安全策略拒绝")
	}
	if policy == nil {
		return nil, "trigger-missing", extproto.Errorf(errRefused, "找不到对应的原飞书触发事件，拒绝执行工单审批")
	}
	if policy.Status != "delivered" {
		return nil, "trigger-not-delivered", extproto.Errorf(errRefused, "原飞书触发事件未处于已投递状态，拒绝执行工单审批")
	}
	return policy, "", nil
}

func safeAccountUserID(accountID string) string {
	_, uid, ok := strings.Cut(accountID, ":")
	if !ok {
		uid = accountID
	}
	uid = strings.TrimSpace(uid)
	if larkSafeTicketIDRe.MatchString(uid) {
		return uid
	}
	return ""
}

func safeStructuredID(v any) string {
	s, _ := v.(string)
	s = strings.TrimSpace(s)
	if larkSafeTicketIDRe.MatchString(s) {
		return s
	}
	return ""
}

func (h *extHost) captureLarkApproveBinding(needDeptCap bool) (larkRunBinding, *ExtManifest, *ExtAction, string, error) {
	h.mu.Lock()
	m, set, r := h.cat[larkxID], h.settingLocked(larkxID), h.runs[larkxID]
	h.mu.Unlock()
	if m == nil {
		return larkRunBinding{}, nil, nil, "extension-missing", extproto.Errorf(errRefused, "no extension %q", larkxID)
	}
	a := m.action(larkActionApproveTicket)
	if a == nil {
		return larkRunBinding{}, m, nil, "action-missing", extproto.Errorf(errRefused, "%s has no action %q", larkxID, larkActionApproveTicket)
	}
	if !set.Enabled || r == nil || !r.running() {
		return larkRunBinding{}, m, a, "connector-offline", extproto.Errorf(errRefused, "飞书扩展未运行，无法执行工单审批")
	}
	if set.NoWrites {
		return larkRunBinding{}, m, a, "no-writes-enabled", extproto.Errorf(errRefused, "%s's actions that change something are turned off in 接入", larkxID)
	}
	if !r.man.has(capLarkTicketApprove) {
		return larkRunBinding{}, m, a, "capability-missing", extproto.Errorf(errRefused, "当前飞书扩展版本不支持受控工单审批入口，请升级扩展")
	}
	if needDeptCap && !r.man.has(capLarkUserDepts) {
		return larkRunBinding{}, m, a, "dept-capability-missing", extproto.Errorf(errRefused, "当前飞书扩展版本不支持通讯录部门校验，已拒绝审批")
	}
	r.mu.Lock()
	ready := r.status.TicketApprovalReady
	state := r.status.State
	accountID := r.status.AccountID
	runID := r.runID
	sessionGen := r.sessionGen
	peer := r.peer
	r.mu.Unlock()
	if !ready {
		return larkRunBinding{}, m, a, "contract-unverified", extproto.Errorf(errRefused, "飞书审批接口尚未验证，已关闭自动审批")
	}
	approverID := safeAccountUserID(accountID)
	if state != extproto.StateOK || accountID == "" || approverID == "" || peer == nil {
		return larkRunBinding{}, m, a, "not-signed-in", extproto.Errorf(errRefused, "飞书未登录，无法执行工单审批")
	}
	return larkRunBinding{
		run:          r,
		peer:         peer,
		runID:        runID,
		sessionGen:   sessionGen,
		bindingEpoch: set.BindingEpoch,
		accountID:    accountID,
		approverID:   approverID,
	}, m, a, "", nil
}

func (h *extHost) doLarkApproveTicket(ctx context.Context, resolveCaller func() approveTicketCaller, re string, args map[string]any) (*actionOut, error) {
	if h.sp == nil {
		return nil, extproto.Errorf(errRefused, "调度与审计存储不可用，拒绝执行工单审批")
	}
	sp := h.sp
	caller := resolveCaller()
	meta := ticketApproveAuditMeta{execID: uuid4(), caller: caller.who}
	refuse := func(reason string, err error) (*actionOut, error) {
		if logErr := sp.recordActivityLog(meta.buildLog(sp.now(), "refused", "warn", reason)); logErr != nil {
			log.Printf("record lark ticket refusal audit: %v", logErr)
		}
		return nil, err
	}
	if caller.kind != approveCallerExternal {
		return refuse("unknown-caller", extproto.Errorf(errRefused, "缺少有效的 /aiq 回合凭证，拒绝执行工单审批"))
	}

	binding, m, a, reason, err := h.captureLarkApproveBinding(true)
	if err != nil {
		return refuse(reason, err)
	}
	meta.approverID = binding.approverID
	meta.ticketSystem = larkTicketSystemFeishu
	if err := a.checkArgs(args); err != nil {
		return refuse("invalid-params", extproto.Errorf(extproto.ErrInvalidParams, "无效的审批参数"))
	}
	inst, task, chat, msg := safeStructuredID(args["instance_id"]), safeStructuredID(args["task_id"]),
		safeStructuredID(args["chat"]), safeStructuredID(args["message_id"])
	for _, name := range []string{"instance_id", "task_id", "chat", "message_id"} {
		if v, ok := args[name]; ok && strings.TrimSpace(fmt.Sprint(v)) != "" && safeStructuredID(v) == "" {
			return refuse("invalid-params", extproto.Errorf(extproto.ErrInvalidParams, "%s 格式无效", name))
		}
	}
	if (chat == "") != (msg == "") || (inst == "" && chat == "") {
		return refuse("invalid-params", extproto.Errorf(extproto.ErrInvalidParams, "必须提供审批实例或完整的引用卡片"))
	}

	sp.mu.Lock()
	policy, reason, err := sp.resolveApproveTicketTriggerLocked(caller, re)
	if err != nil {
		sp.mu.Unlock()
		return refuse(reason, err)
	}
	meta.triggerID, meta.thread = policy.ID, policy.Thread
	sender, allowed, reason, eligible := sp.isAIQDeptApprovalEligibleLocked(policy)
	_, deliverable := sp.larkDeliveryLockedWithSnapshot(policy, nil)
	if !eligible || !deliverable {
		sp.mu.Unlock()
		return refuse(orStr(reason, "access-revoked"), extproto.Errorf(errRefused, "当前 /aiq 事件没有审批权限"))
	}
	target := *policy.LarkRequest.TicketTarget
	meta.senderID = sender
	sp.mu.Unlock()
	if reason, err = verifyBoundTicketArgs(&target, inst, task, chat, msg); err != nil {
		return refuse(reason, err)
	}

	depts, err := h.lookupLarkUserDepartmentsPinned(ctx, binding.run, binding.runID, binding.sessionGen, binding.accountID, sender)
	if err != nil {
		return refuse("lookup-error", extproto.Errorf(errRefused, "无法核实发起人部门，已拒绝工单审批"))
	}
	dept, matched := matchLarkApproveDept(depts, allowed)
	if !matched {
		return refuse("not-in-department", extproto.Errorf(errRefused, "发起人不在配置的放行部门内，拒绝执行工单审批"))
	}
	meta.departmentID = dept

	callCtx, cancel := context.WithTimeout(ctx, a.wait())
	defer cancel()
	attempt := &ticketApprovalAttempt{
		ctx: callCtx, binding: binding, caller: caller, re: re, triggerID: meta.triggerID,
		sender: sender, dept: dept, target: target,
		deptExpires: time.Unix(depts.ObservedAt, 0).Add(larkDeptCacheTTL),
	}
	if reason, err = h.checkTicketApproval(attempt); err != nil {
		return refuse(reason, err)
	}
	if err = sp.recordActivityLog(meta.buildLog(sp.now(), "pending", "info", "executing")); err != nil {
		return refuse("audit-store-error", extproto.Errorf(errRefused, "审批审计日志无法写入，已拒绝执行"))
	}
	h.ticketAttempts.Store(meta.execID, attempt)
	defer h.ticketAttempts.Delete(meta.execID)
	callArgs := map[string]any{
		"_expected_account": binding.accountID, "_expected_approver_id": binding.approverID,
		"_attempt_id": meta.execID,
	}
	if target.InstanceID != "" {
		callArgs["instance_id"] = target.InstanceID
		callArgs["_expected_instance_id"] = target.InstanceID
		if target.TaskID != "" {
			callArgs["task_id"] = target.TaskID
			callArgs["_expected_task_id"] = target.TaskID
		}
	} else {
		callArgs["chat"], callArgs["message_id"] = target.ChatID, target.MessageID
	}
	started := time.Now()
	var out extproto.ActionResult
	err = binding.run.callPinned(callCtx, binding.runID, binding.sessionGen, binding.accountID, binding.peer,
		extproto.MActionsDo, extproto.ActionsDo{
			Contribution: m.Contributes.Connector.ID, Name: larkActionApproveTicket,
			Args: callArgs, RequestID: meta.execID,
		}, &out)
	cancel()
	h.audit(larkxID, larkActionApproveTicket, time.Since(started), err)
	return h.finishTicketApproval(attempt, meta, a, out, err)
}

func verifyBoundTicketArgs(target *larkTicketTarget, instID, taskID, chatID, msgID string) (string, error) {
	if target == nil || target.Status != larkTicketTargetResolved || target.Action != "approve" {
		return "no-bound-target", extproto.Errorf(errRefused, "当前 /aiq 事件未绑定明确的单一审批目标，请补充飞书审批链接或引用审批卡片")
	}
	if target.InstanceID != "" {
		if instID != "" && instID != target.InstanceID {
			return "target-mismatch", extproto.Errorf(errRefused, "请求的审批实例与原 /aiq 事件绑定的目标不一致")
		}
		if taskID != "" && taskID != target.TaskID {
			return "target-mismatch", extproto.Errorf(errRefused, "请求的审批任务与原 /aiq 事件绑定的目标不一致")
		}
		if chatID != "" || msgID != "" {
			if chatID != target.ChatID || msgID != target.MessageID {
				return "target-mismatch", extproto.Errorf(errRefused, "请求的审批卡片与原 /aiq 事件引用的卡片不一致")
			}
		}
		return "", nil
	}
	// Quoted-card binding: must match exact quoted (chat, message_id) and cannot
	// bypass by supplying an unrelated instance_id.
	if instID != "" || taskID != "" {
		return "target-mismatch", extproto.Errorf(errRefused, "本次 /aiq 绑定的是引用审批卡片，不支持传入独立 instance_id")
	}
	if chatID != target.ChatID || msgID != target.MessageID {
		return "target-mismatch", extproto.Errorf(errRefused, "请求的审批卡片与原 /aiq 事件绑定的引用卡片不一致")
	}
	return "", nil
}

func parseVerifiedTicketReceipt(items []json.RawMessage, expectedApprover string, bound *larkTicketTarget, requestedInst, requestedTask string) (*verifiedTicketReceipt, string) {
	if len(items) != 1 {
		return nil, "missing-receipt"
	}
	var r verifiedTicketReceipt
	if err := json.Unmarshal(items[0], &r); err != nil {
		return nil, "invalid-receipt-json"
	}
	if !r.Verified {
		return nil, "unverified-receipt"
	}
	if r.Status != "approved" && r.Status != "already_approved" {
		return nil, "unknown-receipt-status"
	}
	if r.TicketSystem != larkTicketSystemFeishu {
		return nil, "unsupported-ticket-system"
	}
	if !larkSafeTicketIDRe.MatchString(r.InstanceID) || !larkSafeTicketIDRe.MatchString(r.TaskID) {
		return nil, "invalid-receipt-ids"
	}
	if r.ApproverID == "" || r.ApproverID != expectedApprover {
		return nil, "approver-mismatch"
	}
	if r.Action != "approve" {
		return nil, "action-mismatch"
	}
	if r.ExecutedAt != "" {
		if _, err := time.Parse(time.RFC3339, r.ExecutedAt); err != nil {
			return nil, "invalid-executed-at"
		}
	}
	if bound != nil {
		if bound.InstanceID != "" && r.InstanceID != bound.InstanceID {
			return nil, "receipt-instance-mismatch"
		}
		if bound.TaskID != "" && r.TaskID != bound.TaskID {
			return nil, "receipt-task-mismatch"
		}
	}
	if requestedInst != "" && r.InstanceID != requestedInst {
		return nil, "receipt-instance-mismatch"
	}
	if requestedTask != "" && r.TaskID != requestedTask {
		return nil, "receipt-task-mismatch"
	}
	return &r, ""
}

func classifyApproveTicketError(err error) (outcome, severity, reason string) {
	var pe *extproto.Error
	if errors.As(err, &pe) {
		switch pe.Code {
		case errRefused:
			return "refused", "warn", "adapter-refused"
		case extproto.ErrInvalidParams:
			return "refused", "warn", "invalid-params"
		case extproto.ErrUncertain, extproto.ErrTimeout, extproto.ErrClosed:
			return "uncertain", "danger", "uncertain-receipt"
		default:
			return "failed", "danger", "adapter-error"
		}
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "uncertain", "danger", "timeout-uncertain"
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "refused", "warn", "not-found"
	}
	return "failed", "danger", "rpc-error"
}
