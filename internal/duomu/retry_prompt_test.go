package duomu

import (
	"encoding/json"
	"fmt"
	"testing"
)

func retryFixtureLine(t *testing.T, format, text string) string {
	t.Helper()
	var value any
	switch format {
	case "claude":
		value = map[string]any{"type": "user", "message": map[string]any{"content": text}}
	case "codex":
		value = map[string]any{"type": "response_item", "payload": map[string]any{"type": "message", "role": "user", "content": []map[string]any{{"text": text}}}}
	case "agy":
		value = map[string]any{"type": "USER_INPUT", "content": text}
	default:
		t.Fatalf("unknown format %q", format)
	}
	line, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(line) + "\n"
}

func TestSystemRetryPromptClassification(t *testing.T) {
	worker := workerResumeText("resume-test")
	router := routerRetryMark + " on an API error. Carry on with what you were doing; the events you had are still yours to handle."
	watchdog := fmt.Sprintf("%s: nothing on your screen changed for 12 min, so Duomu interrupted it. Carry on with what you were doing; the events you had are still yours to handle. A command that hangs is a job for a worker: hand it over.", routerRetryMark)
	legacyWatchdog := fmt.Sprintf("%s: nothing on your screen changed for 12 min, so Collie interrupted it. Carry on with what you were doing; the events you had are still yours to handle. A command that hangs is a job for a worker: hand it over.", routerRetryMark)
	for _, text := range []string{worker, router, watchdog, legacyWatchdog} {
		if !isSystemRetryPrompt(text) {
			t.Errorf("automatic prompt not recognized: %q", text)
		}
		for _, format := range []string{"claude", "codex", "agy"} {
			msgs := parse(t, format, retryFixtureLine(t, format, text))
			if len(msgs) != 1 || msgs[0].Kind != "retry" {
				t.Errorf("%s parsed %q as %+v, want one retry", format, text, msgs)
			}
		}
	}
	for _, text := range []string{
		"retry",
		"请解释为什么出现 " + worker,
		worker + " 然后再跑一次测试",
		"[" + worker,
	} {
		if isSystemRetryPrompt(text) {
			t.Errorf("human message misclassified: %q", text)
		}
		msgs := parse(t, "claude", retryFixtureLine(t, "claude", text))
		if len(msgs) != 1 || msgs[0].Kind != "user" {
			t.Errorf("human message parsed as %+v", msgs)
		}
	}
}

func TestRetryNoticeDoesNotEndOrStartTurn(t *testing.T) {
	retry := workerResumeText("resume-turn")
	data := retryFixtureLine(t, "codex", retry) + "\n" +
		`{"type":"event_msg","payload":{"type":"task_complete","duration_ms":1000}}` + "\n" +
		retryFixtureLine(t, "codex", "real follow-up")
	msgs := parse(t, "codex", data)
	if len(msgs) != 2 || msgs[0].Kind != "retry" || msgs[0].TurnDone || msgs[0].TurnMS != 0 || msgs[1].Kind != "user" {
		t.Fatalf("retry changed turn boundaries: %+v", msgs)
	}
}
