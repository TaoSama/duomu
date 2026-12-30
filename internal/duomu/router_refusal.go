package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/url"
	"os"
	"strings"
)

type claudeEvidence struct {
	Stop     turnState `json:"stop,omitempty"`
	NoAction bool      `json:"no_action"`
	Empty    bool      `json:"empty,omitempty"`
}

// Only an unclassified diagnostic may fall back to the empty-turn notice.
func noSpecificFailure(msg string, kind agentStop) bool {
	if msg == "" {
		return true
	}
	_, explicit := extractExplicitHTTPStatus(msg)
	return kind == stopBlip && !explicit &&
		!routerServerBackoffErrRe.MatchString(msg) && !routerQuickTransientErrRe.MatchString(msg) &&
		!routerPermanentErrRe.MatchString(msg) && !isRegionRestrictedError(msg)
}

func (sp *Super) settleRefusalLocked(turn *routerTurn, session string, evidence claudeEvidence) bool {
	var requests []*Trigger
	for _, id := range turn.Triggers {
		t, err := sp.deliveryTriggerLocked(id)
		if err != nil {
			log.Printf("read Router request %s: %v", id, err)
			continue
		}
		if larkChatRequest(t) && t.Status == "delivered" {
			snapshot := *t
			requests = append(requests, &snapshot)
		}
	}
	var unanswered []*Entry
	if evidence.Stop == turnRefused {
		_, unanswered = sp.quietChatTurnLocked(turn)
	}
	if len(unanswered) == 0 && len(requests) == 0 {
		return false
	}
	target := sp.routerRestartSelectionLocked()
	retry := evidence.Stop == turnRefused && evidence.NoAction && !turn.Failed && turn.Retries == 0 && !turn.RefusalRetried && turn.HandoffTrigger == "" &&
		len(turn.PromiseActions) == 0 && len(unanswered) == len(turn.Triggers) &&
		!sp.routerLaunching && sp.closingRetiredRouters[target.Machine] == nil && sp.routerFallback.Intent == nil && sp.routerFallback.PendingTail == nil &&
		sp.routerSwitch == nil && sp.dream == nil && !sp.st.Settings.Paused && kinds[target.Kind] == "claude"
	progress := routerProgress{fresh: sp.routerFresh}
	if retry {
		next := *turn
		next.Failed, next.RefusalRetried = true, true
		progress.turn = &next
	}
	rows := make([]*Entry, 0, len(unanswered))
	for _, e := range unanswered {
		row := *e
		row.ModelRefused = true
		rows = append(rows, &row)
	}
	if !sp.saveChatTurnLocked(progress, rows) {
		return true
	}
	sp.routerProblem = ""
	if retry {
		target.pane, target.session, target.requestedAt, target.skipHandover = turn.Pane, session, sp.now(), true
		sp.routerSwitch = &target
		sp.wakeRouterLoop()
	}
	if len(requests) > 0 {
		sp.mu.Unlock()
		for _, request := range requests {
			sp.notifyLarkNoAnswer(request)
		}
		sp.mu.Lock()
	}
	return true
}

func (s *Server) refusalEvidence(ctx context.Context, pane, session string, ids []string) claudeEvidence {
	local, machine := split(pane)
	if machine == "" {
		return s.claudeTurnEvidence(session, ids)
	}
	client, err := s.herdr.Client(machine)
	if err != nil {
		return claudeEvidence{}
	}
	q := url.Values{"refusal_session": {session}, "event": ids}
	var result claudeEvidence
	if err := nodeJSON(ctx, client, "GET", "/api/panes/"+url.PathEscape(local)+"/logged?"+q.Encode(), nil, &result); err != nil {
		return claudeEvidence{}
	}
	return result
}

// Only the delivered batch can authorize a retry. A later input must not
// hide an earlier tool call or attach a stale refusal to a new request.
func (s *Server) claudeTurnEvidence(session string, ids []string) claudeEvidence {
	path, _ := s.findTranscript("claude", "id", session, "", "")
	f, err := os.Open(path)
	if err != nil {
		return claudeEvidence{}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return claudeEvidence{}
	}
	data, _, err := readPromptLog(f, info.Size(), -promptLogTail)
	if err != nil || len(ids) == 0 || !bytes.HasSuffix(data, []byte("\n")) {
		return claudeEvidence{}
	}
	tr := newTranscript(path, "claude")
	probe := []byte(`\n` + receiptProbe(ids[0]))
	matched := 0
	for line := range bytes.SplitSeq(bytes.TrimSuffix(data, []byte("\n")), []byte("\n")) {
		if matched == 0 && !bytes.Contains(line, probe) {
			continue
		}
		if !json.Valid(line) {
			return claudeEvidence{}
		}
		n := len(tr.msgs)
		tr.claudeLine(line)
		for _, m := range tr.msgs[n:] {
			if m.Kind != "user" || m.compact {
				continue
			}
			before := matched
			for matched < len(ids) && strings.Contains(m.Text, "\n"+receiptProbe(ids[matched])) {
				matched++
			}
			if matched > 0 && matched == before && !strings.HasPrefix(m.Text, routerRetryMark) {
				return claudeEvidence{}
			}
		}
		if matched == 0 {
			tr = newTranscript(path, "claude")
		}
	}
	if matched != len(ids) {
		return claudeEvidence{}
	}
	result := claudeEvidence{Stop: tr.claudeStop, NoAction: !tr.unknownAction, Empty: !tr.unknownAction}
	for _, m := range tr.msgs {
		if m.Kind == "user" {
			continue
		}
		result.Empty = false
		if m.Kind == "assistant" {
			continue
		}
		if m.Kind != "tool" || !m.ToolDone || (m.Name != "Read" && m.Name != "Glob" && m.Name != "Grep") {
			result.NoAction = false
		}
	}
	return result
}
