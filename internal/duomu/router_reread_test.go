package duomu

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// A launch that keeps the running Collie, or starts none, leaves a pending
// re-read pending: only a session that actually started read the new manual.
func TestEnsureRouterRereadFollowsLaunchResult(t *testing.T) {
	for _, tc := range []struct {
		name   string
		live   bool
		hidden int
		fail   bool
	}{
		{name: "keeps router back in sight", live: true},
		{name: "keeps router holding the name", live: true, hidden: 2},
		{name: "launch fails", fail: true},
		{name: "starts new router"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			sp := newRouterTestSuper(t, f)
			if tc.live {
				f.add("wA", routerLabel, routerName, "claude", sp.routerCwd(""))
				f.hidden = tc.hidden
			}
			if tc.fail {
				f.startError = &HerdrError{Code: "agent_name_invalid"}
			}
			dir := sp.routerDir()
			if err := sp.writeRouterFiles(); err != nil {
				t.Fatal(err)
			}
			sp.routerReadsFresh() // the running Collie read this one
			old := readTestFile(t, dir, "ROUTER.md")
			sp.st.Settings.ReplyChars++
			if err := sp.writeRouterFiles(); err != nil {
				t.Fatal(err)
			}
			if !rereadQueued(sp) {
				t.Fatal("rewriting ROUTER.md did not queue a re-read")
			}

			launchRouter(t, sp)

			started := !tc.live && !tc.fail
			if started {
				if rereadQueued(sp) || !sp.routerFresh {
					t.Fatalf("new session: queued=%v routerFresh=%v, want false/true", rereadQueued(sp), sp.routerFresh)
				}
			} else if !rereadQueued(sp) || sp.routerFresh {
				t.Fatalf("no new session: queued=%v routerFresh=%v, want true/false", rereadQueued(sp), sp.routerFresh)
			}
			doc := readTestFile(t, dir, "ROUTER.md")
			if bytes.Equal(doc, old) || !bytes.Equal(readTestFile(t, dir, routerReadFile), doc) {
				t.Fatalf("%s should record the asked-about ROUTER.md", routerReadFile)
			}
		})
	}
}

// Collie on another computer kept running through a launch: the rewrite
// waiting for a sync is still asked about once the sync sends it.
func TestEnsureRemoteRouterRereadWhenKept(t *testing.T) {
	sp, f, hubDir, nodeDir := remoteLaunchRig(t)
	prepareRemoteReread(t, sp)
	f.add("wA", routerLabel, routerName, "claude", nodeDir)
	sp.st.Settings.ReplyChars++
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	launchRouter(t, sp)
	if f.count("workspace.create") != 0 || sp.routerFresh {
		t.Fatal("the rig should keep the running Collie")
	}
	mustSyncRouter(t, sp)
	doc := readTestFile(t, hubDir, "ROUTER.md")
	if !bytes.Equal(readTestFile(t, nodeDir, "ROUTER.md"), doc) || !rereadQueued(sp) {
		t.Fatalf("kept Collie was not asked to re-read: queued=%v", rereadQueued(sp))
	}
}

// Collie kept running through a launch whose second sync pulled the node's
// own ROUTER.md back: the generated one stays requested and the node's text
// is not recorded as read.
func TestEnsureRemoteRouterRereadWhenKeptAfterPull(t *testing.T) {
	var gets int
	var armed bool
	var nodeDir string
	sp, f, hubDir, nodeDir := remoteLaunchRigWith(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if armed && r.Method == "GET" {
				if gets++; gets == 2 { // the launch's second sync
					writeTestFile(t, nodeDir, "ROUTER.md", []byte("edited on the node\n"))
					newer := time.Now().Add(time.Hour)
					if err := os.Chtimes(filepath.Join(nodeDir, "ROUTER.md"), newer, newer); err != nil {
						t.Error(err)
					}
				}
			}
			next.ServeHTTP(w, r)
		})
	})
	prepareRemoteReread(t, sp)
	old := readTestFile(t, hubDir, routerReadFile)
	f.add("wA", routerLabel, routerName, "claude", nodeDir)
	sp.st.Settings.ReplyChars++ // the launch writes the new manual
	armed = true
	launchRouter(t, sp)
	if gets < 2 || f.count("workspace.create") != 0 || sp.routerFresh {
		t.Fatalf("the rig should pull during the launch and keep Collie: gets=%d", gets)
	}
	mustSyncRouter(t, sp)
	if rereadQueued(sp) || !bytes.Equal(readTestFile(t, hubDir, routerReadFile), old) {
		t.Fatalf("recorded the node's own ROUTER.md as the manual to re-read: queued=%v", rereadQueued(sp))
	}
	sp.rsync.rereadMu.Lock()
	pending := sp.rsync.reread
	sp.rsync.rereadMu.Unlock()
	if len(pending) == 0 || bytes.Equal(pending, old) || bytes.Contains(pending, []byte("edited on the node")) {
		t.Fatal("the generated manual's re-read request was lost")
	}
}

