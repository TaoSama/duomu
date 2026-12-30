package duomu

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
)

// routerReadFile keeps a copy of the ROUTER.md the running Duomu read.
const routerReadFile = ".router-read.md"

// routerDocChanged: ROUTER.md was just written (a new build, new settings).
// The running Duomu read it when its session began; if it now says
// something else, have it read it again. The caller holds rsync.rereadMu.
func (sp *Super) routerDocChanged(dir string, doc []byte) {
	if sp.checkRouterWritable() != nil {
		return
	}
	read, err := os.ReadFile(filepath.Join(dir, routerReadFile))
	if err != nil || bytes.Equal(read, doc) {
		return // no session has read it yet, or nothing changed
	}
	os.WriteFile(filepath.Join(dir, routerReadFile), doc, 0o600)
	sp.rsync.markGen++
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if t := sp.rereadTrig; t != nil && t.Status == "queued" {
		return // already asked
	}
	sp.rereadTrig = sp.ingestLocked("system", mainThread, "collie", "ROUTER.md changed (a new Duomu build or new settings). Re-read it now and work by it from here on. Nothing to tell the human.", "", "", "")
}

// routerReadsFresh: a new session is starting and reads ROUTER.md as it is.
// It returns what it replaced, for routerKept should no session start.
func (sp *Super) routerReadsFresh() (prev routerRead) {
	if sp.checkRouterWritable() != nil {
		return
	}
	rs := &sp.rsync
	rs.rereadMu.Lock() // a sync finishing now must not ask about an older one
	defer rs.rereadMu.Unlock()
	rs.rereadGen++
	prev.reread, prev.rereadFor, prev.gen = rs.reread, rs.rereadFor, rs.rereadGen
	rs.reread = nil // it reads them anyway
	dir := sp.routerDir()
	prev.marker, _ = os.ReadFile(filepath.Join(dir, routerReadFile))
	if b, err := os.ReadFile(filepath.Join(dir, "ROUTER.md")); err == nil {
		os.WriteFile(filepath.Join(dir, routerReadFile), b, 0o600)
		rs.markGen++
	}
	prev.markGen = rs.markGen
	sp.mu.Lock()
	if t := sp.rereadTrig; t != nil && t.Status == "queued" {
		t.Status = "ignored" // it reads them anyway
		prev.ignored = t
	}
	sp.rereadTrig = nil
	sp.mu.Unlock()
	return prev
}

// routerRead is what routerReadsFresh replaced.
type routerRead struct {
	marker    []byte   // routerReadFile as it was, nil if there was none
	markGen   uint64   // rsync.markGen right after it
	ignored   *Trigger // the queued re-read it set aside
	reread    []byte   // the re-read that was waiting for a sync
	rereadFor string
	gen       uint64 // rsync.rereadGen right after it
}

// routerKept undoes routerReadsFresh when no new session started after it:
// the running Duomu, if any, still has only what it read or was asked
// about before, and the requests it set aside stand again.
func (sp *Super) routerKept(prev routerRead) {
	if sp.checkRouterWritable() != nil {
		return
	}
	rs := &sp.rsync
	rs.rereadMu.Lock()
	rollback := prev.marker != nil && rs.markGen == prev.markGen // else a later ask moved it on
	if rollback {
		if err := os.WriteFile(filepath.Join(sp.routerDir(), routerReadFile), prev.marker, 0o600); err != nil {
			log.Printf("router reread: %v", err)
		}
	}
	restored := rs.rereadGen == prev.gen && prev.reread != nil // else a later rewrite set its own request
	if restored {
		rs.reread, rs.rereadFor = prev.reread, prev.rereadFor
	} else if rollback && rs.rereadGen != prev.gen && rs.reread == nil && rs.asked != nil {
		sp.routerDocChanged(sp.routerDir(), rs.asked) // that later request was checked against the set-aside record
	}
	sp.mu.Lock()
	if t := prev.ignored; t != nil && t.Status == "ignored" && sp.rereadTrig == nil {
		t.Status, sp.rereadTrig = "queued", t
		sp.changed()
	}
	sp.mu.Unlock()
	rs.rereadMu.Unlock()
	if restored {
		sp.syncRouterNow()
	}
}
