package duomu

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"time"
)

const kbRecoveryAuditKey = "kb_recovery_last"

var errKBRecoveryActive = errors.New("知识库接管尚未结束，暂不能迁移或重试失败任务")
var errKBAdoptConflict = errors.New("知识库归属或恢复进度已变化，请重新核对")

// Stored in the placement itself so snapshot replacement never separates a
// recovered owner from its input watermark and model allowance.
type kbRecoveryState struct {
	ID           string             `json:"id"`
	Before       *kbPlacementRecord `json:"before"`
	Inspection   kbOwnerInspection  `json:"inspection"`
	Started      bool               `json:"started"`
	Through      int64              `json:"through"`
	End          int64              `json:"end"`
	Limit        int                `json:"limit"`
	Extended     bool               `json:"extended,omitempty"`
	GapBaseline  int64              `json:"gap_baseline"`
	AcceptedGaps bool               `json:"accepted_gaps,omitempty"`
	Releasing    bool               `json:"releasing,omitempty"`
}

type kbRecoveryRequest struct {
	Action       string `json:"action"`
	Machine      string `json:"machine"`
	Epoch        uint64 `json:"epoch"`
	End          int64  `json:"end"`
	Gaps         int64  `json:"gaps"`
	Confirmation string `json:"confirmation"`
	Revision     string `json:"revision"`
	Through      int64  `json:"through"`
	Limit        int    `json:"limit"`
}

type kbRecoveryReport struct {
	Placement kbPlacementRecord `json:"placement"`
	Revision  string            `json:"revision"`
	Owner     *kbRecoveryBudget `json:"owner,omitempty"`
	Remaining int64             `json:"remaining"`
	InBatch   int64             `json:"in_batch"`
	Gaps      int64             `json:"gaps"`
	Queued    int64             `json:"queued"`
}

func (s *Server) recoverKBPlacement(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if master, _ := s.identity(r); !master {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "仅主管理令牌可接管知识库"})
		return
	}
	var in kbRecoveryRequest
	if !decode(w, r, &in) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), kbOwnerStartupTimeout)
	defer cancel()
	result, err := s.kbPlacement.recoverOwnership(ctx, in)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (p *kbPlacement) recoverOwnership(ctx context.Context, in kbRecoveryRequest) (any, error) {
	if err := p.lockReady(ctx); err != nil {
		return nil, err
	}
	defer p.mu.Unlock()
	if p.host.ha != nil && !p.host.ha.AcceptsBusinessWrites() {
		return nil, errKBAdoptConflict
	}
	db := p.host.sup.db
	revision, err := kbKVString(db, kbRecoveryAuditKey)
	if err != nil {
		return nil, err
	}
	raw, err := kbKVString(db, kbPlacementKey)
	if err != nil {
		return nil, err
	}
	var persisted kbPlacementRecord
	if json.Unmarshal([]byte(raw), &persisted) != nil || !reflect.DeepEqual(persisted, p.record) {
		return nil, errKBAdoptConflict
	}
	if in.Action == "resume-processing" {
		return p.resumeProcessing(ctx)
	}
	state := p.record.Recovery
	report := kbRecoveryReport{Placement: p.record, Revision: revision, Owner: p.view.Load().Owner.Recovery}
	if err := p.countRecovery(ctx, &report); err != nil {
		return nil, err
	}
	if in.Action == "verify" && state != nil {
		var check kbOwnerInspection
		if err := p.nodeControl(ctx, p.record.Machine, "inspect", p.record.Epoch, nil, &check); err != nil {
			return nil, errors.New("运行库校验未通过，请停止恢复")
		}
		return map[string]any{"inspection": check, "quick_check": "ok", "status": report}, nil
	}
	if in.Action == "status" {
		return report, nil
	}
	next := p.record
	switch in.Action {
	case "preview", "adopt":
		if state != nil {
			return nil, errKBRecoveryActive
		}
		plan, err := p.planRecovery(ctx, in, report.Gaps)
		if err != nil {
			return nil, err
		}
		// Bind the preview to this process, exact old placement, approved range,
		// observed target counts and last audit. Recheck the target before commit.
		proof := hmac.New(sha256.New, []byte(p.sourceSecret))
		if err := json.NewEncoder(proof).Encode([]any{raw, revision, in.Machine, in.Epoch, plan}); err != nil {
			return nil, err
		}
		confirmation := hex.EncodeToString(proof.Sum(nil))
		if in.Action == "preview" {
			return map[string]any{"current": p.record, "machine": in.Machine, "epoch": in.Epoch, "inspection": plan.Inspection, "quick_check": "ok", "end": in.End, "confirmation": confirmation, "effect": "仅改归属并暂停投递，不复制或删除运行库；启动前可撤回"}, nil
		}
		if !hmac.Equal([]byte(confirmation), []byte(in.Confirmation)) {
			return nil, errKBAdoptConflict
		}
		plan.ID = randomToken()
		next = kbPlacementRecord{Machine: in.Machine, Epoch: in.Epoch, Stage: kbPlacementReady, Recovery: plan}
	default:
		if state == nil || revision == "" || in.Revision != revision {
			return nil, errKBAdoptConflict
		}
		next, err = p.recoveryTransition(ctx, in, report)
		if err != nil {
			return nil, err
		}
	}
	id, err := p.commitRecovery(ctx, in.Action, raw, revision, next)
	if err != nil {
		return nil, err
	}
	p.record = next
	// Only a committed start has re-inspected this exact owner and matched
	// it against the approved non-empty catalog. A restart checks it again.
	if in.Action == "start" {
		p.verifyHAOwner = false
	}
	p.publish(kbStatusStarting, kbOwnerView{})
	p.poke()
	return map[string]any{"placement": next, "revision": id}, nil
}

