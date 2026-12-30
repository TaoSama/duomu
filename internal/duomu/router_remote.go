package duomu

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Duomu (the router) and its dreams can run on a computer that joined the
// hub instead of on the hub itself: Settings.RouterMachine. The hub's
// ~/.duomu/router stays the copy everything here reads and writes (ROUTER.md,
// memory/, the memory page, dreams); routerSync mirrors it both ways with the
// same folder on that computer, where the agent works in it.

// routerSyncEvery is how often the hub pulls what Duomu wrote on its computer.
const routerSyncEvery = 10 * time.Second

// routerSyncMinGap bounds CLI-triggered full-directory syncs so bursts coalesce
// instead of looping back-to-back over the tunnel.
const routerSyncMinGap = 2 * time.Second

// routerSyncTimeout bounds one background sync. Large files continue in the
// next one, provided that a chunk (retried for up to a minute) got through.
const routerSyncTimeout = 75 * time.Second

// maxRouterFile bounds inline data and generated agent instructions. Larger notes travel separately.
const maxRouterFile = 1 << 20

// routerFile is one file of the router folder, as it travels between hub and node.
type routerFile struct {
	Data    []byte    `json:"data,omitempty"`
	Size    int64     `json:"size,omitempty"`
	SHA     string    `json:"sha,omitempty"` // deferred content, verified before publication
	Mod     time.Time `json:"mod"`
	Replace string    `json:"replace,omitempty"` // expected old task index hash
	Big     bool      `json:"big,omitempty"`     // not mirrored (oversized): preserve without replacing

	staged string // complete, verified content waiting on this computer (router_xfer.go)
}

type routerFiles struct {
	Protocol    int                   `json:"protocol"`
	Chunked     bool                  `json:"chunked,omitempty"` // takes and serves large files in chunks
	Receipt     string                `json:"receipt,omitempty"`
	Applying    string                `json:"applying,omitempty"`
	RetryDelete map[string]bool       `json:"retry_delete,omitempty"`
	Deleted     map[string]string     `json:"deleted,omitempty"`
	Dir         string                `json:"dir"` // the folder's absolute path on that computer
	Files       map[string]routerFile `json:"files"`
}

type routerChanges struct {
	Put       map[string]routerFile `json:"put,omitempty"`
	Del       []string              `json:"del,omitempty"`
	Replace   map[string]routerFile `json:"replace,omitempty"`     // conditional put (only if current hash matches Replace)
	DelIfHash map[string]string     `json:"del_if_hash,omitempty"` // conditional delete (only if current hash matches)
}

func (c routerChanges) empty() bool {
	return len(c.Put) == 0 && len(c.Del) == 0 && len(c.Replace) == 0 && len(c.DelIfHash) == 0
}

// routerSync is the hub's side of the mirror. base is what both copies held
// after the last sync, so a file changed or removed on one side wins over the
// other's old copy; it is kept per computer in the kv table across restarts.
type routerSync struct {
	run      sync.Mutex // held for a whole sync, network included: one at a time
	write    sync.Mutex
	writeGen uint64 // incremented under write whenever writeRouterFilesFor publishes

	mu       sync.Mutex // the fields below; never held across I/O
	machine  string
	dir      string // the folder on that computer, once a sync has told us
	base     map[string]string
	oversize string               // as router_oversize in kv, likewise
	notice   *routerStorageNotice // as in kv; nil: not read yet; guarded by sp.mu instead
	ioOn     string               // the computer that cannot read or write
	ioFails  int                  // and for how many syncs in a row
	fullFor  [2]time.Time         // until when background syncs leave each phase alone
	last     time.Time            // last attempt
	again    bool                 // a trigger arrived while a sync was running or within minGap
	minGap   time.Duration
	timer    *time.Timer
	timerGen uint64

	// A rewritten ROUTER.md Duomu on another computer should re-read. It
	// reads its own computer's copy, so the asking waits for a sync to that
	// computer that started after the write. rereadGen counts every write
	// and fresh read: a sync asks only if neither happened while it ran.
	// rereadMu is taken before sp.mu, never while holding sp.mu or mu.
	rereadMu  sync.Mutex
	reread    []byte
	rereadFor string // the computer it is for
	rereadGen uint64
	// markGen counts writes of routerReadFile; asked is the last request
	// checked against it, once on Duomu's computer.
	markGen uint64
	asked   []byte
}

func (rs *routerSync) minGapDuration() time.Duration {
	if rs.minGap > 0 {
		return rs.minGap
	}
	return routerSyncMinGap
}

func (rs *routerSync) armTimerLocked(wait time.Duration, fn func(uint64)) {
	if rs.timer != nil {
		return
	}
	rs.timerGen++
	gen := rs.timerGen
	rs.timer = time.AfterFunc(wait, func() { fn(gen) })
}

func (rs *routerSync) stopTimerLocked() {
	if rs.timer != nil {
		rs.timer.Stop()
		rs.timer = nil
	}
	rs.timerGen++
}

