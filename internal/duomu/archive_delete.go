package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
)

const nodeArchiveDeletePath = "/api/node/archive-delete"
const nodeArchiveSizePath = "/api/node/archive-size"
const archiveDeleteTimeout = 20 * time.Second
const archiveEndingGrace = time.Minute

var errArchiveOccupied = errors.New("会话被占用")
var errArchiveOffline = errors.New("电脑离线")
var errArchiveIdentity = errors.New("无法确认归档会话的磁盘记录")

type archiveUserError string

func (e archiveUserError) Error() string { return string(e) }

type archiveDeleteResult struct {
	ID      string `json:"id"`
	Session string `json:"session,omitempty"`
	Kind    string `json:"kind,omitempty"`
	Machine string `json:"machine,omitempty"`
	Status  string `json:"status"`
	Bytes   *int64 `json:"bytes,omitempty"`
	Message string `json:"message,omitempty"`
}

func (s *Server) deleteArchivePlan(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Token string `json:"token"`
	}
	if !decode(w, r, &request) {
		return
	}
	plan, ok := s.archivePlans.take(request.Token, s.deletionPlanOwner(r))
	if !ok {
		writeJSON(w, 409, map[string]string{"error": "删除清单已失效，请重新确认"})
		return
	}
	send, err := machineReportFrames(w)
	if err != nil {
		log.Printf("start archive deletion: %v", err)
		return
	}
	for _, target := range plan.targets {
		if r.Context().Err() != nil {
			return
		}
		// Once a node starts deleting, allow it and the hub to record the
		// result even if the browser disconnects before receiving the frame.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), archiveDeleteTimeout)
		result := s.deleteArchiveTarget(ctx, target)
		cancel()
		if err := send(map[string]any{"progress": result}); err != nil {
			log.Printf("send archive deletion progress: %v", err)
			return
		}
	}
	if err := send(map[string]bool{"done": true}); err != nil {
		log.Printf("finish archive deletion: %v", err)
	}
}

func (s *Server) deleteArchiveTarget(ctx context.Context, target archiveTarget) archiveDeleteResult {
	s.archiveChangeMu.Lock()
	defer s.archiveChangeMu.Unlock()
	entry := target.entry
	if target.offline {
		return archiveDeleteFailure(entry.ID, errArchiveOffline)
	}
	if err := s.currentDeleteArchive(ctx, entry); err != nil {
		return archiveDeleteFailure(entry.ID, err)
	}
	if entry.Machine == "" {
		result := s.deleteLocalArchive(ctx, entry)
		if result.Status != "deleted" {
			return result
		}
		return s.finishArchiveDeletion(ctx, entry, result)
	}
	device, ok := s.archiveDevices()[entry.Machine]
	if !ok || s.herdr == nil {
		return archiveDeleteFailure(entry.ID, errArchiveOffline)
	}
	if !device.CreatedAt.Equal(target.machinePair) {
		return archiveDeleteFailure(entry.ID, errors.New("这台电脑的配对已变化，请重新确认"))
	}
	client, err := s.herdr.Client(entry.Machine)
	if err != nil {
		return archiveDeleteFailure(entry.ID, errArchiveOffline)
	}
	var result archiveDeleteResult
	if err := nodeJSON(ctx, client, http.MethodPost, nodeArchiveDeletePath, entry, &result); err != nil {
		var status *nodeStatusError
		if errors.As(err, &status) && status.Code == http.StatusNotFound {
			return archiveDeleteFailure(entry.ID, errors.New("这台电脑的 Duomu 版本不支持删除归档"))
		}
		log.Printf("delete archive on %q: %v", entry.Machine, err)
		if _, down := s.herdr.machine(entry.Machine); down != nil {
			return archiveDeleteFailure(entry.ID, errArchiveOffline)
		}
		return archiveDeleteFailure(entry.ID, errors.New("电脑未返回删除结果，请重新确认后重试"))
	}
	result.ID = entry.ID
	if result.Status != "deleted" {
		return result
	}
	return s.finishArchiveDeletion(ctx, entry, result)
}

func archiveDeleteFailure(id string, err error) archiveDeleteResult {
	result := archiveDeleteResult{ID: id, Status: "failed", Message: err.Error()}
	switch {
	case errors.Is(err, errArchiveOffline):
		result.Status = "offline"
	case errors.Is(err, errArchiveOccupied):
		result.Status = "occupied"
	}
	return result
}

