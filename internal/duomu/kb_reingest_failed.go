package duomu

import (
	"context"
	"database/sql"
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
	kbOutboxReasonMissingSearchProject = "search_docs_missing_project"
	kbOutboxFailReasonPrefix           = "kb_outbox_fail_reason:"
	kbReingestAuditKey                 = "kb_reingest_failed_last"
	kbReingestTimeout                  = 90 * time.Second
)

var (
	errKBReingestBadRequest = errors.New("重新入库参数无效")
	errKBReingestConflict   = errors.New("当前知识库状态不允许重新入库")
)

type kbReingestFailedRequest struct {
	EventIDs []string `json:"event_ids"`
	Reason   string   `json:"reason,omitempty"`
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
}

type kbReingestItemResult struct {
	EventID  string `json:"event_id"`
	Status   string `json:"status"`
	Reason   string `json:"reason,omitempty"`
	ObjectID string `json:"object_id,omitempty"`
}

type kbReingestFailedResponse struct {
	Reason     string                 `json:"reason"`
	NoGenerate bool                   `json:"no_generate"`
	Before     kbReingestCounts       `json:"before"`
	After      kbReingestCounts       `json:"after"`
	Summary    kbReingestSummary      `json:"summary"`
	Results    []kbReingestItemResult `json:"results"`
}

