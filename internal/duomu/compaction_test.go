package duomu

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestScreenCompacting(t *testing.T) {
	for _, tt := range []struct {
		kind, screen string
		want         bool
	}{
		{"claude", "✽ Compacting conversation… (1s · ↓ 2 tokens)\n\n────────\n❯\n────────\n⏵⏵ bypass permissions on (shift+tab to cycle) · esc to interrupt", true},
		{"codex", "◦ Compacting context (1s • Esc to interrupt)\n› Ask Codex to do anything", true},
		{"agy", "> /compact\n⣯  Compacting conversation… (1s · esc to cancel)\nesc to cancel   auto · Gemini 4 Neon · high", true},
		{"agy", "Conversation compacted\n3 steps summarized\n>\n? for shortcuts   auto", false},
		{"claude", "● Error compacting conversation\n❯", false},
		{"claude", "● Started a shell\n❯\n ⏵⏵ bypass permissions on · 1 shell", false},
		{"codex", "› Please explain what Compacting context means\n• Working (2s • esc to interrupt)", false},
		{"codex", "• Context compacted\n› Ask Codex to do anything", false},
		{"claude", "✽ Compacting conversation… (1s)\n● OK\n❯", false},
		{"agy", "◯ wait for build   2m", false},
	} {
		t.Run(tt.kind+"/"+tt.screen, func(t *testing.T) {
			if got := screenCompacting(tt.kind, tt.screen); got != tt.want {
				t.Fatalf("compacting = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestTickDefersWorkerCompletionWhileCompacting(t *testing.T) {
	_, sp, p := simAgent(t)
	sp.st.Settings.Paused = true
	w := &Worker{Name: "worker-1", Thread: mainThread, Status: "working", PaneID: "wA:p1"}
	sp.st.Workers[w.Name] = w
	ctx := context.Background()

	p.status, p.completionSeq = "done", 2
	p.detection = "✻ Compacting conversation… (2s)\n❯\n ⏵⏵ bypass permissions on · esc to interrupt"
	sp.tick(ctx)
	if w.Status != "working" || w.CompletionSeq != 0 || w.Background != nil || len(sp.st.Triggers) != 0 {
		t.Fatalf("compaction settled the turn: %+v", w)
	}

	p.detection = "● OK\n❯"
	sp.tick(ctx)
	if w.Status != "done" || w.Background == nil {
		t.Fatalf("the completed turn was not picked up: %+v", w)
	}
	w.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
	sp.tick(ctx)
	if got := sp.st.Triggers; len(got) != 1 || !strings.Contains(got[0].Text, "finished a turn") {
		t.Fatalf("want one completion, got %+v", got)
	}
}

func TestTickDefersDeliveryToSettledWorkerWhileCompacting(t *testing.T) {
	for _, status := range []string{"idle", "done"} {
		t.Run(status, func(t *testing.T) {
			f, sp, p := simAgent(t)
			w := &Worker{Name: "worker-1", Thread: mainThread, Status: status, PaneID: "wA:p1"}
			sp.st.Workers[w.Name] = w
			p.status, p.launchPending = status, true
			p.detection = "✻ Compacting conversation… (2s)\n❯\n ⏵⏵ bypass permissions on · Esc to interrupt"
			brief := sp.Ingest("system", mainThread, routerName, "deliver after compaction", "", w.Name, w.Name)
			ctx := context.Background()

			sp.tick(ctx)
			if brief.Status != "queued" || f.count("agent.prompt") != 0 {
				t.Fatalf("delivery started during compaction: %+v", brief)
			}

			p.detection = ""
			sp.tick(ctx)
			if brief.Status != "delivered" || f.count("pane.send_text") != 1 || len(p.said) != 1 {
				t.Fatalf("stale launch_pending blocked the prompt fallback: %+v, inputs=%q", brief, p.said)
			}
		})
	}
}

func TestTickRestoresGoneWorkerAfterCompaction(t *testing.T) {
	_, sp, p := simAgent(t)
	sp.st.Settings.Paused = true
	w := &Worker{Name: "worker-1", Thread: mainThread, Status: "gone", Ended: true, PaneID: "wA:p1"}
	sp.st.Workers[w.Name] = w
	p.status, p.launchPending = "idle", true
	p.detection = "✻ Compacting conversation… (2s)\n❯\n ⏵⏵ bypass permissions on · Esc to interrupt"

	sp.tick(context.Background())
	if w.Status != "gone" || !w.Ended {
		t.Fatalf("stored a provisional state during compaction: %+v", w)
	}
	p.detection = ""
	sp.tick(context.Background())
	if w.Status != "idle" || w.Ended {
		t.Fatalf("did not restore the worker after compaction: %+v", w)
	}
}
