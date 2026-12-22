package duomu

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	capLarkUserDepts           = "lark_user_departments"
	capLarkTicketApprove       = "lark_ticket_approve"
	larkActionApproveTicket    = "approve_ticket"
	larkDeptCacheTTL           = 10 * time.Minute
	larkDeptClockSkewMax       = time.Minute
	larkDeptCacheMax           = 512
	larkDeptLookupWait         = 5 * time.Second
	otherApproveDeptMaxEntries = 64
)

var (
	larkDeptIDRe       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	larkSafeTicketIDRe = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)
)

func normalizeOtherApproveDepts(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		v := strings.TrimSpace(item)
		if v == "" {
			continue
		}
		if !larkDeptIDRe.MatchString(v) {
			return nil, errors.New("放行部门仅支持飞书部门 ID（字母、数字、下划线或连字符，最长 64 位）")
		}
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
		if len(out) > otherApproveDeptMaxEntries {
			return nil, fmt.Errorf("最多配置 %d 个放行部门", otherApproveDeptMaxEntries)
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func nonNilStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	return slices.Clone(in)
}

type larkDeptKey struct {
	runID      uint64
	sessionGen uint64
	account    string
	userID     string
}

type larkDeptEntry struct {
	depts     extproto.LarkUserDepartments
	expiresAt time.Time
}

type larkDeptCall struct {
	done  chan struct{}
	depts *extproto.LarkUserDepartments
	err   error
}

type larkDeptCache struct {
	mu       sync.Mutex
	nowFn    func() time.Time
	entries  map[larkDeptKey]larkDeptEntry
	order    []larkDeptKey
	inflight map[larkDeptKey]*larkDeptCall
}

func (c *larkDeptCache) now() time.Time {
	if c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now()
}

func (h *extHost) setDeptClock(fn func() time.Time) {
	h.deptCache.mu.Lock()
	h.deptCache.nowFn = fn
	h.deptCache.mu.Unlock()
}

func (h *extHost) invalidateLarkDeptCache() {
	if h == nil {
		return
	}
	c := &h.deptCache
	c.mu.Lock()
	clear(c.entries)
	c.order = nil
	c.mu.Unlock()
}

func (h *extHost) lookupLarkUserDepartments(ctx context.Context, userID string) (*extproto.LarkUserDepartments, error) {
	if h == nil || !larkInboxNumericID.MatchString(userID) {
		return nil, errors.New("invalid Feishu user id")
	}
	run := h.run(larkxID)
	if run == nil || !run.running() || !run.man.has(capLarkUserDepts) {
		return nil, errors.New("larkx department lookup unavailable")
	}
	run.mu.Lock()
	runID := run.runID
	sessionGen := run.sessionGen
	state := run.status.State
	account := run.status.AccountID
	run.mu.Unlock()
	if state != extproto.StateOK || account == "" {
		return nil, errors.New("larkx account not signed in")
	}

	key := larkDeptKey{runID: runID, sessionGen: sessionGen, account: account, userID: userID}
	c := &h.deptCache
	c.mu.Lock()
	now := c.now()
	if hit, ok := c.entries[key]; ok {
		if now.Before(hit.expiresAt) {
			cp := cloneLarkUserDepartments(hit.depts)
			c.mu.Unlock()
			return &cp, nil
		}
		delete(c.entries, key)
		c.order = slices.DeleteFunc(c.order, func(k larkDeptKey) bool { return k == key })
	}
	if call, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		select {
		case <-call.done:
			if call.err != nil || call.depts == nil {
				return nil, call.err
			}
			cp := cloneLarkUserDepartments(*call.depts)
			return &cp, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if c.inflight == nil {
		c.inflight = map[larkDeptKey]*larkDeptCall{}
	}
	call := &larkDeptCall{done: make(chan struct{})}
	c.inflight[key] = call
	c.mu.Unlock()

	callCtx, cancel := context.WithTimeout(ctx, larkDeptLookupWait)
	var res extproto.InboxLarkActionResult
	err := run.call(callCtx, extproto.MInboxLarkAction, extproto.InboxLarkActionRequest{
		Action: "get_user_departments",
		UserID: userID,
	}, &res)
	cancel()

	var result *extproto.LarkUserDepartments
	var expiresAt time.Time
	if err == nil {
		run.mu.Lock()
		curRunID := run.runID
		curGen := run.sessionGen
		curState := run.status.State
		curAccount := run.status.AccountID
		run.mu.Unlock()
		switch {
		case h.run(larkxID) != run || !run.running() || !run.man.has(capLarkUserDepts) ||
			curRunID != runID || curGen != sessionGen || curState != extproto.StateOK || curAccount != account:
			err = errors.New("larkx session changed during lookup")
		case res.Departments == nil:
			err = errors.New("empty department response")
		case res.Departments.UserID != "" && res.Departments.UserID != userID:
			err = errors.New("department user mismatch")
		case res.Departments.ObservedAt <= 0:
			err = errors.New("missing department observation timestamp")
		default:
			c.mu.Lock()
			checkNow := c.now()
			c.mu.Unlock()
			obs := time.Unix(res.Departments.ObservedAt, 0)
			if obs.After(checkNow.Add(larkDeptClockSkewMax)) {
				err = errors.New("invalid department observation timestamp")
			} else {
				if obs.After(checkNow) {
					obs = checkNow
				}
				expiresAt = obs.Add(larkDeptCacheTTL)
				if !checkNow.Before(expiresAt) {
					err = errors.New("stale department observation")
				} else {
					cp := cloneLarkUserDepartments(*res.Departments)
					cp.UserID = userID
					result = &cp
				}
			}
		}
	}

	c.mu.Lock()
	delete(c.inflight, key)
	if err == nil && result != nil {
		if c.entries == nil {
			c.entries = map[larkDeptKey]larkDeptEntry{}
		}
		c.entries[key] = larkDeptEntry{
			depts:     cloneLarkUserDepartments(*result),
			expiresAt: expiresAt,
		}
		c.order = slices.DeleteFunc(c.order, func(k larkDeptKey) bool { return k == key })
		c.order = append(c.order, key)
		for len(c.entries) > larkDeptCacheMax && len(c.order) > 0 {
			oldest := c.order[0]
			c.order = c.order[1:]
			delete(c.entries, oldest)
		}
	}
	call.depts, call.err = result, err
	close(call.done)
	c.mu.Unlock()

	if err != nil {
		return nil, err
	}
	cp := cloneLarkUserDepartments(*result)
	return &cp, nil
}

func cloneLarkUserDepartments(in extproto.LarkUserDepartments) extproto.LarkUserDepartments {
	return extproto.LarkUserDepartments{
		UserID:          in.UserID,
		DepartmentIDs:   slices.Clone(in.DepartmentIDs),
		DepartmentNames: slices.Clone(in.DepartmentNames),
		ObservedAt:      in.ObservedAt,
	}
}

// matchLarkApproveDept matches only Feishu department IDs across all ancestor
// paths; display names are never used for authorization so same-name nodes in
// different subtrees cannot spoof membership.
func matchLarkApproveDept(depts *extproto.LarkUserDepartments, allowed []string) (string, bool) {
	if depts == nil || len(allowed) == 0 {
		return "", false
	}
	for _, raw := range allowed {
		want := strings.TrimSpace(raw)
		if want == "" || !larkDeptIDRe.MatchString(want) {
			continue
		}
		if slices.Contains(depts.DepartmentIDs, want) {
			return want, true
		}
	}
	return "", false
}

type larkTicketApprovalDecision struct {
	triggerID string
	sender    string
	dept      string
	allowed   bool
	checked   bool
	reason    string
}

func (sp *Super) isAIQDeptApprovalEligibleLocked(policy *Trigger) (sender string, allowedDepts []string, reason string, ok bool) {
	if policy == nil || policy.Source != larkSource || policy.LarkRequest == nil {
		return "", nil, "not-lark-request", false
	}
	req := policy.LarkRequest
	if req.Actor != larkMember {
		return "", nil, "not-member", false
	}
	if !req.OtherTrigger {
		return "", nil, "not-other-trigger", false
	}
	if !strings.EqualFold(strings.TrimSpace(req.TriggerWord), defaultOtherTrigger) {
		return "", nil, "not-aiq-trigger", false
	}
	_, otherWord := sp.st.Settings.triggerWords()
	if !sp.st.Settings.ExtOtherTriggerEnabled || !strings.EqualFold(otherWord, defaultOtherTrigger) {
		return "", nil, "aiq-disabled", false
	}
	allowedDepts = slices.Clone(sp.st.Settings.ExtOtherApproveDepts)
	if len(allowedDepts) == 0 {
		return "", nil, "no-approve-depts", false
	}
	if req.Sender == "" {
		return "", nil, "empty-sender", false
	}
	return req.Sender, allowedDepts, "", true
}

func (sp *Super) resolveLarkTicketApproval(ctx context.Context, first *Trigger) larkTicketApprovalDecision {
	if sp == nil || first == nil || sp.s == nil || sp.s.ext == nil {
		return larkTicketApprovalDecision{}
	}
	sp.mu.Lock()
	policy, err := sp.draftPolicyTriggerLocked(first)
	if err != nil || policy == nil || policy.Source != larkSource {
		sp.mu.Unlock()
		return larkTicketApprovalDecision{}
	}
	sender, allowedDepts, reason, ok := sp.isAIQDeptApprovalEligibleLocked(policy)
	triggerID := policy.ID
	sp.mu.Unlock()
	if !ok {
		if reason == "empty-sender" {
			return larkTicketApprovalDecision{triggerID: triggerID, checked: true, reason: reason}
		}
		return larkTicketApprovalDecision{}
	}

	depts, err := sp.s.ext.lookupLarkUserDepartments(ctx, sender)
	if err != nil {
		return larkTicketApprovalDecision{triggerID: triggerID, sender: sender, checked: true, reason: "lookup-error"}
	}
	matched, ok := matchLarkApproveDept(depts, allowedDepts)
	if !ok {
		return larkTicketApprovalDecision{triggerID: triggerID, sender: sender, checked: true, reason: "not-in-department"}
	}
	return larkTicketApprovalDecision{
		triggerID: triggerID,
		sender:    sender,
		dept:      matched,
		allowed:   true,
		checked:   true,
		reason:    "dept-matched",
	}
}

func (sp *Super) applyLarkTicketApprovalLocked(policy *Trigger, d *larkDelivery, approval larkTicketApprovalDecision) (string, bool) {
	if !approval.allowed || policy == nil || policy.ID != approval.triggerID || policy.Source != larkSource {
		return approval.reason, false
	}
	sender, allowedDepts, reason, ok := sp.isAIQDeptApprovalEligibleLocked(policy)
	if !ok || sender != approval.sender {
		if reason == "" {
			reason = "policy-changed"
		}
		return reason, false
	}
	if !slices.Contains(allowedDepts, approval.dept) {
		return "dept-removed", false
	}
	// Department ticket approval always runs in restricted mode, even in chats
	// or docs that otherwise carry a general AllowDangerous grant.
	d.mode = larkRestricted
	d.grant = 0
	d.ticketApproval = true
	d.ticketApprovalDept = approval.dept
	return approval.reason, true
}

// larkTicketAuthAuditLog records the delivery-time authorization decision using
// only trusted structured identifiers (no raw prompt text or scraped URLs).
func larkTicketAuthAuditLog(t *Trigger, sender, dept string, now time.Time) *ActivityLogInput {
	if t == nil {
		return nil
	}
	return &ActivityLogInput{
		At:       now,
		Category: "auto",
		Kind:     "lark-aiq-ticket-auth",
		Severity: "info",
		Machine:  "hub",
		Session:  t.Thread,
		Summary:  fmt.Sprintf("授权同部门成员 %s 通过 /aiq 使用工单审批入口（%s）", sender, dept),
		Surfaced: "仅留痕（已授权本次同部门 /aiq 审批入口）",
		RefID:    "lark-aiq-auth:" + t.ID,
		Detail: map[string]string{
			"event":         "authorized",
			"trigger":       t.ID,
			"sender_id":     sender,
			"department_id": dept,
			"thread":        t.Thread,
			"trigger_word":  defaultOtherTrigger,
			"at":            now.UTC().Format(time.RFC3339),
		},
	}
}
