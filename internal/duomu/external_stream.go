package duomu

import (
	"encoding/json"
	"net/http"
	"time"
)

// Wait for both the external list and the desktop indexes to refresh.
const (
	externalTranscriptRetry     = 5 * time.Second
	externalTranscriptMaxMisses = 2
	externalTranscriptMaxErrors = 6
)

// streamExternal follows an external agent's conversation, read-only.
func (s *Server) streamExternal(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	e := s.viewableByID(id)
	if e == nil {
		writeJSON(w, 404, map[string]any{"error": "这个会话已经结束了"})
		return
	}
	sse, ok := newSSE(w)
	if !ok {
		return
	}
	send := func(ev string, v any) bool { b, _ := json.Marshal(v); return sse.send(ev, b) == nil }
	structured := e.path != ""
	if !send("meta", map[string]bool{"structured": structured}) {
		return
	}
	var tr *transcript
	var delegated delegatedSignal
	var lastDelegated string
	watchDelegated := r.URL.Query().Get("delegated") == "1"
	ms := msgSync{tailDelta: r.URL.Query().Get("patch") == "append"}
	var errCh chan headlessErr
	var unsub func()
	defer func() {
		if unsub != nil {
			unsub()
		}
	}()
	beat, checked := time.Now(), time.Now()
	var retryAt time.Time
	var misses, readErrors int
	var readPath string
	for r.Context().Err() == nil {
		if time.Since(checked) >= time.Second {
			checked = time.Now()
			if !e.desktop && !alive(e.PID) {
				send("gone", map[string]any{})
				return
			}
		}
		if tr == nil && !time.Now().Before(retryAt) {
			if !retryAt.IsZero() {
				next := s.externalByID(id)
				if next == nil {
					misses++
					if misses == externalTranscriptMaxMisses {
						send("gone", map[string]any{})
						return
					}
				} else {
					misses = 0
					if next.desktop != e.desktop || (!e.desktop && next.Started.Sub(e.Started).Abs() > 2*time.Second) ||
						(e.Session != "" && next.Session != "" && next.Session != e.Session) {
						send("gone", map[string]any{})
						return
					}
					if e.Session == "" || next.Session != "" {
						e = next
					}
				}
			}
			if errCh == nil && e.Session != "" {
				errCh, unsub = s.headless.subscribeErr(e.Session)
			}
			if readPath != e.path {
				readPath, readErrors = e.path, 0
			}
			if misses == 0 && readPath != "" {
				candidate := newTranscript(transcriptPath(e.path, e.format), e.format)
				candidate.ordinary = s.ordinaryExternalTranscript(e)
				candidate.includeAgyStepErrors = true
				candidate.setTurnCwd(s.expand(e.Cwd))
				if err := candidate.load(r.Context(), sse.replayProgress, true); err == nil {
					tr = candidate
					if !structured && !send("meta", map[string]bool{"structured": true}) {
						return
					}
				} else if r.Context().Err() == nil {
					message := "读取会话失败"
					if compressedCodex(candidate.path, candidate.format) {
						message = "读取 Codex 会话失败"
					}
					readErrors++
					retrying := readErrors < externalTranscriptMaxErrors
					if !send("load-error", map[string]any{"error": message, "retrying": retrying}) || !retrying {
						return
					}
				}
			}
			retryAt = time.Now().Add(externalTranscriptRetry)
		}
		if tr != nil && (ms.sent == nil || tr.update()) {
			if p := ms.patch(tr); p != nil {
				p.SourceUpdated = tr.sourceUpdated
				if !send("patch", p) {
					return
				}
				beat = time.Now()
			}
		}
		if watchDelegated && supportedDelegated(e.Kind) && s.ordinaryExternalTranscript(e) && !time.Now().Before(delegated.next) {
			sig := delegated.update(r.Context(), s, delegatedScope{kind: e.Kind, session: e.Session, path: e.path, cwd: s.expand(e.Cwd), config: s.expand(e.launchEnv("CLAUDE_CONFIG_DIR"))})
			if sig != lastDelegated {
				if !send("live", map[string]string{"delegated_sig": sig}) {
					return
				}
				lastDelegated, beat = sig, time.Now()
			}
		}
		if time.Since(beat) > 15*time.Second {
			if err := sse.comment(); err != nil {
				return
			}
			beat = time.Now()
		}
		select {
		case <-r.Context().Done():
			return
		case herr := <-errCh:
			if !send("run-error", map[string]any{"error": herr.msg}) {
				return
			}
			beat = time.Now()
		case <-time.After(250 * time.Millisecond):
		}
	}
}
