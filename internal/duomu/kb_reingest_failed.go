package duomu

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	sqlite "modernc.org/sqlite"
)

const (
	kbReingestFailedMaxBatch           = 20
	kbReingestMaxLegacyWindowSec       = int64(24 * time.Hour / time.Second)
	kbOutboxReasonMissingSearchProject = "search_docs_missing_project"
	kbOutboxFailReasonPrefix           = "kb_outbox_fail_reason:"
	kbReingestAuditPrefix              = "kb_reingest_failed_batch:"
	kbReingestAuditKey                 = "kb_reingest_failed_last"
	kbReingestTimeout                  = 90 * time.Second
	kbReingestWorkTimeout              = 88 * time.Second
)

var (
	errKBReingestBadRequest = errors.New("重新入库参数无效")
	errKBReingestConflict   = errors.New("当前知识库状态不允许重新入库")
)

type kbReingestFailedRequest struct {
	EventIDs            []string `json:"event_ids"`
	Reason              string   `json:"reason,omitempty"`
	LegacyCreatedAfter  int64    `json:"legacy_created_after,omitempty"`
	LegacyCreatedBefore int64    `json:"legacy_created_before,omitempty"`
}

type kbReingestCounts struct {
	OutboxPending int64 `json:"outbox_pending"`
	OutboxStored  int64 `json:"outbox_stored"`
	OutboxSkipped int64 `json:"outbox_skipped"`
	OutboxFailed  int64 `json:"outbox_failed"`
	OutboxExpired int64 `json:"outbox_expired"`
	Receipts      int64 `json:"receipts"`
	Objects       int64 `json:"objects"`
	SearchDocs    int64 `json:"search_docs"`
	JobsPending   int64 `json:"jobs_pending"`
}

type kbReingestSummary struct {
	Requested     int `json:"requested"`
	Stored        int `json:"stored"`
	AlreadyStored int `json:"already_stored"`
	Skipped       int `json:"skipped"`
	Expired       int `json:"expired"`
	Rejected      int `json:"rejected"`
	Failed        int `json:"failed"`
	NotProcessed  int `json:"not_processed,omitempty"`
}

type kbReingestItemResult struct {
	EventID  string `json:"event_id"`
	Status   string `json:"status"`
	Reason   string `json:"reason,omitempty"`
	ObjectID string `json:"object_id,omitempty"`
}

type kbReingestAuditItem struct {
	EventID     string `json:"event_id"`
	EventIDHash string `json:"event_id_hash"`
	Status      string `json:"status"`
	Reason      string `json:"reason,omitempty"`
}

type kbReingestAuditRecord struct {
	BatchID      string                `json:"batch_id"`
	At           time.Time             `json:"at"`
	Reason       string                `json:"reason"`
	NoGenerate   bool                  `json:"no_generate"`
	LegacyWindow []int64               `json:"legacy_window,omitempty"`
	Aborted      bool                  `json:"aborted,omitempty"`
	AbortReason  string                `json:"abort_reason,omitempty"`
	Summary      kbReingestSummary     `json:"summary"`
	Before       kbReingestCounts      `json:"before"`
	After        kbReingestCounts      `json:"after"`
	Items        []kbReingestAuditItem `json:"items"`
}

type kbReingestFailedResponse struct {
	BatchID     string                 `json:"batch_id"`
	Reason      string                 `json:"reason"`
	NoGenerate  bool                   `json:"no_generate"`
	Aborted     bool                   `json:"aborted,omitempty"`
	AbortReason string                 `json:"abort_reason,omitempty"`
	Before      kbReingestCounts       `json:"before"`
	After       kbReingestCounts       `json:"after"`
	Summary     kbReingestSummary      `json:"summary"`
	Results     []kbReingestItemResult `json:"results"`
}

func validateKBReingestFailedRequest(in *kbReingestFailedRequest, now time.Time) error {
	if len(in.EventIDs) == 0 {
		return fmt.Errorf("%w: 请提供需要重新入库的事件编号列表", errKBReingestBadRequest)
	}
	if len(in.EventIDs) > kbReingestFailedMaxBatch {
		return fmt.Errorf("%w: 单次最多重新入库 %d 条记录", errKBReingestBadRequest, kbReingestFailedMaxBatch)
	}
	reason := strings.TrimSpace(in.Reason)
	if reason == "" {
		reason = kbOutboxReasonMissingSearchProject
	}
	if reason != kbOutboxReasonMissingSearchProject {
		return fmt.Errorf("%w: 仅支持补回 search_docs.project 缺列导致的失败记录", errKBReingestBadRequest)
	}
	in.Reason = reason
	if in.LegacyCreatedAfter != 0 || in.LegacyCreatedBefore != 0 {
		if in.LegacyCreatedAfter <= 0 || in.LegacyCreatedBefore <= 0 {
			return fmt.Errorf("%w: 历史故障时间窗需同时指定有效的起止时间戳", errKBReingestBadRequest)
		}
		if in.LegacyCreatedAfter > in.LegacyCreatedBefore {
			return fmt.Errorf("%w: 历史故障时间窗起始时间不能晚于结束时间", errKBReingestBadRequest)
		}
		if in.LegacyCreatedBefore-in.LegacyCreatedAfter > kbReingestMaxLegacyWindowSec {
			return fmt.Errorf("%w: 历史故障时间窗跨度不能超过 24 小时", errKBReingestBadRequest)
		}
		if !now.IsZero() && in.LegacyCreatedBefore > now.Unix() {
			return fmt.Errorf("%w: 历史故障时间窗结束时间不能晚于当前时间", errKBReingestBadRequest)
		}
	}
	return nil
}

