package duomu

import (
	"context"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestCodexOnMacRunsWithoutSharedDaemon(t *testing.T) {
	aliases := func(defs ...string) (rep aliasReport) {
		for _, def := range defs {
			name, command, _ := strings.Cut(def, "=")
			a, ok := parseLauncher(name, command)
			if !ok {
				t.Fatalf("not a launcher: %s", def)
			}
			rep.Aliases = append(rep.Aliases, a)
		}
		return rep
	}
	for _, tc := range []struct {
		name, os string
		aliases  []string // the first one starts Codex, unless it is codex itself
		args     []string
		unread   bool
		want     string // the line the shell gets, without the pane's own settings
	}{
		{name: "no alias", os: "darwin/arm64", want: "codex --no-daemon"},
		{name: "resume", os: "darwin/arm64", args: []string{"resume", "abc"}, want: "codex resume abc --no-daemon"},
		{name: "Leader sets it", os: "darwin/arm64", args: []string{"--no-daemon"}, want: "codex --no-daemon"},
		{name: "after -- it is a prompt", os: "darwin/arm64", args: []string{"--", "--no-daemon"}, want: "codex --no-daemon -- --no-daemon"},
		{name: "remote", os: "darwin/arm64", args: []string{"--remote", "ws://localhost:1"}, want: "codex --remote ws://localhost:1"},
		{name: "Linux", os: "linux/amd64", want: "codex"},
		{name: "alias", os: "darwin/amd64", aliases: []string{"cx=codex -m m"}, want: "cx --no-daemon"},
		{name: "alias ends in --", os: "darwin/arm64", aliases: []string{"cx=codex -m m --"}, want: "codex -m m --"},
		{name: "alias has it", os: "darwin/arm64", aliases: []string{"cx=codex --no-daemon"}, want: "cx"},
		{name: "alias has it after --", os: "darwin/arm64", aliases: []string{"cx=codex -- --no-daemon"}, want: "codex -- --no-daemon"},
		{name: "alias is remote", os: "darwin/arm64", aliases: []string{"cx=codex --remote=ws://localhost:1"}, want: "cx"},
		{name: "alias codex has it", os: "darwin/arm64", aliases: []string{"codex=codex --no-daemon"}, want: "codex"},
		{name: "nested alias has it", os: "darwin/arm64", aliases: []string{"cx=A=1 codex -m m", "codex=codex --no-daemon"}, want: "cx"},
		{name: "alias ends in --, nested alias has it", os: "darwin/arm64", aliases: []string{"cx=codex -m m --", "codex=codex --no-daemon"}, want: "codex -m m --"},
		{name: "nested alias ends in --", os: "darwin/arm64", aliases: []string{"cx=codex -m m", "codex=codex --"}, want: "cx"},
		{name: "nested alias after cd", os: "darwin/arm64", aliases: []string{"cx=cd /tmp && codex -m m", "codex=codex --no-daemon"}, want: "cx"},
		{name: "alias with a variable", os: "darwin/arm64", aliases: []string{"cx=codex $OPTS"}, want: "cx"},
		{name: "aliases unreadable", os: "darwin/arm64", unread: true, want: "codex"},
		{name: "Linux keeps the order", os: "linux/amd64", args: []string{"--no-daemon", "--search"}, want: "codex --no-daemon --search"},
		{name: "command skips alias codex", os: "darwin/arm64", aliases: []string{"cx=command codex -m m", "codex=codex --no-daemon"}, want: "cx --no-daemon"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{herdr: &Herdr{local: &Machine{OS: tc.os, epoch: 1, snap: &listSnap{}}}}
			rep := aliases(tc.aliases...)
			var readErr error
			if tc.unread {
				readErr = errors.New("offline")
			}
			s.aliases.put("", rep, readErr)
			alias := &LauncherAlias{Name: "codex", Kind: "codex"}
			var launch *LauncherAlias
			if len(rep.Aliases) > 0 && rep.Aliases[0].Name != "codex" {
				alias, launch = &rep.Aliases[0], &rep.Aliases[0]
			}
			args := s.codexLaunchArgs(t.Context(), "codex", "w1:p1", launch, tc.args, nil)
			pane, _, _ := splitCodexShellEnvArgs(args)
			line, err := aliasLaunchLine("codex", alias, args)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i+1 < len(pane); i += 2 {
				line = strings.Replace(line, " "+pane[i]+" "+shellQuote(pane[i+1]), "", 1)
			}
			if line != tc.want {
				t.Fatalf("shell gets %q, want %q", line, tc.want)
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
	sp.s.aliases.put("", aliasReport{}, nil)
	for i, argv := range [][]string{{"codex", "--no-daemon"}, {"codex"}, {"codex", "--no-daemon"}, {"claude"}, {"codex"}} {
		id := "w" + strconv.Itoa(i+1) + ":p1"
		f.panes[id] = &fakePane{kind: argv[0], foregroundName: argv[0], foregroundArgv: argv, foregroundPID: 100 + i, shellPID: 50 + i}
	}
	codex, claude, worker, theirs := "codex", "claude", "worker", "theirs"
	sp.s.herdr.Remember("w1:p1", worker)
	sp.s.herdr.Remember("w5:p1", worker+"-5")
	fifth := worker + "-5"
	agents := func(session string) []Agent {
		return []Agent{
			{PaneID: "w3:p1", Agent: &codex, Name: &theirs, Session: &agentSession{Kind: "id", Value: "u1"}}, // not Duomu's
			{PaneID: "w5:p1", Agent: &codex, Name: &fifth, Session: &agentSession{Kind: "id", Value: "u2"}},  // restarted by the user
			{PaneID: "w1:p1", Agent: &codex, Name: &worker, Session: &agentSession{Kind: "id", Value: session}},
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
	told = sp.tellCodexResumes(t.Context(), told, agents("s2")) // /new in the same pane
	expect([]string{"w1:p1", "codex", "--no-daemon", "resume", "s2"})

	alias, _ := parseLauncher("codex", "codex --no-daemon") // herdr's own command already has it
	sp.s.aliases.put("", aliasReport{Aliases: []LauncherAlias{alias}}, nil)
	sp.tellCodexResumes(t.Context(), nil, agents("s3"))
	expect()
}

func TestCodexRunsItself(t *testing.T) {
	for _, tc := range []struct {
		argv string
		want bool
	}{
		{"codex --no-daemon", true},
		{"/opt/bin/codex -m m --no-daemon -- hi", true},
		{"codex", false},
		{"codex -- --no-daemon", false},
		{"other --no-daemon", false},
		{"other codex --no-daemon", false},
		{"", false},
	} {
		if got := codexRunsItself(strings.Fields(tc.argv)); got != tc.want {
			t.Errorf("%q: %v, want %v", tc.argv, got, tc.want)
		}
	}
}
