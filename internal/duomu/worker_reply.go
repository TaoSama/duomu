package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var (
	convReplyRetries = 3
	convReplyWait    = 500 * time.Millisecond
)

func (sp *Super) notifyConvError(w *Worker, text string) {
	sp.notifyConvErrorForTrigger(w, "", text)
}

func (sp *Super) notifyConvErrorForTrigger(w *Worker, trigger, text string) {
	log.Printf("worker %s: %s", w.Name, text)
	sp.mu.Lock()
	sp.notifyConvErrorLocked(w, trigger, text)
	sp.mu.Unlock()
}

func (sp *Super) notifyConvErrorNoRetry(w *Worker, text string) {
	sp.notifyConvErrorForTrigger(w, "", text)
}

func (sp *Super) notifyConvErrorLocked(w *Worker, trigger, text string) {
	e := sp.addEntryReplyLocked("collie", mainThread, text, w.Name, "error", nil, nil, true)
	if e != nil && trigger != "" {
		e.RetryTrigger = trigger
		e.RetryExt = extIDFromConv(w.Conv)
		e.RetryConv = w.Conv
	}
}

// convFreshRereadDetails bypasses any cached local transcript state to reread
// the latest log once before deciding a turn truly produced no answer.
func (sp *Super) convFreshRereadDetails(ctx context.Context, w *Worker, trigger string) workerReplyDetails {
	if pane, machine := split(w.PaneID); machine == "" && pane != "" && sp.s != nil && sp.s.herdr != nil {
		var info struct {
			Agent agentDetail `json:"agent"`
		}
		if err := sp.s.herdr.Call(ctx, "agent.get", map[string]any{"target": w.PaneID}, &info); err == nil {
			if info.Agent.Session == nil && w.Session != "" {
				info.Agent.Session = &agentSession{Kind: "id", Value: w.Session}
			}
			if tr := sp.s.transcriptFor("reread:"+w.Name, w.PaneID, info.Agent, map[string]*transcript{}); tr != nil {
				turn := tr.turnState()
				if err := tr.load(ctx, nil, false); err != nil {
					return workerReplyDetails{readErr: err.Error()}
				}
				details := workerReplyDetails{hasTranscript: true}
				if trigger == "" || tr.replyTrigger == trigger {
					details.turn = turn
				}
				if trigger == "" {
					insp := tr.inspectLatestTurn()
					details.triggerVerified = insp.Matched
					details.firstToken = insp.FirstToken
					details.firstTokenKnown = insp.Matched
					details.hasAssistantText = insp.HasAssistantText
					details.turnActive = insp.TurnActive
					details.turnComplete = insp.TurnComplete && details.turn == turnUnmarked
					details.sideEffect = insp.Level
					details.sideEffectReason = insp.ReasonCode
					details.sideEffectSummary = insp.Summary
					details.text = latestAssistant(tr.view())
				} else {
					insp := tr.inspectTriggerTurn(trigger)
					details.triggerVerified = insp.Matched
					details.firstToken = insp.FirstToken
					details.firstTokenKnown = insp.Matched
					details.hasAssistantText = insp.HasAssistantText
					details.turnActive = insp.TurnActive
					details.sideEffect = insp.Level
					details.sideEffectReason = insp.ReasonCode
					details.sideEffectSummary = insp.Summary
					if details.turn == turnCut {
						details.text, details.noReply = "", true
					} else if details.turn != turnOpen {
						details.text, details.noReply = tr.replyStateForTrigger(trigger)
					}
					details.turnComplete = insp.TurnComplete && details.turn == turnUnmarked && strings.TrimSpace(details.text) != ""
				}
				return details
			}
		}
	}
	return sp.lastReplyDetails(ctx, w, 0, false, trigger, time.Time{})
}

// convLastReplyDetails reads a dedicated worker's last message, retrying briefly
// when the transcript isn't indexed yet (e.g. Codex writing session_index.jsonl
// right after task_complete).
func (sp *Super) convLastReplyDetails(ctx context.Context, w *Worker, trigger string) workerReplyDetails {
	for i := 0; ; i++ {
		details := sp.lastReplyDetails(ctx, w, 0, false, trigger, time.Time{})
		if details.turn == turnCut {
			details.text, details.noReply = "", true
		}
		if details.text != "" || details.turn == turnOpen {
			return details
		}
		if i >= convReplyRetries || sp.workerAgentError(ctx, w, "") != "" {
			return details
		}
		select {
		case <-ctx.Done():
			return workerReplyDetails{}
		case <-time.After(convReplyWait):
		}
	}
}

// nodeTurnHeader carries the turnState behind a last message.
// The body stays as it was, so either side may be the older one.
const nodeTurnHeader = "X-Duomu-Turn"