func (s *Server) nodeArchiveSize(w http.ResponseWriter, r *http.Request) {
	var entry sessionLifecycle
	if !decode(w, r, &entry) {
		return
	}
	size, err := s.archivedEngineSize(r.Context(), entry)
	if err != nil {
		writeJSON(w, 409, map[string]string{"error": "无法读取占用空间"})
		return
	}
	writeJSON(w, 200, size)
}

func (s *Server) nodeArchiveDelete(w http.ResponseWriter, r *http.Request) {
	var entry sessionLifecycle
	if !decode(w, r, &entry) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), archiveDeleteTimeout-2*time.Second)
	defer cancel()
	writeJSON(w, 200, s.deleteLocalArchive(ctx, entry))
}

func validDeleteArchive(entry sessionLifecycle) bool {
	id, err := uuid.Parse(entry.Session)
	return err == nil && id.String() == entry.Session && externalKinds[entry.Kind] == entry.Kind &&
		entry.Kind != "" && (!entry.ArchivedAt.IsZero() || !entry.NativeAt.IsZero())
}

func (s *Server) archivedEngineSize(ctx context.Context, entry sessionLifecycle) (int64, error) {
	if !validDeleteArchive(entry) {
		return 0, errArchiveIdentity
	}
	switch entry.Kind {
	case "claude":
		return s.archivedClaudeSize(ctx, entry)
	case "codex":
		return s.archivedCodexSize(ctx, entry)
	case "agy":
		return s.archivedAgySize(ctx, entry)
	}
	return 0, errArchiveIdentity
}

func (s *Server) deleteLocalArchive(ctx context.Context, entry sessionLifecycle) archiveDeleteResult {
	s.archiveNodeMu.Lock()
	defer s.archiveNodeMu.Unlock()
	if !validDeleteArchive(entry) {
		return archiveDeleteFailure(entry.ID, errArchiveIdentity)
	}
	if err := s.checkArchiveAgent(ctx, entry); err != nil {
		return archiveDeleteFailure(entry.ID, err)
	}
	size, sizeErr := s.archivedEngineSize(ctx, entry)
	var err error
	switch entry.Kind {
	case "claude":
		err = s.deleteArchivedClaude(ctx, entry)
	case "codex":
		err = s.deleteArchivedCodex(ctx, entry)
	case "agy":
		err = s.deleteArchivedAgy(ctx, entry)
	}
	if err != nil {
		log.Printf("delete archived %s session: %v", entry.Kind, err)
		return archiveDeleteFailure(entry.ID, archivePublicError(err))
	}
	s.nativeIndex.invalidate()
	if err := s.deleteLocalSessionSearchIndex(entry.Kind, entry.Session); err != nil {
		log.Printf("delete archived %s search index: %v", entry.Kind, err)
		return archiveDeleteFailure(entry.ID, errors.New("会话文件已删除，但搜索索引清理失败，请重试"))
	}
	forgetDesktopRows()
	forgetExternal()
	forgetArchived()
	forgetPinned()
	forgetLocalTitles()
	result := archiveDeleteResult{ID: entry.ID, Status: "deleted"}
	if sizeErr == nil {
		result.Bytes = &size
	}
	return result
}

func archivePublicError(err error) error {
	var actionable archiveUserError
	switch {
	case errors.Is(err, errArchiveOccupied):
		return errArchiveOccupied
	case errors.As(err, &actionable):
		return actionable
	case errors.Is(err, errArchiveVersion):
		return errArchiveVersion
	default:
		return archiveUserError("电脑未能完成删除，请检查会话记录后重试")
	}
}

func (s *Server) checkArchiveAgent(ctx context.Context, entry sessionLifecycle) error {
	if s.headless.running(entry.Session) {
		return errArchiveOccupied
	}
	if s.herdr == nil {
		return errors.New("无法确认电脑上的会话状态")
	}
	var listed struct {
		Agents []Agent `json:"agents"`
	}
	raw, err := s.herdr.local.conn.call(ctx, "agent.list", nil)
	if err != nil || json.Unmarshal(raw, &listed) != nil || listed.Agents == nil {
		return errors.New("无法确认电脑上的会话状态")
	}
	cwd := entry.Cwd
	if cwd != "" {
		resolved, err := filepath.EvalSymlinks(cwd)
		if err == nil {
			cwd = resolved
		} else if !errors.Is(err, os.ErrNotExist) {
			return errArchiveOccupied
		}
	}
	check := autoArchiveCheck{Session: entry.Session, Kind: entry.Kind, Cwd: cwd}
	if archiveAgentUncertain(check, listed.Agents) {
		return errArchiveOccupied
	}
	return nil
}

