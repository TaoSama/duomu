package duomu

import (
	"testing"

	"github.com/TaoSama/duomu/internal/extproto"
)

func larkNoAnswerRequest(t *testing.T, sp *Super, h *extHost, workerName string) *Trigger {
	t.Helper()
	conv := InboxConv{ID: "larkx:example", Ext: larkxID, Chat: "example", On: true, Handler: handlerCollie}
	if workerName != "" {
		conv.Handler = handlerAgent
	}
	h.store.mu.Lock()
	h.store.convs[conv.ID] = &conv
	h.store.mu.Unlock()
	request := sp.Ingest(larkSource, conv.threadOf(""), "you", "question", "", workerName, "ask")
	sp.mu.Lock()
	defer sp.mu.Unlock()
	request.LarkRequest = &larkRequest{Actor: larkOwner}
	request.Action = "respond"
	request.WaitForConvWorker = workerName != ""
	return request
}

func checkLarkNoAnswer(t *testing.T, outs []*OutboxItem, request *Trigger) {
	t.Helper()
	if len(outs) != 1 || outs[0].Trigger != request.ID || outs[0].ReplyTo != request.Ref ||
		outs[0].Kind != extproto.KindProgress || outs[0].Text != "这次模型没有回答，可以换个说法再试。" {
		t.Fatalf("expected one no-answer notice for %q, got %+v", request.ID, outs)
	}
}

func TestLarkWorkerRefusalNotice(t *testing.T) {
	for _, tc := range []struct {
		name, response, screen string
		answered, retry        bool
	}{
		{"API error", `{"type":"assistant","isApiErrorMessage":true,"message":{"model":"<synthetic>","content":[{"type":"text","text":"API Error: Output blocked by content filtering policy"}]}}`, "❯", false, false},
		{"fetch failed", "", "API Error: Fetch failed\n❯", false, true},
		{"connection dropped", "", "API Error: Connection dropped\n❯", false, true},
		{"candidate", "", "❯", false, false},
		{"no assistant record", "", "API Error: Output blocked by content filtering policy\n❯", false, false},
		{"synthetic error with screen", `{"type":"assistant","isApiErrorMessage":true,"message":{"content":[]}}`, "API Error: Output blocked by content filtering policy\n❯", false, false},
		{"rate limit", `{"type":"assistant","isApiErrorMessage":true,"message":{"content":[]}}`, "API Error: 429 Too Many Requests\n❯", false, true},
		{"refusal stop", `{"type":"assistant","message":{"stop_reason":"refusal","content":[]}}`, "API Error: Output blocked by content filtering policy\n❯", false, false},
		{"already answered", `{"type":"assistant","message":{"stop_reason":"refusal","content":[]}}`, "❯", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, pane := chatServer(t, 0, "claude")
			sp, h, _ := newExtTestHubOn(t, s)
			sp.transcripts = map[string]*transcript{}
			withLog(t, sp, f.panes[pane])
			request := larkNoAnswerRequest(t, sp, h, "worker")
			w := &Worker{Name: "worker", Kind: "claude", Thread: request.Thread, PaneID: pane, Conv: "larkx:example", Status: "done", Session: "5e55-1d"}
			if tc.name == "candidate" {
				request.Action = "candidate"
			}
			w.ConvTrigger = request.ID
			sp.st.Workers[w.Name] = w
			appendLog(t, f.panes[pane].log, `{"type":"user","message":{"content":"[collie] 1 new event\n\n#`+request.ID+` · ext:larkx · 10:00\n  question"}}`+"\n"+tc.response+"\n")
			f.panes[pane].screen = tc.screen
			if tc.answered {
				if _, err := h.sendOut(w.Thread, "answered", extproto.KindAnswer, runInfo{}, request.ID); err != nil {
					t.Fatal(err)
				}
			}
			sp.workerSettled(t.Context(), w, false)
			sp.workerSettled(t.Context(), w, false)
			outs := h.store.outs("conv = ?", w.Conv)
			if tc.name == "candidate" {
				if len(outs) != 0 {
					t.Fatalf("optional request sent %d notices", len(outs))
				}
				return
			}
			if tc.retry {
				if len(outs) != 0 || w.ConvTrigger != request.ID || w.ResumeAt.IsZero() || w.Resumed != 1 {
					t.Fatalf("expected one retry, got outbox %v, trigger %q, resumed %d", outs, w.ConvTrigger, w.Resumed)
				}
				return
			}
			if tc.answered {
				if len(outs) != 1 || outs[0].Kind != extproto.KindAnswer {
					t.Fatalf("notice after answer: %+v", outs)
				}
			} else {
				checkLarkNoAnswer(t, outs, request)
			}
			if w.ConvTrigger != "" || !w.ResumeAt.IsZero() {
				t.Fatalf("unexpected retry: %s %v", w.ConvTrigger, w.ResumeAt)
			}
		})
	}
}

func TestLarkNoAnswerReentry(t *testing.T) {
	s, _, _ := chatServer(t, 0, "claude")
	sp, h, _ := newExtTestHubOn(t, s)
	request := larkNoAnswerRequest(t, sp, h, "worker")
	if _, err := h.sendOut(request.Thread, "正在处理", extproto.KindProgress, runInfo{}, request.ID); err != nil {
		t.Fatal(err)
	}
	sp.notifyLarkNoAnswer(request)
	sp.notifyLarkNoAnswer(request)
	outs := h.store.outs("conv = ?", "larkx:example")
	if len(outs) != 2 {
		t.Fatalf("expected one ordinary update and one failure notice, got %d", len(outs))
	}
}
