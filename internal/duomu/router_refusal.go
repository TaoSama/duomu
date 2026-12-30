package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"os"
	"strings"
)

const (
	claudeFiltered    = "Output blocked by content filtering policy"
	claudeNotRun      = "Not run: the response that made this tool call was stopped by a safety classifier."
	claudeInterrupted = "Interrupted: the response that made this tool call was stopped by a safety classifier while the call was running; it may have partially or fully completed."
)

func claudeRefusal(body string) bool {
	switch strings.TrimPrefix(strings.TrimPrefix(body, "API Error: "), "Error: ") {
	case claudeFiltered, claudeNotRun, claudeInterrupted:
		return true
	}
	return false
}

// Only retry a fully accounted-for main-chat batch. A tool interrupted during
// execution may already have changed external state.
func (sp *Super) settleRefusalLocked(ctx context.Context, turn *routerTurn, session, msg string) bool {
	_, unanswered := sp.quietChatTurnLocked(turn)
	if len(unanswered) == 0 {
		return false
	}
	target := sp.routerRestartSelectionLocked()
	retry := !turn.Failed && !turn.RefusalRetried && len(turn.PromiseActions) == 0 &&
		len(unanswered) == len(turn.Triggers) && !strings.HasSuffix(msg, claudeInterrupted) &&
		kinds[target.Kind] == "claude" && session != ""
	if retry {
		sp.mu.Unlock()
		retry = sp.s.refusalNoAction(ctx, turn.Pane, session, turn.Triggers)
		sp.mu.Lock()
		if sp.routerTurn != turn || sp.routerBusySendingLocked() || sp.routerRestarting || sp.handover != nil || sp.privateAskPane == turn.Pane {
			return true
		}
		_, unanswered = sp.quietChatTurnLocked(turn)
		retry = retry && len(unanswered) == len(turn.Triggers) && sp.routerSwitch == nil && sp.dream == nil &&
			!sp.st.Settings.Paused && sp.routerSwitchSourceLocked(target) && !sp.routerFallbackBlocksLaunchLocked() && !sp.routerFallback.CascadeProbe
	}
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
	if sp.saveChatTurnLocked(progress, rows) {
		sp.routerProblem = ""
		if retry {
			target.pane, target.session, target.requestedAt, target.skipHandover = turn.Pane, session, sp.now(), true
			sp.routerSwitch = &target
			sp.wakeRouterLoop()
		}
	}
	return true
}

func (s *Server) refusalNoAction(ctx context.Context, pane, session string, ids []string) bool {
	local, machine := split(pane)
	if machine == "" {
		return s.claudeNoAction(session, ids)
	}
	client, err := s.herdr.Client(machine)
	if err != nil {
		return false
	}
	q := url.Values{"refusal_session": {session}, "event": ids}
	var result struct {
		NoAction bool `json:"no_action"`
	}
	return nodeJSON(ctx, client, "GET", "/api/panes/"+url.PathEscape(local)+"/logged?"+q.Encode(), nil, &result) == nil && result.NoAction
}

// Anchor at the first delivered event, never at the last user message:
// a later input must not hide a tool call earlier in the same turn.
func (s *Server) claudeNoAction(session string, ids []string) bool {
	path, _ := s.findTranscript("claude", "id", session, "", "")
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return false
	}
	data, _, err := readPromptLog(f, info.Size(), -promptLogTail)
	if err != nil || !bytes.HasSuffix(data, []byte("\n")) {
		return false
	}
	tr := newTranscript(path, "claude")
	matched := 0
	for line := range bytes.SplitSeq(bytes.TrimSuffix(data, []byte("\n")), []byte("\n")) {
		if matched < len(ids) && bytes.Contains(line, []byte(`\n#t`)) {
			input := eventLogText(line)
			for matched < len(ids) && strings.Contains(input, "\n"+receiptProbe(ids[matched])) {
				matched++
			}
		}
		if matched == 0 {
			continue
		}
		if !json.Valid(line) {
			return false
		}
		tr.claudeLine(line)
	}
	for _, m := range tr.msgs {
		switch m.Kind {
		case "assistant", "user":
		case "tool":
			readOnly := m.Name == "Read" || m.Name == "Glob" || m.Name == "Grep"
			notRun := m.Error && m.Output == claudeNotRun
			if !m.ToolDone || (!readOnly && !notRun) {
				return false
			}
		default:
			return false
		}
	}
	return matched > 0 && matched == len(ids)
}