// routerMachineLocked: where Duomu is set to run, "" for the hub. It takes
// effect at the next launch; until then routerOn says where it runs.
func (sp *Super) routerMachineLocked() string { return sp.effectiveRouterSettingsLocked().Machine }

// routerOn: the computer the router runs on (or last started on), "" for the hub.
func (sp *Super) routerOn() string {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.routerOnLocked()
}

// machineBin is the duomu binary to run on m.
func (sp *Super) machineBin(m *Machine) string {
	switch {
	case m.Local:
		return sp.bin
	case m.Bin != "":
		return m.Bin
	}
	// A node too old to report X-*-Bin predates the Duomu rename and only has collie on PATH.
	return "collie"
}

// promptBin resolves the CLI on the computer that receives a prompt.
func (sp *Super) promptBin(machine string) string {
	if machine == "" && sp.bin != "" {
		return sp.bin
	}
	if machine != "" {
		if m, err := sp.s.herdr.machine(machine); err == nil {
			return sp.machineBin(m)
		}
	}
	return "duomu"
}

// routerTarget: the folder Duomu works in and the duomu binary it runs, on
// machine. The folder of a computer not synced with yet is "".
func (sp *Super) routerTarget(machine string) (dir, bin string) {
	if machine == "" {
		return sp.routerDir(), sp.bin
	}
	sp.rsync.mu.Lock()
	if sp.rsync.machine == machine {
		dir = sp.rsync.dir
	}
	sp.rsync.mu.Unlock()
	return dir, sp.promptBin(machine)
}

func (sp *Super) routerCwd(machine string) string {
	dir, _ := sp.routerTarget(machine)
	return dir
}

// syncRouter brings the hub's router folder and the one on Duomu's computer
// level, waiting for a sync already under way. Nothing to do on the hub.
func (sp *Super) syncRouter(ctx context.Context) error {
	machine := sp.routerOn()
	if machine == "" {
		return nil
	}
	rs := &sp.rsync
	rs.run.Lock()
	err := sp.syncRouterWith(ctx, machine)
	rs.mu.Lock()
	rs.last = time.Now()
	rerun := rs.again
	rs.again = false
	rs.run.Unlock()
	rs.mu.Unlock()
	if rerun {
		sp.triggerRouterSync()
	}
	return err
}

// triggerRouterSync requests a non-blocking sync after a Router CLI call;
// bursts within routerSyncMinGap coalesce into one delayed follow-up without
// raising concurrency above 1.
func (sp *Super) triggerRouterSync() {
	sp.startRouterSync(true)
}

// syncRouterDue runs from the loop: a pull every routerSyncEvery, skipped
// while one is still going so a slow tunnel never holds the loop up.
func (sp *Super) syncRouterDue() {
	sp.startRouterSync(false)
}

func (sp *Super) backgroundRouterSyncMachine() string {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if intent := sp.routerFallback.Intent; intent != nil && intent.State == coldSwitchLaunching {
		return ""
	}
	return sp.routerOnLocked()
}

func (sp *Super) startRouterSync(force bool) {
	if sp.s == nil || sp.s.herdr == nil {
		return
	}
	machine := sp.backgroundRouterSyncMachine()
	if machine == "" {
		return
	}
	rs := &sp.rsync
	rs.mu.Lock()
	now := time.Now()
	if now.Before(rs.fullFor[0]) {
		rs.mu.Unlock()
		return
	}
	if force {
		rs.again = true
		if wait := rs.minGapDuration() - now.Sub(rs.last); wait > 0 {
			rs.armTimerLocked(wait, sp.onRouterSyncTimer)
			rs.mu.Unlock()
			return
		}
		if !rs.run.TryLock() {
			rs.mu.Unlock()
			return
		}
		rs.again = false
		rs.stopTimerLocked()
		rs.last = now
		rs.mu.Unlock()
		go sp.runRouterSyncLoop(machine)
		return
	}
	if now.Sub(rs.last) < routerSyncEvery {
		rs.mu.Unlock()
		return
	}
	rs.last = now
	if !rs.run.TryLock() {
		rs.mu.Unlock()
		return
	}
	rs.again = false
	rs.stopTimerLocked()
	rs.mu.Unlock()

	go sp.runRouterSyncLoop(machine)
}

func (sp *Super) onRouterSyncTimer(gen uint64) {
	machine := sp.backgroundRouterSyncMachine()
	rs := &sp.rsync
	rs.mu.Lock()
	if rs.timerGen != gen {
		rs.mu.Unlock()
		return
	}
	rs.timer = nil
	if !rs.again || machine == "" {
		rs.again = false
		rs.mu.Unlock()
		return
	}
	if wait := rs.minGapDuration() - time.Since(rs.last); wait > 0 {
		rs.armTimerLocked(wait, sp.onRouterSyncTimer)
		rs.mu.Unlock()
		return
	}
	if !rs.run.TryLock() {
		// The active sync loop will inspect rs.again before releasing rs.run.
		rs.mu.Unlock()
		return
	}
	rs.again = false
	rs.last = time.Now()
	rs.mu.Unlock()

	sp.runRouterSyncLoop(machine)
}

