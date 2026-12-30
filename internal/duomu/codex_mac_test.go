package duomu

import (
	"context"
	"net"
	"slices"
	"sync"
	"testing"
)

func TestCodexOnMacRunsWithoutSharedDaemon(t *testing.T) {
	plain, _ := parseLauncher("cx", `codex -m gpt-6 --`)
	pinned, _ := parseLauncher("cxnd", `codex --no-daemon`)
	for _, tc := range []struct {
		name, os, kind string
		alias          *LauncherAlias
		args           []string
		want           bool
	}{
		{name: "Mac", os: "darwin/arm64", kind: "codex", want: true},
		{name: "Mac resume", os: "darwin/arm64", kind: "codex", args: []string{"resume", "abc"}, want: true},
		{name: "Mac through an alias", os: "darwin/amd64", kind: "codex", alias: &plain, want: true},
		{name: "alias has it", os: "darwin/arm64", kind: "codex", alias: &pinned},
		{name: "Linux", os: "linux/amd64", kind: "codex"},
		{name: "Claude", os: "darwin/arm64", kind: "claude"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{herdr: &Herdr{local: &Machine{OS: tc.os, epoch: 1, snap: &listSnap{}}}}
			got := s.codexLaunchArgs(tc.kind, "w1:p1", tc.alias, tc.args, nil)
			if slices.Contains(got, codexNoDaemonFlag) != tc.want {
				t.Fatalf("args = %q, want the flag: %v", got, tc.want)
			}
			if again := s.codexLaunchArgs(tc.kind, "w1:p1", tc.alias, got, nil); len(again) != len(got) {
				t.Fatalf("flag added twice: %q", again)
			}
		})
	}
}

func TestCodexOnMacResumesWithoutSharedDaemon(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	var mu sync.Mutex
	var sent [][]string
	dial := sp.s.herdr.local.conn.dial
	sp.s.herdr.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
		conn, err := dial(ctx)
		if err != nil {
			return nil, err
		}
		return &startSpyConn{Conn: conn, onReq: func(method string, params map[string]any) {
			if method != "pane.report_agent_session" {
				return
			}
			got := []string{params["pane_id"].(string)}
			for _, v := range params["resume_argv"].([]any) {
				got = append(got, v.(string))
			}
			mu.Lock()
			sent = append(sent, got)
			mu.Unlock()
		}}, nil
	}
	codex, claude := "codex", "claude"
	agents := func(session string) []Agent {
		return []Agent{
			{PaneID: "w1:p1", Agent: &codex, Session: &agentSession{Kind: "id", Value: session}},
			{PaneID: "w2:p1", Agent: &codex}, // started in the background server: herdr has no session to resume
			{PaneID: "w3:p1", Agent: &claude, Session: &agentSession{Kind: "id", Value: "c1"}},
		}
	}
	expect := func(want ...[]string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if !slices.EqualFunc(sent, want, slices.Equal) {
			t.Fatalf("reported %q, want %q", sent, want)
		}
		sent = nil
	}

	sp.s.herdr.local.OS = "linux/amd64"
	if told := sp.tellCodexResumes(t.Context(), nil, agents("s1")); len(told) != 0 {
		t.Fatalf("told herdr on Linux: %v", told)
	}
	expect()

	sp.s.herdr.local.OS = "darwin/arm64"
	first := []string{"w1:p1", "codex", "--no-daemon", "resume", "s1"}
	told := sp.tellCodexResumes(t.Context(), nil, agents("s1"))
	expect(first)
	if !told["w1:p1"].failed { // the fake herdr doesn't know the method
		t.Fatal("failure was not kept for another try")
	}
	told = sp.tellCodexResumes(t.Context(), told, agents("s1"))
	expect(first)
	told["w1:p1"] = codexResume{session: "s1"}
	told = sp.tellCodexResumes(t.Context(), told, agents("s1"))
	expect()
	sp.tellCodexResumes(t.Context(), told, agents("s2")) // /new in the same pane
	expect([]string{"w1:p1", "codex", "--no-daemon", "resume", "s2"})
}
