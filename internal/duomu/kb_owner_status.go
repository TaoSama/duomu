package duomu

import (
	"context"
	"errors"
)

// Only stable, allowlisted diagnostics cross the node boundary. Raw SQLite,
// filesystem and tunnel errors can contain paths or private configuration.
type kbOwnerIssue struct {
	code    string
	message string
}

func (i *kbOwnerIssue) Error() string { return i.message }

var (
	errKBProcessingPaused = &kbOwnerIssue{"processing_paused", "知识库自动处理已暂停"}
	errKBMarkerMissing    = &kbOwnerIssue{"marker_missing", "未找到知识库运行目录或归属文件"}
	errKBMarkerInvalid    = &kbOwnerIssue{"marker_invalid", "无法读取知识库归属文件"}
	errKBMarkerFrozen     = &kbOwnerIssue{"frozen", "知识库已冻结，请核对迁移进度"}
	errKBCatalogMissing   = &kbOwnerIssue{"catalog_missing", "知识库数据库缺失或为空"}
	errKBCatalogOpen      = &kbOwnerIssue{"catalog_open", "无法打开知识库数据库，请检查存储和数据库版本"}
	errKBOwnerMismatch    = &kbOwnerIssue{"epoch_mismatch", "知识库归属文件与预期代次不符"}
	errKBBudgetIssue      = &kbOwnerIssue{"recovery_conflict", errKBRecoveryConflict.Error()}
	kbOwnerIssues         = []*kbOwnerIssue{errKBProcessingPaused, errKBBudgetIssue, errKBMarkerMissing, errKBMarkerInvalid, errKBMarkerFrozen, errKBCatalogMissing, errKBCatalogOpen, errKBOwnerMismatch}
)

func kbOwnerProblem(err error) (string, string) {
	var issue *kbOwnerIssue
	if errors.As(err, &issue) {
		return issue.code, issue.message
	}
	if errors.Is(err, errKBRecoveryConflict) {
		return errKBBudgetIssue.code, errKBBudgetIssue.message
	}
	if errors.Is(err, errKBOwnerGeneration) {
		return errKBOwnerMismatch.code, errKBOwnerGeneration.Error()
	}
	return "", ""
}

type kbIngestionStatus struct {
	Paused   bool  `json:"paused,omitempty"`
	Known    bool  `json:"known"`
	Pending  int64 `json:"pending"`
	Failed   int64 `json:"failed"`
	Retrying int64 `json:"retrying"`
}

func (e *kbEngine) ingestionStatus(ctx context.Context) (kbIngestionStatus, error) {
	var v kbIngestionStatus
	err := e.db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM kb_outbox WHERE status=?),
		(SELECT count(*) FROM kb_outbox WHERE status=?),
		(SELECT count(*) FROM kb_outbox WHERE status=? AND attempt>0)`,
		kbOutboxFailed, kbOutboxPending, kbOutboxPending).Scan(&v.Failed, &v.Pending, &v.Retrying)
	v.Known = err == nil
	return v, err
}
