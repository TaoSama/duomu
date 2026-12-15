package duomu

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Control cases from the C-05 reviews: these hold on main and must keep
// holding. Oversized files stay as they are and nothing new stops a launch.

// An oversized CLAUDE.md on the node stays; ROUTER.md still arrives and the
// re-read is asked.
func TestRemoteRouterRereadKeepsOversizedNodeFile(t *testing.T) {
	sp, hubDir, nodeDir := remoteRig(t)
	prepareRemoteReread(t, sp)
	big := bytes.Repeat([]byte("x"), maxRouterFile+1)
	writeTestFile(t, nodeDir, "CLAUDE.md", big)
	sp.st.Settings.ReplyChars++
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	mustSyncRouter(t, sp)
	if got := readTestFile(t, nodeDir, "CLAUDE.md"); !bytes.Equal(got, big) {
		t.Fatalf("node's oversized CLAUDE.md became %d bytes", len(got))
	}
	doc := readTestFile(t, hubDir, "ROUTER.md")
	if !bytes.Equal(readTestFile(t, nodeDir, "ROUTER.md"), doc) || !rereadQueued(sp) {
		t.Fatal("ROUTER.md reached the node without a re-read")
	}
}

// remoteLaunchRig: remoteRig whose node also runs a herdr that can start Collie.
func remoteLaunchRig(t *testing.T) (sp *Super, f *fakeHerdr, hubDir, nodeDir string) {
	t.Helper()
	return remoteLaunchRigWith(t, nil)
}

// remoteLaunchRigWith wraps the node's router file endpoints (nil: as they are).
func remoteLaunchRigWith(t *testing.T, wrap func(http.Handler) http.Handler) (sp *Super, f *fakeHerdr, hubDir, nodeDir string) {
	t.Helper()
	sp, hubDir, nodeDir = remoteRigWith(t, wrap)
	f = newFakeHerdr(t)
	h := newHerdr("", "hub", sp.dir)
	m := sp.s.herdr.remote["mac"]
	m.conn, m.Agents = &herdrConn{dial: f.dial}, []string{"claude"}
	h.remote[m.ID] = m
	sp.s.herdr = h
	sp.st.Settings.RouterKind = "claude"
	binCache.Store("claude", "/usr/bin/true")
	return sp, f, hubDir, nodeDir
}

// A rewrite while Collie starts on another computer is asked about once a
// sync sends it, whatever the node held before.
func TestEnsureRemoteRouterRereadKeepsLaunchRewrite(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		prepared, syncOnEdit bool
		nodeMarker, hubMark  bool
	}{
		{name: "still pending", prepared: true},
		{name: "already sent", prepared: true, syncOnEdit: true},
		{name: "first launch", syncOnEdit: true},
		{name: "empty node"},
		{name: "node has an old read record", nodeMarker: true},
		{name: "hub has a read record", hubMark: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, f, hubDir, nodeDir := remoteLaunchRig(t)
			if tc.prepared {
				prepareRemoteReread(t, sp)
			} else {
				fullState(t, sp)
			}
			if tc.nodeMarker {
				writeTestFile(t, nodeDir, routerReadFile, []byte("old\n"))
			}
			if tc.hubMark {
				writeTestFile(t, hubDir, routerReadFile, []byte("old\n"))
			}
			edit := tc.prepared || tc.syncOnEdit
			var atLaunch []byte
			var editErr error
			f.onCreate = func(*fakePane) {
				if atLaunch, editErr = os.ReadFile(filepath.Join(nodeDir, "CLAUDE.md")); editErr != nil || !edit {
					return
				}
				sp.mu.Lock()
				sp.st.Settings.ReplyChars++
				sp.mu.Unlock()
				if editErr = sp.writeRouterFiles(); editErr == nil && tc.syncOnEdit {
					editErr = sp.syncRouter(context.Background())
				}
			}
			launchRouter(t, sp)
			if editErr != nil {
				t.Fatal(editErr)
			}
			if f.count("agent.start") != 1 || !sp.routerFresh || len(atLaunch) == 0 {
				t.Fatalf("Collie did not start on the node: %s", chatEvents(sp))
			}
			if !edit { // a rewrite after the start is asked about
				sp.st.Settings.ReplyChars++
				if err := sp.writeRouterFiles(); err != nil {
					t.Fatal(err)
				}
			}
			mustSyncRouter(t, sp)
			latest := readTestFile(t, hubDir, "ROUTER.md")
			if bytes.Equal(atLaunch, latest) || !bytes.Equal(readTestFile(t, nodeDir, "CLAUDE.md"), latest) || !rereadQueued(sp) {
				t.Fatal("the rewrite was not asked about after the sync")
			}
		})
	}
}