func (sp *Super) runRouterSyncLoop(machine string) {
	rs := &sp.rsync
	for {
		if machine == sp.routerOn() {
			ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), routerBackgroundSync{}, true), routerSyncTimeout)
			known := sp.routerCwd(machine) != ""
			err := sp.syncRouterWith(ctx, machine)
			cancel()
			if errors.Is(err, errRouterSyncHeld) {
				// Said and logged when the space ran out.
			} else if err != nil {
				log.Printf("router sync with %s: %v", machine, err)
			} else if !known { // now ROUTER.md can carry that computer's paths
				if err := sp.writeRouterFiles(); err != nil {
					log.Printf("router files: %v", err)
				}
			}
		}
		nextMachine := sp.backgroundRouterSyncMachine()
		rs.mu.Lock()
		if !rs.again || nextMachine == "" {
			rs.again = false
			rs.run.Unlock()
			rs.mu.Unlock()
			return
		}
		if wait := rs.minGapDuration() - time.Since(rs.last); wait > 0 {
			rs.armTimerLocked(wait, sp.onRouterSyncTimer)
			rs.run.Unlock()
			rs.mu.Unlock()
			return
		}
		rs.again = false
		rs.last = time.Now()
		rs.mu.Unlock()
		machine = nextMachine
	}
}

// syncRouterNow: the hub changed the folder; the next tick sends it.
func (sp *Super) syncRouterNow() {
	sp.rsync.mu.Lock()
	sp.rsync.last = time.Time{}
	sp.rsync.mu.Unlock()
}

// syncRouterWith does one sync while its caller holds rsync.run. Publication
// is conditional on the snapshots and durable receipts fence stale retries.
func (sp *Super) syncRouterWith(ctx context.Context, machine string) (err error) {
	if err := sp.checkRouterWritable(); err != nil {
		return err
	}
	defer func() { err = sp.routerSyncDone(machine, err) }()
	rs := &sp.rsync
	rs.mu.Lock()
	if rs.machine != machine {
		rs.machine, rs.dir, rs.base = machine, "", nil
		rs.fullFor, rs.ioOn, rs.ioFails = [2]time.Time{}, "", 0
	}
	base := rs.base
	rs.mu.Unlock()
	rs.rereadMu.Lock()
	reread, gen := rs.reread, rs.rereadGen // stays pending until this sync is seen to send it
	if rs.rereadFor != machine {
		reread = nil // written for another computer: its own sync asks
	}
	rs.rereadMu.Unlock()
	var next map[string]string
	defer func() {
		if reread == nil {
			return
		}
		rs.rereadMu.Lock()
		defer rs.rereadMu.Unlock()
		if rs.rereadGen != gen {
			return // rewritten or freshly read meanwhile: that one counts
		}
		if err != nil || next["ROUTER.md"] != hashOf(routerFile{Data: reread}, true) {
			return // not on that computer yet: ask after a sync that sends it
		}
		rs.reread = nil
		if sp.routerOn() == machine {
			rs.asked = reread
			sp.routerDocChanged(sp.routerDir(), reread)
		}
	}()
	if base == nil {
		base = sp.loadSyncBase(machine)
	}
	client, cerr := sp.s.herdr.Client(machine)
	if cerr != nil {
		return cerr
	}
	var remote routerFiles
	if err := nodeJSON(ctx, client, "GET", routerPeerURL, nil, &remote); err != nil {
		return err
	}
	if err := sp.checkRouterWritable(); err != nil {
		return err
	}
	if remote.Protocol != routerPeerProtocol {
		return errRouterPeerUpgrade
	}
	if err := validateRouterManifest(remote.Files, remote.Deleted); err != nil {
		return err
	}
	base, stalePeer, err := sp.recoverRouterPush(machine, base, remote)
	if err != nil {
		return err
	}
	rs.write.Lock()
	snapGen := rs.writeGen
	local, err := routerSyncReadAll(sp.routerDir())
	rs.write.Unlock()
	if err != nil {
		return err
	}
	deleted, err := routerDeletionSnapshot(sp.routerDir(), local)
	if err != nil {
		return err
	}
	sp.holdOversizeRouterFiles(machine, local, remote.Files)
	push, pull, planned, geminiConflictErr, geminiBigErr := planRouterSyncDetailed(local, remote.Files, base, deleted, remote.Deleted, stalePeer)
	if geminiConflictErr != nil {
		return geminiConflictErr
	}
	if geminiBigErr != nil && sp.routerNeedsGeminiRules() {
		return geminiBigErr
	}
	changed := stalePeer || base == nil || !push.empty() || !maps.Equal(base, planned)
	conflicts, err := sp.preserveRouterDeletions(machine, local, remote.Files, base, deleted, remote.Deleted, planned, push)
	if err != nil {
		return err
	}
	// Each finished batch moves the baseline on: what an interrupted sync
	// already brought level must not look like a conflict after the next edit.
	if changed {
		base = agreedRouterBase(base, planned, local, remote.Files)
	}
	peer := routerPeer{machine, client, remote.Chunked}
	for i, phase := range splitRouterPhases(push, pull, local, remote.Files) {
		push, pull := phase[0], phase[1]
		if push.empty() && pull.empty() && i > 0 {
			break
		}
		if err := rs.heldPhase(ctx, i); err != nil {
			return err
		}
		exchange := func() error {
			edits, err := sp.preserveRouterEdits(ctx, peer, local, remote.Files, base, planned, push, pull)
			if err != nil {
				return err
			}
			sp.noteRouterConflicts(append(conflicts, edits...))
			conflicts = nil
			if base, err = sp.publishRouterPush(ctx, peer, base, &remote, push, deleted, stalePeer); err != nil {
				return err
			}
			base, err = sp.applyRouterPull(ctx, peer, pull, local, base, planned, snapGen)
			return err
		}
		if err := exchange(); err != nil {
			return sp.routerPhaseFailed(machine, i, err)
		}
	}
	if err := sp.checkRouterWritable(); err != nil {
		return err
	}
	next = planned
	if changed {
		if err := sp.finishRouterPush(machine, next, remote.Receipt); err != nil {
			return err
		}
	}
	rs.mu.Lock()
	rs.dir, rs.base = remote.Dir, next
	rs.mu.Unlock()
	return nil
}

