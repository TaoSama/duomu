package duomu

import (
	"database/sql"
	"log"
	"net/http"
	"sync"
	"time"
)

// herdr says "done" (finished, not looked at yet) until its own TUI focuses
// the pane. Opening it in Collie is looking at it too, so the hub keeps both
// the completion timestamp and the seen acknowledgement for the current round
// in herd.db: a restart or node reconnect preserves done_since, never revives
// an already-seen round, and records a fresh done_since when a new round ends.

const reconnectSeenGrace = 30 * time.Second

type seenRound struct {
	Session       string
	CompletionSeq uint64
	HasAgent      bool
	AgentVer      listVersion
	ActivityAt    time.Time
}

type seenPaneState struct {
	Pane          string
	Session       string
	CompletionSeq uint64
	Done          bool
	DoneSince     time.Time
	Seen          bool
	SeenAt        time.Time
	FirstSeenAt   time.Time
	// UsedAt: when it was first seen running or done, or given a message from
	// here. Only a pane launched as a new session by the user (UserCreated)
	// and not used yet is reported as fresh.
	UsedAt                 time.Time
	UserCreated            bool
	UpdatedAt              time.Time
	startPending           bool        // created by RecordStart, not yet observed in any pane.list snapshot
	startVer               listVersion // lastVer[machine] when RecordStart ran; only a strictly newer snapshot may prune it
	startRecordedAt        time.Time   // host monotonic time.Now() when RecordStart ran; pre-launch samples cannot prune it
	prevSeen               bool        // cleared non-done state came directly from a seen done round
	prevSeenCleared        time.Time   // when prevSeen was cleared by a non-done status
	unverifiedReconnect    bool        // carried over seen across reconnect without ActivityAt yet
	reconnectSeenCandidate bool        // flipped seen->unseen on reconnect with higher seq while ActivityAt was missing
}

type seenPanes struct {
	mu             sync.Mutex
	db             *sql.DB
	loaded         bool
	now            func() time.Time
	entries        map[string]*seenPaneState
	synced         map[string]bool        // machine -> completed initial snapshot after start/reconnect
	baselineEpoch  map[string]uint64      // machine -> highest epoch whose baseline pass has finished
	reconnectAt    map[string]time.Time   // machine -> when the machine most recently reconnected
	reconnectEpoch map[string]uint64      // machine -> epoch that recorded reconnectAt
	lastVer        map[string]listVersion // machine -> highest committed pane snapshot version
	lastAgentVer   map[string]listVersion // machine -> highest committed agent snapshot version
}

func (sp *seenPanes) clock() time.Time {
	if sp.now != nil {
		return sp.now()
	}
	return time.Now()
}

