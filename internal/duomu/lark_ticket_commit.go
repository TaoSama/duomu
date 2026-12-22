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
	"sync"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

type ticketApprovalAttempt struct {
	ctx                         context.Context
	binding                     larkRunBinding
	caller                      approveTicketCaller
	re, triggerID, sender, dept string
	target                      larkTicketTarget
	deptExpires                 time.Time

	mu               sync.Mutex
	key              string
	submit, finished bool
}

type ticketApprovalAuthorization struct {
	AttemptID  string `json:"attempt_id"`
	Key        string `json:"business_key"`
	InstanceID string `json:"instance_id"`
	TaskID     string `json:"task_id"`
	Submit     bool   `json:"submit"`
}

func ticketApprovalKey(account, instance, task string) string {
	sum := sha256.Sum256([]byte(account + "|" + larkTicketSystemFeishu + "|" + instance + "|" + task + "|APPROVE"))
	return hex.EncodeToString(sum[:16])
}

// This check runs after all blocking write reservations. The positive decision
// is the send authorization point. Turn, settings and connector revocations
// that committed before it win. An already-authorized upstream request may
// finish after revocation, so its outcome must still be recorded.
func (h *extHost) checkTicketApproval(a *ticketApprovalAttempt) (string, error) {
	sp := h.sp
	sp.mu.Lock()
	defer sp.mu.Unlock()
	policy, reason, err := sp.resolveApproveTicketTriggerLocked(a.caller, a.re)
	if err != nil {
		return reason, err
	}
	sender, allowed, _, eligible := sp.isAIQDeptApprovalEligibleLocked(policy)
	_, deliverable := sp.larkDeliveryLockedWithSnapshot(policy, nil)
	if sp.ticketApprovalGrants[a.caller.who].binding != a.binding ||
		!eligible || !deliverable || sender != a.sender || policy.ID != a.triggerID ||
		!slices.Contains(allowed, a.dept) || *policy.LarkRequest.TicketTarget != a.target {
		return "access-revoked", extproto.Errorf(errRefused, "审批回合或部门权限已变更")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	set := h.settingLocked(larkxID)
	b := a.binding
	if !set.Enabled || set.NoWrites || set.BindingEpoch != b.bindingEpoch || h.runs[larkxID] != b.run {
		return "connector-changed", extproto.Errorf(errRefused, "飞书连接或写入权限已变更")
	}
	b.run.mu.Lock()
	defer b.run.mu.Unlock()
	if b.run.proc.State != extRunning || b.run.runID != b.runID || b.run.peer != b.peer ||
		b.run.sessionGen != b.sessionGen || b.run.status.State != extproto.StateOK ||
		b.run.status.AccountID != b.accountID || !b.run.status.TicketApprovalReady {
		return "session-changed", extproto.Errorf(errRefused, "飞书登录状态已变更")
	}
	if !sp.now().Before(a.deptExpires) {
		return "dept-observation-expired", extproto.Errorf(errRefused, "飞书部门校验已过期")
	}
	if err := a.ctx.Err(); err != nil {
		return "request-ended", extproto.Errorf(errRefused, "审批请求已结束")
	}
	return "", nil
}

func (h *extHost) authorizeTicketApproval(ctx context.Context, r *extRun, raw json.RawMessage) error {
	var in ticketApprovalAuthorization
	if err := json.Unmarshal(raw, &in); err != nil {
		return extproto.Errorf(extproto.ErrInvalidParams, "invalid ticket authorization")
	}
	value, ok := h.ticketAttempts.Load(in.AttemptID)
	if !ok {
		return extproto.Errorf(errRefused, "审批请求已结束")
	}
	a := value.(*ticketApprovalAttempt)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.binding.run != r || a.finished || a.key != "" || a.ctx.Err() != nil || ctx.Err() != nil {
		return extproto.Errorf(errRefused, "审批请求已失效或已有处理结果")
	}
	if !larkSafeTicketIDRe.MatchString(in.InstanceID) || !larkSafeTicketIDRe.MatchString(in.TaskID) ||
		(a.target.InstanceID != "" && a.target.InstanceID != in.InstanceID) ||
		(a.target.TaskID != "" && a.target.TaskID != in.TaskID) ||
		in.Key != ticketApprovalKey(a.binding.accountID, in.InstanceID, in.TaskID) {
		return extproto.Errorf(errRefused, "审批系统核验目标与原事件不一致")
	}
	if err := h.sp.reserveTicketApproval(a.ctx, a.triggerID, a.binding.accountID, in); err != nil {
		var protocolErr *extproto.Error
		if errors.As(err, &protocolErr) {
			return protocolErr
		}
		log.Printf("reserve lark ticket approval: %v", err)
		return extproto.Errorf(errRefused, "审批状态无法持久化，已拒绝执行")
	}
	if _, err := h.checkTicketApproval(a); err != nil {
		if in.Submit {
			if _, releaseErr := h.sp.db.Exec(
				`DELETE FROM lark_ticket_attempts WHERE business_key=? AND attempt_id=? AND state='in_flight'`,
				in.Key, in.AttemptID); releaseErr != nil {
				log.Printf("release unsubmitted lark ticket approval: %v", releaseErr)
			}
		}
		return err
	}
	a.key, a.submit = in.Key, in.Submit
	return nil
}

func (sp *Super) reserveTicketApproval(ctx context.Context, event, account string, in ticketApprovalAuthorization) error {
	var duplicate bool
	err := sp.ticketApprovalTransaction(ctx, func(tx *sql.Tx) error {
		// The first statement takes the SQLite write reservation before any
		// read, even when another process uses a separate DB connection.
		_, err := tx.ExecContext(ctx, `
			INSERT INTO lark_ticket_event_bindings(trigger_id, business_key) VALUES(?,?)
			ON CONFLICT(trigger_id) DO NOTHING`, event, in.Key)
		if err != nil {
			return err
		}
		var bound string
		if err := tx.QueryRowContext(ctx, `SELECT business_key FROM lark_ticket_event_bindings WHERE trigger_id=?`, event).Scan(&bound); err != nil {
			return err
		}
		if bound != in.Key {
			return extproto.Errorf(errRefused, "单次 /aiq 请求只绑定一个审批任务")
		}
		if !in.Submit {
			return nil
		}
		legacy, err := legacyTicketApprovalAttempt(ctx, tx, event, account, in)
		if err != nil || legacy {
			duplicate = legacy
			return err
		}
		insert, err := tx.ExecContext(ctx, `
			INSERT INTO lark_ticket_attempts(business_key,attempt_id,state,observed_at) VALUES(?,?,'in_flight',?)
			ON CONFLICT(business_key) DO NOTHING`, in.Key, in.AttemptID, sp.now().Unix())
		if err != nil {
			return err
		}
		n, err := insert.RowsAffected()
		if err != nil {
			return err
		}
		duplicate = n != 1
		return nil
	})
	if err == nil && duplicate {
		return extproto.Errorf(extproto.ErrUncertain, "该任务已有审批记录，请在飞书核实，系统不会重复提交")
	}
	return err
}

// Earlier builds did not reliably distinguish card-level and task-level
// attempts. Preserve their write barrier until an authoritative readback.
func legacyTicketApprovalAttempt(ctx context.Context, tx *sql.Tx, event, account string, in ticketApprovalAuthorization) (bool, error) {
	var present bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM sqlite_master WHERE type='table' AND name='lark_ticket_approvals'
	)`).Scan(&present); err != nil || !present {
		return false, err
	}
	var found bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM lark_ticket_approvals
		WHERE (trigger_id=? OR (account_id=? AND (instance_id='' OR (instance_id=? AND (task_id='' OR task_id=?)))))
		AND state IN ('in_flight','uncertain','approved','failed')
	)`, event, account, in.InstanceID, in.TaskID).Scan(&found)
	return found, err
}