func validateKBReingestFailedRequest(in *kbReingestFailedRequest) error {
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
	return nil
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
	if err := validateKBReingestFailedRequest(&in); err != nil {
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
		if s.sup == nil || s.sup.kb == nil || !s.sup.kb.isOn() {
			writeJSON(w, http.StatusConflict, map[string]string{"error": kbOffText})
			return
		}
		resp, err = s.sup.kb.reingestFailed(ctx, in)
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
	if err := validateKBReingestFailedRequest(&in); err != nil {
		return nil, err
	}
	if !p.host.sup.kb.currentSettings().Enabled {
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
	if err := validateKBReingestFailedRequest(&in); err != nil {
		return nil, err
	}
	o.mu.RLock()
	defer o.mu.RUnlock()
	if o.epoch != epoch {
		return nil, errKBOwnerGeneration
	}
	leaseCtx, live := o.liveLease()
	if o.engine == nil || !live || !o.engine.isOn() {
		return nil, errKBOwnerOffline
	}
	runCtx, cancel := context.WithCancel(ctx)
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
	if err := validateKBReingestFailedRequest(&in); err != nil {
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
	before, err := e.reingestCounts(ctx)
	if err != nil {
		return nil, err
	}

	resp := &kbReingestFailedResponse{
		Reason:     in.Reason,
		NoGenerate: true,
		Before:     before,
		Summary:    kbReingestSummary{Requested: len(in.EventIDs)},
		Results:    make([]kbReingestItemResult, 0, len(in.EventIDs)),
	}
	var abortErr error
	for _, rawID := range in.EventIDs {
		if ctx.Err() != nil {
			abortErr = ctx.Err()
			break
		}
		if !e.isOn() {
			abortErr = errKBOff
			break
		}
		item := e.ingest.reingestOneFailed(ctx, rawID)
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
		default:
			resp.Summary.Failed++
		}
	}

	after, afterErr := e.reingestCounts(context.Background())
	if afterErr == nil {
		resp.After = after
		log.Printf(
			"knowledge-base: reingest-failed reason=%s requested=%d stored=%d already_stored=%d skipped=%d expired=%d rejected=%d failed=%d before=(failed=%d stored=%d skipped=%d expired=%d receipts=%d objects=%d docs=%d jobs_pending=%d) after=(failed=%d stored=%d skipped=%d expired=%d receipts=%d objects=%d docs=%d jobs_pending=%d)",
			resp.Reason, resp.Summary.Requested, resp.Summary.Stored, resp.Summary.AlreadyStored,
			resp.Summary.Skipped, resp.Summary.Expired, resp.Summary.Rejected, resp.Summary.Failed,
			before.OutboxFailed, before.OutboxStored, before.OutboxSkipped, before.OutboxExpired,
			before.Receipts, before.Objects, before.SearchDocs, before.JobsPending,
			after.OutboxFailed, after.OutboxStored, after.OutboxSkipped, after.OutboxExpired,
			after.Receipts, after.Objects, after.SearchDocs, after.JobsPending,
		)
		audit := map[string]any{
			"at":          e.clock().UTC(),
			"reason":      resp.Reason,
			"no_generate": true,
			"summary":     resp.Summary,
			"before":      before,
			"after":       after,
		}
		if err := kbPutKV(e.db, kbReingestAuditKey, audit); err != nil {
			log.Printf("knowledge-base: record reingest audit: %v", err)
		}
	}
	if resp.Summary.Stored > 0 || resp.Summary.Skipped > 0 || resp.Summary.Expired > 0 {
		e.publishArchiveChange()
	}
	if abortErr != nil {
		return nil, abortErr
	}
	if afterErr != nil {
		return nil, afterErr
	}
	return resp, nil
}

func (in *kbIngest) reingestOneFailed(ctx context.Context, rawID string) kbReingestItemResult {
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
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "读取失败原因失败"}
	}
	if hasRecorded && recordedReason != kbOutboxReasonMissingSearchProject {
		return kbReingestItemResult{
			EventID: id,
			Status:  "rejected",
			Reason:  "失败原因不是 search_docs.project 缺列（" + recordedReason + "）",
		}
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
	purged, err := in.isRefExpiredPurged(ctx, objectID, ev.Source, ev.Ref, createdAt)
	if err != nil {
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "检查来源过期状态失败"}
	}
	if (expireAt > 0 && expireAt <= now) || purged {
		if err := in.settleReingestOutboxTerminal(ctx, id, kbOutboxExpired); err != nil {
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
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "开启数据库事务失败", ObjectID: objectID}
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx,
		`UPDATE kb_outbox SET status=?, next_at=0 WHERE event_id=? AND status=?`,
		kbOutboxStored, id, kbOutboxFailed,
	)
	if err != nil {
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "更新入库状态失败", ObjectID: objectID}
	}
	if n, err := res.RowsAffected(); err != nil {
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "确认入库状态失败", ObjectID: objectID}
	} else if n != 1 {
		return kbReingestItemResult{EventID: id, Status: "rejected", Reason: "记录状态已变化，请核对后重试", ObjectID: objectID}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM kv WHERE k=?`, kbOutboxFailReasonKey(id)); err != nil {
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "清理失败原因记录失败", ObjectID: objectID}
	}

	// Insert new archive objects with an empty input_hash so background
	// scheduleGeneration() skips them (0 model calls). Existing objects keep
	// their status, visibility, expiry, and input_hash untouched so hidden or
	// expired sources are never revived and completed summaries are not rerun.
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO kb_objects(object_id,kind,path,title,parent_id,status,revision,hash,input_hash,output_hash,pinned,private,sensitive,last_seen_at,last_confirmed_at,updated_at,deleted_at,expire_at)
		VALUES(?,?,?,?,?,'active',1,'','','',0,1,0,?,0,?,0,?)
		ON CONFLICT(object_id) DO NOTHING`,
		objectID, kind, in.relPath(ev), kbTitle(ev), "", eventTS, eventTS, expireAt,
	); err != nil {
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "写入知识库对象失败", ObjectID: objectID}
	}
	obj, err := scanKBObject(tx.QueryRowContext(ctx, `SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, objectID))
	if err != nil {
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "读取知识库对象失败", ObjectID: objectID}
	}
	inserted, err := store.addReceiptTx(tx, kbReceipt{
		Source: ev.Source, Ref: ev.Ref, ObjectID: objectID, Path: obj.Path,
		LineHash: lineHash, BodyHash: bodyHash, RuleSet: decision.Rule, TS: eventTS,
	})
	if err != nil {
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "写入入库回执失败", ObjectID: objectID}
	}
	if !inserted {
		return kbReingestItemResult{EventID: id, Status: "already_stored", Reason: "该编号已存在回执，跳过重复写入", ObjectID: objectID}
	}
	if err := store.addProvenanceTx(tx, objectID, ev.Source, ev.Ref, ev.MsgID, eventTS); err != nil {
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "写入来源记录失败", ObjectID: objectID}
	}
	if err := in.indexObjectTx(tx, obj, ev); err != nil {
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "写入搜索索引失败", ObjectID: objectID}
	}
	var ingestPersonID string
	if obj.Kind == kbKindChat && personHandleHash != "" {
		ingestPersonID, err = in.upsertIngestPersonTx(tx, ev, objectID, personHandleHash, now)
		if err != nil {
			return kbReingestItemResult{EventID: id, Status: "failed", Reason: "更新人物关联失败", ObjectID: objectID}
		}
	}
	var ingestItemIDs []string
	if obj.Kind == kbKindChat {
		ingestItemIDs, err = in.upsertFeishuItemsTx(tx, ev, objectID, obj.Title, now, kbItemNoTag)
		if err != nil {
			return kbReingestItemResult{EventID: id, Status: "failed", Reason: "更新文档关联失败", ObjectID: objectID}
		}
	}
	if err := tx.Commit(); err != nil {
		return kbReingestItemResult{EventID: id, Status: "failed", Reason: "提交事务失败", ObjectID: objectID}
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
	if err := in.rebuildObjectFileForObject(objectID); err != nil {
		log.Printf("knowledge-base: reingest rebuild object file %s: %v", objectID, err)
		return kbReingestItemResult{
			EventID:  id,
			Status:   "stored",
			Reason:   "已入库并建搜索索引，归档文件刷新失败（重放可修复）",
			ObjectID: resultObjectID,
		}
	}
	return kbReingestItemResult{EventID: id, Status: "stored", ObjectID: resultObjectID}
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

func (in *kbIngest) isRefExpiredPurged(ctx context.Context, objectID, source, ref string, createdAt int64) (bool, error) {
	var exists int
	if err := in.engine.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM kb_objects WHERE object_id=?)`, objectID).Scan(&exists); err != nil {
		return false, err
	}
	if exists == 1 {
		return false, nil
	}
	var expired int
	err := in.engine.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM kb_outbox WHERE source=? AND ref=? AND status=? AND created_at>=?)`,
		source, ref, kbOutboxExpired, createdAt,
	).Scan(&expired)
	return expired == 1, err
}