func (sp *seenPanes) attachDB(db *sql.DB) {
	if db == nil {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.db == db {
		return
	}
	sp.db = db
	sp.loaded = false
	sp.ensureLoadedLocked()
}

func (sp *seenPanes) ensureLoadedLocked() {
	if sp.entries == nil {
		sp.entries = map[string]*seenPaneState{}
	}
	if sp.synced == nil {
		sp.synced = map[string]bool{}
	}
	if sp.baselineEpoch == nil {
		sp.baselineEpoch = map[string]uint64{}
	}
	if sp.reconnectAt == nil {
		sp.reconnectAt = map[string]time.Time{}
	}
	if sp.reconnectEpoch == nil {
		sp.reconnectEpoch = map[string]uint64{}
	}
	if sp.lastVer == nil {
		sp.lastVer = map[string]listVersion{}
	}
	if sp.lastAgentVer == nil {
		sp.lastAgentVer = map[string]listVersion{}
	}
	if sp.loaded || sp.db == nil {
		return
	}
	sp.loaded = true
	rows, err := sp.db.Query(`SELECT pane, session, completion_seq, done, done_since, seen, seen_at, first_seen_at, used_at, user_created, updated_at FROM pane_seen`)
	if err != nil {
		log.Printf("load pane_seen: %v", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var (
			pane, session                                             string
			compSeq                                                   int64
			done, seen, userCreated                                   int
			doneSinceNano, seenAtNano, firstSeenAtNano, updatedAtNano int64
			usedAtNano                                                int64
		)
		if err := rows.Scan(&pane, &session, &compSeq, &done, &doneSinceNano, &seen, &seenAtNano, &firstSeenAtNano, &usedAtNano, &userCreated, &updatedAtNano); err != nil {
			log.Printf("scan pane_seen: %v", err)
			continue
		}
		if pane == "" {
			continue
		}
		e := &seenPaneState{
			Pane:        pane,
			Session:     session,
			Done:        done != 0,
			Seen:        seen != 0,
			UserCreated: userCreated != 0,
		}
		if compSeq > 0 {
			e.CompletionSeq = uint64(compSeq)
		}
		if doneSinceNano > 0 {
			e.DoneSince = time.Unix(0, doneSinceNano)
		}
		if seenAtNano > 0 {
			e.SeenAt = time.Unix(0, seenAtNano)
		}
		if firstSeenAtNano > 0 {
			e.FirstSeenAt = time.Unix(0, firstSeenAtNano)
		}
		if usedAtNano > 0 {
			e.UsedAt = time.Unix(0, usedAtNano)
		}
		if updatedAtNano > 0 {
			e.UpdatedAt = time.Unix(0, updatedAtNano)
		}
		sp.entries[pane] = e
	}
}

func timeToNano(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func (sp *seenPanes) saveLocked(e *seenPaneState) error {
	if sp.db == nil || e == nil || e.Pane == "" {
		return nil
	}
	done, seen, userCreated := 0, 0, 0
	if e.Done {
		done = 1
	}
	if e.Seen {
		seen = 1
	}
	if e.UserCreated {
		userCreated = 1
	}
	if _, err := sp.db.Exec(
		`INSERT INTO pane_seen(pane, session, completion_seq, done, done_since, seen, seen_at, first_seen_at, used_at, user_created, updated_at)
		 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(pane) DO UPDATE SET
		   session=excluded.session,
		   completion_seq=excluded.completion_seq,
		   done=excluded.done,
		   done_since=excluded.done_since,
		   seen=excluded.seen,
		   seen_at=excluded.seen_at,
		   first_seen_at=COALESCE(NULLIF(pane_seen.first_seen_at, 0), excluded.first_seen_at),
		   used_at=COALESCE(NULLIF(pane_seen.used_at, 0), excluded.used_at),
		   user_created=MAX(pane_seen.user_created, excluded.user_created),
		   updated_at=excluded.updated_at`,
		e.Pane, e.Session, int64(e.CompletionSeq), done, timeToNano(e.DoneSince), seen, timeToNano(e.SeenAt), timeToNano(e.FirstSeenAt), timeToNano(e.UsedAt), userCreated, timeToNano(e.UpdatedAt),
	); err != nil {
		log.Printf("save pane_seen %s: %v", e.Pane, err)
		return err
	}
	return nil
}

func (sp *seenPanes) deleteLocked(pane string) {
	if sp.db == nil || pane == "" {
		return
	}
	if _, err := sp.db.Exec(`DELETE FROM pane_seen WHERE pane = ?`, pane); err != nil {
		log.Printf("delete pane_seen %s: %v", pane, err)
	}
}

func sameSeenRound(e *seenPaneState, round seenRound) bool {
	if e == nil || !e.Done {
		return false
	}
	if !round.HasAgent {
		return true
	}
	if e.Session != "" && round.Session != "" && e.Session != round.Session {
		return false
	}
	if round.CompletionSeq > 0 && e.CompletionSeq > 0 && e.CompletionSeq != round.CompletionSeq {
		return false
	}
	return true
}

// status is what to show for a pane herdr reports as status.
func (sp *seenPanes) status(pane, status string) string {
	st, _ := sp.observe(pane, status, seenRound{})
	return st
}

// acceptVersionLocked reports whether ver is current for machine (>= lastVer[machine])
// and advances lastVer[machine] when accepted. Zero versions (direct/legacy
// callers without a snapshot version) are always accepted.
func (sp *seenPanes) acceptVersionLocked(machine string, ver listVersion) bool {
	if ver.zero() {
		return true
	}
	if ver.before(sp.lastVer[machine]) {
		return false
	}
	if sp.lastVer[machine].before(ver) {
		sp.lastVer[machine] = ver
	}
	return true
}

// acceptObservationLocked reports whether an observation stamped with paneVer
// and optional agentVer is current for machine. A stale paneVer or stale
// non-zero agentVer is rejected without advancing either watermark so an older
// cached agent sample sharing the same paneVer cannot overwrite a newer
// completion round or its seen acknowledgement.
func (sp *seenPanes) acceptObservationLocked(machine string, paneVer, agentVer listVersion) bool {
	if !paneVer.zero() && paneVer.before(sp.lastVer[machine]) {
		return false
	}
	if !agentVer.zero() && agentVer.before(sp.lastAgentVer[machine]) {
		return false
	}
	if !paneVer.zero() && sp.lastVer[machine].before(paneVer) {
		sp.lastVer[machine] = paneVer
	}
	if !agentVer.zero() && sp.lastAgentVer[machine].before(agentVer) {
		sp.lastAgentVer[machine] = agentVer
	}
	return true
}

// observe updates the tracked completion round for pane and returns the
// effective display status and the current round's done_since timestamp.
func (sp *seenPanes) observe(pane, status string, round seenRound) (string, time.Time) {
	return sp.observeAt(pane, status, round, listVersion{})
}

// observeAt applies an observation stamped with per-machine pane and optional
// agent snapshot versions. Stale snapshots are evaluated read-only so they can
// never overwrite newer observations or seen acknowledgements.
func (sp *seenPanes) observeAt(pane, status string, round seenRound, ver listVersion) (string, time.Time) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.ensureLoadedLocked()
	now := sp.clock()
	_, machine := split(pane)
	e := sp.entries[pane]
	if !sp.acceptObservationLocked(machine, ver, round.AgentVer) {
		if status == "done" && sameSeenRound(e, round) {
			if e.Seen {
				return "idle", time.Time{}
			}
			return "done", e.DoneSince
		}
		if status == "done" {
			return "idle", time.Time{}
		}
		return status, time.Time{}
	}

	if !ver.zero() && sp.baselineEpoch[machine] > 0 && ver.Epoch > sp.baselineEpoch[machine] && sp.reconnectEpoch[machine] < ver.Epoch {
		sp.reconnectEpoch[machine] = ver.Epoch
		sp.reconnectAt[machine] = now
	}
	isBaseline := (!ver.zero() && ver.Epoch > sp.baselineEpoch[machine]) || (ver.zero() && !sp.synced[machine])
	if status != "done" {
		if e == nil {
			e = &seenPaneState{
				Pane:          pane,
				Session:       round.Session,
				CompletionSeq: round.CompletionSeq,
				UpdatedAt:     now,
			}
			if !isBaseline {
				e.FirstSeenAt = now
			}
			sp.entries[pane] = e
			if !isBaseline {
				sp.saveLocked(e)
			}
			return status, time.Time{}
		}
		wasDone := e.Done
		wasSeen := e.Seen
		e.Done = false
		e.DoneSince = time.Time{}
		e.Seen = false
		e.unverifiedReconnect = false
		e.reconnectSeenCandidate = false
		if wasDone {
			e.prevSeen = wasSeen
			if wasSeen {
				e.prevSeenCleared = now
			} else {
				e.prevSeenCleared = time.Time{}
			}
		}
		e.startPending = false
		e.startVer = listVersion{}
		e.startRecordedAt = time.Time{}
		if round.Session != "" {
			e.Session = round.Session
		}
		if round.HasAgent && round.CompletionSeq > 0 {
			e.CompletionSeq = round.CompletionSeq
		}
		e.UpdatedAt = now
		if wasDone {
			sp.saveLocked(e)
		}
		return status, time.Time{}
	}

	fromUnverifiedReconnect := false
	if sameSeenRound(e, round) {
		if e.Seen && e.unverifiedReconnect && !round.ActivityAt.IsZero() {
			if round.ActivityAt.After(e.SeenAt) {
				fromUnverifiedReconnect = true
			} else {
				e.unverifiedReconnect = false
			}
		} else if !e.Seen && e.reconnectSeenCandidate && !round.ActivityAt.IsZero() {
			e.reconnectSeenCandidate = false
			if !round.ActivityAt.After(e.SeenAt) {
				e.Seen = true
				e.DoneSince = time.Time{}
				e.UpdatedAt = now
				sp.saveLocked(e)
				return "idle", time.Time{}
			}
		}
		if !fromUnverifiedReconnect {
			e.startPending = false
			e.startVer = listVersion{}
			e.startRecordedAt = time.Time{}
			changed := false
			if e.Session == "" && round.Session != "" {
				e.Session = round.Session
				changed = true
			}
			if e.CompletionSeq == 0 && round.HasAgent && round.CompletionSeq > 0 {
				e.CompletionSeq = round.CompletionSeq
				changed = true
			}
			if changed {
				e.UpdatedAt = now
				sp.saveLocked(e)
			}
			if e.Seen {
				return "idle", time.Time{}
			}
			return "done", e.DoneSince
		}
	}

	if !fromUnverifiedReconnect && sp.isReconnectSeenReplayLocked(machine, e, round, now) {
		next := *e
		next.Done = true
		next.DoneSince = time.Time{}
		next.Seen = true
		next.prevSeen = false
		next.prevSeenCleared = time.Time{}
		next.unverifiedReconnect = round.ActivityAt.IsZero()
		next.startPending = false
		next.startVer = listVersion{}
		next.startRecordedAt = time.Time{}
		if round.Session != "" {
			next.Session = round.Session
		}
		if round.HasAgent && round.CompletionSeq > 0 {
			next.CompletionSeq = round.CompletionSeq
		}
		next.UpdatedAt = now
		sp.entries[pane] = &next
		sp.saveLocked(&next)
		return "idle", time.Time{}
	}

	// New completion round: baseline passes leave done_since zero so callers use
	// deterministic fallback timestamps instead of stamping startup/reconnect time.
	var doneSince, firstSeenAt time.Time
	usedAt := now // finishing a round means something was sent in it
	if !isBaseline && !fromUnverifiedReconnect {
		doneSince = now
	}
	if e != nil {
		firstSeenAt = e.FirstSeenAt
		if !e.UsedAt.IsZero() {
			usedAt = e.UsedAt
		}
	} else if !isBaseline {
		firstSeenAt = now
	}
	next := &seenPaneState{
		Pane:          pane,
		Session:       round.Session,
		CompletionSeq: round.CompletionSeq,
		Done:          true,
		DoneSince:     doneSince,
		Seen:          false,
		FirstSeenAt:   firstSeenAt,
		UsedAt:        usedAt,
		UpdatedAt:     now,
	}
	if e != nil {
		next.SeenAt = e.SeenAt
		next.UserCreated = e.UserCreated
		if !fromUnverifiedReconnect && round.ActivityAt.IsZero() && sp.isReconnectHigherSeqCandidateLocked(machine, e, round, now) {
			next.reconnectSeenCandidate = true
		}
	}
	sp.entries[pane] = next
	sp.saveLocked(next)
	return "done", doneSince
}

// RecordStart persists the immutable start timestamp for a launched pane.
func (sp *seenPanes) RecordStart(pane string, at time.Time) {
	sp.recordStart(pane, at, false)
}

// RecordUserStart persists the start timestamp for a new session launched
// directly by the user and marks it eligible for temporary fresh pinning until
// its first message.
func (sp *seenPanes) RecordUserStart(pane string, at time.Time) {
	sp.recordStart(pane, at, true)
}

func (sp *seenPanes) recordStart(pane string, at time.Time, userCreated bool) {
	if pane == "" {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.ensureLoadedLocked()
	if at.IsZero() {
		at = sp.clock()
	}
	_, machine := split(pane)
	e := sp.entries[pane]
	if e == nil {
		e = &seenPaneState{
			Pane:            pane,
			FirstSeenAt:     at,
			UserCreated:     userCreated,
			UpdatedAt:       at,
			startPending:    true,
			startVer:        sp.lastVer[machine],
			startRecordedAt: time.Now(),
		}
		sp.entries[pane] = e
		sp.saveLocked(e)
		return
	}
	changed := false
	if e.FirstSeenAt.IsZero() {
		e.FirstSeenAt = at
		changed = true
	}
	if userCreated && !e.UserCreated {
		e.UserCreated = true
		changed = true
	}
	if !changed {
		return
	}
	e.UpdatedAt = at
	sp.saveLocked(e)
}

// usedStatus: a pane in one of these has been given something to do.
// blocked is left out: a fresh Claude can stop on its folder-trust question.
var usedStatus = map[string]bool{"working": true, "compacting": true, "waiting": true, "done": true}

// fresh says whether a user-created new session has had nothing sent in it yet,
// and records as used a pane now running or with context in use. Panes not
// launched as new sessions by the user (workers, extension agents, external
// panes, resumed or handed-over sessions) are never fresh.
func (sp *seenPanes) fresh(pane, status string, hasContext bool) bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.ensureLoadedLocked()
	e := sp.entries[pane]
	if e == nil || e.FirstSeenAt.IsZero() || !e.UserCreated {
		return false
	}
	if e.UsedAt.IsZero() && (usedStatus[status] || hasContext) {
		sp.useLocked(e)
	}
	return e.UsedAt.IsZero()
}

// markUsed records that a message was just sent to the pane, so it stops
// being fresh before its status catches up.
func (sp *seenPanes) markUsed(pane string) {
	if pane == "" {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.ensureLoadedLocked()
	// A pane not seen yet has no entry to be fresh by; its running status will
	// record it once it shows up.
	if e := sp.entries[pane]; e != nil && e.UsedAt.IsZero() {
		sp.useLocked(e)
	}
}

func (sp *seenPanes) useLocked(e *seenPaneState) {
	e.UsedAt = sp.clock()
	e.UpdatedAt = e.UsedAt
	sp.saveLocked(e)
}

func (sp *seenPanes) firstSeen(pane string) time.Time {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.ensureLoadedLocked()
	if e := sp.entries[pane]; e != nil {
		return e.FirstSeenAt
	}
	return time.Time{}
}

func (sp *seenPanes) sessionsFor(panes []string) []string {
	if len(panes) == 0 {
		return nil
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.ensureLoadedLocked()
	var out []string
	for _, pane := range panes {
		if e := sp.entries[pane]; e != nil && e.Session != "" {
			out = append(out, e.Session)
		}
	}
	return out
}

func (sp *seenPanes) mark(pane string) error {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.ensureLoadedLocked()
	now := sp.clock()
	e := sp.entries[pane]
	if e == nil {
		e = &seenPaneState{Pane: pane}
		sp.entries[pane] = e
	}
	if !e.Done {
		e.SeenAt = now
		e.UpdatedAt = now
		return nil
	}
	next := *e
	next.Seen = true
	next.SeenAt = now
	next.UpdatedAt = now
	next.prevSeen = false
	next.prevSeenCleared = time.Time{}
	next.unverifiedReconnect = false
	next.reconnectSeenCandidate = false
	if err := sp.saveLocked(&next); err != nil {
		return err
	}
	*e = next
	return nil
}

// isReconnectSeenReplayLocked reports whether a done observation after a
// machine reconnect is a replay of an already-seen round rather than new work.
// When ActivityAt is available, old activity suppresses replays even after the
// grace window; when ActivityAt is missing, pre-reconnect seen state is only
// carried over inside reconnectSeenGrace when CompletionSeq did not strictly
// advance past a known previous round.
func (sp *seenPanes) isReconnectSeenReplayLocked(machine string, e *seenPaneState, round seenRound, now time.Time) bool {
	if e == nil || e.SeenAt.IsZero() {
		return false
	}
	reconnAt := sp.reconnectAt[machine]
	if reconnAt.IsZero() || reconnAt.Before(e.SeenAt) {
		return false
	}
	wasSeen := e.Seen || (!e.Done && e.prevSeen)
	if !wasSeen {
		return false
	}
	if !round.ActivityAt.IsZero() {
		return !round.ActivityAt.After(e.SeenAt)
	}
	if now.Sub(reconnAt) > reconnectSeenGrace {
		return false
	}
	if round.HasAgent && e.CompletionSeq > 0 && round.CompletionSeq > e.CompletionSeq {
		return false
	}
	return e.Seen || (!e.prevSeenCleared.IsZero() && !e.prevSeenCleared.Before(reconnAt))
}

func (sp *seenPanes) isReconnectHigherSeqCandidateLocked(machine string, e *seenPaneState, round seenRound, now time.Time) bool {
	if e == nil || e.SeenAt.IsZero() {
		return false
	}
	reconnAt := sp.reconnectAt[machine]
	if reconnAt.IsZero() || reconnAt.Before(e.SeenAt) || now.Sub(reconnAt) > reconnectSeenGrace {
		return false
	}
	if !(e.Seen || (!e.Done && e.prevSeen && !e.prevSeenCleared.IsZero() && !e.prevSeenCleared.Before(reconnAt))) {
		return false
	}
	return round.HasAgent && e.CompletionSeq > 0 && round.CompletionSeq > e.CompletionSeq
}

// finishSync updates per-machine sync state and prunes closed panes only on
// machines that returned a complete valid pane list in this pass.
func (sp *seenPanes) finishSync(alive map[string]bool, answered map[string]bool, online map[string]bool) {
	sp.finishSyncAt(alive, answered, nil, 0, online)
}

// finishSyncAt applies snapshot completion under sp.mu, ignoring machines whose
// snapshot version is older than the newest version already committed for them.
// It returns the subset of machines whose snapshot was fresh and accepted.
func (sp *seenPanes) finishSyncAt(alive map[string]bool, answered map[string]bool, sampleVer map[string]listVersion, passEpoch uint64, online map[string]bool) map[string]bool {
	return sp.finishSyncSampled(alive, answered, nil, sampleVer, passEpoch, online)
}

func (sp *seenPanes) finishSyncSampled(alive map[string]bool, answered map[string]bool, sampledAt map[string]time.Time, sampleVer map[string]listVersion, passEpoch uint64, online map[string]bool) map[string]bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.ensureLoadedLocked()
	fresh := make(map[string]bool, len(answered))
	for m, ok := range answered {
		if !ok {
			continue
		}
		if !sp.acceptVersionLocked(m, sampleVer[m]) {
			continue
		}
		fresh[m] = true
		sp.synced[m] = true
		if !sampleVer[m].zero() && sampleVer[m].Epoch > sp.baselineEpoch[m] {
			if sp.baselineEpoch[m] > 0 && sp.reconnectEpoch[m] < sampleVer[m].Epoch {
				sp.reconnectEpoch[m] = sampleVer[m].Epoch
				sp.reconnectAt[m] = sp.clock()
			}
			sp.baselineEpoch[m] = sampleVer[m].Epoch
		}
	}
	for m := range sp.synced {
		if !online[m] && !answered[m] && (passEpoch == 0 || passEpoch >= sp.lastVer[m].Epoch) {
			sp.synced[m] = false
		}
	}
	for m, up := range online {
		if !up && !answered[m] && (passEpoch == 0 || passEpoch >= sp.lastVer[m].Epoch) {
			sp.synced[m] = false
		}
	}
	for pane, e := range sp.entries {
		_, machine := split(pane)
		if !fresh[machine] || alive[pane] {
			continue
		}
		if e.startPending {
			ver := sampleVer[machine]
			sampleAt := sampledAt[machine]
			if ver.zero() || !e.startVer.before(ver) {
				continue
			}
			if !sampleAt.IsZero() && !sampleAt.After(e.startRecordedAt) {
				continue
			}
		}
		delete(sp.entries, pane)
		sp.deleteLocked(pane)
	}
	return fresh
}

func (s *Server) supDB() *sql.DB {
	if s.sup != nil {
		return s.sup.db
	}
	return nil
}

// usedOnSubmit marks a pane used once a message to it went through, here on
// the hub, whichever computer runs it. Its status can lag a few seconds.
func (s *Server) usedOnSubmit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w, code: http.StatusOK}
		next.ServeHTTP(rec, r)
		if rec.code < 300 {
			s.seen.attachDB(s.supDB())
			s.seen.markUsed(r.PathValue("id"))
		}
	})
}

type statusRecorder struct {
	http.ResponseWriter
	code int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.code = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// seenPane: the page has this pane open in front of you.
func (s *Server) seenPane(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Pane string `json:"pane"`
	}
	if !decode(w, r, &body) || body.Pane == "" {
		return
	}
	s.seen.attachDB(s.supDB())
	if err := s.seen.mark(body.Pane); err != nil {
		writeJSON(w, 500, map[string]string{"error": "Duomu 没能保存这次更改，请重试"})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
