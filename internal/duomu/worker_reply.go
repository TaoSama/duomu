package duomu

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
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

func (sp *Super) notifyConvErrorLocked(w *Worker, trigger, text string) {
	if trigger != "" {
		sp.notifyCapacityFailureLocked(sp.st.trigger(trigger))
	}
	e := sp.addEntryReplyLocked("collie", mainThread, text, w.Name, "error", nil, nil, true)
	if e != nil && trigger != "" {
		e.RetryTrigger = trigger
		e.RetryExt = extIDFromConv(w.Conv)
		e.RetryConv = w.Conv
	}
}

// convLastReplyDetails reads a dedicated worker's last message, retrying briefly
// when the transcript isn't indexed yet (e.g. Codex writing session_index.jsonl
// right after task_complete).
func (sp *Super) convLastReplyDetails(ctx context.Context, w *Worker, trigger string) workerReplyDetails {
	for i := 0; ; i++ {
		details := sp.lastReplyDetails(ctx, w, 0, false, trigger, time.Time{})
		if details.turn == turnRefused {
			details.text, details.noReply = "", true
			return details
		}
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
	text             string
	terminalFallback bool
	hasTranscript    bool
	noReply          bool
	turn             turnState
	readErr          string
	postReportWork   bool
	past             bool // see turnAnswer
}

// finalAnswer is the text to send as this turn's answer. ok is false when the
// turn still runs, stopped short, or said nothing: then turn, noReply and
// readErr say why, and nothing may go out.
func (d workerReplyDetails) finalAnswer() (text string, ok bool) {
	if d.turn != turnUnmarked || d.noReply || d.readErr != "" || d.terminalFallback || d.text == "" {
		return "", false
	}
	return d.text, true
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
	after := "" // where an unchecked request was delivered
	if trigger == "" && !screen {
		after = cmp.Or(w.DraftTrigger, w.ConvTrigger)
	}
	exited := w.Ended && trigger != "" && w.Session != ""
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
			if after != "" {
				q.Set("after", after)
			}
			if exited {
				q.Set("exited", canonicalKind(w.Kind))
				q.Set("cwd", w.Cwd)
				q.Set("since", strconv.FormatInt(w.BackgroundLog, 10))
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
					NoReply bool            `json:"no_reply"`
					Exited  bool            `json:"exited"`
					Past    bool            `json:"past"`
					Error   string          `json:"error"`
					Detail  string          `json:"detail"`
				}
				decodeErr := json.NewDecoder(resp.Body).Decode(&out)
				resp.Body.Close()
				if exited && !out.Exited {
					return workerReplyDetails{} // an older node can't tell what an exited agent finished
				}
				turn := turnState(resp.Header.Get(nodeTurnHeader))
				if turn != turnUnmarked && trigger == "" && (out.Text == "" || decodeErr != nil) {
					return workerReplyDetails{hasTranscript: true, turn: turn}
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
					return workerReplyDetails{hasTranscript: true, turn: turn}
				}
				if validReply && out.Text != "" {
					if trigger == "" {
						return workerReplyDetails{
							text:             cut(out.Text),
							terminalFallback: getDualHeader(resp.Header, nodeTerminalFallbackHeader) == "1",
							turn:             turn,
							past:             out.Past,
						}
					}
					if out.Trigger == nil {
						if isDocWorker(w) {
							return workerReplyDetails{}
						}
						log.Printf("worker %s: node %s returned a legacy reply without request verification", w.Name, machine)
						return workerReplyDetails{noReply: true} // may be an earlier turn's
					}
					if triggerConfirmed {
						return workerReplyDetails{text: cut(out.Text), past: out.Past}
					}
				}
				if validReply && out.NoReply && (trigger == "" || triggerConfirmed) {
					return workerReplyDetails{hasTranscript: true, noReply: true}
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
		var err error
		if exited {
			kind := canonicalKind(w.Kind)
			info.Agent = agentDetail{Agent: &kind, Cwd: &w.Cwd}
		} else {
			err = sp.s.herdr.Call(ctx, "agent.get", map[string]any{"target": w.PaneID}, &info)
		}
		if err == nil {
			if info.Agent.Session == nil && w.Session != "" {
				info.Agent.Session = &agentSession{Kind: "id", Value: w.Session}
			}
			if tr := sp.s.transcriptFor(w.Name, w.PaneID, info.Agent, sp.transcripts); tr != nil {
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
				if screen && trigger == "" {
					details.turn, details.text = turn, cut(latestAssistant(msgs))
					return details
				}
				var reply turnAnswer
				if exited {
					reply = tr.exitedAnswer(trigger, w.BackgroundLog, turn)
				} else {
					reply = tr.answerFor(trigger, after, turn)
				}
				details.turn, details.past = reply.turn, reply.past
				if trigger == "" || reply.turn != turnOpen {
					details.text, details.noReply = cut(reply.text), reply.noReply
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