func kbReingestBatchID(at time.Time) string {
	var raw [4]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return fmt.Sprintf("%s-%d", at.UTC().Format("20060102T150405.000000000Z"), at.UnixNano())
	}
	return fmt.Sprintf("%s-%s", at.UTC().Format("20060102T150405.000000000Z"), hex.EncodeToString(raw[:]))
}

func kbReingestAbortReason(err error) string {
	switch {
	case errors.Is(err, errKBOff):
		return "知识库已关闭，未处理条目可重放本批继续"
	case errors.Is(err, context.DeadlineExceeded):
		return "单批处理超时，未处理条目可重放本批继续"
	case errors.Is(err, context.Canceled):
		return "请求已取消或租约中断，未处理条目可重放本批继续"
	default:
		return "批次中途中断，未处理条目可重放本批继续"
	}
}

func isKBReingestContextErr(ctx context.Context, err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		(ctx != nil && ctx.Err() != nil)
}

func isKBSearchDocsMissingProjectError(cause error) bool {
	var se *sqlite.Error
	if !errors.As(cause, &se) {
		return false
	}
	if se.Code()&0xff != kbSQLiteCodeError {
		return false
	}
	detail := parseSQLiteMissingSchema(se.Error())
	return detail == "missing column search_docs.project" || detail == "missing column project"
}

func kbClassifyOutboxError(cause error) string {
	if isKBSearchDocsMissingProjectError(cause) {
		return kbOutboxReasonMissingSearchProject
	}
	if cause == nil {
		return "unknown_error"
	}
	var syntaxErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	if errors.As(cause, &syntaxErr) || errors.As(cause, &typeErr) {
		return "invalid_payload"
	}
	if strings.Contains(cause.Error(), "merge cycle") {
		return "merge_cycle"
	}
	return sanitizeKBStorageReason(cause)
}

func kbOutboxFailReasonKey(eventID string) string {
	return kbOutboxFailReasonPrefix + kbHash(eventID)
}

func (in *kbIngest) recordOutboxFailReason(eventID, reason string) {
	if in == nil || in.engine == nil || in.engine.db == nil || eventID == "" || reason == "" {
		return
	}
	if _, err := in.engine.db.Exec(
		`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`,
		kbOutboxFailReasonKey(eventID), reason,
	); err != nil {
		log.Printf("knowledge-base: record outbox failure reason %s: %v", eventID, err)
	}
}

func kbOutboxFailReason(db *sql.DB, eventID string) (string, bool, error) {
	var reason string
	err := db.QueryRow(`SELECT v FROM kv WHERE k=?`, kbOutboxFailReasonKey(eventID)).Scan(&reason)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return reason, true, nil
}

