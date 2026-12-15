package duomu

import "testing"

func TestHandoverStatusRunningSet(t *testing.T) {
	for _, st := range []string{"working", "WORKING", "compacting", "blocked", "waiting", "starting"} {
		if !handoverStatusRunning(st) {
			t.Errorf("%q must count as running", st)
		}
	}
	for _, st := range []string{"idle", "done", "shell", "unknown", ""} {
		if handoverStatusRunning(st) {
			t.Errorf("%q must not count as running", st)
		}
	}
}

func TestHandoverIdentityExactSessionAllowsLauncherCwdDifference(t *testing.T) {
	history := &agentSwitchSource{kind: "claude", session: "sess-1", cwd: "/repo/sub", isHistory: true}
	holder := &agentSwitchSource{kind: "claude", session: "sess-1", cwd: "/repo/launch"}
	if !sameHandoverIdentity(history, holder) {
		t.Fatal("exact native session match must survive a launcher/history cwd difference")
	}
	holder.session = "sess-2"
	if sameHandoverIdentity(history, holder) {
		t.Fatal("a different native session must remain a source change")
	}
	history.session, holder.session = "", ""
	if sameHandoverIdentity(history, holder) {
		t.Fatal("anonymous holders still need matching cwd identity")
	}
}
