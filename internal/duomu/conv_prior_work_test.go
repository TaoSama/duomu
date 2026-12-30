package duomu

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func (e *replayEnv) deliveryText() string {
	e.sp.mu.Lock()
	defer e.sp.mu.Unlock()
	lark, ok := e.sp.larkDeliveryLocked(e.trig)
	if !ok {
		e.t.Fatal("request may not be delivered")
	}
	return e.sp.deliveryPrompt("new", "duomu", []*Trigger{e.trig}, lark, false, 0)
}

// Only a retry by hand of a turn that had used tools carries the note.
func TestConvPriorWorkNoteOnlyAfterToolsByHand(t *testing.T) {
	const note = "这条请求之前交给过另一个会话，它中途断了，可能已经改过文件或做过一部分。先核对现状，做过的不要重复，再接着做完。"
	read := codexToolCallLine("a", "Read", map[string]string{"file_path": "a"})
	for name, tc := range map[string]struct {
		after  string
		closed bool
		want   int
	}{
		"used a tool":                    {read + codexFailedLine, false, 1},
		"used a tool, pane already gone": {read + codexFailedLine, true, 1},
		"did nothing":                    {codexFailedLine, false, 0},
		"only spoke":                     {codexConvAssistantLine("MID") + codexFailedLine, false, 0},
	} {
		t.Run(name, func(t *testing.T) {
			e := newReplayEnv(t, "")
			e.log(e.turn() + tc.after)
			e.failed()
			if tc.closed {
				e.sp.mu.Lock()
				e.w.Ended, e.w.Stopped, e.w.PaneID, e.w.WorkspaceID = true, true, "", ""
				e.sp.mu.Unlock()
				e.f.mu.Lock()
				delete(e.f.panes, e.pane)
				e.f.mu.Unlock()
			}
			if code, body := e.click(); code != http.StatusAccepted {
				t.Fatalf("click = %d %s", code, body)
			}
			got := e.wantOneSession()
			if n := strings.Count(got, note); n != tc.want {
				t.Fatalf("note appears %d times, want %d:\n%s", n, tc.want, got)
			}
			if tc.want == 1 && !strings.Contains(got, "\n"+note+"\n  "+replayRequest) {
				t.Fatalf("note is not right before the request:\n%s", got)
			}
			saved, err := triggerByID(e.sp.db, e.trig.ID)
			if err != nil || saved.ConvPriorWork != (tc.want == 1) {
				t.Fatalf("saved = %+v, %v", saved, err)
			}
		})
	}
	t.Run("automatic", func(t *testing.T) {
		e := newReplayEnv(t, "")
		e.log(e.turn() + codexFailedLine)
		e.auto("settle")
		if got := e.wantOneSession(); strings.Contains(got, note) {
			t.Fatalf("an automatic switch must send the request as it was:\n%s", got)
		}
	})
}

// The note stays between Duomu and the new session.
func TestConvPriorWorkNoteStaysHidden(t *testing.T) {
	e := newReplayEnv(t, "")
	e.sp.mu.Lock()
	e.trig.ConvPriorWork = true
	e.sp.mu.Unlock()
	prompt := e.deliveryText()
	if !strings.Contains(prompt, convPriorWorkNote) {
		t.Fatal("no note to hide")
	}
	quoted, _ := json.Marshal(prompt)
	for format, line := range map[string]string{
		"codex":  `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":` + string(quoted) + `}]}}`,
		"claude": `{"type":"user","message":{"content":` + string(quoted) + `}}`,
		"agy":    `{"type":"USER_INPUT","content":` + string(quoted) + `}`,
	} {
		path := filepath.Join(t.TempDir(), "log.jsonl")
		if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		tr := newTranscript(path, format)
		tr.ordinary = true
		if err := tr.load(t.Context(), nil, false); err != nil {
			t.Fatal(err)
		}
		if len(tr.msgs) != 1 || strings.Contains(tr.msgs[0].Text, convPriorWorkNote) || !strings.Contains(tr.msgs[0].Text, "请查一下报错") {
			t.Fatalf("%s shows %+v", format, tr.msgs)
		}
		if tr.replyTrigger != e.trig.ID {
			t.Fatalf("%s lost its request: %q", format, tr.replyTrigger)
		}
	}
	for _, text := range []string{convPriorWorkNote, "a\n" + convPriorWorkNote + "\nb", singleEventMark + "t1 · x · 21:00\n  a\n  " + convPriorWorkNote + "\n  b"} {
		if hideConvPriorWorkNote(text) != text {
			t.Errorf("words a person wrote were dropped from %q", text)
		}
	}
	e.sp.mu.Lock()
	defer e.sp.mu.Unlock()
	if strings.Contains(e.trig.Text+e.trig.LarkText+e.trig.PromptNote, convPriorWorkNote) {
		t.Fatal("note stored with the request")
	}
	for _, en := range e.sp.st.Entries {
		if strings.Contains(en.Text, convPriorWorkNote) {
			t.Fatalf("note in the chat: %+v", en)
		}
	}
}