func (sp *Super) loadSyncBase(machine string) map[string]string {
	if sp.db == nil {
		return nil
	}
	var raw string
	err := sp.db.QueryRow(`SELECT v FROM kv WHERE k=?`, "router_sync:"+machine).Scan(&raw)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			log.Printf("router sync base: %v", err)
		}
		return nil
	}
	var base map[string]string
	if err := json.Unmarshal([]byte(raw), &base); err != nil {
		log.Printf("router sync base: %v", err)
		return nil
	}
	return base
}

func (sp *Super) saveSyncBase(machine string, base map[string]string) {
	if sp.db == nil {
		return
	}
	b, err := json.Marshal(base)
	if err == nil {
		_, err = sp.db.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, "router_sync:"+machine, string(b))
	}
	if err != nil {
		log.Printf("router sync base: %v", err)
	}
}

// routerNeedsGeminiRules reports whether the active router engine reads
// GEMINI.md / .agents/rules/router-part*.md (or when no engine is configured).
// Non-Gemini engines (e.g., claude, codex) still skip an unmirrorable Gemini
// group atomically without blocking unrelated operations like dreams.
func (sp *Super) routerNeedsGeminiRules() bool {
	if sp == nil || sp.st == nil {
		return true
	}
	sp.mu.Lock()
	kind := sp.effectiveRouterSettingsLocked().Kind
	sp.mu.Unlock()
	if kind == "" {
		return true
	}
	return kinds[kind] == "agy"
}

// A first contact or a missing baseline has no deletion authority.
// Without an explicit matching tombstone, missing files are repaired.
// It returns what to send to the node, what to apply here, and the new base.
func planRouterSync(local, remote map[string]routerFile, base map[string]string) (push, pull routerChanges, next map[string]string) {
	push, pull, next, _, _ = planRouterSyncDetailed(local, remote, base, nil, nil, false)
	return push, pull, next
}

