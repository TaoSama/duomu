package duomu

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAutomaticHandoverUsesContextPercentage(t *testing.T) {
	for _, tc := range []struct {
		name      string
		used      int
		rotatePct int
		notice    string
		want      bool
	}{
		{"below saved 80 percent despite reaching 150k", 150_000, 80, "", false},
		{"at saved 70 percent despite being below 150k", 140_000, 70, "70%", true},
		{"former 150k setting uses 60 percent by default", 120_000, 0, "60%", true},
		{"former 150k setting stays idle below 60 percent", 119_999, 0, "", false},
		{"automatic handover remains optional", 200_000, -1, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CLAUDE_CONFIG_DIR", "")
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			sp.st.Settings.RotatePct = tc.rotatePct
			pane := f.add("wOld", routerLabel, routerName, "claude", sp.routerDir())
			line := claudeUsageLine("message", time.Now().Format(time.RFC3339Nano), tc.used, 0, 0, 0)
			appendFile(t, filepath.Join(sp.s.home, ".claude", "projects", "router", "old-session.jsonl"),
				strings.Replace(line, "claude-opus-5-5", "claude-sonnet-4-5", 1))

			sp.checkHandover(context.Background(), map[string]liveAgent{
				routerName: {Pane: pane, Kind: "claude", Status: "idle", Session: "old-session"},
			}, map[string]bool{"": true}, false)

			if sp.routerUsage.Window != claudeStandardWindow {
				t.Fatalf("expected standard context window, got %+v", sp.routerUsage)
			}
			if (sp.handover != nil) != tc.want || (f.count("agent.prompt") == 1) != tc.want {
				t.Fatalf("handover = %+v, prompts = %d, want %v", sp.handover, f.count("agent.prompt"), tc.want)
			}
			if tc.want && !strings.Contains(chatEvents(sp), tc.notice) {
				t.Fatalf("handover notice does not report %s:\n%s", tc.notice, chatEvents(sp))
			}
		})
	}
}
