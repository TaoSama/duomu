package duomu

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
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
}

func (m ticketApproveAuditMeta) buildLog(now time.Time, outcome, severity, reason string) ActivityLogInput {
	detail := map[string]string{
		"action":  "approve",
		"outcome": outcome,
		"reason":  reason,
		"at":      now.UTC().Format(time.RFC3339),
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
	if m.instanceID != "" {
		detail["instance_id"] = m.instanceID
	}
	if m.taskID != "" {
		detail["task_id"] = m.taskID
	}
	target := m.instanceID
	if target == "" {
		target = "未核验单据"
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
	run        *extRun
	peer       *extproto.Peer
	runID      uint64
	sessionGen uint64
	accountID  string
	approverID string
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
	if caller.kind != approveCallerExternal || caller.who == "" || caller.pane == "" {
		return nil, "unknown-caller", extproto.Errorf(errRefused, "无法核实调用会话，拒绝执行工单审批")
	}
	var candidates []string
	switch caller.who {
	case routerName:
		turn := sp.routerTurn
		if turn == nil || sp.privateAskPane == turn.Pane ||
			(turn.Pane != caller.pane && turn.HandoffPane != caller.pane) {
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

func buildTicketApprovalKey(accountID, system, instanceID, taskID, chatID, messageID string) (approvalKey, idempotencyKey string) {
	targetPart := instanceID
	if targetPart != "" && taskID != "" {
		targetPart = instanceID + ":" + taskID
	} else if targetPart == "" {
		targetPart = "card:" + chatID + ":" + messageID
	}
	approvalKey = fmt.Sprintf("%s|%s|%s|approve", accountID, system, targetPart)
	sum := sha256.Sum256([]byte(approvalKey))
	return approvalKey, "lark-approve-" + hex.EncodeToString(sum[:16])
}

func (sp *Super) checkTriggerSingleTarget(triggerID, approvalKey string) error {
	if sp == nil || sp.db == nil || triggerID == "" {
		return nil
	}
	rows, err := sp.db.Query(`SELECT approval_key FROM lark_ticket_approvals WHERE trigger_id = ?`, triggerID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var existingKey string
		if err := rows.Scan(&existingKey); err != nil {
			return err
		}
		if existingKey != approvalKey {
			return extproto.Errorf(errRefused, "单次 /aiq 审批请求仅允许绑定并执行单个目标工单")
		}
	}
	return rows.Err()
}

func (sp *Super) upsertTicketApprovalState(approvalKey, idempotencyKey, triggerID, accountID, system, instanceID, taskID, state, executedAt string, now time.Time) error {
	if sp == nil || sp.db == nil {
		return errors.New("approval store unavailable")
	}
	_, err := sp.db.Exec(`
		INSERT INTO lark_ticket_approvals(
			approval_key, idempotency_key, trigger_id, account_id, ticket_system,
			instance_id, task_id, action, state, executed_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, 'approve', ?, ?, ?)
		ON CONFLICT(approval_key) DO UPDATE SET
			idempotency_key = excluded.idempotency_key,
			trigger_id = CASE WHEN lark_ticket_approvals.trigger_id = '' THEN excluded.trigger_id ELSE lark_ticket_approvals.trigger_id END,
			instance_id = CASE WHEN excluded.instance_id != '' THEN excluded.instance_id ELSE lark_ticket_approvals.instance_id END,
			task_id = CASE WHEN excluded.task_id != '' THEN excluded.task_id ELSE lark_ticket_approvals.task_id END,
			state = excluded.state,
			executed_at = CASE WHEN excluded.executed_at != '' THEN excluded.executed_at ELSE lark_ticket_approvals.executed_at END,
			updated_at = excluded.updated_at
	`, approvalKey, idempotencyKey, triggerID, accountID, system, instanceID, taskID, state, executedAt, now.Unix())
	return err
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
	state := r.status.State
	accountID := r.status.AccountID
	runID := r.runID
	sessionGen := r.sessionGen
	peer := r.peer
	r.mu.Unlock()
	approverID := safeAccountUserID(accountID)
	if state != extproto.StateOK || accountID == "" || approverID == "" || peer == nil {
		return larkRunBinding{}, m, a, "not-signed-in", extproto.Errorf(errRefused, "飞书未登录，无法执行工单审批")
	}
	return larkRunBinding{
		run:        r,
		peer:       peer,
		runID:      runID,
		sessionGen: sessionGen,
		accountID:  accountID,
		approverID: approverID,
	}, m, a, "", nil
}

func (h *extHost) verifyLarkApproveBinding(b larkRunBinding, needDeptCap bool) (string, error) {
	cur, _, _, reason, err := h.captureLarkApproveBinding(needDeptCap)
	if err != nil {
		return reason, err
	}
	if cur.run != b.run || cur.peer != b.peer || cur.runID != b.runID ||
		cur.sessionGen != b.sessionGen || cur.accountID != b.accountID {
		return "session-changed", extproto.Errorf(errRefused, "飞书连接或登录账号已变更，已按安全策略拒绝执行")
	}
	return "", nil
}

func (h *extHost) doLarkApproveTicket(ctx context.Context, resolveCaller func() approveTicketCaller, re string, args map[string]any) (*actionOut, error) {
	now := time.Now()
	if h.sp != nil {
		now = h.sp.now()
	}
	caller := approveTicketCaller{kind: approveCallerUnknown}
	if resolveCaller != nil {
		caller = resolveCaller()
	}
	// Audit metadata ONLY carries Hub-trusted session/trigger fields before
	// verification; unverified caller args are never written to audit logs.
	meta := ticketApproveAuditMeta{
		execID: uuid4(),
		caller: caller.who,
	}

	auditRefusal := func(reason string, err error) (*actionOut, error) {
		if h.sp != nil {
			if logErr := h.sp.recordActivityLog(meta.buildLog(h.sp.now(), "refused", "warn", reason)); logErr != nil {
				log.Printf("record lark ticket refusal audit: %v", logErr)
			}
		}
		return nil, err
	}

	// Explicit caller proof: unrecognized panes, ended workers, and unverified
	// remote tokens are always hard-refused (never treated as owner fallback).
	if caller.kind != approveCallerHuman && caller.kind != approveCallerOwner && caller.kind != approveCallerExternal {
		return auditRefusal("unknown-caller", extproto.Errorf(errRefused, "无法核实调用方会话身份，拒绝执行工单审批"))
	}
	isExternal := caller.kind == approveCallerExternal

	binding, m, a, reason, err := h.captureLarkApproveBinding(isExternal)
	if err != nil {
		return auditRefusal(reason, err)
	}
	meta.approverID = binding.approverID

	if args == nil {
		args = map[string]any{}
	}
	if err := a.checkArgs(args); err != nil {
		return auditRefusal("invalid-params", extproto.Errorf(extproto.ErrInvalidParams, "%v", err))
	}

	rawInst, hasInst := args["instance_id"]
	rawTask, hasTask := args["task_id"]
	rawChat, hasChat := args["chat"]
	rawMsg, hasMsg := args["message_id"]

	instID := safeStructuredID(rawInst)
	taskID := safeStructuredID(rawTask)
	chatID := safeStructuredID(rawChat)
	msgID := safeStructuredID(rawMsg)

	if hasInst && strings.TrimSpace(fmt.Sprint(rawInst)) != "" && instID == "" {
		return auditRefusal("invalid-params", extproto.Errorf(extproto.ErrInvalidParams, "instance_id 格式无效"))
	}
	if hasTask && strings.TrimSpace(fmt.Sprint(rawTask)) != "" && taskID == "" {
		return auditRefusal("invalid-params", extproto.Errorf(extproto.ErrInvalidParams, "task_id 格式无效"))
	}
	if hasChat && strings.TrimSpace(fmt.Sprint(rawChat)) != "" && chatID == "" {
		return auditRefusal("invalid-params", extproto.Errorf(extproto.ErrInvalidParams, "chat 格式无效"))
	}
	if hasMsg && strings.TrimSpace(fmt.Sprint(rawMsg)) != "" && msgID == "" {
		return auditRefusal("invalid-params", extproto.Errorf(extproto.ErrInvalidParams, "message_id 格式无效"))
	}
	if (chatID != "") != (msgID != "") {
		return auditRefusal("invalid-params", extproto.Errorf(extproto.ErrInvalidParams, "chat 和 message_id 必须同时提供"))
	}
	if instID == "" && (chatID == "" || msgID == "") {
		return auditRefusal("invalid-params", extproto.Errorf(extproto.ErrInvalidParams, "必须提供 instance_id 或 (chat, message_id)"))
	}

	var boundTarget *larkTicketTarget
	if isExternal {
		if h.sp == nil {
			return nil, extproto.Errorf(errRefused, "调度状态不可用，拒绝执行工单审批")
		}
		h.sp.mu.Lock()
		policy, trigReason, trigErr := h.sp.resolveApproveTicketTriggerLocked(caller, re)
		if trigErr != nil {
			h.sp.mu.Unlock()
			return auditRefusal(trigReason, trigErr)
		}
		policyID := policy.ID
		meta.triggerID = policy.ID
		meta.thread = policy.Thread
		if policy.LarkRequest != nil {
			meta.senderID = policy.LarkRequest.Sender
		}
		sender, allowedDepts, eligReason, ok := h.sp.isAIQDeptApprovalEligibleLocked(policy)
		if !ok {
			h.sp.mu.Unlock()
			return auditRefusal(eligReason, extproto.Errorf(errRefused, "当前 /aiq 事件未获工单审批放行资格（%s）", eligReason))
		}
		if _, delivOK := h.sp.larkDeliveryLockedWithSnapshot(policy, nil); !delivOK {
			h.sp.mu.Unlock()
			return auditRefusal("access-revoked", extproto.Errorf(errRefused, "原飞书请求的投递权限已失效，拒绝执行工单审批"))
		}
		targetCopy := *policy.LarkRequest.TicketTarget
		boundTarget = &targetCopy
		h.sp.mu.Unlock()

		// Enforce event-level target binding BEFORE directory lookup or RPC.
		if matchReason, matchErr := verifyBoundTicketArgs(boundTarget, instID, taskID, chatID, msgID); matchErr != nil {
			return auditRefusal(matchReason, matchErr)
		}

		depts, lookupErr := h.lookupLarkUserDepartmentsPinned(ctx, binding.run, binding.runID, binding.sessionGen, binding.accountID, sender)
		if lookupErr != nil {
			return auditRefusal("lookup-error", extproto.Errorf(errRefused, "无法核实发起人的飞书通讯录部门归属，已按安全策略拒绝"))
		}
		matchedDept, matched := matchLarkApproveDept(depts, allowedDepts)
		if !matched {
			return auditRefusal("not-in-department", extproto.Errorf(errRefused, "发起人不在配置的放行部门内，拒绝执行工单审批"))
		}

		// Full post-lookup re-verification: caller identity, active delivered
		// turn/trigger, settings/policy, AND pinned connection/account generation!
		recheckedCaller := resolveCaller()
		if recheckedCaller != caller {
			return auditRefusal("caller-changed", extproto.Errorf(errRefused, "调用会话在校验期间发生变更，拒绝执行工单审批"))
		}
		if bindReason, bindErr := h.verifyLarkApproveBinding(binding, true); bindErr != nil {
			return auditRefusal(bindReason, bindErr)
		}
		h.sp.mu.Lock()
		curPolicy, curTrigReason, curTrigErr := h.sp.resolveApproveTicketTriggerLocked(caller, re)
		if curTrigErr != nil {
			h.sp.mu.Unlock()
			return auditRefusal(curTrigReason, curTrigErr)
		}
		if curPolicy.ID != policyID {
			h.sp.mu.Unlock()
			return auditRefusal("turn-changed", extproto.Errorf(errRefused, "当前回合触发事件已变化，拒绝执行工单审批"))
		}
		curSender, curAllowed, curReason, curOK := h.sp.isAIQDeptApprovalEligibleLocked(curPolicy)
		_, curDelivOK := h.sp.larkDeliveryLockedWithSnapshot(curPolicy, nil)
		stillAllowed := curOK && curDelivOK && curSender == sender && slices.Contains(curAllowed, matchedDept) &&
			curPolicy.LarkRequest != nil && curPolicy.LarkRequest.TicketTarget != nil &&
			*curPolicy.LarkRequest.TicketTarget == *boundTarget
		h.sp.mu.Unlock()
		if !stillAllowed {
			if curReason == "" {
				curReason = "policy-changed"
			}
			return auditRefusal(curReason, extproto.Errorf(errRefused, "审批放行配置或回合权限已变更，拒绝执行工单审批"))
		}
		meta.departmentID = matchedDept
		meta.ticketSystem = larkTicketSystemFeishu
		if boundTarget.InstanceID != "" {
			meta.instanceID = boundTarget.InstanceID
		}
		if boundTarget.TaskID != "" {
			meta.taskID = boundTarget.TaskID
		}
	}

	if h.sp == nil {
		return nil, extproto.Errorf(errRefused, "审计存储不可用，拒绝执行工单审批")
	}

	effectiveInst := instID
	effectiveTask := taskID
	effectiveChat := chatID
	effectiveMsg := msgID
	if boundTarget != nil {
		if boundTarget.InstanceID != "" {
			effectiveInst = boundTarget.InstanceID
		}
		if boundTarget.TaskID != "" {
			effectiveTask = boundTarget.TaskID
		}
		if effectiveInst == "" {
			effectiveChat = boundTarget.ChatID
			effectiveMsg = boundTarget.MessageID
		}
	}
	approvalKey, idempotencyKey := buildTicketApprovalKey(
		binding.accountID, larkTicketSystemFeishu,
		effectiveInst, effectiveTask, effectiveChat, effectiveMsg,
	)

	// Single-target-per-trigger enforcement for external /aiq events.
	if isExternal {
		if err := h.sp.checkTriggerSingleTarget(meta.triggerID, approvalKey); err != nil {
			var pe *extproto.Error
			if errors.As(err, &pe) && pe.Code == errRefused {
				return auditRefusal("trigger-target-limit", err)
			}
			return auditRefusal("approval-store-error", extproto.Errorf(errRefused, "无法核实本次事件的审批范围记录，已拒绝执行"))
		}
	}

	// Pre-execution durable state & audit gates: fail closed BEFORE calling RPC.
	if err := h.sp.upsertTicketApprovalState(
		approvalKey, idempotencyKey, meta.triggerID, binding.accountID,
		larkTicketSystemFeishu, effectiveInst, effectiveTask, "in_flight", "", now,
	); err != nil {
		log.Printf("record pre-exec lark ticket state failed (aborting before RPC): %v", err)
		return nil, extproto.Errorf(errRefused, "审批幂等状态无法写入，已按安全策略拒绝执行")
	}
	if err := h.sp.recordActivityLog(meta.buildLog(now, "pending", "info", "executing")); err != nil {
		log.Printf("record pre-exec lark ticket audit failed (aborting before RPC): %v", err)
		return nil, extproto.Errorf(errRefused, "审批审计日志无法写入，已按安全策略拒绝执行")
	}

	// Build clean adapter args with Hub-verified session & target constraints.
	callArgs := map[string]any{
		"_expected_account":     binding.accountID,
		"_expected_approver_id": binding.approverID,
		"_idempotency_key":      idempotencyKey,
	}
	if effectiveInst != "" {
		callArgs["instance_id"] = effectiveInst
	}
	if effectiveTask != "" {
		callArgs["task_id"] = effectiveTask
	}
	if effectiveChat != "" && effectiveMsg != "" {
		callArgs["chat"] = effectiveChat
		callArgs["message_id"] = effectiveMsg
	}
	if boundTarget != nil {
		if boundTarget.InstanceID != "" {
			callArgs["_expected_instance_id"] = boundTarget.InstanceID
		}
		if boundTarget.TaskID != "" {
			callArgs["_expected_task_id"] = boundTarget.TaskID
		}
	}

	callCtx, cancel := context.WithTimeout(ctx, a.wait())
	defer cancel()
	started := time.Now()
	var out extproto.ActionResult
	callErr := binding.run.callPinned(
		callCtx, binding.runID, binding.sessionGen, binding.accountID, binding.peer,
		extproto.MActionsDo, extproto.ActionsDo{
			Contribution: m.Contributes.Connector.ID,
			Name:         larkActionApproveTicket,
			Args:         callArgs,
			RequestID:    idempotencyKey,
		}, &out,
	)
	h.audit(larkxID, larkActionApproveTicket, time.Since(started), callErr)

	finishTime := h.sp.now()
	if callErr != nil {
		outcome, severity, errReason := classifyApproveTicketError(callErr)
		_ = h.sp.upsertTicketApprovalState(
			approvalKey, idempotencyKey, meta.triggerID, binding.accountID,
			larkTicketSystemFeishu, meta.instanceID, meta.taskID, outcome, "", finishTime,
		)
		if logErr := h.sp.recordActivityLog(meta.buildLog(finishTime, outcome, severity, errReason)); logErr != nil {
			log.Printf("record post-exec lark ticket error audit: %v", logErr)
		}
		return nil, callErr
	}

	// Strict post-write business receipt validation (NEVER default to approved!).
	receipt, receiptReason := parseVerifiedTicketReceipt(out.Items, binding.approverID, boundTarget, effectiveInst, effectiveTask)
	if receipt == nil {
		_ = h.sp.upsertTicketApprovalState(
			approvalKey, idempotencyKey, meta.triggerID, binding.accountID,
			larkTicketSystemFeishu, meta.instanceID, meta.taskID, "uncertain", "", finishTime,
		)
		if logErr := h.sp.recordActivityLog(meta.buildLog(finishTime, "uncertain", "danger", receiptReason)); logErr != nil {
			log.Printf("record post-exec unverified receipt audit: %v", logErr)
		}
		return nil, extproto.Errorf(extproto.ErrUncertain, "审批回执缺少可核实的状态证明（%s），请到飞书核实", receiptReason)
	}

	// Project ONLY approval-system-verified structured identifiers into audit & output.
	meta.ticketSystem = receipt.TicketSystem
	meta.instanceID = receipt.InstanceID
	meta.taskID = receipt.TaskID
	meta.approverID = receipt.ApproverID

	_ = h.sp.upsertTicketApprovalState(
		approvalKey, idempotencyKey, meta.triggerID, binding.accountID,
		receipt.TicketSystem, receipt.InstanceID, receipt.TaskID, "approved", receipt.ExecutedAt, finishTime,
	)
	if logErr := h.sp.recordActivityLog(meta.buildLog(finishTime, receipt.Status, "ok", receipt.Status)); logErr != nil {
		log.Printf("record post-exec lark ticket success audit failed: %v", logErr)
		return nil, fmt.Errorf("工单审批已执行（%s），但审计日志更新失败，请检查本地数据库", receipt.InstanceID)
	}

	projectedItem, _ := json.Marshal(receipt)
	summaryText := fmt.Sprintf("已审批通过审批单 %s（任务 %s）", receipt.InstanceID, receipt.TaskID)
	if receipt.Status == "already_approved" {
		summaryText = fmt.Sprintf("审批单 %s（任务 %s）此前已审批通过（无需重复操作）", receipt.InstanceID, receipt.TaskID)
	}
	return &actionOut{
		ActionResult: extproto.ActionResult{
			Text:  summaryText,
			Items: []json.RawMessage{projectedItem},
		},
		Untrusted: a.Untrusted,
	}, nil
}

func verifyBoundTicketArgs(target *larkTicketTarget, instID, taskID, chatID, msgID string) (string, error) {
	if target == nil || target.Status != larkTicketTargetResolved || target.Action != "approve" {
		return "no-bound-target", extproto.Errorf(errRefused, "当前 /aiq 事件未绑定明确的单一审批目标，请补充飞书审批链接或引用审批卡片")
	}
	if target.InstanceID != "" {
		if instID != "" && instID != target.InstanceID {
			return "target-mismatch", extproto.Errorf(errRefused, "请求的审批实例与原 /aiq 事件绑定的目标不一致")
		}
		if target.TaskID != "" && taskID != "" && taskID != target.TaskID {
			return "target-mismatch", extproto.Errorf(errRefused, "请求的审批任务与原 /aiq 事件绑定的目标不一致")
		}
		if target.ChatID != "" && target.MessageID != "" && (chatID != "" || msgID != "") {
			if chatID != target.ChatID || msgID != target.MessageID {
				return "target-mismatch", extproto.Errorf(errRefused, "请求的审批卡片与原 /aiq 事件引用的卡片不一致")
			}
		}
		return "", nil
	}
	// Quoted-card binding: must match exact quoted (chat, message_id) and cannot
	// bypass by supplying an unrelated instance_id.
	if instID != "" {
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
	if _, err := time.Parse(time.RFC3339, r.ExecutedAt); err != nil {
		return nil, "invalid-executed-at"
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
			return "failed", "danger", orStr(safeStructuredID(pe.Code), "adapter-error")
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