func planRouterSyncDetailed(local, remote map[string]routerFile, base, localDeleted, remoteDeleted map[string]string, stalePeer bool) (push, pull routerChanges, next map[string]string, geminiConflictErr, geminiBigErr error) {
	push.Put, pull.Put, next = map[string]routerFile{}, map[string]routerFile{}, map[string]string{}
	if stalePeer {
		// A different receipt can mean an offline revert, even if the node
		// currently holds the exact bytes in our older snapshot.
		localDeleted = nil
	}
	seen := map[string]bool{}
	for _, m := range []map[string]routerFile{local, remote} {
		for p := range m {
			seen[p] = true
		}
	}
	for p := range base {
		seen[p] = true
	}
	var geminiGroup []string
	for p := range seen {
		if isManagedGeminiSyncPath(p, local, remote, base) {
			geminiGroup = append(geminiGroup, p)
		}
	}
	sort.Strings(geminiGroup)
	if len(geminiGroup) > 0 {
		geminiConflictErr, geminiBigErr = planGeminiGroupSync(geminiGroup, local, remote, base, localDeleted, &push, next)
	}
	geminiSet := make(map[string]struct{}, len(geminiGroup))
	for _, p := range geminiGroup {
		geminiSet[p] = struct{}{}
	}
	for p := range seen {
		if p == routerReadFile { // the hub's own record of what Duomu read
			continue
		}
		if _, ok := geminiSet[p]; ok {
			continue
		}
		if isRemoteGeminiRulePath(p) {
			// Unmanaged router-part<N>.md that the Hub does not own: leave it
			// alone rather than deleting the user's file or pulling it into
			// the Hub's reserved rule slot.
			if b, ok := base[p]; ok {
				next[p] = b
			}
			continue
		}
		l, lok := local[p]
		r, rok := remote[p]
		if l.Big || r.Big { // too big to mirror: leave both copies alone
			if b, ok := base[p]; ok {
				next[p] = b
			}
			continue
		}
		if topic, isInlined := legacyInlinedHelpTopic(p); isInlined && rok && isLegacyInlinedHelpFile(topic, r.Data) {
			rh := hashOf(r, true)
			if !lok {
				// Never pull an obsolete built-in help artifact back to the hub;
				// conditionally purge the stale snapshot via DelIfHash only (never
				// Put/Del) so older nodes safely skip until upgraded and concurrent
				// user edits between GET and POST are preserved.
				push.delIfHash(p, rh)
				continue
			}
			if !isLegacyInlinedHelpFile(topic, l.Data) {
				// Hub holds a user-authored file at this path; conditionally replace
				// the remote's obsolete built-in artifact via Replace only (never Put)
				// so older nodes safely skip until upgraded and concurrent node edits
				// between GET and POST are preserved.
				push.replaceIfHash(p, l, rh)
				next[p] = hashOf(l, true)
				continue
			}
		}
		lh, rh := hashOf(l, lok), hashOf(r, rok)
		b, known := base[p]
		canDeleteLocal := known && b != "" && remoteDeleted[p] != ""
		canDeleteRemote := known && b != "" && localDeleted[p] != ""
		switch {
		case lh == rh:
		case p == "ROUTER.md" && (!known || stalePeer):
			// The Hub generates the manual after discovering the node's paths.
			// Until then, leave any previous installation's manual on the node.
			if lok {
				push.take(p, l, true)
			}
		case !lok && rok && p != routerTaskIndexPath && strings.EqualFold(p, routerTaskIndexPath) &&
			generatedTaskIndex(local[routerTaskIndexPath].Data) && (stalePeer || !known || rh != b):
			// Preserve a remote legacy spelling of the generated path.
			pull.take(p, r, true)
			lh = rh
		case p == routerTaskIndexPath && generatedTaskIndex(l.Data) && rok && !generatedTaskIndex(r.Data) && (stalePeer || !known || rh != b):
			// A task file from before the index was introduced takes priority.
			pull.take(p, r, true)
			lh = rh
		case p == routerTaskIndexPath && generatedTaskIndex(l.Data):
			if taskIndexNameConflict(local) || taskIndexNameConflict(remote) {
				if known {
					next[p] = b
				}
				continue
			}
			if rok && !generatedTaskIndex(r.Data) {
				l.Replace = rh // the legacy file matches base and was removed on the hub
			}
			push.take(p, l, true)
		case p == routerTaskIndexPath && generatedTaskIndex(r.Data):
			if lok {
				push.take(p, l, true)
			}
		case !lok && canDeleteRemote && rh == b:
			push.take(p, l, false)
		case !rok && canDeleteLocal && lh == b:
			pull.take(p, r, false)
			lh = ""
		case !lok:
			pull.take(p, r, true)
			lh = rh
		case !rok || !stalePeer && known && rh == b:
			push.take(p, l, true)
		case known && (lh == b || stalePeer && rh == b || p == "ROUTER.md"):
			// With a shared receipt, keep an actual node edit to the manual.
			// A pending re-read waits until the generated text reaches the node.
			pull.take(p, r, true)
			lh = rh
		default:
			// Concurrent edits have no reliable clock ordering. The displaced
			// version is persisted under its digest before publishing either side.
			push.take(p, l, true)
		}
		if lh != "" {
			next[p] = lh
		}
	}
	return push, pull, next, geminiConflictErr, geminiBigErr
}

func isManagedGeminiSyncPath(p string, local, remote map[string]routerFile, base map[string]string) bool {
	if !isRemoteGeminiRulePath(p) {
		return false
	}
	if p == "GEMINI.md" {
		return true
	}
	l, lok := local[p]
	r, rok := remote[p]
	if lok && bytes.HasPrefix(l.Data, []byte(geminiRuleHeader)) {
		return true
	}
	if rok && bytes.HasPrefix(r.Data, []byte(geminiRuleHeader)) {
		return true
	}
	if base[p] != "" && ((!lok && !rok) || (lok && l.Big) || (rok && r.Big)) {
		return true
	}
	return false
}

// planGeminiGroupSync makes the Hub authoritative for GEMINI.md and its managed
// router-part<N>.md files, syncing them as one indivisible unit so remote clock
// skew never pulls stale Gemini rules back onto the Hub. If any managed member
// cannot be mirrored (>maxRouterFile) or a remote managed slot is occupied by
// an unmanaged file, the entire group is refused with no partial transfer.
func planGeminiGroupSync(paths []string, local, remote map[string]routerFile, base, deleted map[string]string, push *routerChanges, next map[string]string) (conflictErr, bigErr error) {
	preserveBase := func() {
		for _, p := range paths {
			if b, ok := base[p]; ok {
				next[p] = b
			}
		}
	}
	for _, p := range paths {
		l, lok := local[p]
		r, rok := remote[p]
		if l.Big || r.Big {
			preserveBase()
			return nil, fmt.Errorf("cannot sync Gemini rules: %s exceeds %dB mirror limit", p, maxRouterFile)
		}
		if p != "GEMINI.md" && lok && rok && !bytes.HasPrefix(r.Data, []byte(geminiRuleHeader)) {
			preserveBase()
			return fmt.Errorf("cannot sync Gemini rules: remote %s is occupied by an unmanaged file", p), nil
		}
	}
	for _, p := range paths {
		l, lok := local[p]
		r, rok := remote[p]
		lh, rh := hashOf(l, lok), hashOf(r, rok)
		if !lok && rok && (deleted[p] == "" || base[p] != rh) {
			// Missing managed rules alone do not authorize a deletion.
			if b, ok := base[p]; ok {
				next[p] = b
			}
			continue
		}
		if lh != rh {
			push.take(p, l, lok)
		}
		if lh != "" {
			next[p] = lh
		}
	}
	return nil, nil
}