func kbSearchDocsHasProjectColumn(db *sql.DB) (bool, error) {
	var has int
	err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('search_docs') WHERE name='project'`).Scan(&has)
	return has > 0, err
}

func (s *Server) reingestKBFailed(w http.ResponseWriter, r *http.Request) {
	curSup := s.currentSuper()
	w.Header().Set("Cache-Control", "no-store")
	if master, _ := s.identity(r); !master {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "仅主管理令牌可重新入库失败记录"})
		return
	}
	if s.ha != nil && !s.ha.AcceptsBusinessWrites() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "当前非主节点，禁止写入知识库"})
		return
	}
	var in kbReingestFailedRequest
	if !decode(w, r, &in) {
		return
	}
	now := time.Now()
	if curSup != nil && curSup.kb != nil && curSup.kb.clock != nil {
		now = curSup.kb.clock()
	}
	if err := validateKBReingestFailedRequest(&in, now); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), kbReingestTimeout)
	defer cancel()

	var resp *kbReingestFailedResponse
	var err error
	if s.kbPlacement != nil {
		resp, err = s.kbPlacement.reingestFailed(ctx, in)
	} else {
		if curSup == nil || curSup.kb == nil || !curSup.kb.isOn() {
			writeJSON(w, http.StatusConflict, map[string]string{"error": kbOffText})
			return
		}
		workCtx, workCancel := context.WithTimeout(ctx, kbReingestWorkTimeout)
		defer workCancel()
		resp, err = curSup.kb.reingestFailed(workCtx, in)
	}
	if err != nil {
		switch {
		case errors.Is(err, errKBReingestBadRequest):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		case errors.Is(err, errKBOff):
			writeJSON(w, http.StatusConflict, map[string]string{"error": kbOffText})
		case errors.Is(err, errKBReingestConflict), errors.Is(err, errKBRecoveryActive):
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		default:
			var statusErr *nodeStatusError
			if errors.As(err, &statusErr) && (statusErr.Code == http.StatusBadRequest || statusErr.Code == http.StatusConflict) {
				writeJSON(w, statusErr.Code, map[string]string{"error": err.Error()})
				return
			}
			kbRuntimeError(w, err)
		}
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (p *kbPlacement) reingestFailed(ctx context.Context, in kbReingestFailedRequest) (*kbReingestFailedResponse, error) {
	now := time.Now()
	var hostSup *Super
	if p.host != nil {
		hostSup = p.host.currentSuper()
	}
	if hostSup != nil && hostSup.kb != nil && hostSup.kb.clock != nil {
		now = hostSup.kb.clock()
	}
	if err := validateKBReingestFailedRequest(&in, now); err != nil {
		return nil, err
	}
	if hostSup == nil || !hostSup.kb.currentSettings().Enabled {
		return nil, errKBOff
	}
	view := p.view.Load()
	switch {
	case view.HAUnverified:
		return nil, errKBHAUnverified
	case view.Recovery != nil:
		return nil, errKBRecoveryActive
	case view.Stage != kbPlacementReady:
		return nil, errKBOwnerMoving
	case view.Status != kbStatusOn:
		return nil, errKBOwnerOffline
	}
	if view.Machine == "" {
		return p.local.reingestFailed(ctx, view.Epoch, in)
	}
	var resp kbReingestFailedResponse
	if err := p.nodeControl(ctx, view.Machine, "reingest-failed", view.Epoch, in, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (o *kbOwnerRuntime) reingestFailed(ctx context.Context, epoch uint64, in kbReingestFailedRequest) (*kbReingestFailedResponse, error) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	if o.epoch != epoch {
		return nil, errKBOwnerGeneration
	}
	leaseCtx, live := o.liveLease()
	if o.engine == nil || !live || !o.engine.isOn() {
		return nil, errKBOwnerOffline
	}
	if err := validateKBReingestFailedRequest(&in, o.engine.clock()); err != nil {
		return nil, err
	}
	runCtx, cancel := context.WithTimeout(ctx, kbReingestWorkTimeout)
	defer cancel()
	if leaseCtx != nil {
		stop := context.AfterFunc(leaseCtx, cancel)
		defer stop()
	}
	return o.engine.reingestFailed(runCtx, in)
}

func (e *kbEngine) reingestCounts(ctx context.Context) (kbReingestCounts, error) {
	var c kbReingestCounts
	err := e.db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM kb_outbox WHERE status=?),
		(SELECT count(*) FROM kb_outbox WHERE status IN (?,?)),
		(SELECT count(*) FROM kb_outbox WHERE status=?),
		(SELECT count(*) FROM kb_outbox WHERE status=?),
		(SELECT count(*) FROM kb_outbox WHERE status=?),
		(SELECT count(*) FROM kb_receipts),
		(SELECT count(*) FROM kb_objects),
		(SELECT count(*) FROM search_docs WHERE kind=?),
		(SELECT count(*) FROM kb_jobs WHERE status=?)`,
		kbOutboxPending, kbOutboxStored, kbOutboxLegacyDone,
		kbOutboxSkipped, kbOutboxFailed, kbOutboxExpired,
		searchKindKB, kbJobPending,
	).Scan(
		&c.OutboxPending, &c.OutboxStored, &c.OutboxSkipped,
		&c.OutboxFailed, &c.OutboxExpired, &c.Receipts,
		&c.Objects, &c.SearchDocs, &c.JobsPending,
	)
	return c, err
}

