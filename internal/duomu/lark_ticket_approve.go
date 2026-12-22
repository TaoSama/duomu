package duomu

import (
	"context"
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
	chatID       string
	messageID    string
	ticketSystem string
	ticketID     string
	actionID     string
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
	if m.chatID != "" {
		detail["chat_id"] = m.chatID
	}
	if m.messageID != "" {
		detail["message_id"] = m.messageID
	}
	if m.ticketSystem != "" {
		detail["ticket_system"] = m.ticketSystem
	}
	if m.ticketID != "" {
		detail["ticket_id"] = m.ticketID
	}
	if m.actionID != "" {
		detail["action_id"] = m.actionID
	}
	target := m.ticketID
	if target == "" {
		target = m.messageID
	}
	if target == "" {
		target = "未指定工单"
	}
	var summary string
	switch outcome {
	case "pending":
		summary = fmt.Sprintf("开始执行同部门工单审批（%s）", target)
	case "approved":
		summary = fmt.Sprintf("已审批通过工单 %s", target)
	case "already_approved":
		summary = fmt.Sprintf("工单 %s 此前已审批通过（幂等跳过）", target)
	case "refused":
		summary = fmt.Sprintf("已拒绝工单审批请求（%s：%s）", target, reason)
	case "uncertain":
		summary = fmt.Sprintf("工单审批结果不确定（%s），请到飞书核实", target)
	default:
		summary = fmt.Sprintf("工单审批执行失败（%s：%s）", target, reason)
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

func (sp *Super) resolveApproveTicketTriggerLocked(who, re string) (*Trigger, string, error) {
	re = strings.TrimPrefix(strings.TrimSpace(re), "#")
	if who == "" || who == wbHuman {
		return nil, "unknown-caller", extproto.Errorf(errRefused, "无法核实调用会话，拒绝执行工单审批")
	}
	var candidates []string
	if who == routerName {
		candidates = sp.routerUnsettledTriggersLocked()
	} else if w := sp.st.Workers[who]; w != nil && !w.Ended {
		if w.ConvTrigger != "" {
			candidates = append(candidates, w.ConvTrigger)
		}
		if w.LarkRequestTrigger != "" && w.ConvTrigger != w.LarkRequestTrigger {
			candidates = append(candidates, w.LarkRequestTrigger)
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
	if t != nil && t.LarkRequestTrigger != "" {
		t, err = sp.deliveryTriggerLocked(t.LarkRequestTrigger)
		if err != nil {
			return nil, "trigger-read-error", extproto.Errorf(errRefused, "无法读取原飞书请求，已按安全策略拒绝")
		}
	}
	policy, err := sp.draftPolicyTriggerLocked(t)
	if err != nil || policy == nil {
		return nil, "trigger-missing", extproto.Errorf(errRefused, "找不到对应的原飞书触发事件，拒绝执行工单审批")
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

func (h *extHost) doLarkApproveTicket(ctx context.Context, who string, external bool, re string, args map[string]any) (*actionOut, error) {
	now := time.Now()
	if h.sp != nil {
		now = h.sp.now()
	}
	meta := ticketApproveAuditMeta{
		execID: uuid4(),
		caller: who,
	}
	if args != nil {
		if c := safeStructuredID(args["chat"]); c != "" {
			meta.chatID = c
		}
		if m := safeStructuredID(args["message_id"]); m != "" {
			meta.messageID = m
		}
		if a := safeStructuredID(args["action_id"]); a != "" {
			meta.actionID = a
		}
	}

	auditRefusal := func(reason string, err error) (*actionOut, error) {
		if h.sp != nil {
			if logErr := h.sp.recordActivityLog(meta.buildLog(h.sp.now(), "refused", "warn", reason)); logErr != nil {
				log.Printf("record lark ticket refusal audit: %v", logErr)
			}
		}
		return nil, err
	}

	h.mu.Lock()
	m, set, r := h.cat[larkxID], h.settingLocked(larkxID), h.runs[larkxID]
	h.mu.Unlock()
	if m == nil {
		return auditRefusal("extension-missing", extproto.Errorf(errRefused, "no extension %q", larkxID))
	}
	a := m.action(larkActionApproveTicket)
	if a == nil {
		return auditRefusal("action-missing", extproto.Errorf(errRefused, "%s has no action %q", larkxID, larkActionApproveTicket))
	}
	if !set.Enabled || r == nil || !r.running() {
		return auditRefusal("connector-offline", extproto.Errorf(errRefused, "飞书扩展未运行，无法执行工单审批"))
	}
	if set.NoWrites {
		return auditRefusal("no-writes-enabled", extproto.Errorf(errRefused, "%s's actions that change something are turned off in 接入", larkxID))
	}
	if !r.man.has(capLarkTicketApprove) {
		return auditRefusal("capability-missing", extproto.Errorf(errRefused, "当前飞书扩展版本不支持受控工单审批入口，请升级扩展"))
	}
	r.mu.Lock()
	state := r.status.State
	accountID := r.status.AccountID
	r.mu.Unlock()
	if state != extproto.StateOK || accountID == "" {
		return auditRefusal("not-signed-in", extproto.Errorf(errRefused, "飞书未登录，无法执行工单审批"))
	}
	meta.approverID = safeAccountUserID(accountID)

	if args == nil {
		args = map[string]any{}
	}
	if err := a.checkArgs(args); err != nil {
		return auditRefusal("invalid-params", extproto.Errorf(extproto.ErrInvalidParams, "%v", err))
	}
	chatID := safeStructuredID(args["chat"])
	msgID := safeStructuredID(args["message_id"])
	if chatID == "" || msgID == "" {
		return auditRefusal("invalid-params", extproto.Errorf(extproto.ErrInvalidParams, "chat 和 message_id 必须为有效标识"))
	}
	meta.chatID, meta.messageID = chatID, msgID
	if rawAID, ok := args["action_id"]; ok {
		if s, _ := rawAID.(string); s != "" {
			aid := safeStructuredID(s)
			if aid == "" {
				return auditRefusal("invalid-params", extproto.Errorf(extproto.ErrInvalidParams, "action_id 格式无效"))
			}
			meta.actionID = aid
		}
	}

	// Execution-time authorization enforcement for non-owner/external callers.
	if external {
		if h.sp == nil {
			return nil, extproto.Errorf(errRefused, "调度状态不可用，拒绝执行工单审批")
		}
		if !r.man.has(capLarkUserDepts) {
			return auditRefusal("dept-capability-missing", extproto.Errorf(errRefused, "当前飞书扩展版本不支持通讯录部门校验，已拒绝审批"))
		}
		h.sp.mu.Lock()
		policy, reason, err := h.sp.resolveApproveTicketTriggerLocked(who, re)
		if err != nil {
			h.sp.mu.Unlock()
			return auditRefusal(reason, err)
		}
		meta.triggerID = policy.ID
		meta.thread = policy.Thread
		if policy.LarkRequest != nil {
			meta.senderID = policy.LarkRequest.Sender
		}
		sender, allowedDepts, eligReason, ok := h.sp.isAIQDeptApprovalEligibleLocked(policy)
		if !ok {
			h.sp.mu.Unlock()
			return auditRefusal(eligReason, extproto.Errorf(errRefused, "仅允许已配置部门成员的 /aiq 请求执行工单审批（%s）", eligReason))
		}
		if _, delivOK := h.sp.larkDeliveryLockedWithSnapshot(policy, nil); !delivOK {
			h.sp.mu.Unlock()
			return auditRefusal("access-revoked", extproto.Errorf(errRefused, "原飞书请求的投递权限已失效，拒绝执行工单审批"))
		}
		h.sp.mu.Unlock()

		depts, lookupErr := h.lookupLarkUserDepartments(ctx, sender)
		if lookupErr != nil {
			return auditRefusal("lookup-error", extproto.Errorf(errRefused, "无法核实发起人的飞书通讯录部门归属，已按安全策略拒绝"))
		}
		matchedDept, matched := matchLarkApproveDept(depts, allowedDepts)
		if !matched {
			return auditRefusal("not-in-department", extproto.Errorf(errRefused, "发起人不在配置的放行部门内，拒绝执行工单审批"))
		}
		// Re-check policy under lock in case settings changed during RPC.
		h.sp.mu.Lock()
		curSender, curAllowed, curReason, curOK := h.sp.isAIQDeptApprovalEligibleLocked(policy)
		stillAllowed := curOK && curSender == sender && slices.Contains(curAllowed, matchedDept)
		h.sp.mu.Unlock()
		if !stillAllowed {
			if curReason == "" {
				curReason = "policy-changed"
			}
			return auditRefusal(curReason, extproto.Errorf(errRefused, "审批放行配置已变更，拒绝执行工单审批"))
		}
		meta.departmentID = matchedDept
	}

	// Pre-execution audit gate: fail closed BEFORE calling the approval API if
	// the audit record cannot be persisted.
	if h.sp == nil {
		return nil, extproto.Errorf(errRefused, "审计存储不可用，拒绝执行工单审批")
	}
	if err := h.sp.recordActivityLog(meta.buildLog(now, "pending", "info", "executing")); err != nil {
		log.Printf("record pre-exec lark ticket audit failed (aborting before RPC): %v", err)
		return nil, extproto.Errorf(errRefused, "审批审计日志无法写入，已按安全策略拒绝执行")
	}

	ref, err := newRef()
	if err != nil {
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, a.wait())
	defer cancel()
	started := time.Now()
	var out extproto.ActionResult
	callErr := r.call(callCtx, extproto.MActionsDo, extproto.ActionsDo{
		Contribution: m.Contributes.Connector.ID,
		Name:         larkActionApproveTicket,
		Args:         args,
		RequestID:    ref,
	}, &out)
	h.audit(larkxID, larkActionApproveTicket, time.Since(started), callErr)

	// Extract ONLY validated structured fields from adapter response.
	status := "approved"
	if callErr == nil && len(out.Items) > 0 {
		var item struct {
			Status       string `json:"status"`
			TicketSystem string `json:"ticket_system"`
			TicketID     string `json:"ticket_id"`
			ActionID     string `json:"action_id"`
			ApproverID   string `json:"approver_id"`
		}
		if json.Unmarshal(out.Items[0], &item) == nil {
			if s := safeStructuredID(item.Status); s == "already_approved" || s == "approved" {
				status = s
			}
			if ts := safeStructuredID(item.TicketSystem); ts != "" {
				meta.ticketSystem = ts
			}
			if tid := safeStructuredID(item.TicketID); tid != "" {
				meta.ticketID = tid
			}
			if aid := safeStructuredID(item.ActionID); aid != "" {
				meta.actionID = aid
			}
			if ap := safeStructuredID(item.ApproverID); ap != "" {
				meta.approverID = ap
			}
		}
	}

	finishTime := h.sp.now()
	if callErr != nil {
		outcome, severity, reason := classifyApproveTicketError(callErr)
		if logErr := h.sp.recordActivityLog(meta.buildLog(finishTime, outcome, severity, reason)); logErr != nil {
			log.Printf("record post-exec lark ticket error audit: %v", logErr)
		}
		return nil, callErr
	}

	if logErr := h.sp.recordActivityLog(meta.buildLog(finishTime, status, "ok", status)); logErr != nil {
		log.Printf("record post-exec lark ticket success audit failed: %v", logErr)
		return nil, fmt.Errorf("工单审批已执行（%s），但审计日志更新失败，请检查本地数据库", orStr(meta.ticketID, meta.messageID))
	}
	return &actionOut{ActionResult: out, Untrusted: a.Untrusted}, nil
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
	return "failed", "danger", "rpc-error"
}