// The first launch on the hub with a rewrite while it starts asks about it.
func TestEnsureRouterRereadFirstLocalLaunch(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	var before []byte
	var editErr error
	f.onCreate = func(*fakePane) {
		if before, editErr = os.ReadFile(filepath.Join(sp.routerDir(), "CLAUDE.md")); editErr != nil {
			return
		}
		sp.mu.Lock()
		sp.st.Settings.ReplyChars++
		sp.mu.Unlock()
		editErr = sp.writeRouterFiles()
	}
	launchRouter(t, sp)
	if editErr != nil {
		t.Fatal(editErr)
	}
	latest := readTestFile(t, sp.routerDir(), "ROUTER.md")
	if len(before) == 0 || bytes.Equal(before, latest) || !sp.routerFresh {
		t.Fatal("expected a rewrite during the first launch")
	}
	if !rereadQueued(sp) || !bytes.Equal(readTestFile(t, sp.routerDir(), routerReadFile), latest) {
		t.Fatal("the rewrite during the first launch was not asked about")
	}
}

// Moving Collie off a computer whose CLAUDE.md is oversized still brings
// its memory and starts Collie on the hub; the file stays.
func TestFinishHandoverWithOversizedSourceRouterFile(t *testing.T) {
	sp, hubDir, nodeDir := remoteRig(t)
	prepareRemoteReread(t, sp)
	source, destination := newFakeHerdr(t), newFakeHerdr(t)
	h := newHerdr("", "hub", sp.dir)
	h.local.conn.dial = destination.dial
	node := sp.s.herdr.remote["mac"]
	node.conn = &herdrConn{dial: source.dial}
	h.remote[node.ID] = node
	sp.s.herdr = h
	binCache.Store("claude", "/usr/bin/true")
	sp.st.Settings.RouterKind = "claude"
	sourcePane := source.add("old", routerLabel, routerName, "claude", nodeDir)
	big := bytes.Repeat([]byte("x"), maxRouterFile+1)
	writeTestFile(t, nodeDir, "CLAUDE.md", big)
	const notePath, note = "memory/notes/source.md", "source memory"
	writeTestFile(t, nodeDir, notePath, []byte(note))

	hub := ""
	target := sp.routerSelectionLocked(routerSwitchRequest{Kind: "claude", Machine: &hub})
	target.pane = join(sourcePane, node.ID)
	sp.finishHandover(t.Context(), &handover{at: time.Now(), machine: node.ID, target: &target})
	if got := readTestFile(t, hubDir, notePath); string(got) != note {
		t.Fatalf("hub got memory %q, want %q", got, note)
	}
	if got := readTestFile(t, nodeDir, "CLAUDE.md"); !bytes.Equal(got, big) {
		t.Fatalf("source CLAUDE.md became %d bytes", len(got))
	}
	sp.mu.Lock()
	machine := sp.st.Settings.RouterMachine
	sp.mu.Unlock()
	if machine != hub {
		t.Fatalf("RouterMachine = %q, events %q", machine, chatEvents(sp))
	}
	launchRouter(t, sp)
	if destination.count("agent.start") != 1 {
		t.Fatalf("Collie did not start on the hub: %s", chatEvents(sp))
	}
}