// filterStalePull drops pull entries whose local targets changed after the sync
// snapshot, hit a symlink inside the router folder, or target a Gemini rule
// path (the Hub is the sole authority for generated Gemini rules), restoring
// planned base entries for skipped paths so the next sync reconciles cleanly.
func filterStalePull(pull routerChanges, snap, now map[string]routerFile, blocked map[string]bool, base, planned map[string]string) (routerChanges, bool) {
	out := routerChanges{Put: map[string]routerFile{}}
	skipped := false
	restoreBase := func(p string) {
		if b, ok := base[p]; ok {
			planned[p] = b
		} else {
			delete(planned, p)
		}
	}
	for p, f := range pull.Put {
		if isRemoteGeminiRulePath(p) || blocked[p] {
			restoreBase(p)
			skipped = true
			continue
		}
		l1, ok1 := snap[p]
		l2, ok2 := now[p]
		if hashOf(l1, ok1) != hashOf(l2, ok2) {
			restoreBase(p)
			skipped = true
			continue
		}
		out.Put[p] = f
	}
	for _, p := range pull.Del {
		if isRemoteGeminiRulePath(p) || blocked[p] {
			restoreBase(p)
			skipped = true
			continue
		}
		l1, ok1 := snap[p]
		l2, ok2 := now[p]
		if hashOf(l1, ok1) != hashOf(l2, ok2) {
			restoreBase(p)
			skipped = true
			continue
		}
		out.Del = append(out.Del, p)
	}
	return out, skipped
}

func (c *routerChanges) take(p string, f routerFile, ok bool) {
	if ok {
		c.Put[p] = f
	} else {
		c.Del = append(c.Del, p)
	}
}

func (c *routerChanges) replaceIfHash(p string, f routerFile, expected string) {
	if expected == "" {
		return
	}
	f.Replace = expected
	if c.Replace == nil {
		c.Replace = map[string]routerFile{}
	}
	c.Replace[p] = f
}

func (c *routerChanges) delIfHash(p, expected string) {
	if expected == "" {
		return
	}
	if c.DelIfHash == nil {
		c.DelIfHash = map[string]string{}
	}
	c.DelIfHash[p] = expected
}

func hashOf(f routerFile, ok bool) string {
	if !ok {
		return ""
	}
	if f.SHA != "" {
		return f.SHA
	}
	h := sha256.Sum256(f.Data)
	return hex.EncodeToString(h[:])
}

// routerSyncReadAll is overridden in tests to count full-directory scans during sync.
var routerSyncReadAll = readRouterFiles

// readRouterFilePaths reads only the local paths referenced by pull.Put and
// pull.Del (skipping Gemini rule paths, which filterStalePull always rejects),
// verifying dir itself and every parent component inside dir are real
// directories without following symlinks (while still allowing ancestor
// components above dir, such as a symlinked home directory). Paths whose root,
// parent, or leaf hits a symlink are recorded in blocked so filterStalePull
// skips them.
func readRouterFilePaths(dir string, pull routerChanges) (map[string]routerFile, map[string]bool, error) {
	out := make(map[string]routerFile, len(pull.Put)+len(pull.Del))
	var blocked map[string]bool
	markBlocked := func(p string) {
		if blocked == nil {
			blocked = map[string]bool{}
		}
		blocked[p] = true
	}
	cleanDir := filepath.Clean(dir)
	rootInfo, err := os.Lstat(cleanDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return out, nil, nil
		}
		return nil, nil, err
	}
	if rootInfo.Mode()&os.ModeSymlink != 0 {
		for p := range pull.Put {
			markBlocked(p)
		}
		for _, p := range pull.Del {
			markBlocked(p)
		}
		return out, blocked, nil
	}
	if !rootInfo.IsDir() {
		return out, nil, nil
	}
	seen := make(map[string]struct{}, len(pull.Put)+len(pull.Del))
	readOne := func(p string) error {
		if isRemoteGeminiRulePath(p) {
			return nil
		}
		if _, dup := seen[p]; dup {
			return nil
		}
		seen[p] = struct{}{}
		full, err := routerPath(cleanDir, p)
		if err != nil {
			return err
		}
		parts := strings.Split(p, "/")
		cur := cleanDir
		for _, part := range parts[:len(parts)-1] {
			cur = filepath.Join(cur, part)
			fi, err := os.Lstat(cur)
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
					return nil
				}
				return err
			}
			if fi.Mode()&os.ModeSymlink != 0 {
				markBlocked(p)
				return nil
			}
			if !fi.IsDir() {
				return nil
			}
		}
		fi, err := os.Lstat(full)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
				return nil
			}
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			markBlocked(p)
			return nil
		}
		if !fi.Mode().IsRegular() || strings.HasPrefix(fi.Name(), ".duomu-archive-") || strings.HasPrefix(fi.Name(), ".collie-archive-") {
			return nil
		}
		f, err := scanRouterEntry(full, p, fi)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		out[p] = f
		return nil
	}
	for p := range pull.Put {
		if err := readOne(p); err != nil {
			return nil, nil, err
		}
	}
	for _, p := range pull.Del {
		if err := readOne(p); err != nil {
			return nil, nil, err
		}
	}
	return out, blocked, nil
}