// A sync that chose the previous computer before taking rsync.run must not
// drop the re-read waiting for Collie's new computer.
func TestRemoteRouterRereadSurvivesPreviousMachineSync(t *testing.T) {
	sp, hubDir, _ := remoteRig(t)
	prepareRemoteReread(t, sp)

	m := *sp.s.herdr.remote["mac"]
	m.ID, m.Name = "mac2", "mac2"
	sp.s.herdr.remote[m.ID] = &m
	sp.setRouterOn(m.ID, "")
	mustSyncRouter(t, sp) // learn the new computer's folder
	sp.st.Settings.ReplyChars++
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}

	sp.rsync.run.Lock()
	err := sp.syncRouterWith(context.Background(), "mac")
	sp.rsync.run.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if rereadQueued(sp) {
		t.Fatal("the previous computer's sync queued a re-read")
	}

	mustSyncRouter(t, sp)
	if !rereadQueued(sp) || !bytes.Equal(readTestFile(t, hubDir, routerReadFile), readTestFile(t, hubDir, "ROUTER.md")) {
		t.Fatal("the new computer's sync lost its pending re-read")
	}
}

// A sync that ends without the node holding the new ROUTER.md neither marks
// it read nor asks; the request waits for a sync that does send it.
func TestRemoteRouterRereadWaitsForRouterMDOnNode(t *testing.T) {
	for _, tc := range []struct {
		name  string
		block func(t *testing.T, hubDir, nodeDir string, old []byte) // keeps the new ROUTER.md off the node
		lift  func(t *testing.T, hubDir, nodeDir string, doc []byte)
	}{
		{
			name: "node copy newer",
			block: func(t *testing.T, _, nodeDir string, _ []byte) {
				writeTestFile(t, nodeDir, "ROUTER.md", []byte("edited on the node\n"))
				newer := time.Now().Add(time.Hour)
				if err := os.Chtimes(filepath.Join(nodeDir, "ROUTER.md"), newer, newer); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "node copy oversized",
			block: func(t *testing.T, _, nodeDir string, _ []byte) {
				writeTestFile(t, nodeDir, "ROUTER.md", bytes.Repeat([]byte("x"), maxRouterFile+1))
			},
			lift: func(t *testing.T, _, nodeDir string, _ []byte) {
				if err := os.Remove(filepath.Join(nodeDir, "ROUTER.md")); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "hub copy back to base",
			block: func(t *testing.T, hubDir, _ string, old []byte) {
				writeTestFile(t, hubDir, "ROUTER.md", old)
			},
			lift: func(t *testing.T, hubDir, _ string, doc []byte) {
				writeTestFile(t, hubDir, "ROUTER.md", doc)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, hubDir, nodeDir := remoteRig(t)
			prepareRemoteReread(t, sp)
			old := readTestFile(t, hubDir, routerReadFile)
			sp.st.Settings.ReplyChars++
			if err := sp.writeRouterFiles(); err != nil {
				t.Fatal(err)
			}
			doc := readTestFile(t, hubDir, "ROUTER.md")
			tc.block(t, hubDir, nodeDir, old)
			mustSyncRouter(t, sp)
			if bytes.Equal(readTestFile(t, nodeDir, "ROUTER.md"), doc) {
				t.Fatal("the rig let the new ROUTER.md reach the node")
			}
			if rereadQueued(sp) || !bytes.Equal(readTestFile(t, hubDir, routerReadFile), old) {
				t.Fatal("recorded a re-read of a ROUTER.md the node does not have")
			}
			sp.rsync.rereadMu.Lock()
			pending := bytes.Equal(sp.rsync.reread, doc)
			sp.rsync.rereadMu.Unlock()
			if !pending {
				t.Fatal("the re-read request was dropped")
			}
			if tc.lift == nil {
				return
			}
			tc.lift(t, hubDir, nodeDir, doc)
			mustSyncRouter(t, sp)
			if !bytes.Equal(readTestFile(t, nodeDir, "ROUTER.md"), doc) || !rereadQueued(sp) {
				t.Fatal("the sync that sent ROUTER.md did not ask for the re-read")
			}
		})
	}
}

// The node's copy of routerReadFile, left by an older hub, never comes back
// to stand in for what Collie read.
func TestRemoteRouterRereadIgnoresNodeReadFile(t *testing.T) {
	sp, hubDir, nodeDir := remoteRig(t)
	prepareRemoteReread(t, sp)
	old := readTestFile(t, hubDir, routerReadFile)
	sp.rsync.base[routerReadFile] = hashOf(routerFile{Data: old}, true) // as an older hub saved it

	sp.st.Settings.ReplyChars++
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, nodeDir, routerReadFile, readTestFile(t, hubDir, "ROUTER.md"))
	mustSyncRouter(t, sp)
	if !rereadQueued(sp) {
		t.Error("the node's read record suppressed the re-read")
	}
	if _, ok := sp.rsync.base[routerReadFile]; ok {
		t.Error("the read record stayed in the sync base")
	}
	if !bytes.Equal(readTestFile(t, hubDir, routerReadFile), readTestFile(t, hubDir, "ROUTER.md")) {
		t.Error("the hub's read record does not hold the asked-about ROUTER.md")
	}
}

// The hub's read record stays on the hub: a fresh node never gets it.
func TestRemoteRouterReadFileStaysOnHub(t *testing.T) {
	sp, hubDir, nodeDir := remoteRig(t)
	prepareRemoteReread(t, sp)
	mustSyncRouter(t, sp)
	if _, err := os.Stat(filepath.Join(hubDir, routerReadFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(nodeDir, routerReadFile)); err == nil {
		t.Fatal("the hub's read record reached the node")
	}
}

// prepareRemoteReread: the node has the hub's files and Collie read them.
func prepareRemoteReread(t *testing.T, sp *Super) {
	t.Helper()
	fullState(t, sp)
	mustSyncRouter(t, sp)
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	mustSyncRouter(t, sp)
	sp.routerReadsFresh()
}

func mustSyncRouter(t *testing.T, sp *Super) {
	t.Helper()
	if err := sp.syncRouter(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func readTestFile(t *testing.T, dir, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func writeTestFile(t *testing.T, dir, name string, b []byte) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A rewrite asked about while the launch looks for the running Collie
// stays recorded when that Collie is kept: the same text later is not asked
// about again.
func TestEnsureRouterKeptLeavesLaterReadRecord(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	f.add("wA", routerLabel, routerName, "claude", sp.routerCwd(""))
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	sp.routerReadsFresh()
	var editErr error
	f.afterList = func() {
		f.afterList = nil
		sp.mu.Lock()
		sp.st.Settings.ReplyChars++
		sp.mu.Unlock()
		editErr = sp.writeRouterFiles()
	}
	launchRouter(t, sp)
	if editErr != nil {
		t.Fatal(editErr)
	}
	if f.count("workspace.create") != 0 || !rereadQueued(sp) {
		t.Fatal("the rig should keep Collie and ask about the rewrite")
	}
	latest := readTestFile(t, sp.routerDir(), "ROUTER.md")
	if !bytes.Equal(readTestFile(t, sp.routerDir(), routerReadFile), latest) {
		t.Fatal("the read record went back to before the rewrite")
	}
	sp.mu.Lock()
	sp.rereadTrig.Status = "delivered"
	sp.mu.Unlock()
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(readTestFile(t, sp.routerDir(), "ROUTER.md"), latest) {
		t.Fatal("the rig should write the same text again")
	}
	if rereadQueued(sp) {
		t.Fatal("asked again about the text Collie was already asked to read")
	}
}

// A sync that took the pending re-read before a launch set it aside does
// not lose it: when the running Collie is kept, it is asked once the text is
// on its computer.
func TestRemoteRouterKeptKeepsRereadTakenBySync(t *testing.T) {
	inGet, release := make(chan struct{}), make(chan struct{})
	var armed atomic.Bool
	sp, hubDir, nodeDir := remoteRigWith(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "GET" && armed.CompareAndSwap(true, false) {
				close(inGet)
				<-release
			}
			next.ServeHTTP(w, r)
		})
	})
	prepareRemoteReread(t, sp)
	old := readTestFile(t, hubDir, routerReadFile)
	sp.st.Settings.ReplyChars++
	if err := sp.writeRouterFiles(); err != nil {
		t.Fatal(err)
	}
	doc := readTestFile(t, hubDir, "ROUTER.md")
	armed.Store(true)
	done := make(chan error)
	go func() { done <- sp.syncRouter(context.Background()) }()
	<-inGet // the sync has taken the request
	prev := sp.routerReadsFresh()
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	sp.routerKept(prev) // the launch kept the running Collie
	if !bytes.Equal(readTestFile(t, hubDir, routerReadFile), old) {
		t.Fatal("the read record should go back to what Collie read")
	}
	mustSyncRouter(t, sp)
	if !bytes.Equal(readTestFile(t, nodeDir, "ROUTER.md"), doc) || !rereadQueued(sp) {
		t.Fatalf("kept Collie was not asked about the rewrite: queued=%v", rereadQueued(sp))
	}
}

// keptRemoteLaunch launches with Collie running on the node (it is kept)
// and runs during() while the launch lists the node's agents, after
// routerReadsFresh has set the read record aside.
func keptRemoteLaunch(t *testing.T, during func(sp *Super) error) (sp *Super, hubDir, nodeDir string) {
	t.Helper()
	sp, f, hubDir, nodeDir := remoteLaunchRig(t)
	prepareRemoteReread(t, sp)
	f.add("wA", routerLabel, routerName, "claude", nodeDir)
	sp.st.Settings.ReplyChars++ // the launch writes the new manual
	var duringErr error
	f.afterList = func() {
		f.afterList = nil
		duringErr = during(sp)
	}
	launchRouter(t, sp)
	if duringErr != nil {
		t.Fatal(duringErr)
	}
	if f.count("workspace.create") != 0 || sp.routerFresh {
		t.Fatal("the rig should keep the running Collie")
	}
	return sp, hubDir, nodeDir
}

func rewriteAndSync(sp *Super, delta int) error {
	sp.mu.Lock()
	sp.st.Settings.ReplyChars += delta
	sp.mu.Unlock()
	if err := sp.writeRouterFiles(); err != nil {
		return err
	}
	return sp.syncRouter(context.Background())
}

// The same text written and sent again while the launch waits is still
// asked about once the running Collie is kept.
func TestEnsureRemoteRouterKeptAsksAboutSameRewrite(t *testing.T) {
	sp, hubDir, nodeDir := keptRemoteLaunch(t, func(sp *Super) error { return rewriteAndSync(sp, 0) })
	mustSyncRouter(t, sp)
	doc := readTestFile(t, hubDir, "ROUTER.md")
	if !bytes.Equal(readTestFile(t, nodeDir, "ROUTER.md"), doc) || !rereadQueued(sp) {
		t.Fatalf("kept Collie was not asked about the new manual: queued=%v", rereadQueued(sp))
	}
	if !bytes.Equal(readTestFile(t, hubDir, routerReadFile), doc) {
		t.Fatal("the read record does not hold the asked-about manual")
	}
}

// Rewrites that go B → C → B while the launch waits leave the record at
// the last ask: B again later is not asked about twice.
func TestEnsureRemoteRouterKeptAfterRewriteBack(t *testing.T) {
	sp, hubDir, nodeDir := keptRemoteLaunch(t, func(sp *Super) error {
		if err := rewriteAndSync(sp, 1); err != nil {
			return err
		}
		return rewriteAndSync(sp, -1)
	})
	doc := readTestFile(t, hubDir, "ROUTER.md")
	if !bytes.Equal(readTestFile(t, nodeDir, "ROUTER.md"), doc) || !rereadQueued(sp) {
		t.Fatal("the rewrites were not asked about")
	}
	if !bytes.Equal(readTestFile(t, hubDir, routerReadFile), doc) {
		t.Fatal("the read record went back to before the rewrites")
	}
	sp.mu.Lock()
	sp.rereadTrig.Status = "delivered"
	sp.mu.Unlock()
	if err := rewriteAndSync(sp, 0); err != nil {
		t.Fatal(err)
	}
	if rereadQueued(sp) {
		t.Fatal("asked again about the text Collie was already asked to read")
	}
}