func (e *kbEngine) reingestFailed(ctx context.Context, in kbReingestFailedRequest) (*kbReingestFailedResponse, error) {
	if err := validateKBReingestFailedRequest(&in, e.clock()); err != nil {
		return nil, err
	}
	if !e.isOn() {
		return nil, errKBOff
	}
	e.reingestMu.Lock()
	defer e.reingestMu.Unlock()
	if !e.isOn() {
		return nil, errKBOff
	}
	hasProject, err := kbSearchDocsHasProjectColumn(e.db)
	if err != nil {
		return nil, err
	}
	if !hasProject {
		return nil, fmt.Errorf("%w: search_docs 仍缺少 project 列，无法补回", errKBReingestConflict)
	}
	before, err := e.reingestCounts(context.Background())
	if err != nil {
		return nil, err
	}

	at := e.clock().UTC()
	resp := &kbReingestFailedResponse{
		BatchID:    kbReingestBatchID(at),
		Reason:     in.Reason,
		NoGenerate: true,
		Before:     before,
		Summary:    kbReingestSummary{Requested: len(in.EventIDs)},
		Results:    make([]kbReingestItemResult, 0, len(in.EventIDs)),
	}
	appendNotProcessed := func(remaining []string, reason string) {
		for _, rawID := range remaining {
			id := strings.TrimSpace(rawID)
			if id == "" {
				id = rawID
			}
			resp.Results = append(resp.Results, kbReingestItemResult{
				EventID: id,
				Status:  "not_processed",
				Reason:  reason,
			})
			resp.Summary.NotProcessed++
		}
	}

	var abortErr error
	for idx, rawID := range in.EventIDs {
		if ctx.Err() != nil {
			abortErr = ctx.Err()
			appendNotProcessed(in.EventIDs[idx:], kbReingestAbortReason(abortErr))
			break
		}
		if !e.isOn() {
			abortErr = errKBOff
			appendNotProcessed(in.EventIDs[idx:], kbReingestAbortReason(abortErr))
			break
		}
		item := e.ingest.reingestOneFailed(ctx, rawID, in)
		resp.Results = append(resp.Results, item)
		switch item.Status {
		case "stored":
			resp.Summary.Stored++
		case "already_stored":
			resp.Summary.AlreadyStored++
		case "skipped":
			resp.Summary.Skipped++
		case "expired":
			resp.Summary.Expired++
		case "rejected":
			resp.Summary.Rejected++
		case "not_processed":
			resp.Summary.NotProcessed++
			if ctx.Err() != nil {
				abortErr = ctx.Err()
			} else {
				abortErr = context.Canceled
			}
			appendNotProcessed(in.EventIDs[idx+1:], kbReingestAbortReason(abortErr))
		default:
			resp.Summary.Failed++
		}
		if abortErr != nil {
			break
		}
		if e.reingestAfterItemHook != nil {
			e.reingestAfterItemHook(idx)
		}
	}
	if abortErr != nil {
		resp.Aborted = true
		resp.AbortReason = kbReingestAbortReason(abortErr)
	}

	after, afterErr := e.reingestCounts(context.Background())
	if afterErr == nil {
		resp.After = after
		log.Printf(
			"knowledge-base: reingest-failed batch=%s reason=%s aborted=%v requested=%d stored=%d already_stored=%d skipped=%d expired=%d rejected=%d failed=%d not_processed=%d before=(failed=%d stored=%d skipped=%d expired=%d receipts=%d objects=%d docs=%d jobs_pending=%d) after=(failed=%d stored=%d skipped=%d expired=%d receipts=%d objects=%d docs=%d jobs_pending=%d)",
			resp.BatchID, resp.Reason, resp.Aborted, resp.Summary.Requested,
			resp.Summary.Stored, resp.Summary.AlreadyStored, resp.Summary.Skipped,
			resp.Summary.Expired, resp.Summary.Rejected, resp.Summary.Failed, resp.Summary.NotProcessed,
			before.OutboxFailed, before.OutboxStored, before.OutboxSkipped, before.OutboxExpired,
			before.Receipts, before.Objects, before.SearchDocs, before.JobsPending,
			after.OutboxFailed, after.OutboxStored, after.OutboxSkipped, after.OutboxExpired,
			after.Receipts, after.Objects, after.SearchDocs, after.JobsPending,
		)
		auditItems := make([]kbReingestAuditItem, 0, len(resp.Results))
		for _, r := range resp.Results {
			auditItems = append(auditItems, kbReingestAuditItem{
				EventID:     r.EventID,
				EventIDHash: kbHash(r.EventID),
				Status:      r.Status,
				Reason:      r.Reason,
			})
		}
		audit := kbReingestAuditRecord{
			BatchID:     resp.BatchID,
			At:          at,
			Reason:      resp.Reason,
			NoGenerate:  true,
			Aborted:     resp.Aborted,
			AbortReason: resp.AbortReason,
			Summary:     resp.Summary,
			Before:      before,
			After:       after,
			Items:       auditItems,
		}
		if in.LegacyCreatedAfter > 0 && in.LegacyCreatedBefore > 0 {
			audit.LegacyWindow = []int64{in.LegacyCreatedAfter, in.LegacyCreatedBefore}
		}
		if err := kbPutKV(e.db, kbReingestAuditPrefix+resp.BatchID, audit); err != nil {
			log.Printf("knowledge-base: record reingest batch audit %s: %v", resp.BatchID, err)
		}
		if err := kbPutKV(e.db, kbReingestAuditKey, audit); err != nil {
			log.Printf("knowledge-base: record reingest last audit %s: %v", resp.BatchID, err)
		}
	}
	if resp.Summary.Stored > 0 || resp.Summary.Skipped > 0 || resp.Summary.Expired > 0 {
		e.publishArchiveChange()
	}
	if afterErr != nil && !resp.Aborted {
		return nil, afterErr
	}
	return resp, nil
}

