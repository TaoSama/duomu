package duomu

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
)

const deferredPendingKey = "deferred_pending"

func (st *State) isDeferred(id string) bool {
	return slices.Contains(st.Deferred, id)
}

func (st *State) withoutDeferred(remove func(string) bool) []string {
	if !slices.ContainsFunc(st.Deferred, remove) {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(st.Deferred), remove)
}

func (st *State) pinCount() int {
	count := len(st.Pinned)
	for _, id := range st.Deferred {
		if !slices.Contains(st.Pinned, id) {
			count++
		}
	}
	return count
}

func deferredAnswerID(entry *Entry) string {
	if entry == nil {
		return ""
	}
	return chatQuote(entry)
}

func (sp *Super) applyDeferredLocked(next []string) {
	if next == nil {
		return
	}
	for _, id := range sp.st.Deferred {
		if !slices.Contains(next, id) && !sp.heldLocked(id) {
			delete(sp.heldCache, id)
		}
	}
	sp.st.Deferred = next
}

func writeDeferredTx(tx *sql.Tx, next []string) error {
	if next == nil {
		return nil
	}
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, deferredPendingKey, string(data))
	return err
}

func (sp *Super) setDeferredPending(id string, deferCard bool) (int, bool, error) {
	sp.mu.Lock()
	defer sp.mu.Unlock()

	e, idx, err := sp.lookupEntryLocked(id)
	if err != nil {
		return 0, false, err
	}
	if !askEntry(e) {
		return http.StatusBadRequest, false, nil
	}
	status, _, err := sp.entryOutcomeLocked(e, idx)
	if err != nil {
		return 0, false, err
	}
	if status != decisionOpen {
		return http.StatusConflict, false, nil
	}
	if sp.st.isDeferred(id) == deferCard {
		return http.StatusOK, false, nil
	}
	if deferCard && sp.st.pinCount() >= maxPinned && !slices.Contains(sp.st.Pinned, id) {
		return http.StatusUnprocessableEntity, false, nil
	}

	next := slices.Clone(sp.st.Deferred)
	var changes *autoPickChanges
	var resumed *Entry
	var held []string
	now := sp.now()
	if deferCard {
		next = append(next, id)
		changes = sp.autoPickCancellationChangesLocked(id, "defer", now)
	} else {
		next = slices.DeleteFunc(next, func(key string) bool { return key == id })
		if askExpired(e, now) {
			cp := *e
			cp.ResumedAt = &now
			resumed = &cp
		}
	}
	if !sp.heldLocked(id) {
		held = append(slices.Clone(sp.st.Held), id)
	}
	tx, err := sp.db.Begin()
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()
	if err := writeStateSeq(tx, sp.st.Seq); err != nil {
		return 0, false, err
	}
	// The card can be visible over SSE before the normal state flush.
	if resumed != nil {
		e = resumed
	}
	if changes == nil || len(changes.Entries) == 0 {
		if err := writeEntry(tx, e); err != nil {
			return 0, false, err
		}
	}
	if err := changes.writeTx(tx); err != nil {
		return 0, false, err
	}
	if err := writeDeferredTx(tx, next); err != nil {
		return 0, false, err
	}
	if held != nil {
		if err := writeHeldTx(tx, held); err != nil {
			return 0, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, false, err
	}
	sp.applyDeferredLocked(next)
	if held != nil {
		sp.st.Held = held
	}
	if resumed != nil {
		if idx >= 0 {
			sp.st.Entries[idx] = resumed
		}
		delete(sp.heldCache, id)
		delete(sp.pinnedCache, id)
	}
	sp.applyAutoPickChangesLocked(changes)
	syncTaskIndex := false
	if task := sp.taskForDecisionLocked(id); task != nil && task.ClosedAt.IsZero() {
		sp.refreshTaskIndexLocked(now)
		syncTaskIndex = true
	}
	sp.changed()
	return http.StatusOK, syncTaskIndex, nil
}

func writeHeldTx(tx *sql.Tx, held []string) error {
	data, err := json.Marshal(held)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO kv(k,v) VALUES('held',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, string(data))
	return err
}

func (s *Server) superDeferPending(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID       string          `json:"id"`
		Deferred *bool           `json:"deferred"`
		Pane     json.RawMessage `json:"pane"`
	}
	if !decode(w, r, &body) {
		return
	}
	id := strings.TrimSpace(body.ID)
	if id == "" || id == "pane" || strings.HasPrefix(id, "pane:") || body.Pane != nil || body.Deferred == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请选择一条对话确认卡"})
		return
	}
	status, syncTaskIndex, err := s.sup.setDeferredPending(id, *body.Deferred)
	switch {
	case err != nil:
		queuedWriteError(w, err)
	case status == http.StatusOK:
		if syncTaskIndex {
			s.sup.triggerRouterSync()
		}
		writeJSON(w, status, map[string]any{"ok": true, "deferred": *body.Deferred})
	case status == http.StatusUnprocessableEntity:
		writeJSON(w, status, map[string]any{"error": "钉住数量已达上限"})
	case status == http.StatusConflict:
		writeJSON(w, status, map[string]any{"error": "这条确认已经处理"})
	default:
		writeJSON(w, status, map[string]any{"error": "请选择一条对话确认卡"})
	}
}