func (p *kbPlacement) countRecovery(ctx context.Context, out *kbRecoveryReport) error {
	var through, end int64
	if state := p.record.Recovery; state != nil {
		through, end = state.Through, state.End
	}
	return p.host.sup.db.QueryRowContext(ctx, `SELECT count(*),count(CASE WHEN seq<=? THEN 1 END),count(CASE WHEN seq<=? THEN 1 END),
 COALESCE((SELECT v FROM kv WHERE k=?),0) FROM kb_source_delivery`, through, end, kbIngressGapKey).Scan(&out.Queued, &out.InBatch, &out.Remaining, &out.Gaps)
}

func (p *kbPlacement) planRecovery(ctx context.Context, in kbRecoveryRequest, gaps int64) (*kbRecoveryState, error) {
	old := p.record
	if old.Stage != kbPlacementReady || old.Machine != "" || old.Previous != nil || old.Target != nil || len(old.PendingClean) > 0 || in.Machine == "" || in.Epoch <= old.Epoch {
		return nil, errors.New("仅允许从缺失的本机运行库接管更高代次的远端库")
	}
	// Never displace an existing source, even one with an unreadable marker.
	for _, path := range []string{p.local.livePath(), p.local.stagePath(), p.local.stageIntentPath()} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("本机仍有运行库或迁移痕迹，停止接管")
		}
	}
	if p.view.Load().hasSourceLease() {
		return nil, errors.New("原运行库租约仍有效")
	}
	var check kbOwnerInspection
	if err := p.nodeControl(ctx, in.Machine, "inspect", in.Epoch, nil, &check); err != nil {
		return nil, errors.New("目标离线或未通过归属、代次及完整性检查")
	}
	if check.Epoch != in.Epoch || check.Objects <= 0 || check.Leased || check.Cursor < 0 {
		return nil, errors.New("目标代次冲突、仍有租约或运行库为空")
	}
	if check.Pending != 0 {
		return nil, errors.New("目标仍有未完成任务，不能与恢复批次混合")
	}
	if in.End < check.Cursor {
		return nil, errors.New("批准的末序号不能低于目标已接收的游标")
	}
	if err := p.checkRecoveryExpiry(ctx, in.End); err != nil {
		return nil, err
	}
	var n, oldRows int64
	if err := p.host.sup.db.QueryRowContext(ctx, "SELECT count(*),count(CASE WHEN seq<=? THEN 1 END) FROM kb_source_delivery WHERE seq<=?", check.Cursor, in.End).Scan(&n, &oldRows); err != nil {
		return nil, err
	}
	if oldRows != 0 || n != in.End-check.Cursor {
		return nil, errors.New("积压与目标游标不连续，停止接管")
	}
	return &kbRecoveryState{Before: &old, GapBaseline: gaps, Inspection: check, Through: check.Cursor, End: in.End}, nil
}

// Retention still applies after approval. Before start the operator can
// roll back; later gaps require an explicit, audited acknowledgement.
func (p *kbPlacement) checkRecoveryExpiry(ctx context.Context, end int64) error {
	var expired bool
	if err := p.host.sup.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM kb_source_delivery WHERE seq<=? AND expires_at<=?)", end, time.Now().Unix()).Scan(&expired); err != nil {
		return err
	}
	if expired {
		if state := p.record.Recovery; state != nil && state.Started {
			return errors.New("批准范围包含已过期内容，请等待清理并核对来源缺口，禁止撤回或重设额度")
		}
		return errors.New("批准范围包含已过期内容，请核对来源缺口后重新预检")
	}
	return nil
}