// After a hub restart the first sync meets an oversized node CLAUDE.md: it
// stays, and once it is gone the rewrite arrives and is asked about.
func TestRemoteRouterRereadAfterColdStartOversizedNodeFile(t *testing.T) {
	sp, hubDir, nodeDir := remoteRig(t)
	prepareRemoteReread(t, sp)
	old := readTestFile(t, hubDir, routerReadFile)
	sp.rsync = routerSync{} // a restart keeps the disk and the node
	sp.st.Settings.ReplyChars++
	if err := sp.writeRouterFiles(); err != nil { // the node's folder is not known yet
		t.Fatal(err)
	}
	big := bytes.Repeat([]byte("x"), maxRouterFile+1)
	writeTestFile(t, nodeDir, "CLAUDE.md", big)
	loop := func() {
		sp.rsync.run.Lock()
		sp.runRouterSyncLoop("mac")
	}
	loop()
	if sp.routerCwd("mac") != nodeDir || !bytes.Equal(readTestFile(t, nodeDir, "CLAUDE.md"), big) {
		t.Fatal("the first sync should learn the folder and leave the oversized file")
	}
	if err := os.Remove(filepath.Join(nodeDir, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	loop()
	loop()
	latest := readTestFile(t, nodeDir, "ROUTER.md")
	if bytes.Equal(latest, old) || !bytes.Equal(latest, readTestFile(t, hubDir, "ROUTER.md")) || !rereadQueued(sp) {
		t.Fatalf("node updated=%v, queued=%v", !bytes.Equal(latest, old), rereadQueued(sp))
	}
}

// After a hub restart with the node's folder known, the sync loop leaves an
// oversized CLAUDE.md on the hub alone.
func TestRouterSyncLoopKeepsOversizedHubFile(t *testing.T) {
	sp, hubDir, _ := remoteRig(t)
	prepareRemoteReread(t, sp)
	sp.rsync = routerSync{}
	mustSyncRouter(t, sp) // learn the node's folder again
	big := bytes.Repeat([]byte("x"), maxRouterFile+1)
	writeTestFile(t, hubDir, "CLAUDE.md", big)
	sp.rsync.run.Lock()
	sp.runRouterSyncLoop("mac")
	if got := readTestFile(t, hubDir, "CLAUDE.md"); !bytes.Equal(got, big) {
		t.Fatalf("hub's oversized CLAUDE.md became %d bytes", len(got))
	}
}

// A read record the hub cannot write does not stop the re-read.
func TestRouterRereadQueuesWithReadOnlyRecord(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	sp.routerReadsFresh()
	p := filepath.Join(sp.routerDir(), routerReadFile)
	if err := os.Chmod(p, 0o400); err != nil {
		t.Fatal(err)
	}
	if os.WriteFile(p, []byte("probe"), 0o400) == nil {
		t.Skip("running with rights that ignore file modes")
	}
	sp.st.Settings.ReplyChars++
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	if !rereadQueued(sp) {
		t.Fatal("a read-only read record stopped the re-read")
	}
}

// An oversized GEMINI.md that a Claude Collie never reads does not stop a dream.
func TestDreamWithOversizedUnusedInstructions(t *testing.T) {
	sp, f, _, nodeDir := remoteLaunchRig(t)
	prepareRemoteReread(t, sp)
	writeTestFile(t, nodeDir, "GEMINI.md", bytes.Repeat([]byte("x"), maxRouterFile+1))
	f.onCreate = func(pane *fakePane) {
		pane.screen = "❯"
		pane.onPrompt = func(prompt string) {
			pane.screen += " " + prompt + "\n❯"
			pane.status = "working"
		}
	}
	if err := sp.StartDream(t.Context(), "test"); err != nil {
		t.Fatal(err)
	}
	for until := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		sp.mu.Lock()
		started := sp.dream != nil && sp.dream.started
		failed := !sp.dreamFailAt.IsZero()
		sp.mu.Unlock()
		if started {
			break
		}
		if failed || time.Now().After(until) {
			t.Fatalf("dream did not start: %s", chatEvents(sp))
		}
	}
	if f.count("agent.start") != 1 {
		t.Fatalf("agent.start calls = %d, want 1", f.count("agent.start"))
	}
	if !strings.Contains(chatEvents(sp), "做梦") {
		t.Fatal("no dream event in chat")
	}
}
