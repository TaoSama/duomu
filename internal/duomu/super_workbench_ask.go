package duomu

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
)

const (
	privateAskPaneKey   = "private_ask_pane"
	nodeWBPrivateHeader = "X-Duomu-Workbench-Private"
)

func (sp *Super) loadPrivateAskPane() error {
	err := sp.db.QueryRow(`SELECT v FROM kv WHERE k=?`, privateAskPaneKey).Scan(&sp.privateAskPane)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

func (sp *Super) setPrivateAskPaneLocked(pane string) error {
	if pane == sp.privateAskPane {
		return nil
	}
	if pane != "" {
		// The terminal can still contain private text after the next public turn.
		if _, err := sp.db.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO NOTHING`, wbAskScrollbackKey+pane, "1"); err != nil {
			return err
		}
	}
	_, err := sp.db.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, privateAskPaneKey, pane)
	if err == nil {
		sp.privateAskPane = pane
	}
	return err
}

// Keep the question and its reply reference out of Trigger.Text and the
// regular prompt's spill path. A receipt still tracks the public trigger ID.
func (sp *Super) prepareWBAskDelivery(pane string, t *Trigger) (string, bool, bool) {
	if !sp.wbAskDeliveryReady(pane) {
		return "", false, false
	}
	sp.mu.Lock()
	if !tracksDelivery(t, routerName) {
		sp.mu.Unlock()
		return "", false, false
	}
	question, ref, err := sp.wbAskPromptLocked(t)
	if err != nil {
		sp.mu.Unlock()
		log.Printf("workbench ask %s: loading private delivery failed (%T)", t.ID, err)
		return "", false, false
	}
	fresh := sp.routerFresh
	if !sp.beginDeliveryLocked(routerName, pane, []*Trigger{t}, fresh) {
		sp.mu.Unlock()
		return "", false, false
	}
	// Preserve the privacy boundary even when the hub restarts mid-turn.
	if err := sp.setPrivateAskPaneLocked(pane); err != nil {
		log.Printf("workbench ask %s: saving private Router turn failed (%T)", t.ID, err)
		sp.finishDeliveryLocked(routerName, []*Trigger{t}, true, "")
		sp.mu.Unlock()
		return "", false, false
	}
	sp.mu.Unlock()
	return sp.wbAskDeliveryPrompt(t, question, ref, fresh), fresh, true
}

func (sp *Super) wbAskDeliveryReady(pane string) bool {
	machine := machineOf(pane)
	if machine == "" {
		return true
	}
	m, err := sp.s.herdr.machine(machine)
	return err == nil && m.wbPrivate
}

func (sp *Super) wbAskDeliveryPrompt(t *Trigger, question, ref string, fresh bool) string {
	var b strings.Builder
	if fresh {
		b.WriteString(sp.sessionStart())
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "%s%s · %s · %s\n", singleEventMark, t.ID, t.Source, t.At.Format("15:04"))
	fmt.Fprintf(&b, "%s%s` and its text on stdin. Keep the question, its source data, and any answers in this turn. Do not use ordinary replies, send this content externally, delegate it, or save it to memory.\n\n", wbAskPromptIntro, ref)
	b.WriteString(indent(strings.TrimSpace(question), "  "))
	b.WriteByte('\n')
	return b.String()
}

func logDeliveryError(target string, trigger *Trigger, err error) {
	if trigger.Source == wbAskSource {
		log.Printf("deliver private workbench ask %s: %T", trigger.ID, err)
		return
	}
	log.Printf("deliver to %s: %v", target, err)
}

// The numeric event ID is a receipt reference only. Reject it as an answer
// destination even after the event has left the recent in-memory window.
func (sp *Super) wbAskPublicRef(ref string) (bool, error) {
	n := idNum(ref)
	if n <= 0 || ref != "t"+strconv.FormatInt(n, 10) {
		return false, nil
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	t, err := sp.deliveryTriggerLocked(ref)
	return t != nil && t.Source == wbAskSource, err
}

func (s *Server) wbAskReply(w http.ResponseWriter, ref, text string) {
	sup := s.currentSuper()
	sup.mu.Lock()
	err := sup.wbAskAppendReplyLocked(ref, text)
	sup.mu.Unlock()
	switch {
	case errors.Is(err, errWBAskReplyUnavailable):
		writeJSON(w, 404, map[string]any{"error": "工作台私有回复引用不可用"})
	case err != nil:
		log.Printf("workbench ask: private reply could not be saved (%T)", err)
		writeJSON(w, 500, map[string]any{"error": "无法保存工作台私有回复"})
	default:
		writeJSON(w, 200, map[string]any{"ok": true})
	}
}