func (p *kbPlacement) recoveryTransition(ctx context.Context, in kbRecoveryRequest, r kbRecoveryReport) (kbPlacementRecord, error) {
	next := p.record
	state := *next.Recovery
	next.Recovery = &state
	switch in.Action {
	case "rollback":
		if state.Started || state.Before == nil {
			return next, errors.New("启动后不得回退到旧库，请保留新增数据并核对")
		}
		return *state.Before, nil
	case "start":
		if state.Started {
			return next, errKBAdoptConflict
		}
		var fresh kbOwnerInspection
		if err := p.nodeControl(ctx, next.Machine, "inspect", next.Epoch, nil, &fresh); err != nil || fresh != state.Inspection {
			return next, errors.New("目标库已变化，请撤回后重新预检")
		}
		if err := p.checkRecoveryExpiry(ctx, state.End); err != nil {
			return next, err
		}
		if r.Gaps != state.GapBaseline || r.Remaining != state.End-state.Through {
			return next, errKBAdoptConflict
		}
		state.Started = true
	case "confirm-gaps":
		if !state.Started || state.Releasing || in.Confirmation != "acknowledge-source-gaps" || in.Gaps != r.Gaps || r.Gaps <= state.GapBaseline {
			return next, errKBAdoptConflict
		}
		state.GapBaseline = r.Gaps
		state.AcceptedGaps = true
	case "advance":
		if err := p.checkRecoveryExpiry(ctx, state.End); err != nil {
			return next, err
		}
		if r.Gaps != state.GapBaseline {
			return next, errors.New("来源缺口已变化，请先核对并确认缺口计数")
		}
		if !state.Started || state.Releasing || r.Owner == nil || r.Owner.ID != state.ID || r.Owner.Release || r.Owner.Limit != state.Limit {
			return next, errKBAdoptConflict
		}
		if in.Limit > kbRecoveryDefaultCeiling && in.Limit > state.Limit && in.Confirmation != "raise-recovery-limit" {
			return next, errors.New("提高恢复调用上限需要明确确认累计额度")
		}
		if in.Through < state.Through || in.Through > state.End || in.Limit < state.Limit {
			return next, errors.New("不得降低已批准的进度或超过恢复范围和模型调用上限")
		}
		if r.InBatch != 0 && in.Through != state.Through || (in.Through == state.Through && in.Limit == state.Limit) {
			return next, errKBAdoptConflict
		}
		if in.Through > state.Through && !state.AcceptedGaps && r.Remaining != state.End-state.Through {
			return next, errors.New("积压序列已变化，请核对来源")
		}
		if in.Through > state.Through && in.Limit > 0 && r.Owner.Used >= in.Limit {
			return next, errors.New("积压序列已变化或模型额度已用尽，请核对")
		}
		state.Through, state.Limit = in.Through, in.Limit
		state.Extended = state.Limit > kbRecoveryDefaultCeiling
	case "release":
		// A durable source ACK is independent of model completion. Pending
		// work stays in the same catalog and resumes after the owner handshake.
		resumePending := in.Confirmation == "resume-with-pending"
		if !resumePending && in.Confirmation != "resume-normal-processing" && in.Confirmation != "resume-after-source-gaps" {
			return next, errKBAdoptConflict
		}
		if !state.Started || state.Releasing || state.Through != state.End || r.Remaining != 0 ||
			r.Owner == nil || r.Owner.ID != state.ID || r.Owner.Release || r.Owner.Limit != state.Limit {
			return next, errKBAdoptConflict
		}
		var final kbOwnerInspection
		if err := p.nodeControl(ctx, next.Machine, "inspect", next.Epoch, nil, &final); err != nil || final.Epoch != next.Epoch || final.Cursor > state.End || final.Objects <= 0 || !final.Leased {
			return next, errors.New("请核对运行库归属、租约和已接收范围")
		}
		if final.Pending != 0 && !resumePending {
			return next, errors.New("运行库仍有待办，请明确确认转为正常处理")
		}
		if r.Gaps != state.GapBaseline || (final.Cursor != state.End || state.AcceptedGaps) && in.Confirmation != "resume-after-source-gaps" {
			return next, errors.New("来源出现缺口，请核对缺口计数和实际游标再解除")
		}
		if final.Cursor < state.End {
			state.AcceptedGaps = true
		}
		state.Releasing = true
	case "finish":
		if !state.Releasing || r.Owner == nil || r.Owner.ID != state.ID || r.Owner.Limit != state.Limit || !r.Owner.Release {
			return next, errKBAdoptConflict
		}
		next.Recovery = nil
	default:
		return next, errors.New("未知接管操作")
	}
	return next, nil
}

// Persist the pointer, rollback metadata and append-only audit together.
// The HA commit hook also fences a lease lost during remote validation.
func (p *kbPlacement) commitRecovery(ctx context.Context, action, raw, revision string, next kbPlacementRecord) (string, error) {
	db := p.host.sup.db
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	data, err := json.Marshal(next)
	if err != nil {
		return "", err
	}
	res, err := tx.ExecContext(ctx, `UPDATE kv SET v=? WHERE k=? AND v=? AND COALESCE((SELECT v FROM kv WHERE k=?),'')=?`, string(data), kbPlacementKey, raw, kbRecoveryAuditKey, revision)
	if err != nil {
		return "", err
	}
	if n, err := res.RowsAffected(); err != nil {
		return "", err
	} else if n != 1 {
		return "", errKBAdoptConflict
	}
	id := randomToken()
	event := map[string]any{"id": id, "previous": revision, "at": time.Now().UTC(), "action": action, "actor": "master", "from": p.record, "to": next}
	b, err := json.Marshal(event)
	if err != nil {
		return "", err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO kv(k,v) VALUES(?,?)", "kb_recovery_audit_"+id, string(b)); err != nil {
		return "", fmt.Errorf("记录知识库接管审计失败: %w", err)
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v", kbRecoveryAuditKey, id); err != nil {
		return "", err
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	return id, nil
}
