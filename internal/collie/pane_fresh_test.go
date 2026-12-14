package collie

import (
	"os"
	"testing"
	"time"
)

// A pane with a session id but no log has had nothing sent in it yet; the
// sidebar keeps it on top until its log appears with the first message.
func TestLocalSessionsMarksSessionsWithoutLogFresh(t *testing.T) {
	f := newBotTestFixture(t)
	sp := f.sp
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"projects/fixture/used-session.jsonl": `{"type":"user","message":{"role":"user","content":"hi"},"timestamp":"2026-12-14T08:00:00Z"}` + "\n",
	})
	pane := func(name, session string) string {
		p := f.terminal.add(name, name, name, "claude", "/tmp")
		f.terminal.panes[p].log = session
		sp.s.contextLaunches.Store(p, contextLaunch{
			pid: os.Getpid(), kind: "claude", session: session, at: time.Now(),
			launch: &procLaunch{env: map[string]string{"CLAUDE_CONFIG_DIR": dir}},
		})
		return p
	}
	fresh, used := pane("fresh-ws", "fresh-session"), pane("used-ws", "used-session")
	got := sp.s.localSessions(t.Context(), projectPaths{})
	if !got[fresh].Fresh || got[fresh].Session != "fresh-session" {
		t.Fatalf("fresh pane = %+v, want Fresh with its session", got[fresh])
	}
	if got[used].Fresh {
		t.Fatalf("used pane = %+v, want not Fresh", got[used])
	}
	writeFiles(t, dir, map[string]string{
		"projects/fixture/fresh-session.jsonl": `{"type":"user","message":{"role":"user","content":"first"},"timestamp":"2026-12-14T08:01:00Z"}` + "\n",
	})
	if again := sp.s.localSessions(t.Context(), projectPaths{}); again[fresh].Fresh {
		t.Fatalf("after its first message = %+v, want not Fresh", again[fresh])
	}
}