func (sp *Super) ticketApprovalTransaction(ctx context.Context, write func(*sql.Tx) error) (err error) {
	if sp.db == nil {
		return errors.New("approval store unavailable")
	}
	conn, err := sp.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			err = errors.Join(err, closeErr)
		}
	}()
	// Hub normally trades power-loss durability for throughput. Approval
	// reservations must survive before a possibly remote process may submit.
	if _, err := conn.ExecContext(ctx, "PRAGMA synchronous=FULL"); err != nil {
		return err
	}
	defer func() {
		if _, resetErr := conn.ExecContext(context.Background(), "PRAGMA synchronous=NORMAL"); resetErr != nil {
			err = errors.Join(err, resetErr)
		}
	}()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if rollback := tx.Rollback(); rollback != nil && !errors.Is(rollback, sql.ErrTxDone) {
			err = errors.Join(err, rollback)
		}
	}()
	if err = write(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (h *extHost) finishTicketApproval(a *ticketApprovalAttempt, meta ticketApproveAuditMeta, action *ExtAction, out extproto.ActionResult, callErr error) (*actionOut, error) {
	a.mu.Lock()
	a.finished = true
	key, submitted := a.key, a.submit
	a.mu.Unlock()

	sp := h.sp
	now := sp.now()
	outcome, severity, reason := "uncertain", "danger", "uncertain-receipt"
	var receipt *verifiedTicketReceipt
	if callErr != nil {
		outcome, severity, reason = classifyApproveTicketError(callErr)
	} else {
		receipt, reason = parseVerifiedTicketReceipt(out.Items, a.binding.approverID, &a.target, "", "")
		if receipt != nil && (key == "" || key != ticketApprovalKey(a.binding.accountID, receipt.InstanceID, receipt.TaskID) ||
			(!submitted && receipt.Status != "already_approved")) {
			receipt, reason = nil, "receipt-authorization-mismatch"
		}
		if receipt == nil {
			callErr = extproto.Errorf(extproto.ErrUncertain, "审批回执无法核实（%s），请到飞书核实", reason)
		} else {
			outcome, severity, reason = receipt.Status, "ok", receipt.Status
			meta.instanceID, meta.taskID, meta.executedAt = receipt.InstanceID, receipt.TaskID, receipt.ExecutedAt
		}
	}
	if submitted && receipt == nil && outcome == "failed" {
		outcome, severity = "uncertain", "danger"
	}
	if receipt == nil {
		switch outcome {
		case "refused":
			callErr = extproto.Errorf(errRefused, "飞书工单审批已拒绝（%s）", reason)
		case "uncertain":
			callErr = extproto.Errorf(extproto.ErrUncertain, "审批结果无法核实（%s），请到飞书核实", reason)
		default:
			callErr = extproto.Errorf(extproto.ErrInternal, "飞书工单审批失败（%s）", reason)
		}
	}
	audit := meta.buildLog(now, outcome, severity, reason)
	if err := sp.recordTicketApprovalOutcome(key, meta.execID, submitted, receipt, audit, outcome); err != nil {
		log.Printf("record lark ticket approval outcome: %v", err)
		return nil, extproto.Errorf(extproto.ErrUncertain, "审批状态或审计写入失败，请到飞书核实")
	}
	if callErr != nil {
		return nil, callErr
	}
	item, err := json.Marshal(receipt)
	if err != nil {
		return nil, err
	}
	text := fmt.Sprintf("已审批通过审批单 %s（任务 %s）", receipt.InstanceID, receipt.TaskID)
	if receipt.Status == "already_approved" {
		text = fmt.Sprintf("审批单 %s（任务 %s）此前已审批通过（无需重复操作）", receipt.InstanceID, receipt.TaskID)
	}
	return &actionOut{ActionResult: extproto.ActionResult{Text: text, Items: []json.RawMessage{item}}, Untrusted: action.Untrusted}, nil
}

func (sp *Super) recordTicketApprovalOutcome(key, attempt string, submitted bool, receipt *verifiedTicketReceipt, audit ActivityLogInput, outcome string) error {
	if key == "" {
		return sp.recordActivityLog(audit)
	}
	detail, err := json.Marshal(audit.Detail)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = sp.ticketApprovalTransaction(ctx, func(tx *sql.Tx) error {
		switch {
		case receipt != nil:
			// An authoritative APPROVED readback can promote an older attempt.
			// It cannot erase an already known business timestamp.
			_, err = tx.ExecContext(ctx, `
				INSERT INTO lark_ticket_attempts(business_key,attempt_id,state,executed_at,observed_at)
				VALUES(?,?,'approved',?,?)
				ON CONFLICT(business_key) DO UPDATE SET state='approved',
					executed_at=COALESCE(NULLIF(lark_ticket_attempts.executed_at,''), excluded.executed_at),
					observed_at=excluded.observed_at`, key, attempt, receipt.ExecutedAt, audit.At.Unix())
		case submitted:
			_, err = tx.ExecContext(ctx, `
				UPDATE lark_ticket_attempts SET state=?,observed_at=?
				WHERE business_key=? AND attempt_id=? AND state='in_flight'`, outcome, audit.At.Unix(), key, attempt)
		}
		if err != nil {
			return err
		}
		return sp.insertActivityLogTx(ctx, tx, "al_"+uuid4(), audit, detail)
	})
	if err == nil {
		sp.activityLogChanged()
	}
	return err
}
