package duomu

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func newConvRetryTestSuper(t *testing.T, s *Server) (*Super, *extHost) {
	t.Helper()
	sp, h, _ := newExtTestHubOn(t, s)
	return sp, h
}

func writeCodexRolloutFixture(t *testing.T, codexHome, session, body string) {
	t.Helper()
	p := filepath.Join(codexHome, "sessions", "2026", "12", "30", "rollout-2026-12-30-"+session+".jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func codexUserTurnLine(triggerID, body string) string {
	msg := "[collie] 1 new event\n\n#" + triggerID + " · ext:larkx · from user · 21:00\n" + body
	raw, _ := json.Marshal(map[string]any{
		"type": "response_item",
		"payload": map[string]any{
			"type": "message",
			"role": "user",
			"content": []map[string]string{
				{"type": "input_text", "text": msg},
			},
		},
	})
	return string(raw) + "\n"
}

func codexTurnCompleteLine() string {
	return `{"type":"event_msg","payload":{"type":"task_complete","turn_id":"1"}}` + "\n"
}

func codexConvAssistantLine(text string) string {
	raw, _ := json.Marshal(map[string]any{
		"type": "response_item",
		"payload": map[string]any{
			"type": "message",
			"role": "assistant",
			"content": []map[string]string{
				{"type": "output_text", "text": text},
			},
		},
	})
	return string(raw) + "\n"
}

func codexToolCallLine(callID, name string, args any) string {
	argBytes, _ := json.Marshal(args)
	raw, _ := json.Marshal(map[string]any{
		"type": "response_item",
		"payload": map[string]any{
			"type":      "function_call",
			"call_id":   callID,
			"name":      name,
			"arguments": string(argBytes),
		},
	})
	return string(raw) + "\n"
}

// proveConvTurn makes w hold trig's current attempt, with a log showing it
// failed before doing anything.
func proveConvTurn(sp *Super, w *Worker, trig *Trigger) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	trig.Status, trig.Deliveries = "delivered", nil
	w.ConvAttempt = trig.ConvAttempt
	if w.Session == "" {
		w.Session = "sess-" + w.Name
	}
	sp.turnProofFn = func(_ context.Context, req turnProofRequest) turnProof {
		return turnProof{Version: turnProofVersion, Session: req.session, Trigger: req.trigger, Outcome: turnOutcomeFailed}
	}
}