func (in *kbIngest) reingestOneFailed(ctx context.Context, rawID string, req kbReingestFailedRequest) kbReingestItemResult {
	id := strings.TrimSpace(rawID)
	if id == "" {
		return kbReingestItemResult{EventID: rawID, Status: "rejected", Reason: "事件编号不能为空"}
	}
	var source, ref, payload, status string
	var attempt int
	var nextAt, createdAt int64
	err := in.engine.db.QueryRowContext(ctx,
		`SELECT source,ref,payload_json,status,attempt,next_at,created_at FROM kb_outbox WHERE event_id=?`,
		id,
	).Scan(&source, &ref, &payload, &status, &attempt, &nextAt, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return kbReingestItemResult{EventID: id, Status: "rejected", Reason: "未找到该编号的入库记录"}
	}
	if err != nil {
		if isKBReingestContextErr(ctx, err) {
			return kbReingestItemResult{EventID: id, Status: "not_processed", Reason: kbReingestAbortReason(ctx.Err())}
		}
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "读取入库记录失败"}
	}
	if status == kbOutboxStored || status == kbOutboxLegacyDone {
		var ev kbEvent
		var visibleOID string
		if json.Unmarshal([]byte(payload), &ev) == nil && ev.Source != "" && ev.Ref != "" {
			if oid, oidErr := in.currentObjectID(kbObjectIDFor(ev)); oidErr == nil {
				if fileErr := in.ensureObjectFileCurrent(oid); fileErr != nil {
					log.Printf("knowledge-base: reingest ensure file %s: %v", oid, fileErr)
				}
				if obj, getErr := (&kbObjectStore{db: in.engine.db}).get(oid); getErr == nil && obj.readable() {
					visibleOID = oid
				}
			}
		}
		return kbReingestItemResult{
			EventID:  id,
			Status:   "already_stored",
			Reason:   "该编号已入库，跳过重复写入",
			ObjectID: visibleOID,
		}
	}
	if status != kbOutboxFailed {
		return kbReingestItemResult{
			EventID: id,
			Status:  "rejected",
			Reason:  fmt.Sprintf("记录状态为 %s，仅接受 failed 记录", status),
		}
	}

	recordedReason, hasRecorded, err := kbOutboxFailReason(in.engine.db, id)
	if err != nil {
		if isKBReingestContextErr(ctx, err) {
			return kbReingestItemResult{EventID: id, Status: "not_processed", Reason: kbReingestAbortReason(ctx.Err())}
		}
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "读取失败原因失败"}
	}
	legacyWindowMatched := false
	if hasRecorded {
		if recordedReason != kbOutboxReasonMissingSearchProject {
			return kbReingestItemResult{
				EventID: id,
				Status:  "rejected",
				Reason:  "失败原因不是 search_docs.project 缺列（" + recordedReason + "）",
			}
		}
	} else {
		if req.LegacyCreatedAfter == 0 || req.LegacyCreatedBefore == 0 {
			return kbReingestItemResult{
				EventID: id,
				Status:  "rejected",
				Reason:  "旧失败条目缺少失败原因记录，无法证明为 search_docs.project 缺列失败；如需补回历史故障期间记录，请显式指定已核对的 created_at 时间窗",
			}
		}
		if createdAt < req.LegacyCreatedAfter || createdAt > req.LegacyCreatedBefore {
			return kbReingestItemResult{
				EventID: id,
				Status:  "rejected",
				Reason:  "旧失败条目缺少失败原因记录且创建时间不在指定的历史故障时间窗内",
			}
		}
		legacyWindowMatched = true
	}
	if attempt != kbOutboxMaxAttempts || nextAt != 0 {
		return kbReingestItemResult{
			EventID: id,
			Status:  "rejected",
			Reason:  "记录未达到 8 次重试耗尽，非这次缺列失败记录",
		}
	}

	var ev kbEvent
	if err := json.Unmarshal([]byte(payload), &ev); err != nil {
		return kbReingestItemResult{EventID: id, Status: "rejected", Reason: "事件载荷损坏，非这次缺列失败记录"}
	}
	if ev.Source == "" || ev.Ref == "" || ev.MsgID == "" ||
		id != ev.Source+":"+ev.Ref+":"+ev.MsgID || source != ev.Source || ref != ev.Ref {
		return kbReingestItemResult{EventID: id, Status: "rejected", Reason: "事件编号或来源字段不一致，非这次缺列失败记录"}
	}

	lineHash := kbHash(ev.Source, ev.Ref, ev.MsgID, ev.Text)
	bodyHash := kbHash(ev.Text)
	store := &kbObjectStore{db: in.engine.db}
	seen, err := store.hasReceipt(ev.Source, ev.Ref, lineHash)
	if err != nil {
		if isKBReingestContextErr(ctx, err) {
			return kbReingestItemResult{EventID: id, Status: "not_processed", Reason: kbReingestAbortReason(ctx.Err())}
		}
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "检查入库回执失败"}
	}
	if seen {
		return kbReingestItemResult{EventID: id, Status: "rejected", Reason: "已存在相同入库回执，不符合缺列失败特征"}
	}

	rawObjectID := kbObjectIDFor(ev)
	objectID, err := in.currentObjectID(rawObjectID)
	if err != nil {
		return kbReingestItemResult{EventID: id, Status: "rejected", Reason: "目标对象合并关系异常，非这次缺列失败记录"}
	}
	if objectID != rawObjectID {
		if _, err := store.get(objectID); err != nil {
			return kbReingestItemResult{EventID: id, Status: "rejected", Reason: "目标主对象不可用，非这次缺列失败记录"}
		}
	}

	rules := in.currentRules()
	sel := newKBSelection(rules)
	decision := sel.Evaluate(ev)
	if ev.IsDoc {
		decision = sel.EvaluateDoc(ev)
	}
	if !decision.Store {
		if err := in.settleReingestOutboxTerminal(ctx, id, kbOutboxSkipped); err != nil {
			if isKBReingestContextErr(ctx, err) {
				return kbReingestItemResult{EventID: id, Status: "not_processed", Reason: kbReingestAbortReason(ctx.Err())}
			}
			return kbReingestItemResult{EventID: id, Status: "failed", Reason: "更新跳过状态失败"}
		}
		return kbReingestItemResult{
			EventID: id,
			Status:  "skipped",
			Reason:  "不符合当前采集规则（" + decision.Rule + "）",
		}
	}

	now := in.engine.clock().Unix()
	eventTS := createdAt
	if !ev.At.IsZero() {
		eventTS = ev.At.Unix()
	}
	if eventTS <= 0 {
		eventTS = now
	}
	expireAt := in.expireAt(decision, eventTS)
	purged, err := in.isRefExpiredPurged(ctx, ev.Source, ev.Ref, createdAt)
	if err != nil {
		if isKBReingestContextErr(ctx, err) {
			return kbReingestItemResult{EventID: id, Status: "not_processed", Reason: kbReingestAbortReason(ctx.Err())}
		}
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "检查来源过期状态失败"}
	}
	if (expireAt > 0 && expireAt <= now) || purged {
		if err := in.settleReingestOutboxTerminal(ctx, id, kbOutboxExpired); err != nil {
			if isKBReingestContextErr(ctx, err) {
				return kbReingestItemResult{EventID: id, Status: "not_processed", Reason: kbReingestAbortReason(ctx.Err())}
			}
			return kbReingestItemResult{EventID: id, Status: "failed", Reason: "更新过期状态失败"}
		}
		return kbReingestItemResult{
			EventID: id,
			Status:  "expired",
			Reason:  "已超过当前保留期限或来源已过期清理",
		}
	}

	kind := kbKindChat
	if ev.IsDoc {
		kind = kbKindDoc
	}
	var personHandleHash string
	if kind == kbKindChat && kbEligiblePersonEvent(ev) {
		h, hErr := in.engine.store.hashHandle(ev.Source, strings.TrimSpace(ev.SenderID))
		if hErr != nil {
			log.Printf("knowledge-base: hash sender handle: %v", hErr)
		} else {
			personHandleHash = h
		}
	}

	tx, err := in.engine.db.BeginTx(ctx, nil)
	if err != nil {
		if isKBReingestContextErr(ctx, err) {
			return kbReingestItemResult{EventID: id, Status: "not_processed", Reason: kbReingestAbortReason(ctx.Err())}
		}
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "开启数据库事务失败"}
	}
	defer tx.Rollback()

	// A split may have changed the owner since it was checked above.
	if objectID, err = kbCurrentObjectID(tx, rawObjectID); err != nil {
		if isKBReingestContextErr(ctx, err) {
			return kbReingestItemResult{EventID: id, Status: "not_processed", Reason: kbReingestAbortReason(ctx.Err())}
		}
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "检查目标档案归属失败"}
	}
	// Nothing is added to an archive that is hidden now. The row stays failed,
	// so that it can be replayed once the archive is back.
	if hidden, err := kbArchiveHidden(tx, objectID); err != nil {
		if isKBReingestContextErr(ctx, err) {
			return kbReingestItemResult{EventID: id, Status: "not_processed", Reason: kbReingestAbortReason(ctx.Err())}
		}
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "检查目标档案状态失败"}
	} else if hidden {
		return kbReingestItemResult{EventID: id, Status: "rejected", Reason: "目标档案当前不可用，未写入，恢复后可重放"}
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE kb_outbox SET status=?, next_at=0 WHERE event_id=? AND status=?`,
		kbOutboxStored, id, kbOutboxFailed,
	)
	if err != nil {
		if isKBReingestContextErr(ctx, err) {
			return kbReingestItemResult{EventID: id, Status: "not_processed", Reason: kbReingestAbortReason(ctx.Err())}
		}
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "更新入库状态失败"}
	}
	if n, err := res.RowsAffected(); err != nil {
		if isKBReingestContextErr(ctx, err) {
			return kbReingestItemResult{EventID: id, Status: "not_processed", Reason: kbReingestAbortReason(ctx.Err())}
		}
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "确认入库状态失败"}
	} else if n != 1 {
		return kbReingestItemResult{EventID: id, Status: "rejected", Reason: "记录状态已变化，请核对后重试"}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM kv WHERE k=?`, kbOutboxFailReasonKey(id)); err != nil {
		if isKBReingestContextErr(ctx, err) {
			return kbReingestItemResult{EventID: id, Status: "not_processed", Reason: kbReingestAbortReason(ctx.Err())}
		}
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "清理失败原因记录失败"}
	}

	// Insert new archive objects with an empty input_hash so background
	// scheduleGeneration() skips them (0 model calls). Existing objects keep
	// their status, expiry and input_hash, so completed summaries are not rerun.
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO kb_objects(object_id,kind,path,title,parent_id,status,revision,hash,input_hash,output_hash,pinned,private,sensitive,last_seen_at,last_confirmed_at,updated_at,deleted_at,expire_at)
		VALUES(?,?,?,?,?,'active',1,'','','',0,1,0,?,0,?,0,?)
		ON CONFLICT(object_id) DO NOTHING`,
		objectID, kind, in.relPath(ev), kbTitle(ev), "", eventTS, eventTS, expireAt,
	); err != nil {
		if isKBReingestContextErr(ctx, err) {
			return kbReingestItemResult{EventID: id, Status: "not_processed", Reason: kbReingestAbortReason(ctx.Err())}
		}
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "写入知识库对象失败"}
	}
	obj, err := scanKBObject(tx.QueryRowContext(ctx, `SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, objectID))
	if err != nil {
		if isKBReingestContextErr(ctx, err) {
			return kbReingestItemResult{EventID: id, Status: "not_processed", Reason: kbReingestAbortReason(ctx.Err())}
		}
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "读取知识库对象失败"}
	}

	// Check watermark advancement before adding this row's receipt so we only
	// advance past this backfilled entry when the object's compress job is done
	// and no other stored or pending messages sit after the current watermark.
	wmTS, wmEventID, advanceWatermark, err := in.shouldAdvanceReingestWatermarkTx(ctx, tx, obj, ev, createdAt, id)
	if err != nil {
		if isKBReingestContextErr(ctx, err) {
			return kbReingestItemResult{EventID: id, Status: "not_processed", Reason: kbReingestAbortReason(ctx.Err())}
		}
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "检查整理水位失败"}
	}

	inserted, err := store.addReceiptTx(tx, kbReceipt{
		Source: ev.Source, Ref: ev.Ref, ObjectID: objectID, Path: obj.Path,
		LineHash: lineHash, BodyHash: bodyHash, RuleSet: decision.Rule, TS: eventTS,
	})
	if err != nil {
		if isKBReingestContextErr(ctx, err) {
			return kbReingestItemResult{EventID: id, Status: "not_processed", Reason: kbReingestAbortReason(ctx.Err())}
		}
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "写入入库回执失败"}
	}
	if !inserted {
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "写入回执时发生并发冲突，事务已回滚，请核对后重试"}
	}
	if err := store.addProvenanceTx(tx, objectID, ev.Source, ev.Ref, ev.MsgID, eventTS); err != nil {
		if isKBReingestContextErr(ctx, err) {
			return kbReingestItemResult{EventID: id, Status: "not_processed", Reason: kbReingestAbortReason(ctx.Err())}
		}
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "写入来源记录失败"}
	}
	if advanceWatermark {
		if _, err := tx.ExecContext(ctx,
			`UPDATE kb_entity_meta SET covered_ts=?, covered_event_id=? WHERE object_id=? AND covered_ts=? AND covered_event_id=?`,
			createdAt, id, objectID, wmTS, wmEventID,
		); err != nil {
			if isKBReingestContextErr(ctx, err) {
				return kbReingestItemResult{EventID: id, Status: "not_processed", Reason: kbReingestAbortReason(ctx.Err())}
			}
			return kbReingestItemResult{EventID: id, Status: "failed", Reason: "推进整理水位失败"}
		}
	}
	if err := in.indexObjectTx(tx, obj, ev); err != nil {
		if isKBReingestContextErr(ctx, err) {
			return kbReingestItemResult{EventID: id, Status: "not_processed", Reason: kbReingestAbortReason(ctx.Err())}
		}
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "写入搜索索引失败"}
	}
	var ingestPersonID string
	if obj.Kind == kbKindChat && personHandleHash != "" {
		ingestPersonID, err = in.upsertIngestPersonTx(tx, ev, objectID, personHandleHash, now)
		if err != nil {
			if isKBReingestContextErr(ctx, err) {
				return kbReingestItemResult{EventID: id, Status: "not_processed", Reason: kbReingestAbortReason(ctx.Err())}
			}
			return kbReingestItemResult{EventID: id, Status: "failed", Reason: "更新人物关联失败"}
		}
	}
	var ingestItemIDs []string
	if obj.Kind == kbKindChat {
		ingestItemIDs, err = in.upsertFeishuItemsTx(tx, ev, objectID, obj.Title, now, kbItemNoTag)
		if err != nil {
			if isKBReingestContextErr(ctx, err) {
				return kbReingestItemResult{EventID: id, Status: "not_processed", Reason: kbReingestAbortReason(ctx.Err())}
			}
			return kbReingestItemResult{EventID: id, Status: "failed", Reason: "更新文档关联失败"}
		}
	}
	if err := tx.Commit(); err != nil {
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "提交事务失败"}
	}

	if ingestPersonID != "" {
		if err := in.engine.store.recordPersonHandle(ingestPersonID, ev.Source, personHandleHash); err != nil {
			log.Printf("knowledge-base: record reingest person handle %s: %v", ingestPersonID, err)
		}
		if err := in.writePersonSummary(ingestPersonID); err != nil {
			log.Printf("knowledge-base: write reingest person summary %s: %v", ingestPersonID, err)
		}
	}
	for _, itemID := range ingestItemIDs {
		if err := in.writeItemSummary(itemID); err != nil {
			log.Printf("knowledge-base: write reingest item summary %s: %v", itemID, err)
		}
	}
	resultObjectID := ""
	if obj.readable() {
		resultObjectID = objectID
	}
	storedReason := ""
	if legacyWindowMatched {
		storedReason = "按已核对的历史故障时间窗放行入库"
	}
	if err := in.rebuildObjectFileForObject(objectID); err != nil {
		log.Printf("knowledge-base: reingest rebuild object file %s: %v", objectID, err)
		reason := "已入库并建搜索索引，归档文件刷新失败（重放可修复）"
		if legacyWindowMatched {
			reason = storedReason + "；归档文件刷新失败（重放可修复）"
		}
		return kbReingestItemResult{
			EventID:  id,
			Status:   "stored",
			Reason:   reason,
			ObjectID: resultObjectID,
		}
	}
	return kbReingestItemResult{EventID: id, Status: "stored", Reason: storedReason, ObjectID: resultObjectID}
}

