package duomu

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
)

// ---------------------------------------------------------------- API

// superDecision: where a decision is and whether it is still open, by its
// id or by a pane's dialog.
func (s *Server) superDecision(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	sp := s.sup
	sp.mu.Lock()
	var d *Decision
	var readErr error
	if id := q.Get("id"); id != "" {
		d, readErr = sp.decisionResultLocked(id)
	} else if pane := q.Get("pane"); pane != "" {
		d = sp.decisionForPaneLocked(pane)
	}
	sp.mu.Unlock()
	if readErr != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "决策状态暂时读取失败，请稍后重试"})
		return
	}
	if d == nil {
		writeJSON(w, 404, map[string]any{"error": "没有这个决策"})
		return
	}
	writeJSON(w, 200, d)
}

// superDecide answers a decision with one of its choices, word for word: a
// button on a system notification, pressed without opening the page. A
// decision already settled, or a dialog that changed since, is not answered
// (409): the page opens instead.
func (s *Server) superDecide(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID     string `json:"id"`
		Pane   string `json:"pane"`
		Sig    string `json:"sig"` // the dialog the notification showed
		Choice string `json:"choice"`
		Reply  string `json:"reply"`
	}
	if !decode(w, r, &body) {
		return
	}
	choice := oneLine(body.Choice)
	reply := strings.TrimSpace(body.Reply)
	sp := s.sup
	pane, sig := body.Pane, body.Sig
	if body.ID != "" {
		// Checked and answered under one lock: the button and the page may
		// both answer at once.
		sp.mu.Lock()
		if e, _ := sp.entryLocked(body.ID); e != nil && e.Tone == "leader-decision" {
			if !s.humanLeaderAction(w, r) {
				sp.mu.Unlock()
				return
			}
			entryID, err := sp.answerLeaderDecisionLocked(e, choice, "")
			syncTaskIndex := sp.takeTaskIndexSyncNeededLocked()
			sp.mu.Unlock()
			if err == nil && syncTaskIndex {
				sp.triggerRouterSync()
			}
			s.writeLeaderDecisionResult(w, entryID, choice, err)
			return
		}
		d, readErr := sp.decisionResultLocked(body.ID)
		code, out := 0, map[string]any{}
		switch {
		case readErr != nil:
			code, out = http.StatusServiceUnavailable, map[string]any{"error": "决策状态暂时读取失败，请稍后重试"}
		case d == nil:
			code, out = 404, map[string]any{"error": "没有这个决策"}
		case d.Status != decisionOpen:
			code, out = 409, map[string]any{"error": "已经处理过了", "decision": d}
		case d.Kind == kindCheck:
			if err := sp.dismissLocked(d.ID); err != nil {
				sp.mu.Unlock()
				queuedWriteError(w, err)
				return
			}
			code, out = 200, map[string]any{"ok": true}
		case d.Kind == kindOptions:
			if reply != "" && d.RequireChoice {
				code, out = 422, map[string]any{"error": errLeaderDecisionChoice.Error()}
				break
			}
			if reply != "" {
				if _, _, err := sp.sayAnswerLocked(reply, d.ID, "", "", true); err != nil {
					sp.mu.Unlock()
					queuedWriteError(w, err)
					return
				}
				code, out = 200, map[string]any{"ok": true, "replied": reply}
				break
			}
			index := slices.Index(d.Options, choice)
			if index < 0 {
				index = slices.IndexFunc(d.Options, func(o string) bool { return strings.EqualFold(o, choice) })
			}
			if index < 0 {
				code, out = 400, map[string]any{"error": "没有这个选项"}
				break
			}
			choice = d.Options[index]
			if _, _, err := sp.sayWithImmediateLocked(choice, d.ID, "", "", true); err != nil {
				sp.mu.Unlock()
				queuedWriteError(w, err)
				return
			}
			code, out = 200, map[string]any{"ok": true, "picked": choice}
		case (pane != "" && pane != d.Pane) || (sig != "" && sig != d.Sig):
			code, out = 409, map[string]any{"error": "对话框已经变化"}
		default:
			pane, sig = d.Pane, d.Sig
		}
		syncTaskIndex := sp.takeTaskIndexSyncNeededLocked()
		sp.mu.Unlock()
		if syncTaskIndex {
			sp.triggerRouterSync()
		}
		if code != 0 {
			writeJSON(w, code, out)
			return
		}
	}
	if pane == "" {
		writeJSON(w, 400, map[string]any{"error": "id or pane?"})
		return
	}
	if sig == "" {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "请刷新对话框后再选"})
		return
	}
	picked, err := sp.answerPane(r.Context(), pane, byYou, dialogSelection{Sig: sig, Choice: choice, decisionID: body.ID})
	if err != nil {
		var none noChoiceError
		if errors.Is(err, errDialogNeedsHuman) {
			writeDialogNeedsHuman(w)
		} else if errors.Is(err, errNotAsking) || errors.As(err, &none) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "对话框已经变化，请重新查看后再选"})
		} else {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": "选择结果未确认，请查看终端（" + err.Error() + "）"})
		}
		return
	}
	sp.mu.Lock()
	if name := sp.workerByPaneLocked(pane); name != "" {
		sp.addEntryLocked("event", sp.st.Workers[name].Thread, "你替 "+name+" 选了："+clip(picked, 80), name, "info")
	}
	sp.mu.Unlock()
	writeJSON(w, 200, map[string]any{"ok": true, "picked": picked})
}

// superDecided: the page answered a pane's dialog from its card and says
// which choice it was, so the decision reads "选了 X" afterwards. It only
// names the choice: the dialog counts as answered once it is gone (a send
// that failed leaves it open).
func (s *Server) superDecided(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Pane   string `json:"pane"`
		Choice string `json:"choice"`
	}
	if !decode(w, r, &body) {
		return
	}
	if body.Pane == "" {
		writeJSON(w, 400, map[string]any{"error": "pane?"})
		return
	}
	sp := s.sup
	choice := clip(oneLine(body.Choice), 80)
	sp.push.answered(body.Pane)
	sp.mu.Lock()
	sp.clearMutedAskLocked(body.Pane)
	if e := sp.lastAskLocked(body.Pane); e != nil && e.Ask.Done != nil {
		sp.settleAskLocked(body.Pane, choice, byYou)
	} else if e != nil {
		if sp.picked == nil {
			sp.picked = map[string]Answer{}
		}
		sp.picked[body.Pane] = Answer{Choice: choice, By: byYou, At: time.Now()}
	}
	sp.mu.Unlock()
	writeJSON(w, 200, map[string]any{"ok": true})
}