type workerReplyDetails struct {
	text              string
	terminalFallback  bool
	hasTranscript     bool
	noReply           bool
	turn              turnState // text is an answer only when unmarked
	readErr           string
	postReportWork    bool
	triggerVerified   bool
	turnComplete      bool
	turnActive        bool
	hasAssistantText  bool
	legacyReply       bool
	session           string
	firstToken        bool
	firstTokenKnown   bool
	sideEffect        convSideEffectLevel
	sideEffectReason  string
	sideEffectSummary string
}

func (sp *Super) lastAssistantForSettlement(ctx context.Context, w *Worker, reportAt time.Time) workerReplyDetails {
	return sp.lastReplyDetails(ctx, w, 1200, true, "", reportAt)
}

// lastReply is w's last message, clipped to most runes (0: all of it). With
// screen, the bottom of its screen stands in when its transcript can't be
// found; without, that is "".
func (sp *Super) lastReply(ctx context.Context, w *Worker, most int, screen bool, trigger string) string {
	return sp.lastReplyDetails(ctx, w, most, screen, trigger, time.Time{}).text
}

func (sp *Super) lastReplyDetails(ctx context.Context, w *Worker, most int, screen bool, trigger string, reportAt time.Time) workerReplyDetails {
	cut := func(s string) string {
		if most > 0 {
			return clip(s, most)
		}
		return s
	}
	if pane, machine := split(w.PaneID); machine != "" {
		// Its transcript lives on that computer: ask its node. Older nodes only
		// return text, so settlement also observes the live screen for work.
		if c, err := sp.s.herdr.Client(machine); err == nil {
			q := url.Values{}
			if !screen {
				q.Set("screen", "0")
			}
			if w.Session != "" {
				q.Set("session", w.Session)
			}
			if trigger != "" {
				q.Set("trigger", trigger)
			}
			u := "http://node/api/panes/" + url.PathEscape(pane) + "/last"
			if encoded := q.Encode(); encoded != "" {
				u += "?" + encoded
			}
			req, _ := http.NewRequestWithContext(ctx, "GET", u, nil)
			if resp, err := c.Do(req); err == nil {
				var out struct {
					Text    string          `json:"text"`
					Trigger json.RawMessage `json:"trigger"`
					Session string          `json:"session"`
					NoReply bool            `json:"no_reply"`
					Error   string          `json:"error"`
					Detail  string          `json:"detail"`
				}
				decodeErr := json.NewDecoder(resp.Body).Decode(&out)
				resp.Body.Close()
				turn := turnState(resp.Header.Get(nodeTurnHeader))
				attachNodeInspect := func(d workerReplyDetails) workerReplyDetails {
					d.session = out.Session
					switch resp.Header.Get(nodeFirstTokenHeader) {
					case "1":
						d.firstToken, d.firstTokenKnown = true, true
					case "0":
						d.firstToken, d.firstTokenKnown = false, true
					}
					if resp.Header.Get(nodeTurnCompleteHeader) == "1" {
						d.turnComplete = true
					}
					if resp.Header.Get(nodeTurnActiveHeader) == "1" {
						d.turnActive = true
					}
					if resp.Header.Get(nodeAssistantProgressHeader) == "1" {
						d.hasAssistantText = true
					}
					if se := strings.TrimSpace(resp.Header.Get(nodeSideEffectHeader)); se != "" {
						d.sideEffect = convSideEffectLevel(se)
						d.sideEffectReason, d.sideEffectSummary = decodeSideEffectHeader(resp.Header.Get(nodeSideEffectReasonHeader))
					}
					return d
				}
				if validReply := resp.StatusCode == http.StatusOK && decodeErr == nil; validReply && w.Session != "" && out.Session != "" && out.Session != w.Session {
					// Session on the remote pane changed: never trust text or safety
					// metadata from a different session.
					return workerReplyDetails{
						sideEffect:       convSideEffectUnknown,
						sideEffectReason: "unmatched_turn",
					}
				}
				if turn != turnUnmarked && trigger == "" && (out.Text == "" || decodeErr != nil) {
					return attachNodeInspect(workerReplyDetails{hasTranscript: true, turn: turn})
				}
				validReply := resp.StatusCode == http.StatusOK && decodeErr == nil
				if !validReply && !screen && resp.StatusCode != http.StatusNotFound {
					if decodeErr != nil {
						return workerReplyDetails{readErr: fmt.Sprintf("decode node %s reply: %v", machine, decodeErr)}
					}
					detail := out.Detail
					if detail == "" {
						detail = out.Error
					}
					if detail != "" {
						return workerReplyDetails{readErr: fmt.Sprintf("node %s: HTTP %d: %s", machine, resp.StatusCode, detail)}
					}
					return workerReplyDetails{readErr: fmt.Sprintf("node %s: HTTP %d", machine, resp.StatusCode)}
				}
				triggerConfirmed := false
				if validReply && trigger != "" && out.Trigger != nil {
					var confirmed string
					triggerConfirmed = json.Unmarshal(out.Trigger, &confirmed) == nil && confirmed == trigger
				}
				if validReply && turn != turnUnmarked && triggerConfirmed {
					return attachNodeInspect(workerReplyDetails{hasTranscript: true, triggerVerified: true, turn: turn})
				}
				if validReply && out.Text != "" {
					if trigger == "" {
						return attachNodeInspect(workerReplyDetails{
							hasTranscript:    true,
							text:             cut(out.Text),
							terminalFallback: getDualHeader(resp.Header, nodeTerminalFallbackHeader) == "1",
							turn:             turn,
						})
					}
					if out.Trigger == nil {
						if isDocWorker(w) {
							return workerReplyDetails{}
						}
						log.Printf("worker %s: node %s returned a legacy reply without request verification", w.Name, machine)
						d := attachNodeInspect(workerReplyDetails{
							hasTranscript:    true,
							legacyReply:      true,
							triggerVerified:  false,
							turnComplete:     false,
							text:             cut(out.Text),
							sideEffect:       convSideEffectUnknown,
							sideEffectReason: "legacy_node",
						})
						d.firstTokenKnown = false
						d.turnComplete = false
						return d
					}
					if triggerConfirmed {
						return attachNodeInspect(workerReplyDetails{
							hasTranscript:   true,
							triggerVerified: true,
							text:            cut(out.Text),
						})
					}
				}
				if validReply && out.NoReply && triggerConfirmed {
					return attachNodeInspect(workerReplyDetails{
						hasTranscript:   true,
						triggerVerified: true,
						noReply:         true,
					})
				}
			} else if !screen {
				return workerReplyDetails{readErr: fmt.Sprintf("node %s request: %v", machine, err)}
			}
		} else if !screen {
			return workerReplyDetails{readErr: fmt.Sprintf("node %s client: %v", machine, err)}
		}
	} else if w.PaneID != "" {
		var info struct {
			Agent agentDetail `json:"agent"`
		}
		if err := sp.s.herdr.Call(ctx, "agent.get", map[string]any{"target": w.PaneID}, &info); err == nil {
			if info.Agent.Session == nil && w.Session != "" {
				info.Agent.Session = &agentSession{Kind: "id", Value: w.Session}
			}
			cache := sp.transcripts
			if cache == nil {
				cache = map[string]*transcript{}
			}
			if tr := sp.s.transcriptFor(w.Name, w.PaneID, info.Agent, cache); tr != nil {
				turn := tr.turnState()
				_, updateErr := tr.updateWithError()
				if updateErr != nil && !screen {
					return workerReplyDetails{readErr: updateErr.Error()}
				}
				msgs := tr.view()
				details := workerReplyDetails{
					hasTranscript:  true,
					postReportWork: transcriptHasPostReportWork(msgs, reportAt),
				}
				if trigger == "" || tr.replyTrigger == trigger {
					details.turn = turn
				}
				if trigger != "" {
					insp := tr.inspectTriggerTurn(trigger)
					details.triggerVerified = insp.Matched
					details.firstToken = insp.FirstToken
					details.firstTokenKnown = insp.Matched
					details.hasAssistantText = insp.HasAssistantText
					details.turnActive = insp.TurnActive
					details.sideEffect = insp.Level
					details.sideEffectReason = insp.ReasonCode
					details.sideEffectSummary = insp.Summary
					switch {
					case details.turn != turnOpen:
						text, noReply := tr.replyStateForTrigger(trigger)
						details.text, details.noReply = cut(text), noReply
					}
					details.turnComplete = insp.TurnComplete && details.turn == turnUnmarked && strings.TrimSpace(details.text) != ""
				} else {
					insp := tr.inspectLatestTurn()
					details.triggerVerified = insp.Matched
					details.firstToken = insp.FirstToken
					details.firstTokenKnown = insp.Matched
					details.hasAssistantText = insp.HasAssistantText
					details.turnActive = insp.TurnActive
					details.turnComplete = insp.TurnComplete && details.turn == turnUnmarked
					details.sideEffect = insp.Level
					details.sideEffectReason = insp.ReasonCode
					details.sideEffectSummary = insp.Summary
					details.text = cut(latestAssistant(msgs))
				}
				return details
			}
		} else if !screen {
			return workerReplyDetails{readErr: fmt.Sprintf("agent lookup: %v", err)}
		}
		if !screen {
			return workerReplyDetails{}
		}
		if res, err := sp.s.herdr.Read(ctx, w.PaneID, "detection", "text", 0); err == nil {
			return workerReplyDetails{text: tailLines(res.Text, 14), terminalFallback: true}
		}
	}
	if !screen {
		return workerReplyDetails{}
	}
	return workerReplyDetails{text: "(no output captured)"}
}
