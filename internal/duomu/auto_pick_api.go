package duomu

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

func (s *Server) superCancelAutoPick(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if !decode(w, r, &body) {
		return
	}
	id := strings.TrimSpace(body.ID)
	sp := s.currentSuper()
	sp.mu.Lock()
	entry, index := sp.entryLocked(id)
	if entry == nil || entry.AutoPick == nil {
		sp.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{"error": "倒计时已结束或不存在"})
		return
	}
	if status, _, err := sp.entryOutcomeLocked(entry, index); err != nil || status != decisionOpen {
		sp.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{"error": "已经处理过了"})
		return
	}
	if entry.AutoPick.State == autoPickCancelled {
		sp.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id, "already_cancelled": true})
		return
	}
	if entry.AutoPick.State != autoPickScheduled {
		sp.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{"error": "倒计时已结束或不存在"})
		return
	}
	if err := sp.cancelAutoPickLocked(id, "user-cancel", sp.now()); err != nil {
		sp.mu.Unlock()
		queuedWriteError(w, err)
		return
	}
	sp.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

func (s *Server) superCorrectAutoPick(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID     string `json:"id"`
		Choice string `json:"choice"`
	}
	if !decode(w, r, &body) {
		return
	}
	sp := s.currentSuper()
	sp.mu.Lock()
	entry, _ := sp.entryLocked(strings.TrimSpace(body.ID))
	if entry == nil || entry.AutoPick == nil || entry.AutoPick.State != autoPickFired || entry.AutoPick.Correction != nil || !entry.AutoPick.InvalidatedAt.IsZero() {
		sp.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{"error": "没有可改选的自动选择"})
		return
	}
	choice := strings.TrimSpace(body.Choice)
	if !slices.Contains(cleanOptions(entry.Options), choice) {
		sp.mu.Unlock()
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "没有这个选项"})
		return
	}
	original := sp.latestAutoPickTriggerLocked(entry)
	now := sp.now()
	updated := cloneAutoPickEntry(entry)
	updated.AutoPick.Correction = &AutoPickCorrection{Choice: choice, At: now}
	changes := &autoPickChanges{Entries: []*Entry{updated}}
	mode := "correction"
	attempted := original == nil || !original.FirstDeliveryAttemptAt.IsZero()
	if !attempted {
		mode = "replaced"
		cp := *original
		cp.Status = "ignored"
		changes.Triggers = []*Trigger{&cp}
	}
	instruction := "The original auto-pick trigger had a delivery attempt. Re-read what Router actually executed, stop or compensate the reversible parts using the persisted rollback instruction, then apply the new choice."
	if !attempted {
		instruction = "The original auto-pick trigger was cancelled before its first delivery attempt. Apply the new choice; do not assume any automatic action ran."
	}
	prompt := fmt.Sprintf("[Human correction for auto-pick %s]\nOriginal automatic choice: %s\nNew human choice: %s\n\nOriginal question:\n%s\n\nPersisted rollback instruction:\n%s\n\n%s", entry.ID, entry.AutoPick.Choice, choice, clip(entry.Text, 1600), entry.AutoPick.Rollback, instruction)
	trigger, thread := sp.prepareTriggerLocked(autoPickCorrectionSource, mainThread, "you", prompt, "", routerName, entry.ID)
	trigger.Entry = entry.ID
	trigger.AutoPickTimerID = entry.AutoPick.TimerID
	trigger.Immediate = true
	changes.Activity = autoPickActivity("auto-pick-corrected", "人已改选自动选择", entry, now, map[string]string{"old_choice": entry.AutoPick.Choice, "new_choice": choice, "mode": mode, "trigger_id": trigger.ID})
	if err := sp.commitTriggerWithAutoPickLocked(trigger, thread, nil, nil, changes); err != nil {
		sp.mu.Unlock()
		queuedWriteError(w, err)
		return
	}
	sp.wakeRouterLoop()
	sp.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mode": mode, "trigger": trigger.ID})
}

func (s *Server) superAutoPickReceipts(w http.ResponseWriter, r *http.Request) {
	sp := s.currentSuper()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	query := r.URL.Query()
	if !query.Has("after") {
		var cursor int64
		if err := sp.db.QueryRow(`SELECT COALESCE(MAX(data->>'$.auto_pick.receipt_seq'),0) FROM entries WHERE ` + autoPickFiredWhere + ` AND data->>'$.auto_pick.receipt_seq' IS NOT NULL`).Scan(&cursor); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"receipts": []AutoPickReceipt{}, "cursor": cursor, "has_more": false})
		return
	}
	after, err := strconv.ParseInt(query.Get("after"), 10, 64)
	if err != nil || after < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "after must be a non-negative integer"})
		return
	}
	const pageSize = 50
	rows, err := sp.db.Query(`SELECT data->>'$.auto_pick.receipt_seq',data FROM entries WHERE `+autoPickFiredWhere+` AND data->>'$.auto_pick.receipt_seq' > ? ORDER BY data->>'$.auto_pick.receipt_seq' LIMIT ?`, after, pageSize+1)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	defer rows.Close()
	receipts := []AutoPickReceipt{}
	for rows.Next() {
		var cursor int64
		var raw string
		if err := rows.Scan(&cursor, &raw); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		var entry Entry
		if err := json.Unmarshal([]byte(raw), &entry); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": fmt.Sprintf("decode auto-pick receipt at %d: %v", cursor, err)})
			return
		}
		if entry.AutoPick == nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": fmt.Sprintf("auto-pick receipt %s has no state", entry.ID)})
			return
		}
		receipts = append(receipts, AutoPickReceipt{ID: entry.ID, Choice: entry.AutoPick.Choice, SettledAt: entry.AutoPick.SettledAt, Cursor: cursor})
	}
	if err := rows.Err(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	hasMore := len(receipts) > pageSize
	if hasMore {
		receipts = receipts[:pageSize]
	}
	cursor := after
	if len(receipts) > 0 {
		cursor = receipts[len(receipts)-1].Cursor
	}
	writeJSON(w, http.StatusOK, map[string]any{"receipts": receipts, "cursor": cursor, "has_more": hasMore})
}