func (s *Server) finishArchiveDeletion(ctx context.Context, entry sessionLifecycle, result archiveDeleteResult) archiveDeleteResult {
	// A pre-delete inventory must not reinsert the record.
	s.nativeInventory.Lock()
	defer s.nativeInventory.Unlock()
	s.nativeInventory.revision++
	s.nativeInventory.at, s.nativeInventory.retryAt = time.Time{}, time.Time{}
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	s.archiveEndingsMu.Lock()
	defer s.archiveEndingsMu.Unlock()
	delKey := sessionKey(entry.Machine, entry.Kind, entry.Session)
	s.markSessionSearchDeleted(delKey)
	if err := s.removeArchiveMetadata(save, entry); err != nil {
		log.Printf("remove deleted archive metadata: %v", err)
		return archiveDeleteFailure(entry.ID, errors.New("文件已删除，但列表更新失败，请重试"))
	}
	// watchEndings waits for consecutive missing snapshots. Drop a late
	// ending report from a pane that was already gone when we deleted it.
	now := time.Now()
	for key, until := range s.archiveEndings {
		if !now.Before(until) {
			delete(s.archiveEndings, key)
		}
	}
	if s.archiveEndings == nil {
		s.archiveEndings = map[string]time.Time{}
	}
	s.archiveEndings[sessionKey(entry.Machine, entry.Kind, entry.Session)] = now.Add(archiveEndingGrace)
	if entry.Machine != "" {
		remoteExternal.dropSession(entry.Machine, entry.Kind, entry.Session)
	}
	s.markSessionSearchDeleted(sessionKey(entry.Machine, entry.Kind, entry.Session))
	result.Session, result.Kind, result.Machine = entry.Session, entry.Kind, entry.Machine
	s.lifecycleVersion.Add(1)
	return result
}

func (s *Server) removeArchiveMetadata(ctx context.Context, entry sessionLifecycle) error {
	s.marks.Lock()
	defer s.marks.Unlock()
	if err := s.loadMarksLocked(ctx); err != nil {
		return err
	}
	history.Lock()
	defer history.Unlock()
	s.loadHistory()
	next := make([]*Ended, 0, len(history.list))
	for _, item := range history.list {
		if item == nil || item.Machine != entry.Machine || item.Session != entry.Session || externalKinds[item.Kind] != entry.Kind {
			next = append(next, item)
		}
	}
	tx, err := s.sup.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	key := sessionKey(entry.Machine, entry.Kind, entry.Session)
	row, err := tx.ExecContext(ctx, "DELETE FROM session_lifecycle WHERE id=?", entry.ID)
	if err != nil {
		return err
	}
	if n, err := row.RowsAffected(); err != nil || n != 1 {
		return fmt.Errorf("archive metadata remove: %d rows, error %v", n, err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM session_auto_archive WHERE key=?", key); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM terminal_tails WHERE session_key=?", key); err != nil {
		return err
	}
	if err := deleteSessionSearchStateTx(ctx, tx, key); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO search_session_deleted(session_key, deleted_at) VALUES (?, ?)`, key, time.Now().UnixMilli()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM search_session_refs WHERE session_key=?`, key); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM search_session_delete_outbox WHERE session_key=?`, key); err != nil {
		return err
	}
	marks := maps.Clone(s.marks.m)
	if _, ok := marks[key]; ok {
		delete(marks, key)
		if err := saveArchiveKV(ctx, tx, "session_marks", marks); err != nil {
			return err
		}
	}
	if len(next) != len(history.list) {
		if err := saveArchiveKV(ctx, tx, "ended_sessions", next); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.marks.m, history.list = marks, next
	s.getSessionIndexer().invalidateStatsCache()
	return nil
}

func saveArchiveKV(ctx context.Context, tx *sql.Tx, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO kv(k,v) VALUES (?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v", key, string(raw))
	return err
}