// readRouterFiles lists the folder: regular files only, by slash path.
func readRouterFiles(dir string) (map[string]routerFile, error) {
	out := map[string]routerFile{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if !d.Type().IsRegular() || strings.HasPrefix(d.Name(), ".duomu-archive-") || strings.HasPrefix(d.Name(), ".collie-archive-") {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		f, err := scanRouterEntry(p, key, fi)
		if err != nil {
			return err
		}
		out[key] = f
		return nil
	})
	return out, err
}

// routerChangesTouchTasks reports whether a pulled sync changes any task file under memory/tasks/.
func routerChangesTouchTasks(c routerChanges) bool {
	for p := range c.Put {
		if strings.HasPrefix(p, "memory/tasks/") {
			return true
		}
	}
	for _, p := range c.Del {
		if strings.HasPrefix(p, "memory/tasks/") {
			return true
		}
	}
	for p := range c.Replace {
		if strings.HasPrefix(p, "memory/tasks/") {
			return true
		}
	}
	for p := range c.DelIfHash {
		if strings.HasPrefix(p, "memory/tasks/") {
			return true
		}
	}
	return false
}

// applyRouterChanges writes and removes files inside dir, keeping their times.
// Gemini rule files (GEMINI.md and .agents/rules/router-part<N>.md) are staged
// and committed as one group so a mid-update failure never leaves partial rules.
func applyRouterChanges(dir string, c routerChanges) error {
	return applyCheckedRouterChanges(dir, c, nil, nil)
}

func applyCheckedRouterChanges(dir string, c routerChanges, expect, stamps map[string]string) error {
	var geminiPut []string
	var otherPut []string
	for p := range c.Put {
		if isRemoteGeminiRulePath(p) {
			geminiPut = append(geminiPut, p)
		} else {
			otherPut = append(otherPut, p)
		}
	}
	sort.Strings(geminiPut)
	sort.Strings(otherPut)

	var geminiDel []string
	var otherDel []string
	for _, p := range c.Del {
		if isRemoteGeminiRulePath(p) {
			geminiDel = append(geminiDel, p)
		} else {
			otherDel = append(otherDel, p)
		}
	}
	sort.Strings(geminiDel)
	sort.Strings(otherDel)

	if len(geminiPut) > 0 || len(geminiDel) > 0 {
		if err := applyGeminiRouterChanges(dir, geminiPut, geminiDel, c.Put); err != nil {
			return err
		}
	}

	for _, p := range otherPut {
		if err := publishRouterFile(dir, p, c.Put[p], expect); err != nil {
			return err
		}
	}
	for _, p := range otherDel {
		if err := removeRouterFile(dir, p, expect, stamps[p]); err != nil {
			return err
		}
	}

	var replacePaths []string
	for p := range c.Replace {
		if !isRemoteGeminiRulePath(p) {
			replacePaths = append(replacePaths, p)
		}
	}
	sort.Strings(replacePaths)
	for _, p := range replacePaths {
		f := c.Replace[p]
		if f.Replace == "" {
			continue
		}
		full, err := routerPath(dir, p)
		if err != nil {
			return err
		}
		ok, err := routerFileMatchesHash(full, f.Replace)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if err := publishRouterFile(dir, p, f, map[string]string{p: f.Replace}); err != nil {
			return err
		}
	}

	var delIfHashPaths []string
	for p := range c.DelIfHash {
		if !isRemoteGeminiRulePath(p) {
			delIfHashPaths = append(delIfHashPaths, p)
		}
	}
	sort.Strings(delIfHashPaths)
	for _, p := range delIfHashPaths {
		expected := c.DelIfHash[p]
		if expected == "" {
			continue
		}
		full, err := routerPath(dir, p)
		if err != nil {
			return err
		}
		ok, err := routerFileMatchesHash(full, expected)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if err := removeRouterFile(dir, p, map[string]string{p: expected}, ""); err != nil {
			return err
		}
	}
	return flushRouterChangeDirs(dir, expect)
}

// routerFileMatchesHash reports whether full currently holds a regular file
// whose SHA-256 equals expected.
func routerFileMatchesHash(full, expected string) (bool, error) {
	fi, err := os.Lstat(full)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if !fi.Mode().IsRegular() {
		return false, nil
	}
	b, err := os.ReadFile(full)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return hashOf(routerFile{Data: b}, true) == expected, nil
}