func (in *kbIngest) shouldAdvanceReingestWatermarkTx(
	ctx context.Context, tx *sql.Tx, obj *kbObject, ev kbEvent, createdAt int64, eventID string,
) (coveredTS int64, coveredEventID string, ok bool, err error) {
	if obj == nil || (obj.Kind != kbKindChat && obj.Kind != kbKindDoc) || obj.InputHash == "" {
		return 0, "", false, nil
	}
	var compressPartial int
	err = tx.QueryRowContext(ctx,
		`SELECT covered_ts, covered_event_id, compress_partial FROM kb_entity_meta WHERE object_id=?`,
		obj.ID,
	).Scan(&coveredTS, &coveredEventID, &compressPartial)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", false, nil
	}
	if err != nil {
		return 0, "", false, err
	}
	if coveredEventID == "" || compressPartial != 0 {
		return 0, "", false, nil
	}
	if createdAt < coveredTS || (createdAt == coveredTS && eventID <= coveredEventID) {
		return 0, "", false, nil
	}
	var latestStatus string
	err = tx.QueryRowContext(ctx,
		`SELECT status FROM kb_jobs WHERE object_id=? AND input_hash=? AND lane=? ORDER BY rowid DESC LIMIT 1`,
		obj.ID, obj.InputHash, kbLaneCompress,
	).Scan(&latestStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", false, nil
	}
	if err != nil {
		return 0, "", false, err
	}
	if latestStatus != kbJobDone {
		return 0, "", false, nil
	}
	// Never skip any other already-stored message owned by this object that
	// sits strictly after the current watermark.
	messages, err := storedKBOutboxRowsForObject(tx, obj.ID)
	if err != nil {
		return 0, "", false, err
	}
	for _, m := range messages {
		if m.EventID == eventID {
			continue
		}
		if m.CreatedAt > coveredTS || (m.CreatedAt == coveredTS && m.EventID > coveredEventID) {
			return 0, "", false, nil
		}
	}
	// Never jump over a pending live message for this object's sources sitting
	// between the current watermark and this backfilled entry.
	var hasPendingBetween int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM kb_outbox p
		WHERE p.status=?
		  AND ((p.source=? AND p.ref=?)
		       OR EXISTS(SELECT 1 FROM kb_receipts r WHERE r.object_id=? AND r.source=p.source AND r.ref=p.ref))
		  AND (p.created_at, p.event_id) > (?, ?)
		  AND (p.created_at, p.event_id) < (?, ?)
	)`, kbOutboxPending, ev.Source, ev.Ref, obj.ID, coveredTS, coveredEventID, createdAt, eventID).Scan(&hasPendingBetween); err != nil {
		return 0, "", false, err
	}
	if hasPendingBetween == 1 {
		return 0, "", false, nil
	}
	return coveredTS, coveredEventID, true, nil
}

// kbArchiveHidden reports an archive that exists but may not be shown.
func kbArchiveHidden(q kbDBQuerier, id string) (bool, error) {
	if _, err := kbVisibleObject(q, id); !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	var exists bool
	err := q.QueryRow(`SELECT EXISTS (SELECT 1 FROM kb_objects WHERE object_id=?)`, id).Scan(&exists)
	return exists, err
}

func (in *kbIngest) settleReingestOutboxTerminal(ctx context.Context, eventID, status string) error {
	tx, err := in.engine.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`UPDATE kb_outbox SET status=?, next_at=0 WHERE event_id=? AND status=?`,
		status, eventID, kbOutboxFailed,
	)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return errKBReingestConflict
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM kv WHERE k=?`, kbOutboxFailReasonKey(eventID)); err != nil {
		return err
	}
	return tx.Commit()
}

// isRefExpiredPurged reports that the conversation was purged after this line.
// A later message may have started its archive anew; the line is gone all the same.
func (in *kbIngest) isRefExpiredPurged(ctx context.Context, source, ref string, createdAt int64) (bool, error) {
	var expired int
	err := in.engine.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM kb_outbox WHERE source=? AND ref=? AND status=? AND created_at>=?)`,
		source, ref, kbOutboxExpired, createdAt,
	).Scan(&expired)
	return expired == 1, err
}
