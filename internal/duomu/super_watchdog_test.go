package duomu

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRouterWatchdogOffersRecoveryAfterSecondStall(t *testing.T) {
	isolateHistory(t)
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("old", routerLabel, routerName, "claude", sp.routerDir())
	f.panes[pane].status, f.panes[pane].sim = "working", true
	f.panes[pane].log = filepath.Join(t.TempDir(), "old-session.jsonl")
	if err := os.WriteFile(f.panes[pane].log, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	list, answered, ok := sp.agentsListed(t.Context())
	if !ok {
		t.Fatal("agent list failed")
	}
	live := sp.byName(list)
	if a := live[routerName]; a.Status != "working" || a.Session == "" {
		t.Fatalf("expected working session: %+v", a)
	}

	sp.routerNudged = true
	sp.watchRouter(t.Context(), live, time.Minute)
	sp.routerScreen.since = time.Now().Add(-2 * time.Minute)
	sp.watchRouter(t.Context(), live, time.Minute)
	if got := sp.s.superState(t.Context()).Router.Problem; !strings.Contains(got, "卡住") {
		t.Fatalf("second stall should surface recovery in Router state: %q", got)
	}
	w := requestTestRouterSwitch(sp, "")
	if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"handover":false`) {
		t.Fatalf("recovery should skip the stuck session's handover: %d %s", w.Code, w.Body)
	}
	sp.checkHandover(t.Context(), live, answered, false)
	launchRouter(t, sp)
	if f.count("workspace.close") != 1 || f.count("agent.start") != 1 || sp.routerProblem != "" {
		t.Fatal("recovery did not replace the stuck Router")
	}
}