func applyGeminiRouterChanges(dir string, putPaths, delPaths []string, put map[string]routerFile) error {
	type preparedRemote struct {
		rel       string
		full      string
		file      routerFile
		hadPrev   bool
		prevBytes []byte
		prevMod   time.Time
		unchanged bool
	}
	// Put overflow parts before GEMINI.md so parts are validated and committed first.
	ordered := make([]string, 0, len(putPaths))
	hasMain := false
	for _, p := range putPaths {
		if p == "GEMINI.md" {
			hasMain = true
			continue
		}
		ordered = append(ordered, p)
	}
	if hasMain {
		ordered = append(ordered, "GEMINI.md")
	}

	targets := make([]preparedRemote, 0, len(ordered))
	for _, p := range ordered {
		full, err := routerPath(dir, p)
		if err != nil {
			return err
		}
		requireMarker := p != "GEMINI.md"
		exists, allowed, prev, err := inspectGeminiRouterTarget(full, requireMarker)
		if err != nil {
			return err
		}
		if !allowed {
			return fmt.Errorf("cannot sync %s: path is occupied by an unmanaged file or directory", p)
		}
		var prevMod time.Time
		if exists {
			if fi, err := os.Stat(full); err == nil {
				prevMod = fi.ModTime()
			}
		}
		f := put[p]
		targets = append(targets, preparedRemote{
			rel:       p,
			full:      full,
			file:      f,
			hadPrev:   exists,
			prevBytes: prev,
			prevMod:   prevMod,
			unchanged: exists && bytes.Equal(prev, f.Data),
		})
	}

	var ops []stagedFileOp
	for _, t := range targets {
		if t.unchanged {
			if !t.file.Mod.IsZero() {
				if err := os.Chtimes(t.full, t.file.Mod, t.file.Mod); err != nil {
					cleanupStagedFiles(ops)
					return err
				}
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(t.full), 0o700); err != nil {
			cleanupStagedFiles(ops)
			return err
		}
		staged, err := stageArchiveFile(t.full, t.file.Data, 0o600)
		if err != nil {
			cleanupStagedFiles(ops)
			return err
		}
		if !t.file.Mod.IsZero() {
			if err := os.Chtimes(staged, t.file.Mod, t.file.Mod); err != nil {
				_ = os.Remove(staged)
				cleanupStagedFiles(ops)
				return err
			}
		}
		ops = append(ops, stagedFileOp{
			target:    t.full,
			staged:    staged,
			hadPrev:   t.hadPrev,
			prevBytes: t.prevBytes,
			prevMod:   t.prevMod,
		})
	}
	var dels []stagedDeleteOp
	for _, p := range delPaths {
		full, err := routerPath(dir, p)
		if err != nil {
			cleanupStagedFiles(ops)
			return err
		}
		if p != "GEMINI.md" {
			exists, managed, _, err := inspectGeminiRouterTarget(full, true)
			if err != nil {
				cleanupStagedFiles(ops)
				return err
			}
			if !exists || !managed {
				continue
			}
		}
		dels = append(dels, newStagedDeleteOp(full))
	}
	return commitStagedAndDeletes(ops, dels, os.Rename)
}

// routerPath resolves a synced path inside dir and refuses anything outside it.
func routerPath(dir, rel string) (string, error) {
	clean := path.Clean("/" + rel)[1:]
	if clean == "" || clean != rel || strings.HasPrefix(rel, "/") {
		return "", fmt.Errorf("bad router path %q", rel)
	}
	return filepath.Join(dir, filepath.FromSlash(clean)), nil
}

// routerContext is checkHandover's reading of Duomu's context, wherever it runs.
func (sp *Super) routerContext(ctx context.Context, machine, kind, session, pane string) ctxUsage {
	cwd := sp.routerCwd(machine)
	if machine == "" {
		return sp.s.contextFor(ctx, kind, session, pane, cwd, 0)
	}
	client, err := sp.s.herdr.Client(machine)
	if err != nil {
		return ctxUsage{}
	}
	local, _ := split(pane)
	q := url.Values{"kind": {kind}, "session": {session}, "pane": {local}, "cwd": {cwd}}
	var u ctxUsage
	if err := nodeJSON(ctx, client, "GET", "/api/context?"+q.Encode(), nil, &u); err != nil {
		log.Printf("router context: %v", err)
	}
	return u
}

// remoteMessages reads an ended session of Duomu's on another computer, for
// the dream's input.
func (sp *Super) remoteMessages(ctx context.Context, e *Ended) transcriptPage {
	client, err := sp.s.herdr.Client(e.Machine)
	if err != nil {
		return transcriptPage{}
	}
	q := url.Values{"kind": {e.Kind}, "session": {e.Session}, "cwd": {e.Cwd}}
	var out transcriptPage
	if err := nodeJSON(ctx, client, "GET", "/api/transcript?"+q.Encode(), nil, &out); err != nil {
		log.Printf("dream input from %s: %v", e.Machine, err)
		return transcriptPage{}
	}
	return out
}
