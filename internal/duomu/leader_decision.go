package duomu

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"
)

func (s *Server) leaderDecisionSay(w http.ResponseWriter, r *http.Request, entry, text, clientID string) bool {
	if entry == "" {
		return false
	}
	sp := s.currentSuper()
	sp.mu.Lock()
	e, _ := sp.entryLocked(entry)
	if e == nil || e.Tone != "leader-decision" {
		sp.mu.Unlock()
		return false
	}
	if !s.humanLeaderAction(w, r) {
		sp.mu.Unlock()
		return true
	}
	entryID, err := sp.answerLeaderDecisionLocked(e, text, clientID)
	syncTaskIndex := sp.takeTaskIndexSyncNeededLocked()
	sp.mu.Unlock()
	if err == nil && syncTaskIndex {
		sp.triggerRouterSync()
	}
	s.writeLeaderDecisionResult(w, entryID, text, err)
	return true
}

var (
	errLeaderDecisionClosed = errors.New("这条确认已经处理")
	errLeaderDecisionChoice = errors.New("请从卡片上选择一项")
)

func (s *Server) writeLeaderDecisionResult(w http.ResponseWriter, entry, choice string, err error) {
	switch {
	case errors.Is(err, errLeaderDecisionClosed):
		leaderHTTPError(w, http.StatusConflict, err.Error())
	case errors.Is(err, errLeaderDecisionChoice):
		leaderHTTPError(w, http.StatusUnprocessableEntity, err.Error())
	case err != nil:
		queuedWriteError(w, err)
	default:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "entry": entry, "picked": strings.TrimSpace(choice)})
	}
}

func (sp *Super) answerLeaderDecisionLocked(e *Entry, text, clientID string) (string, error) {
	entry := e.ID
	if clientID != "" {
		var id string
		err := sp.db.QueryRow(`SELECT id FROM entries WHERE data->>'client_id'=? AND data->'re'->>'entry'=?`, clientID, entry).Scan(&id)
		switch err {
		case nil:
			return id, nil
		case sql.ErrNoRows:
		default:
			return "", err
		}
	}
	run, ok := sp.leaders.runs[e.Ref]
	if !ok || run.Decision != entry || run.State != "waiting_human" {
		return "", errLeaderDecisionClosed
	}
	text = strings.TrimSpace(text)
	if !slices.Contains(e.Options, text) {
		return "", errLeaderDecisionChoice
	}
	now := time.Now()
	mine := &Entry{ID: sp.st.nextID("e"), Role: "user", Thread: mainThread, Text: text, At: now, Re: sp.sayQuoteLocked(entry), ClientID: clientID}
	op := &leaderOp{Actor: run.ID, Request: entry, Action: "decision", State: "prepared", Target: run.ID, Text: "主聊对「" + clip(e.Text, 1000) + "」的确认：" + text}
	op.Answer = &Answer{Choice: text, By: byYou, At: now}
	run.Decision, run.DecisionType, run.State = "", "", run.DecisionFrom
	run.DecisionFrom = ""
	if run.State == "" {
		run.State = "running"
	}
	switch text {
	case leaderStop:
		run.State = "stopping"
		op.Action, op.Target = "stop", ""
	case leaderExtend:
		run.Deadline = now.Add(leaderReviewWindow)
		if run.Pane == "" {
			op.State, op.Target = "confirmed", ""
		}
	}
	if err := sp.saveLeaderLocked(&run, op, mine); err != nil {
		return "", err
	}
	return mine.ID, nil
}

func (sp *Super) leaderDecisionOutcomeLocked(e *Entry, reply *Entry) (string, *Answer) {
	if sp.leaderDecisionPendingLocked(e) {
		return decisionOpen, nil
	}
	if reply != nil {
		return decisionDone, &Answer{Choice: clip(oneLine(humanText(reply.Text)), 80), By: byYou, At: reply.At}
	}
	var raw string
	err := sp.db.QueryRow(`SELECT data FROM leader_ops WHERE actor_instance=? AND request_id=?`, e.Ref, e.ID).Scan(&raw)
	if err == nil {
		var op leaderOp
		err = json.Unmarshal([]byte(raw), &op)
		if err == nil && op.Answer != nil {
			return decisionDone, op.Answer
		}
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		log.Printf("load Leader decision outcome: %v", err)
	}
	return decisionGone, nil
}

func (sp *Super) leaderDecisionPendingLocked(e *Entry) bool {
	run := sp.leaders.runs[e.Ref]
	return run.State == "waiting_human" && run.Decision == e.ID
}
