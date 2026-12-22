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
	"unicode"
	"unicode/utf8"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	larkDeptCacheTTL           = 10 * time.Minute
	larkDeptCacheMax           = 512
	larkDeptLookupWait         = 5 * time.Second
	otherApproveDeptMaxEntries = 64
	otherApproveDeptMaxRunes   = 128
)

var (
	ticketURLRe = regexp.MustCompile(`https?://[^\s<>()"'，。！？；：、】）]+`)
	ticketNumRe = regexp.MustCompile(`\b[0-9]{6,24}\b`)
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
		if utf8.RuneCountInString(v) > otherApproveDeptMaxRunes {
			return nil, fmt.Errorf("部门 ID 或名称最长 %d 个字", otherApproveDeptMaxRunes)
		}
		if strings.IndexFunc(v, func(r rune) bool {
			return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)
		}) >= 0 {
			return nil, errors.New("部门 ID 或名称不能包含控制字符或换行")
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
	account string
	userID  string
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

func (h *extHost) lookupLarkUserDepartments(ctx context.Context, userID string) (*extproto.LarkUserDepartments, error) {
	if h == nil || !larkInboxNumericID.MatchString(userID) {
		return nil, errors.New("invalid Feishu user id")
	}
	run := h.run(larkxID)
	if run == nil || !run.running() || !run.man.has(capLarkInbox) {
		return nil, errors.New("larkx connector unavailable")
	}
	run.mu.Lock()
	account := run.status.AccountID
	run.mu.Unlock()
	if account == "" {
		return nil, errors.New("larkx account not signed in")
	}

	key := larkDeptKey{account: account, userID: userID}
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
	if err == nil {
		if h.run(larkxID) != run || h.larkAccountID() != account {
			err = errors.New("larkx session changed during lookup")
		} else if res.Departments == nil {
			err = errors.New("empty department response")
		} else if res.Departments.UserID != "" && res.Departments.UserID != userID {
			err = errors.New("department user mismatch")
		} else {
			cp := cloneLarkUserDepartments(*res.Departments)
			cp.UserID = userID
			result = &cp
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
			expiresAt: c.now().Add(larkDeptCacheTTL),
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
	}
}

func matchLarkApproveDept(depts *extproto.LarkUserDepartments, allowed []string) (string, bool) {
	if depts == nil || len(allowed) == 0 {
		return "", false
	}
	for _, raw := range allowed {
		want := strings.TrimSpace(raw)
		if want == "" {
			continue
		}
		if slices.Contains(depts.DepartmentIDs, want) || slices.Contains(depts.DepartmentNames, want) {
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
	req := policy.LarkRequest
	_, otherWord := sp.st.Settings.triggerWords()
	otherWake := req != nil && req.OtherTrigger && sp.st.Settings.ExtOtherTriggerEnabled && otherWord != ""
	allowedDepts := slices.Clone(sp.st.Settings.ExtOtherApproveDepts)
	if !otherWake || req.Actor != larkMember || len(allowedDepts) == 0 {
		sp.mu.Unlock()
		return larkTicketApprovalDecision{}
	}
	triggerID := policy.ID
	sender := req.Sender
	sp.mu.Unlock()

	if sender == "" {
		return larkTicketApprovalDecision{triggerID: triggerID, checked: true, reason: "empty-sender"}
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
	req := policy.LarkRequest
	_, otherWord := sp.st.Settings.triggerWords()
	if req == nil || req.Actor != larkMember || req.Sender == "" || req.Sender != approval.sender ||
		!req.OtherTrigger || !sp.st.Settings.ExtOtherTriggerEnabled || otherWord == "" {
		return "policy-changed", false
	}
	if !slices.Contains(sp.st.Settings.ExtOtherApproveDepts, approval.dept) {
		return "dept-removed", false
	}
	d.ticketApproval = true
	d.ticketApprovalDept = approval.dept
	return approval.reason, true
}

func extractTicketRefs(texts ...string) []string {
	var out []string
	add := func(s string) {
		s = strings.TrimRight(strings.TrimSpace(s), ".,;!?)]}，。；！？】）")
		if s == "" || slices.Contains(out, s) {
			return
		}
		if len(out) < 5 {
			out = append(out, s)
		}
	}
	for _, text := range texts {
		for _, u := range ticketURLRe.FindAllString(text, 5) {
			add(u)
		}
		// Only record standalone numeric ticket IDs when not already part of a URL.
		withoutURLs := ticketURLRe.ReplaceAllString(text, " ")
		for _, num := range ticketNumRe.FindAllString(withoutURLs, 5) {
			add(num)
		}
	}
	return out
}

func larkTicketApprovalAuditLog(t *Trigger, sender, dept string, now time.Time) *ActivityLogInput {
	if t == nil {
		return nil
	}
	who := strings.TrimSpace(t.From)
	if who == "" {
		who = sender
	}
	reqText := strings.TrimSpace(t.LarkText)
	refSource := reqText
	if reqText == "" {
		reqText = strings.TrimSpace(t.Text)
		refSource = reqText
	}
	refs := extractTicketRefs(refSource)
	detail := map[string]string{
		"trigger":     t.ID,
		"sender_id":   sender,
		"sender_name": who,
		"department":  dept,
		"thread":      t.Thread,
		"request":     clip(oneLine(reqText), 240),
		"at":          now.UTC().Format(time.RFC3339),
	}
	if len(refs) > 0 {
		detail["ticket_refs"] = strings.Join(refs, ", ")
	}
	return &ActivityLogInput{
		At:       now,
		Category: "auto",
		Kind:     "lark-aiq-ticket-approve",
		Severity: "ok",
		Machine:  "hub",
		Session:  t.Thread,
		Summary:  fmt.Sprintf("放行同部门 %s 的待办工单审批请求（%s）", who, dept),
		Surfaced: "仅留痕（已授权本次同部门审批）",
		RefID:    "lark-aiq-approve:" + t.ID,
		Detail:   detail,
	}
}
