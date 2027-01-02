package duomu

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	// Bounds for Phase 2 KeysOnly exact deduplication so synced directories
	// across machines cannot trigger unbounded RPCs or blow the 2.5s budget.
	searchSessionKeysOnlyMaxTurnsPerSource    = 4000
	searchSessionKeysOnlyMaxSessionsPerSource = 64
	searchSessionKeysOnlyBatchSessions        = 16
	searchSessionKeysOnlyMaxKeysPerCall       = 5000
)

type sourceCursorBound struct {
	FromStart bool    `json:"fs,omitempty"` // resume source from beginning (After = nil)
	Exhausted bool    `json:"ex,omitempty"` // source returned 0 hits and hit EOF; skip hit query
	Score     float64 `json:"s,omitempty"`
	At        int64   `json:"a,omitempty"`
	DocID     string  `json:"d,omitempty"`
	Inclusive bool    `json:"inc,omitempty"`
}

// boundStrictlyEarlier returns true if bound a starts strictly earlier
// (higher-ranked) than bound b in global descending order.
func boundStrictlyEarlier(a, b sourceCursorBound) bool {
	if a.Exhausted || b.FromStart {
		return false
	}
	if a.FromStart || b.Exhausted {
		return true
	}
	if a.Score != b.Score {
		return a.Score > b.Score
	}
	if a.At != b.At {
		return a.At > b.At
	}
	if a.DocID != b.DocID {
		return a.DocID > b.DocID
	}
	return a.Inclusive && !b.Inclusive
}

func (b sourceCursorBound) toKeysetBound() *searchKeysetBound {
	if b.FromStart || b.Exhausted {
		return nil
	}
	return &searchKeysetBound{
		Score:     b.Score,
		At:        b.At,
		DocID:     b.DocID,
		Inclusive: b.Inclusive,
	}
}

const (
	unseenMachineTier = 1 << 30
)

// emittedTurnRef records compact identity metadata across pages so recovering
// sources can deduplicate turns across key versions and preserve ambiguity.
type emittedTurnRef struct {
	KeyHash    uint64 `json:"k"`
	RawKeyHash uint64 `json:"rk,omitempty"`
	CompatHash uint64 `json:"c,omitempty"`
	HasFP      bool   `json:"fp,omitempty"`
	HasMsgTS   bool   `json:"ht,omitempty"`
	MsgTS      int64  `json:"t,omitempty"`
}

func emittedTurnCompatibleWith(e emittedTurnRef, p parsedTurnKey, pCompatHash uint64) bool {
	if e.CompatHash == 0 || e.CompatHash != pCompatHash {
		return false
	}
	// Two distinct v2 turns NEVER collapse against each other.
	if e.HasFP && p.hasFP {
		return false
	}
	if e.HasFP && !p.hasFP {
		if p.hasMsgTS && p.msgTS > 0 {
			return e.MsgTS == p.msgTS
		}
		return true
	}
	if !e.HasFP && p.hasFP {
		if e.HasMsgTS && e.MsgTS > 0 {
			return p.msgTS == e.MsgTS
		}
		return true
	}
	if e.HasMsgTS && e.MsgTS > 0 && p.hasMsgTS && p.msgTS > 0 {
		return e.MsgTS == p.msgTS
	}
	return true
}

// sourceTurnKeys is one source's KeysOnly answer, by compat.
type sourceTurnKeys struct {
	byCompat map[string][]parsedTurnKey
	claimed  map[string]string // legacy key of the answer -> v2 key of the hit it stands for
}

func (k *sourceTurnKeys) add(p parsedTurnKey) {
	if k.byCompat == nil {
		k.byCompat = map[string][]parsedTurnKey{}
	}
	k.byCompat[p.compat] = append(k.byCompat[p.compat], p)
}

// answerKey returns the key under which the source's KeysOnly answer lists a
// hit. A source can upgrade its legacy rows between two calls of one search:
// the hit and the answer then carry the old and the new key of the same turn.
// certain is false when several turns could be the one. A hit whose text changed
// in between has another compat and keeps its own key.
func (k *sourceTurnKeys) answerKey(rawTK string) (key string, certain bool) {
	p := parseTurnKey(rawTK)
	var matched []string
	for _, a := range k.byCompat[p.compat] {
		if a.raw == rawTK {
			return rawTK, true
		}
		if legacyMatchesV2(p, a) || legacyMatchesV2(a, p) {
			matched = append(matched, a.raw)
		}
	}
	switch len(matched) {
	case 0:
		return rawTK, true
	case 1:
	default:
		return rawTK, false
	}
	if p.hasFP {
		// Turns that differ only past the indexed text share one legacy key.
		// It stands for the first of them, the others stay separate.
		if first, ok := k.claimed[matched[0]]; ok && first != rawTK {
			return rawTK, false
		}
		if k.claimed == nil {
			k.claimed = map[string]string{}
		}
		k.claimed[matched[0]] = rawTK
	}
	return matched[0], true
}

// contradictsTurnGroup says whether a hit's v2 key shows that its turn is not the
// one of its group. A legacy key without a time joins the only turn it could be,
// and the upgraded key can turn out to have another time or another full text.
func contradictsTurnGroup(rawTK, group string) bool {
	p := parseTurnKey(rawTK)
	return p.hasFP && group != rawTK && !strings.HasPrefix(group, "ambig:") && !legacyMatchesV2(parseTurnKey(group), p)
}

type sessionSearchCursor struct {
	NowMS           int64                        `json:"n,omitempty"`
	Score           float64                      `json:"s,omitempty"`
	At              int64                        `json:"a,omitempty"`
	DocID           string                       `json:"d,omitempty"`
	Machine         string                       `json:"m,omitempty"`
	Browse          bool                         `json:"b,omitempty"`
	Offset          int                          `json:"o,omitempty"`
	SourceBounds    map[string]sourceCursorBound `json:"sb,omitempty"`
	MachineTier     map[string]int               `json:"mt,omitempty"`
	RecoveryStateID string                       `json:"rs,omitempty"`
	EmittedTurns    []emittedTurnRef             `json:"et,omitempty"`
}

func encodeSessionSearchCursor(c sessionSearchCursor) string {
	b, err := json.Marshal(c)
	if err != nil {
		return ""
	}
	return "k:" + base64.RawURLEncoding.EncodeToString(b)
}

func decodeSessionSearchCursor(raw string) (sessionSearchCursor, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return sessionSearchCursor{}, false
	}
	if rest, ok := strings.CutPrefix(raw, "k:"); ok {
		if b, err := base64.RawURLEncoding.DecodeString(rest); err == nil {
			var c sessionSearchCursor
			if json.Unmarshal(b, &c) == nil && (c.DocID != "" || c.At != 0 || c.NowMS != 0 || len(c.SourceBounds) > 0) {
				return c, true
			}
		}
	}
	if off := decodeSearchCursor(raw); off > 0 {
		return sessionSearchCursor{Offset: off}, false
	}
	return sessionSearchCursor{}, false
}

// targetMachineForSessionFilter extracts the owning machine ID when req.Session
// filters to a specific session key. Returns ("", true) for local machine keys,
// (machine, true) for remote machine keys, or ("", false) when unrestricted.
func targetMachineForSessionFilter(sessionFilter string) (machine string, scoped bool) {
	sessionFilter = strings.TrimSpace(sessionFilter)
	if sessionFilter == "" {
		return "", false
	}
	if m, _, _, ok := splitSessionKey(sessionFilter); ok {
		return m, true
	}
	if rest, ok := strings.CutPrefix(sessionFilter, "pane:"); ok {
		_, m := split(rest)
		return m, true
	}
	if rest, ok := strings.CutPrefix(sessionFilter, "ext:"); ok {
		_, m := split(rest)
		return m, true
	}
	return "", false
}

// rewriteSessionFilterForNode maps a Hub-scoped session key to the node's local
// key format (empty machine segment and unsuffixed pane/ext ID).
func rewriteSessionFilterForNode(sessionFilter, machine string) string {
	if sessionFilter == "" || machine == "" {
		return sessionFilter
	}
	if m, kind, sess, ok := splitSessionKey(sessionFilter); ok && m == machine {
		return sessionKey("", kind, sess)
	}
	if rest, ok := strings.CutPrefix(sessionFilter, "pane:"); ok {
		local, m := split(rest)
		if m == machine {
			return "pane:" + local
		}
	}
	if rest, ok := strings.CutPrefix(sessionFilter, "ext:"); ok {
		local, m := split(rest)
		if m == machine {
			return "ext:" + local
		}
	}
	return sessionFilter
}

func machineExcludeKeysForNode(blocked map[string]bool, machine string) []string {
	if len(blocked) == 0 || machine == "" {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	add := func(k string) {
		if k != "" && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	for k := range blocked {
		if m, kind, sess, ok := splitSessionKey(k); ok && m == machine {
			add(sessionKey("", kind, sess))
		} else if rest, ok := strings.CutPrefix(k, "pane:"); ok {
			if local, m := split(rest); m == machine {
				add("pane:" + local)
			}
		} else if rest, ok := strings.CutPrefix(k, "ext:"); ok {
			if local, m := split(rest); m == machine {
				add("ext:" + local)
			}
		}
	}
	sort.Strings(out)
	return out
}

type hubSessionEnrichment struct {
	archivedKeys map[string]bool
	historyIDs   map[string]string // session_key -> preferred history_id (history.list or session_lifecycle.id)
}

func (s *Server) loadHubSessionEnrichment(ctx context.Context) hubSessionEnrichment {
	en := hubSessionEnrichment{
		archivedKeys: map[string]bool{},
		historyIDs:   map[string]string{},
	}
	if s == nil {
		return en
	}
	if sup := s.currentSuper(); sup != nil && sup.db != nil {
		rows, err := sup.db.QueryContext(ctx, `SELECT key, id, archived, native FROM session_lifecycle`)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var key, id string
				var archived, native int64
				if rows.Scan(&key, &id, &archived, &native) == nil && key != "" {
					if id != "" {
						en.historyIDs[key] = id
					}
					if archived > 0 || native > 0 {
						en.archivedKeys[key] = true
					}
				}
			}
		}
	}
	history.Lock()
	s.loadHistory()
	for _, e := range history.list {
		if e == nil || e.Session == "" || e.ID == "" {
			continue
		}
		kind := externalKinds[e.Kind]
		if kind == "" {
			kind = e.Kind
		}
		key := sessionKey(e.Machine, kind, e.Session)
		en.historyIDs[key] = e.ID
	}
	history.Unlock()
	return en
}

// upsertSearchSessionRefs records lightweight metadata (never transcript text)
// for disk-backfilled history hits/options so clicking #/h/s-... resolves via
// GET /api/session-lifecycle/{id} instead of returning 404.
func (s *Server) upsertSearchSessionRefs(ctx context.Context, hits []sessionSearchHit, opts []sessionSearchOption) {
	curSup := s.currentSuper()
	if s == nil || s.node || curSup == nil || s.currentSuper().db == nil {
		return
	}
	type refRec struct {
		id, key, machine, kind, session, title, cwd string
		archived                                    bool
		lastMsgAt                                   int64
	}
	refs := map[string]refRec{}
	add := func(id, key, machine, kind, session, title, cwd string, archived bool, lastAt int64) {
		if !strings.HasPrefix(id, "s-") || key == "" || kind == "" || session == "" {
			return
		}
		prev, exists := refs[id]
		if !exists || lastAt > prev.lastMsgAt || (prev.cwd == "" && cwd != "") || (prev.title == "" && title != "") {
			if exists {
				title = firstNonEmpty(title, prev.title)
				cwd = firstNonEmpty(cwd, prev.cwd)
				archived = archived || prev.archived
				if prev.lastMsgAt > lastAt {
					lastAt = prev.lastMsgAt
				}
			}
			refs[id] = refRec{
				id: id, key: key, machine: machine, kind: kind, session: session,
				title: title, cwd: cwd, archived: archived, lastMsgAt: lastAt,
			}
		}
	}
	for _, h := range hits {
		if h.SourceType == "history" {
			add(h.HistoryID, h.SessionKey, h.Machine, h.Kind, h.Session, h.Title, h.Cwd, h.Archived, h.At)
		}
	}
	for _, o := range opts {
		if o.SourceType == "history" {
			add(o.HistoryID, o.SessionKey, o.Machine, o.Kind, o.Session, o.Title, o.Cwd, o.Archived, o.LastMsgAt)
		}
	}
	if len(refs) == 0 {
		return
	}
	tx, err := curSup.db.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer tx.Rollback()
	nowMS := time.Now().UnixMilli()
	for _, r := range refs {
		arch := 0
		if r.archived {
			arch = 1
		}
		_, _ = tx.ExecContext(ctx, `INSERT INTO search_session_refs
			(id, session_key, machine, kind, session, title, cwd, archived, last_msg_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				session_key=excluded.session_key,
				machine=excluded.machine,
				kind=excluded.kind,
				session=excluded.session,
				title=COALESCE(NULLIF(excluded.title,''), title),
				cwd=COALESCE(NULLIF(excluded.cwd,''), cwd),
				archived=max(archived, excluded.archived),
				last_msg_at=max(last_msg_at, excluded.last_msg_at),
				updated_at=excluded.updated_at`,
			r.id, r.key, r.machine, r.kind, r.session, r.title, r.cwd, arch, r.lastMsgAt, nowMS)
	}
	_ = tx.Commit()
}

// lookupSearchSessionRefLifecycle resolves a disk-backfilled history lifecycle
// ID (s-...) for GET /api/session-lifecycle/{id} when no row exists yet in
// session_lifecycle, enabling direct navigation to the read-only transcript.
func (s *Server) lookupSearchSessionRefLifecycle(ctx context.Context, id string) (sessionLifecycle, bool) {
	curSup := s.currentSuper()
	if s == nil || curSup == nil || s.currentSuper().db == nil || !strings.HasPrefix(id, "s-") {
		return sessionLifecycle{}, false
	}
	var key, machine, kind, session, title, cwd string
	var archived int
	var lastMsgAt int64
	err := curSup.db.QueryRowContext(ctx,
		`SELECT session_key, machine, kind, session, title, cwd, archived, last_msg_at FROM search_session_refs WHERE id = ?`, id).
		Scan(&key, &machine, &kind, &session, &title, &cwd, &archived, &lastMsgAt)
	if errors.Is(err, sql.ErrNoRows) {
		// Also check Hub's own local search_session_state for local disk sessions.
		err = curSup.db.QueryRowContext(ctx,
			`SELECT session_key, machine, kind, session_id, title, cwd, archived, last_msg_at FROM search_session_state WHERE history_id = ? AND machine = '' LIMIT 1`, id).
			Scan(&key, &machine, &kind, &session, &title, &cwd, &archived, &lastMsgAt)
	}
	if err != nil || key == "" || kind == "" || session == "" {
		return sessionLifecycle{}, false
	}
	// Never resolve tombstoned/deleted sessions.
	if s.isSessionSearchDeleted(key) || isSessionSearchTombstonedDB(ctx, curSup.db, key) {
		return sessionLifecycle{}, false
	}
	t := lifecycleTime(lastMsgAt)
	if t.IsZero() {
		t = time.UnixMilli(1)
	}
	entry := sessionLifecycle{
		Ended: Ended{
			ID:      id,
			Machine: machine,
			Kind:    kind,
			Session: session,
			Title:   title,
			Cwd:     cwd,
			Ended:   t,
		},
	}
	if archived != 0 {
		entry.NativeAt = t
	} else {
		entry.StoppedAt = t
	}
	return entry, true
}

func qualifyRemoteSessionKey(machine, kind, session, localKey, paneID, extID string) string {
	if session != "" && kind != "" {
		return sessionKey(machine, kind, session)
	}
	if paneID != "" {
		return "pane:" + join(paneID, machine)
	}
	if extID != "" {
		return "ext:" + join(extID, machine)
	}
	if m, k, s, ok := splitSessionKey(localKey); ok && m == "" {
		return sessionKey(machine, k, s)
	}
	if localKey == "" {
		return ""
	}
	return machine + ":" + localKey
}

func qualifyRemoteDocID(docID, qualifiedKey string, loc TranscriptLoc) string {
	if qualifiedKey != "" {
		return searchSessionDocPrefix + qualifiedKey + ":" + strconvItoa64(loc.At) + ":" + strconvItoa(loc.Part)
	}
	return docID
}

func strconvItoa(n int) string {
	return strconvItoa64(int64(n))
}

func strconvItoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [24]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

type sourcePriorityMeta struct {
	sourceType string
	archived   bool
	lastMsgAt  int64
	docCount   int
	machine    string
}

func sourceTypeRank(st string) int {
	switch st {
	case "pane":
		return 3
	case "external":
		return 2
	case "history":
		return 1
	default:
		return 0
	}
}

// sourcePriorityBetter returns true if a is deterministically preferred over b
// as the canonical owner of a session replicated across multiple machines.
func sourcePriorityBetter(a, b sourcePriorityMeta) bool {
	if ra, rb := sourceTypeRank(a.sourceType), sourceTypeRank(b.sourceType); ra != rb {
		return ra > rb
	}
	if a.archived != b.archived {
		return !a.archived
	}
	if a.docCount != b.docCount {
		return a.docCount > b.docCount
	}
	if a.lastMsgAt != b.lastMsgAt {
		return a.lastMsgAt > b.lastMsgAt
	}
	// Prefer local Hub ("") over remote, then lexicographically smallest machine ID.
	if a.machine == "" && b.machine != "" {
		return true
	}
	if b.machine == "" && a.machine != "" {
		return false
	}
	return a.machine < b.machine
}

type mergedSearchHit struct {
	hit        sessionSearchHit
	rawDocID   string
	turnKey    string
	rawTurnKey string
}

func mergedHitBefore(a, b mergedSearchHit) bool {
	if a.hit.Score != b.hit.Score {
		return a.hit.Score > b.hit.Score
	}
	if a.hit.At != b.hit.At {
		return a.hit.At > b.hit.At
	}
	if a.rawDocID != b.rawDocID {
		return a.rawDocID > b.rawDocID
	}
	return a.hit.Machine > b.hit.Machine
}

// boundAfterCutoff returns true when cutoff strictly precedes b in the global
// merge order. Because every source returns rows strictly descending after b,
// no subsequent row from this source can rank ahead of cutoff.
func boundAfterCutoff(b *searchKeysetBound, machine string, cutoff *mergedSearchHit) bool {
	if b == nil || cutoff == nil {
		return false
	}
	probe := mergedSearchHit{
		hit:      sessionSearchHit{Score: b.Score, At: b.At, Machine: machine},
		rawDocID: b.DocID,
	}
	return mergedHitBefore(*cutoff, probe)
}

type fanoutTarget struct {
	id       string
	name     string
	client   *http.Client
	metaOnly bool
}

type sourceQueryState struct {
	machineID   string // "" for Hub local
	machineName string
	client      *http.Client // nil for Hub local
	metaOnly    bool
	exhausted   bool // source had 0 hits and reached EOF on an earlier recovery page
	resp        nodeSessionSearchResponse
	ok          bool
	timedOut    bool
	failed      bool
	errMsg      string
}

// SearchSessions queries cross-session Agent transcript turns locally and, on
// the Hub, fans out in parallel to all online Nodes that maintain a local FTS5
// index, merging, deduplicating across machines, and paginating with keyset
// boundaries and single-node timeout/error isolation.
func (s *Server) SearchSessions(ctx context.Context, req sessionSearchRequest) (sessionSearchResponse, error) {
	q := strings.TrimSpace(req.Query)
	resp := sessionSearchResponse{
		Query:    q,
		Results:  []sessionSearchHit{},
		Sessions: []sessionSearchOption{},
	}
	if s == nil {
		return resp, nil
	}
	if err := ctx.Err(); err != nil {
		return resp, err
	}
	if s.node {
		cur, isKeyset := decodeSessionSearchCursor(req.Cursor)
		opts := localSearchOptions{TriggerRefresh: true}
		if isKeyset {
			opts.NowMS = cur.NowMS
			opts.After = &searchKeysetBound{Score: cur.Score, At: cur.At, DocID: cur.DocID, Inclusive: false}
		}
		localRes, err := s.searchLocalSessionIndex(ctx, req, opts)
		return localRes.sessionSearchResponse, err
	}
	if s.sessionSearchIndexDB() == nil {
		return resp, nil
	}

	idx := s.getSessionIndexer()
	doneFG := idx.beginForeground()
	defer doneFG()

	// Refresh local candidates asynchronously without blocking foreground search.
	s.triggerSessionSearchRefresh()
	if err := ctx.Err(); err != nil {
		return resp, err
	}

	limit := req.Limit
	if limit <= 0 {
		limit = searchSessionDefaultLimit
	} else if limit > searchSessionMaxLimit {
		limit = searchSessionMaxLimit
	}
	cur, isKeyset := decodeSessionSearchCursor(req.Cursor)
	var emittedTurns []emittedTurnRef
	if cur.RecoveryStateID != "" {
		loaded, ok := idx.loadRecoveryEmitted(cur.RecoveryStateID)
		if !ok {
			return resp, errSessionSearchCursorExpired
		}
		emittedTurns = loaded
	} else if len(cur.EmittedTurns) > 0 {
		emittedTurns = cur.EmittedTurns
	}
	nowMS := time.Now().UnixMilli()
	if isKeyset && cur.NowMS > 0 {
		nowMS = cur.NowMS
	}
	hasQuery := q != "" || req.Browse

	// Classify online remote nodes: FTS-capable vs init-failed vs legacy unsupported.
	targetMachine, scopedMachine := targetMachineForSessionFilter(req.Session)
	var targets []fanoutTarget
	var initFailedNames, unsupportedNames []string
	initMachineErrors := map[string]string{}
	if s.herdr != nil {
		s.herdr.mu.RLock()
		for id, m := range s.herdr.remote {
			if m == nil || !m.Online {
				continue
			}
			name := firstNonEmpty(m.Name, id)
			switch {
			case m.sessionSearch && m.client != nil:
				targets = append(targets, fanoutTarget{
					id:       id,
					name:     name,
					client:   m.client,
					metaOnly: scopedMachine && id != targetMachine,
				})
			case m.sessionSearchErr != "":
				initFailedNames = append(initFailedNames, name)
				initMachineErrors[name] = m.sessionSearchErr
			default:
				// Legacy online node without local FTS5 indexing: never tap
				// bodies into Hub DB; report explicitly as unsupported.
				unsupportedNames = append(unsupportedNames, name)
			}
		}
		s.herdr.mu.RUnlock()
		sort.Slice(targets, func(i, j int) bool { return targets[i].id < targets[j].id })
		sort.Strings(initFailedNames)
		sort.Strings(unsupportedNames)
	}

	blocked := s.collectSearchBlockedKeys()
	initialFetchLimit := limit + 1
	if !isKeyset && cur.Offset > 0 {
		initialFetchLimit = min(nodeSessionSearchFanoutMaxLimit, cur.Offset+limit+1)
	}

	// Single shared fan-out deadline budget across Phase 1 (initial search),
	// Phase 2 (KeysOnly dedup), and Phase 3 (parallel refill) so a slow node
	// never stacks multiple per-RPC timeouts on one search request.
	fanoutCtx, fanoutCancel := context.WithTimeout(ctx, nodeSessionSearchTimeout)
	defer fanoutCancel()

	recordSourceErr := func(st *sourceQueryState, err error) {
		if err == nil || ctx.Err() != nil {
			return
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(fanoutCtx.Err(), context.DeadlineExceeded) {
			st.timedOut = true
		} else {
			st.failed = true
			if st.errMsg == "" {
				st.errMsg = sanitizeSingleLineHeader(err.Error(), 200)
			}
		}
	}

	// Build source states: index 0 is Hub local, indices 1..N are online remote nodes.
	// Hub local and all online remote nodes execute IN PARALLEL sharing the same context.
	sources := make([]sourceQueryState, 1+len(targets))
	sources[0] = sourceQueryState{
		machineID:   "",
		machineName: "local",
		metaOnly:    scopedMachine && targetMachine != "",
	}
	for i, tgt := range targets {
		sources[1+i] = sourceQueryState{
			machineID:   tgt.id,
			machineName: tgt.name,
			client:      tgt.client,
			metaOnly:    tgt.metaOnly,
		}
	}

	// Resolve each source's incoming keyset boundary (respecting per-source
	// recovery overrides carried over from a previously degraded/partial page).
	inBounds := make([]sourceCursorBound, len(sources))
	for si := range sources {
		if !isKeyset || !hasQuery {
			inBounds[si] = sourceCursorBound{FromStart: true}
			continue
		}
		m := sources[si].machineID
		if sb, ok := cur.SourceBounds[m]; ok {
			inBounds[si] = sb
			if sb.Exhausted {
				sources[si].exhausted = true
				sources[si].metaOnly = true
			}
		} else if cur.DocID == "" && cur.At == 0 && cur.Score == 0 {
			// Recovery cursor from a 0-result degraded page: any newly joined
			// source without an explicit bound starts from the beginning.
			inBounds[si] = sourceCursorBound{FromStart: true}
		} else {
			inBounds[si] = sourceCursorBound{
				Score:     cur.Score,
				At:        cur.At,
				DocID:     cur.DocID,
				Inclusive: m < cur.Machine,
			}
		}
	}

	var localErr error
	var wg sync.WaitGroup
	// Hub local query goroutine (runs concurrently with remote fan-out).
	wg.Add(1)
	go func() {
		defer wg.Done()
		localReq := req
		localReq.Cursor = ""
		localReq.Limit = initialFetchLimit
		if sources[0].metaOnly {
			localReq.Query = ""
			localReq.Browse = false
		}
		opts := localSearchOptions{
			ExtraBlocked: blocked,
			NowMS:        nowMS,
			IncludeMeta:  true,
		}
		if isKeyset && !sources[0].metaOnly && hasQuery {
			opts.After = inBounds[0].toKeysetBound()
		}
		lResp, err := s.searchLocalSessionIndex(ctx, localReq, opts)
		if err != nil {
			localErr = err
			return
		}
		sources[0].ok = true
		sources[0].resp = lResp
	}()

	// Remote node fan-out goroutines.
	for i, tgt := range targets {
		wg.Add(1)
		go func(slot int, tgt fanoutTarget) {
			defer wg.Done()
			nodeReq := nodeSessionSearchRequest{
				ExcludeKeys: machineExcludeKeysForNode(blocked, tgt.id),
				NowMS:       nowMS,
				IncludeMeta: true,
			}
			if !sources[slot].metaOnly {
				nodeReq.sessionSearchRequest = sessionSearchRequest{
					Browse:        req.Browse,
					Query:         q,
					Engine:        req.Engine,
					Role:          req.Role,
					Since:         req.Since,
					Session:       rewriteSessionFilterForNode(req.Session, tgt.id),
					CaseSensitive: req.CaseSensitive,
					Limit:         initialFetchLimit,
				}
				if isKeyset && hasQuery {
					nodeReq.After = inBounds[slot].toKeysetBound()
				}
			}
			var nodeResp nodeSessionSearchResponse
			err := nodeJSON(fanoutCtx, tgt.client, http.MethodPost, nodeSessionSearchPath, nodeReq, &nodeResp)
			if err == nil {
				sources[slot].ok = true
				sources[slot].resp = nodeResp
			} else {
				recordSourceErr(&sources[slot], err)
			}
		}(1+i, tgt)
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return resp, err
	}
	if localErr != nil {
		return resp, localErr
	}

	anyIndexing := idx.isBackfilling()
	for i := 1; i < len(sources); i++ {
		if sources[i].ok && sources[i].resp.Coverage.Indexing {
			anyIndexing = true
		}
	}

	enrich := s.loadHubSessionEnrichment(ctx)

	// Deduplicate IndexedSessions via FNV-64 hashes of canonical session IDs across all sources.
	indexedHashSet := map[uint64]bool{}
	// Merge Sessions dropdown options, deduplicating cross-node replicas by canonical session ID.
	type optEntry struct {
		opt  sessionSearchOption
		prio sourcePriorityMeta
	}
	optByCanon := map[string]optEntry{}
	// Also keep per-source metadata for canonical sessions to rank overlapping owners.
	prioBySourceSession := make([]map[string]sourcePriorityMeta, len(sources))

	qualifyOption := func(m string, o sessionSearchOption) (sessionSearchOption, string, bool) {
		qKey := o.SessionKey
		if m != "" {
			qKey = qualifyRemoteSessionKey(m, o.Kind, o.Session, o.SessionKey, o.PaneID, o.ExtID)
			if qKey == "" || blocked[qKey] {
				return o, "", false
			}
			o.Machine = m
			o.SessionKey = qKey
			if o.PaneID != "" {
				o.PaneID = join(o.PaneID, m)
				if blocked["pane:"+o.PaneID] {
					blocked[qKey] = true
					return o, "", false
				}
			}
			if o.ExtID != "" {
				o.ExtID = join(o.ExtID, m)
			}
		} else if blocked[qKey] || (o.PaneID != "" && blocked["pane:"+o.PaneID]) {
			if qKey != "" {
				blocked[qKey] = true
			}
			return o, "", false
		}
		if o.SourceType == "history" {
			if hid := enrich.historyIDs[qKey]; hid != "" {
				o.HistoryID = hid
			} else if qKey != "" && (o.HistoryID == "" || strings.HasPrefix(o.HistoryID, "s-")) {
				o.HistoryID = lifecycleID(qKey)
			}
		}
		if enrich.archivedKeys[qKey] {
			o.Archived = true
		}
		o.SessionRef = canonicalSessionRef(o.SourceType, o.PaneID, o.ExtID, o.HistoryID)
		o.Title = sessionDisplayTitle(o.Title, o.Cwd, o.Kind)
		return o, canonicalSessionIdentity(o.Kind, o.Session, qKey), true
	}

	for si := range sources {
		if !sources[si].ok {
			continue
		}
		prioBySourceSession[si] = map[string]sourcePriorityMeta{}
		m := sources[si].machineID
		for _, h := range sources[si].resp.IndexedSessionHashes {
			indexedHashSet[h] = true
		}
		for _, rawOpt := range sources[si].resp.Sessions {
			o, cs, ok := qualifyOption(m, rawOpt)
			if !ok {
				continue
			}
			p := sourcePriorityMeta{
				sourceType: o.SourceType,
				archived:   o.Archived,
				lastMsgAt:  o.LastMsgAt,
				docCount:   o.DocCount,
				machine:    m,
			}
			prioBySourceSession[si][cs] = p
			if prev, exists := optByCanon[cs]; !exists || sourcePriorityBetter(p, prev.prio) {
				optByCanon[cs] = optEntry{opt: o, prio: p}
			}
		}
	}

	sessions := make([]sessionSearchOption, 0, len(optByCanon))
	for _, ent := range optByCanon {
		sessions = append(sessions, ent.opt)
	}
	sort.Slice(sessions, func(i, j int) bool {
		if sessions[i].LastMsgAt != sessions[j].LastMsgAt {
			return sessions[i].LastMsgAt > sessions[j].LastMsgAt
		}
		return sessions[i].SessionKey < sessions[j].SessionKey
	})
	if len(sessions) > 200 {
		sessions = sessions[:200]
	}

	totalIndexed := len(indexedHashSet)
	if totalIndexed == 0 {
		// Fallback when a source didn't populate hashes (should not happen).
		for si := range sources {
			if sources[si].ok {
				totalIndexed += sources[si].resp.Coverage.IndexedSessions
			}
		}
	}

	// Build coverage snapshot dynamically from unified source states across all
	// phases (Phase 1 initial search, Phase 2 KeysOnly dedup, Phase 3 refill).
	buildCoverage := func(matchedSessions int, countUncertain bool) sessionSearchCoverage {
		timedOutSet := map[string]bool{}
		failedSet := map[string]bool{}
		machineErrors := map[string]string{}
		for _, name := range initFailedNames {
			failedSet[name] = true
		}
		for name, msg := range initMachineErrors {
			machineErrors[name] = msg
		}
		for i := 1; i < len(sources); i++ {
			st := &sources[i]
			if st.timedOut {
				timedOutSet[st.machineName] = true
			}
			if st.failed {
				failedSet[st.machineName] = true
				if st.errMsg != "" {
					machineErrors[st.machineName] = st.errMsg
				}
			}
		}
		var timedOutNames, failedNames []string
		for name := range timedOutSet {
			timedOutNames = append(timedOutNames, name)
		}
		for name := range failedSet {
			failedNames = append(failedNames, name)
		}
		sort.Strings(timedOutNames)
		sort.Strings(failedNames)

		cov := s.sessionSearchCoverageInfo(totalIndexed, matchedSessions)
		cov.Indexing = anyIndexing
		cov.CountUncertain = countUncertain
		if len(timedOutNames) > 0 {
			cov.TimedOutMachines = len(timedOutNames)
			cov.TimedOutMachineNames = timedOutNames
		}
		if len(failedNames) > 0 {
			cov.FailedMachines = len(failedNames)
			cov.FailedMachineNames = failedNames
		}
		if len(unsupportedNames) > 0 {
			cov.UnsupportedMachines = len(unsupportedNames)
			cov.UnsupportedMachineNames = unsupportedNames
		}
		if len(machineErrors) > 0 {
			cov.MachineErrors = machineErrors
		}
		return cov
	}

	if !hasQuery {
		s.upsertSearchSessionRefs(ctx, nil, sessions)
		resp.Sessions = sessions
		resp.Coverage = buildCoverage(0, false)
		return resp, nil
	}

	// Detect overlapping canonical sessions matched on 2+ sources.
	sessionOwners := map[string][]int{}
	for si := range sources {
		if !sources[si].ok || sources[si].metaOnly {
			continue
		}
		for cs, cnt := range sources[si].resp.MatchedSessionCounts {
			if cnt > 0 {
				sessionOwners[cs] = append(sessionOwners[cs], si)
			}
		}
	}

	totalMatchedSessions := len(sessionOwners)
	totalCapped := false
	for si := range sources {
		if sources[si].ok && sources[si].resp.TotalCapped {
			totalCapped = true
		}
	}

	machineTierOf := func(m string) int {
		if len(cur.MachineTier) == 0 {
			return 0
		}
		if t, ok := cur.MachineTier[m]; ok && t > 0 {
			return t
		}
		return unseenMachineTier
	}

	var overlapList []string
	overlapBySource := make([][]string, len(sources))
	for cs, owners := range sessionOwners {
		if len(owners) > 1 {
			overlapList = append(overlapList, cs)
			// Order owning sources deterministically by recovery tier first (freezing
			// replica ownership across a degraded pagination sequence so a recovering
			// preferred replica cannot re-emit turns already owned/emitted by an
			// earlier healthy replica), then by normal source priority.
			sort.Slice(owners, func(i, j int) bool {
				si, sj := owners[i], owners[j]
				if len(cur.MachineTier) > 0 {
					ti, tj := machineTierOf(sources[si].machineID), machineTierOf(sources[sj].machineID)
					if ti != tj {
						return ti < tj
					}
				}
				pi, okI := prioBySourceSession[si][cs]
				if !okI {
					pi = sourcePriorityMeta{docCount: sources[si].resp.MatchedSessionCounts[cs], machine: sources[si].machineID}
				}
				pj, okJ := prioBySourceSession[sj][cs]
				if !okJ {
					pj = sourcePriorityMeta{docCount: sources[sj].resp.MatchedSessionCounts[cs], machine: sources[sj].machineID}
				}
				return sourcePriorityBetter(pi, pj)
			})
			sessionOwners[cs] = owners
			for _, si := range owners {
				overlapBySource[si] = append(overlapBySource[si], cs)
			}
		}
	}
	sort.Strings(overlapList)

	// Compute exact deduplicated totalHits and per-source suppressed turn keys.
	// Per-turn compatibility matching keeps full v2 keys strictly distinct from
	// one another even when legacy rows exist elsewhere in the same session.
	totalHits := 0
	countUncertain := false
	anyKeysBudgetDegraded := false
	suppressedTurnKeys := make([]map[string]bool, len(sources))
	logicalTurnKeyBySource := make([]map[string]string, len(sources))
	rawAliasesByLogicalKey := map[string][]string{}
	fullyShadowedSessions := make([][]string, len(sources))
	keysOK := make([]bool, len(sources))
	answeredTurnKeys := make([]sourceTurnKeys, len(sources))
	// Track distinct candidate turn identities per compatHash across overlapping
	// online sources so cross-page emitted-turn matching preserves ambiguity when
	// 2+ distinct candidates exist in the same compat bucket.
	overlapBucketCandidates := map[uint64][]parsedTurnKey{}
	// Sessions whose Phase 2 KeysOnly candidate sets are incomplete (budget skip,
	// hard-cap truncation, or RPC failure on at least one owner). Those sessions
	// must only deduplicate exact keys, never cross-version compat buckets.
	incompleteOverlapSessions := map[string]bool{}

	if len(overlapList) == 0 {
		for si := range sources {
			if sources[si].ok && !sources[si].metaOnly {
				totalHits += sources[si].resp.Total
			}
		}
	} else {
		// Fetch compact TurnKeys in parallel ONLY for bounded overlapping sessions,
		// sharing the single request fanoutCtx deadline. When synced directories
		// produce too many overlapping sessions or turns, proactively skip Phase 2
		// and degrade cleanly to page-window dedup + count_uncertain=true without
		// saturating tunnels or flagging healthy nodes as timed out.
		turnKeysBySource := make([]map[string]bool, len(sources))
		budgetDegraded := make([]bool, len(sources))
		var keysLocalErr error
		var keyWG sync.WaitGroup
		skipAllKeysOnly := searchSessionKeysOnlyMaxSessionsPerSource > 0 && len(overlapList) > searchSessionKeysOnlyMaxSessionsPerSource
		if skipAllKeysOnly {
			anyKeysBudgetDegraded = true
			countUncertain = true
		} else {
			for si := range sources {
				if len(overlapBySource[si]) == 0 {
					continue
				}
				sort.Strings(overlapBySource[si])
				overlapTurns := 0
				for _, cs := range overlapBySource[si] {
					overlapTurns += sources[si].resp.MatchedSessionCounts[cs]
				}
				if (searchSessionKeysOnlyMaxSessionsPerSource > 0 && len(overlapBySource[si]) > searchSessionKeysOnlyMaxSessionsPerSource) ||
					(searchSessionKeysOnlyMaxTurnsPerSource > 0 && overlapTurns > searchSessionKeysOnlyMaxTurnsPerSource) {
					budgetDegraded[si] = true
					continue
				}
				keyWG.Add(1)
				go func(si int, sf []string) {
					defer keyWG.Done()
					matchTier := sources[si].resp.MatchTier
					batchSize := searchSessionKeysOnlyBatchSessions
					// Avoid splitting non-browse batches against older nodes that do
					// not report a pinnable Phase 1 MatchTier.
					if (q != "" && matchTier == "") || batchSize <= 0 || batchSize > len(sf) {
						batchSize = len(sf)
					}
					maxKeys := searchSessionKeysOnlyMaxKeysPerCall
					m := make(map[string]bool)
					for startIdx := 0; startIdx < len(sf); startIdx += batchSize {
						if ctx.Err() != nil {
							return
						}
						if si > 0 && fanoutCtx.Err() != nil {
							recordSourceErr(&sources[si], fanoutCtx.Err())
							return
						}
						endIdx := min(len(sf), startIdx+batchSize)
						chunk := sf[startIdx:endIdx]
						var r nodeSessionSearchResponse
						var err error
						if si == 0 {
							localReq := req
							localReq.Cursor = ""
							r, err = s.searchLocalSessionIndex(ctx, localReq, localSearchOptions{
								ExtraBlocked:   blocked,
								NowMS:          nowMS,
								KeysOnly:       true,
								SessionsFilter: chunk,
								MatchTier:      matchTier,
							})
							if err != nil {
								keysLocalErr = err
								return
							}
						} else {
							nodeReq := nodeSessionSearchRequest{
								sessionSearchRequest: sessionSearchRequest{
									Browse:        req.Browse,
									Query:         q,
									Engine:        req.Engine,
									Role:          req.Role,
									Since:         req.Since,
									Session:       rewriteSessionFilterForNode(req.Session, sources[si].machineID),
									CaseSensitive: req.CaseSensitive,
								},
								ExcludeKeys:    machineExcludeKeysForNode(blocked, sources[si].machineID),
								NowMS:          nowMS,
								KeysOnly:       true,
								SessionsFilter: chunk,
								MatchTier:      matchTier,
							}
							err = nodeJSON(fanoutCtx, sources[si].client, http.MethodPost, nodeSessionSearchPath, nodeReq, &r)
							if err != nil {
								recordSourceErr(&sources[si], err)
								return
							}
						}
						if r.KeysTruncated {
							budgetDegraded[si] = true
							return
						}
						for _, tk := range r.TurnKeys {
							m[tk] = true
							if maxKeys > 0 && len(m) > maxKeys {
								budgetDegraded[si] = true
								return
							}
						}
					}
					turnKeysBySource[si] = m
					keysOK[si] = true
				}(si, overlapBySource[si])
			}
			keyWG.Wait()
		}
		for _, deg := range budgetDegraded {
			if deg {
				anyKeysBudgetDegraded = true
				countUncertain = true
				break
			}
		}
		if err := ctx.Err(); err != nil {
			return resp, err
		}
		if keysLocalErr != nil {
			return resp, keysLocalErr
		}

		// Non-overlapping sessions contribute their exact counts directly.
		overlapSet := make(map[string]bool, len(overlapList))
		for _, cs := range overlapList {
			overlapSet[cs] = true
		}
		for si := range sources {
			if !sources[si].ok || sources[si].metaOnly {
				continue
			}
			for cs, cnt := range sources[si].resp.MatchedSessionCounts {
				if !overlapSet[cs] {
					totalHits += cnt
				}
			}
		}

		// Collect Phase 1 hit turn keys per source+session so degraded Phase 2
		// fallbacks can still suppress known duplicates while counting conservatively.
		phase1TurnKeys := func(si int, cs string) []string {
			r := sources[si].resp
			prefix := cs + "|"
			var out []string
			seen := map[string]bool{}
			for i, h := range r.Results {
				tk := ""
				if i < len(r.HitTurnKeys) {
					tk = r.HitTurnKeys[i]
				}
				if tk == "" {
					tk = canonicalTurnKey(h.Kind, h.Session, h.SessionKey, h.Loc, 0, h.Turn, h.Role, h.ToolName, h.Snippet, "")
				}
				if strings.HasPrefix(tk, prefix) && !seen[tk] {
					seen[tk] = true
					out = append(out, tk)
				}
			}
			return out
		}

		suppressRaw := func(si int, rawTK string) {
			if suppressedTurnKeys[si] == nil {
				suppressedTurnKeys[si] = map[string]bool{}
			}
			suppressedTurnKeys[si][rawTK] = true
		}
		setLogical := func(si int, rawTK, logicalID string) {
			if logicalTurnKeyBySource[si] == nil {
				logicalTurnKeyBySource[si] = map[string]string{}
			}
			logicalTurnKeyBySource[si][rawTK] = logicalID
		}

		type bucketEntry struct {
			oi int
			si int
			p  parsedTurnKey
		}

		// Resolve overlapping sessions per compat bucket:
		// - Complete v2 keys ALWAYS distinguish from other distinct v2 keys.
		// - Legacy keys (missing turnFP) match a v2 key 1-to-1 ONLY when there
		//   is a unique compatible v2 candidate (respecting available msgTS).
		// - If a legacy key matches 2+ distinct compatible v2 (or timestamped
		//   legacy) candidates, keep all candidates unsuppressed and flag
		//   coverage.count_uncertain = true.
		for _, cs := range overlapList {
			owners := sessionOwners[cs]
			prefix := cs + "|"
			sessionKeysComplete := true
			for _, si := range owners {
				if !keysOK[si] {
					sessionKeysComplete = false
					break
				}
			}
			if !sessionKeysComplete {
				incompleteOverlapSessions[cs] = true
			}
			buckets := map[string][]bucketEntry{}
			for oi, si := range owners {
				if keysOK[si] {
					for rawTK := range turnKeysBySource[si] {
						if !strings.HasPrefix(rawTK, prefix) {
							continue
						}
						p := parseTurnKey(rawTK)
						answeredTurnKeys[si].add(p)
						buckets[p.compat] = append(buckets[p.compat], bucketEntry{oi: oi, si: si, p: p})
					}
				} else {
					for _, rawTK := range phase1TurnKeys(si, cs) {
						p := parseTurnKey(rawTK)
						buckets[p.compat] = append(buckets[p.compat], bucketEntry{oi: oi, si: si, p: p})
					}
				}
			}

			bucketKeys := make([]string, 0, len(buckets))
			for ck := range buckets {
				bucketKeys = append(bucketKeys, ck)
			}
			sort.Strings(bucketKeys)

			uniqueByOwner := make([]int, len(owners))
			knownDupByOwner := make([]int, len(owners))

			assignGroup := func(logicalID string, group []bucketEntry) {
				if len(group) == 0 {
					return
				}
				sort.Slice(group, func(i, j int) bool {
					if group[i].oi != group[j].oi {
						return group[i].oi < group[j].oi
					}
					return group[i].p.raw < group[j].p.raw
				})
				winner := group[0]
				setLogical(winner.si, winner.p.raw, logicalID)
				if keysOK[winner.si] {
					uniqueByOwner[winner.oi]++
				}
				for _, e := range group[1:] {
					if sessionKeysComplete && e.p.raw != logicalID && e.p.raw != winner.p.raw {
						rawAliasesByLogicalKey[logicalID] = append(rawAliasesByLogicalKey[logicalID], e.p.raw)
					}
					setLogical(e.si, e.p.raw, logicalID)
					if e.si == winner.si && e.p.raw == winner.p.raw {
						continue
					}
					suppressRaw(e.si, e.p.raw)
					if !keysOK[e.si] {
						knownDupByOwner[e.oi]++
					}
				}
			}

			keepAmbiguous := func(e bucketEntry) {
				countUncertain = true
				ambigID := "ambig:" + sources[e.si].machineID + ":" + e.p.raw
				setLogical(e.si, e.p.raw, ambigID)
				if keysOK[e.si] {
					uniqueByOwner[e.oi]++
				}
			}

			for _, ck := range bucketKeys {
				entries := buckets[ck]
				if !sessionKeysComplete {
					// Partial Phase 1 window candidates cannot prove 1-to-1 legacy/v2
					// equivalence; only collapse exact identical turn keys.
					byRaw := map[string][]bucketEntry{}
					var rawOrder []string
					for _, e := range entries {
						if _, exists := byRaw[e.p.raw]; !exists {
							rawOrder = append(rawOrder, e.p.raw)
						}
						byRaw[e.p.raw] = append(byRaw[e.p.raw], e)
					}
					sort.Strings(rawOrder)
					for _, raw := range rawOrder {
						assignGroup(raw, byRaw[raw])
					}
					continue
				}
				v2Groups := map[string][]bucketEntry{}
				var v2Order []string
				v2Parsed := map[string]parsedTurnKey{}
				var legacyWithTS []bucketEntry
				var legacyNoTS []bucketEntry

				for _, e := range entries {
					if e.p.hasFP {
						if _, exists := v2Groups[e.p.raw]; !exists {
							v2Order = append(v2Order, e.p.raw)
							v2Parsed[e.p.raw] = e.p
						}
						v2Groups[e.p.raw] = append(v2Groups[e.p.raw], e)
					} else if e.p.hasMsgTS && e.p.msgTS > 0 {
						legacyWithTS = append(legacyWithTS, e)
					} else {
						legacyNoTS = append(legacyNoTS, e)
					}
				}
				sort.Strings(v2Order)

				// Step 1: Match timestamped legacy turns against v2 groups first,
				// placing any that do not match a v2 group into unmatchedTSGroups.
				unmatchedTSGroups := map[int64][]bucketEntry{}
				var unmatchedTSOrder []int64
				for _, e := range legacyWithTS {
					var matchedV2 []string
					for _, vr := range v2Order {
						if legacyMatchesV2(e.p, v2Parsed[vr]) {
							matchedV2 = append(matchedV2, vr)
						}
					}
					switch len(matchedV2) {
					case 0:
						if _, exists := unmatchedTSGroups[e.p.msgTS]; !exists {
							unmatchedTSOrder = append(unmatchedTSOrder, e.p.msgTS)
						}
						unmatchedTSGroups[e.p.msgTS] = append(unmatchedTSGroups[e.p.msgTS], e)
					case 1:
						v2Groups[matchedV2[0]] = append(v2Groups[matchedV2[0]], e)
					default:
						keepAmbiguous(e)
					}
				}
				sort.Slice(unmatchedTSOrder, func(i, j int) bool { return unmatchedTSOrder[i] < unmatchedTSOrder[j] })

				// Step 2: Count ALL distinct candidate groups (v2 + unmatched
				// timestamped legacy) BEFORE deciding timestamp-less legacy turns.
				totalCandGroups := len(v2Order) + len(unmatchedTSOrder)
				switch totalCandGroups {
				case 0:
					if len(legacyNoTS) > 0 {
						assignGroup(ck+"|v1", legacyNoTS)
					}
				case 1:
					if len(v2Order) == 1 {
						v2Groups[v2Order[0]] = append(v2Groups[v2Order[0]], legacyNoTS...)
					} else {
						tsOnly := unmatchedTSOrder[0]
						unmatchedTSGroups[tsOnly] = append(unmatchedTSGroups[tsOnly], legacyNoTS...)
					}
				default:
					for _, e := range legacyNoTS {
						keepAmbiguous(e)
					}
				}

				// Record distinct candidate identities for cross-page emitted matching.
				ckHash := fnv64a(ck)
				for _, vr := range v2Order {
					assignGroup(vr, v2Groups[vr])
					overlapBucketCandidates[ckHash] = append(overlapBucketCandidates[ckHash], v2Parsed[vr])
				}
				for _, ts := range unmatchedTSOrder {
					assignGroup(ck+"|v1|"+strconvItoa64(ts), unmatchedTSGroups[ts])
					overlapBucketCandidates[ckHash] = append(overlapBucketCandidates[ckHash], parsedTurnKey{
						raw:      ck + "|v1|" + strconvItoa64(ts),
						compat:   ck,
						msgTS:    ts,
						hasMsgTS: true,
					})
				}
			}

			higherDegraded := false
			for oi, si := range owners {
				if keysOK[si] {
					totalHits += uniqueByOwner[oi]
					if !higherDegraded && oi > 0 && uniqueByOwner[oi] == 0 {
						fullyShadowedSessions[si] = append(fullyShadowedSessions[si], cs)
					}
				} else {
					higherDegraded = true
					countUncertain = true
					rem := sources[si].resp.MatchedSessionCounts[cs] - knownDupByOwner[oi]
					if rem > 0 {
						totalHits += rem
					}
				}
			}
		}
	}

	var emittedMu sync.Mutex // guards countUncertain once refills run in parallel
	// qualifyHit also returns the key under which the source's KeysOnly answer
	// lists the hit, for looking up its suppression.
	qualifyHit := func(si int, m string, h sessionSearchHit, rawDocID, hitTurnKey string) (mergedSearchHit, string, bool) {
		if rawDocID == "" {
			rawDocID = h.DocID
		}
		qKey := h.SessionKey
		if m != "" {
			qKey = qualifyRemoteSessionKey(m, h.Kind, h.Session, h.SessionKey, h.PaneID, h.ExtID)
			if qKey != "" && blocked[qKey] {
				return mergedSearchHit{}, "", false
			}
			h.Machine = m
			h.SessionKey = qKey
			h.DocID = qualifyRemoteDocID(h.DocID, qKey, h.Loc)
			if h.PaneID != "" {
				h.PaneID = join(h.PaneID, m)
				if blocked["pane:"+h.PaneID] {
					return mergedSearchHit{}, "", false
				}
			}
			if h.ExtID != "" {
				h.ExtID = join(h.ExtID, m)
			}
		} else if (qKey != "" && blocked[qKey]) || (h.PaneID != "" && blocked["pane:"+h.PaneID]) {
			return mergedSearchHit{}, "", false
		}
		if h.SourceType == "history" {
			if hid := enrich.historyIDs[qKey]; hid != "" {
				h.HistoryID = hid
			} else if qKey != "" && (h.HistoryID == "" || strings.HasPrefix(h.HistoryID, "s-")) {
				h.HistoryID = lifecycleID(qKey)
			}
		}
		if enrich.archivedKeys[qKey] {
			h.Archived = true
		}
		h.SessionRef = canonicalSessionRef(h.SourceType, h.PaneID, h.ExtID, h.HistoryID)
		h.Title = sessionDisplayTitle(h.Title, h.Cwd, h.Kind)
		rawTK := hitTurnKey
		if rawTK == "" {
			rawTK = canonicalTurnKey(h.Kind, h.Session, qKey, h.Loc, 0, h.Turn, h.Role, h.ToolName, h.Snippet, "")
		}
		answerTK, certain := answeredTurnKeys[si].answerKey(rawTK)
		if !certain {
			emittedMu.Lock()
			countUncertain = true
			emittedMu.Unlock()
		}
		logicalTK := answerTK
		if lm := logicalTurnKeyBySource[si]; lm != nil {
			if mapped, ok := lm[answerTK]; ok && mapped != "" {
				logicalTK = mapped
				if answerTK != rawTK && contradictsTurnGroup(rawTK, mapped) {
					answerTK, logicalTK = rawTK, rawTK
				}
			}
		}
		return mergedSearchHit{hit: h, rawDocID: rawDocID, turnKey: logicalTK, rawTurnKey: rawTK}, answerTK, true
	}

	emittedByKey := map[uint64]bool{}
	emittedByRawKey := map[uint64]bool{}
	emittedByCompat := map[uint64][]emittedTurnRef{}
	for _, ref := range emittedTurns {
		if ref.KeyHash != 0 {
			emittedByKey[ref.KeyHash] = true
		}
		if ref.RawKeyHash != 0 {
			emittedByRawKey[ref.RawKeyHash] = true
		}
		if ref.CompatHash != 0 {
			emittedByCompat[ref.CompatHash] = append(emittedByCompat[ref.CompatHash], ref)
		}
	}

	// checkEmittedSuppression determines whether a candidate turn was already
	// emitted on an earlier page by matching logical/raw keys or unambiguous
	// cross-version identities. Matching rawTK alongside logicalTK preserves
	// the turn identity across changes in KeysOnly availability. When candidates are
	// incomplete (KeysOnly skipped/truncated/failed) it only suppresses exact key
	// matches; when a cross-version match is ambiguous against 2+ distinct
	// candidates on this page or in emitted history, it preserves the candidate
	// and flags countUncertain = true.
	checkEmittedSuppression := func(cs, logicalTK, rawTK string) bool {
		if (logicalTK == "" && rawTK == "") || len(emittedTurns) == 0 {
			return false
		}
		if logicalTK != "" && emittedByKey[fnv64a(logicalTK)] {
			return true
		}
		ambiguous := strings.HasPrefix(logicalTK, "ambig:")
		if rawTK != "" {
			rkh := fnv64a(rawTK)
			// Complete KeysOnly can retain distinct machine-scoped ambiguous
			// hits with the same raw key. A degraded page uses the raw key.
			if emittedByKey[rkh] || (!ambiguous && emittedByRawKey[rkh]) {
				return true
			}
		}
		if logicalTK == "" || ambiguous {
			return false
		}
		for _, alias := range rawAliasesByLogicalKey[logicalTK] {
			aliasHash := fnv64a(alias)
			if emittedByKey[aliasHash] || emittedByRawKey[aliasHash] {
				return true
			}
		}
		p := parseTurnKey(logicalTK)
		cHash := fnv64a(p.compat)
		refs := emittedByCompat[cHash]
		if len(refs) == 0 {
			return false
		}
		if anyKeysBudgetDegraded || (cs != "" && incompleteOverlapSessions[cs]) {
			emittedMu.Lock()
			countUncertain = true
			emittedMu.Unlock()
			return false
		}
		var compatRefs []emittedTurnRef
		for _, ref := range refs {
			if emittedTurnCompatibleWith(ref, p, cHash) {
				compatRefs = append(compatRefs, ref)
			}
		}
		if len(compatRefs) == 0 {
			return false
		}
		// Verify uniqueness against both emitted candidates and current-page
		// overlapping candidates in this compat bucket.
		pageCands := overlapBucketCandidates[cHash]
		if p.hasFP {
			// Incoming is v2; matching emitted ref(s) are legacy.
			// Count how many distinct current-page candidates match compatRefs[0].
			matchedPage := 0
			for _, cand := range pageCands {
				if emittedTurnCompatibleWith(compatRefs[0], cand, cHash) {
					matchedPage++
				}
			}
			if matchedPage > 1 {
				emittedMu.Lock()
				countUncertain = true
				emittedMu.Unlock()
				return false
			}
			return true
		}
		// Incoming is legacy; check if multiple emitted refs or multiple page candidates could match.
		if len(compatRefs) > 1 {
			emittedMu.Lock()
			countUncertain = true
			emittedMu.Unlock()
			return false
		}
		distinctOtherPage := 0
		for _, cand := range pageCands {
			if cand.raw != p.raw && (cand.hasFP || (cand.hasMsgTS && cand.msgTS > 0)) {
				if !p.hasMsgTS || p.msgTS <= 0 || cand.msgTS == p.msgTS {
					distinctOtherPage++
				}
			}
		}
		if distinctOtherPage > 0 {
			emittedMu.Lock()
			countUncertain = true
			emittedMu.Unlock()
			return false
		}
		return true
	}

	// Collect valid hits from Phase 1 for every source first, then determine the
	// global page cutoff and run Phase 3 refills IN PARALLEL under fanoutCtx.
	start := 0
	if !isKeyset && cur.Offset > 0 {
		start = cur.Offset
	}
	needPerSource := start + limit + 1

	validBySource := make([][]mergedSearchHit, len(sources))
	hasMoreBySource := make([]bool, len(sources))
	lastBoundBySource := make([]*searchKeysetBound, len(sources))

	ingestSourceBatch := func(si int, r nodeSessionSearchResponse) {
		m := sources[si].machineID
		sup := suppressedTurnKeys[si]
		hasMoreBySource[si] = r.HasMore
		for idxHit, h := range r.Results {
			rawID := h.DocID
			if idxHit < len(r.RawDocIDs) && r.RawDocIDs[idxHit] != "" {
				rawID = r.RawDocIDs[idxHit]
			}
			htk := ""
			if idxHit < len(r.HitTurnKeys) {
				htk = r.HitTurnKeys[idxHit]
			}
			lastBoundBySource[si] = &searchKeysetBound{Score: h.Score, At: h.At, DocID: rawID, Inclusive: false}
			mh, answerTK, ok := qualifyHit(si, m, h, rawID, htk)
			if !ok {
				continue
			}
			if sup != nil && sup[answerTK] {
				continue
			}
			cs := canonicalSessionIdentity(mh.hit.Kind, mh.hit.Session, mh.hit.SessionKey)
			if checkEmittedSuppression(cs, mh.turnKey, mh.rawTurnKey) {
				continue
			}
			validBySource[si] = append(validBySource[si], mh)
		}
	}

	for si := range sources {
		if !sources[si].ok || sources[si].metaOnly {
			continue
		}
		ingestSourceBatch(si, sources[si].resp)
	}

	// Compute the global page cutoff if Phase 1 already gathered >= start+limit valid hits.
	var pageCutoff *mergedSearchHit
	{
		totalValid := 0
		for si := range validBySource {
			totalValid += len(validBySource[si])
		}
		if totalValid >= start+limit && start+limit > 0 {
			probe := make([]mergedSearchHit, 0, totalValid)
			for si := range validBySource {
				probe = append(probe, validBySource[si]...)
			}
			sort.Slice(probe, func(i, j int) bool { return mergedHitBefore(probe[i], probe[j]) })
			c := probe[start+limit-1]
			pageCutoff = &c
		}
	}

	// Phase 3: refill depleted sources IN PARALLEL sharing fanoutCtx.
	var refillLocalErr error
	var refillWG sync.WaitGroup
	for si := range sources {
		if !sources[si].ok || sources[si].metaOnly {
			continue
		}
		if (len(suppressedTurnKeys[si]) == 0 && len(emittedTurns) == 0) || !hasMoreBySource[si] || len(validBySource[si]) >= needPerSource || lastBoundBySource[si] == nil {
			continue
		}
		if boundAfterCutoff(lastBoundBySource[si], sources[si].machineID, pageCutoff) {
			continue
		}
		refillWG.Add(1)
		go func(si int) {
			defer refillWG.Done()
			m := sources[si].machineID
			refillLim := min(nodeSessionSearchFanoutMaxLimit, max(limit+1, 100))
			for attempt := 0; attempt < 32 && hasMoreBySource[si] && len(validBySource[si]) < needPerSource; attempt++ {
				if boundAfterCutoff(lastBoundBySource[si], m, pageCutoff) {
					break
				}
				if ctx.Err() != nil {
					break
				}
				if si > 0 && fanoutCtx.Err() != nil {
					recordSourceErr(&sources[si], fanoutCtx.Err())
					break
				}
				var nextResp nodeSessionSearchResponse
				var err error
				if si == 0 {
					localReq := req
					localReq.Cursor = ""
					localReq.Limit = refillLim
					nextResp, err = s.searchLocalSessionIndex(ctx, localReq, localSearchOptions{
						ExtraBlocked:    blocked,
						NowMS:           nowMS,
						After:           lastBoundBySource[si],
						ExcludeSessions: fullyShadowedSessions[si],
						MatchTier:       sources[si].resp.MatchTier,
					})
				} else {
					nodeReq := nodeSessionSearchRequest{
						sessionSearchRequest: sessionSearchRequest{
							Browse:        req.Browse,
							Query:         q,
							Engine:        req.Engine,
							Role:          req.Role,
							Since:         req.Since,
							Session:       rewriteSessionFilterForNode(req.Session, m),
							CaseSensitive: req.CaseSensitive,
							Limit:         refillLim,
						},
						ExcludeKeys:     machineExcludeKeysForNode(blocked, m),
						NowMS:           nowMS,
						After:           lastBoundBySource[si],
						ExcludeSessions: fullyShadowedSessions[si],
						MatchTier:       sources[si].resp.MatchTier,
					}
					err = nodeJSON(fanoutCtx, sources[si].client, http.MethodPost, nodeSessionSearchPath, nodeReq, &nextResp)
				}
				if err != nil {
					if si == 0 {
						refillLocalErr = err
					} else {
						recordSourceErr(&sources[si], err)
					}
					break
				}
				if len(nextResp.Results) == 0 {
					hasMoreBySource[si] = false
					break
				}
				ingestSourceBatch(si, nextResp)
				if refillLim < nodeSessionSearchFanoutMaxLimit {
					refillLim = min(nodeSessionSearchFanoutMaxLimit, refillLim*2)
				}
			}
		}(si)
	}
	refillWG.Wait()
	if err := ctx.Err(); err != nil {
		return resp, err
	}
	if refillLocalErr != nil {
		return resp, refillLocalErr
	}

	merged := make([]mergedSearchHit, 0, needPerSource)
	for si := range validBySource {
		merged = append(merged, validBySource[si]...)
	}
	sort.Slice(merged, func(i, j int) bool {
		return mergedHitBefore(merged[i], merged[j])
	})

	// Defensive final dedup by DocID and canonical TurnKey.
	deduped := make([]mergedSearchHit, 0, len(merged))
	seenDoc := make(map[string]bool, len(merged))
	seenTurn := make(map[string]bool, len(merged))
	for _, mh := range merged {
		if mh.hit.DocID != "" && seenDoc[mh.hit.DocID] {
			continue
		}
		if mh.turnKey != "" && seenTurn[mh.turnKey] {
			continue
		}
		if mh.hit.DocID != "" {
			seenDoc[mh.hit.DocID] = true
		}
		if mh.turnKey != "" {
			seenTurn[mh.turnKey] = true
		}
		deduped = append(deduped, mh)
	}

	var pageMerged []mergedSearchHit
	if start < len(deduped) {
		end := min(len(deduped), start+limit)
		pageMerged = deduped[start:end]
	}

	anyHealthySourceHasMore := false
	var advanceBound *mergedSearchHit
	for si, hm := range hasMoreBySource {
		if !hm {
			continue
		}
		if !sources[si].failed && !sources[si].timedOut {
			anyHealthySourceHasMore = true
			if b := lastBoundBySource[si]; b != nil {
				cand := mergedSearchHit{
					hit:      sessionSearchHit{Score: b.Score, At: b.At, Machine: sources[si].machineID},
					rawDocID: b.DocID,
				}
				if advanceBound == nil || mergedHitBefore(cand, *advanceBound) {
					c := cand
					advanceBound = &c
				}
			}
		}
	}

	inSources := make(map[string]bool, len(sources))
	for si := range sources {
		inSources[sources[si].machineID] = true
	}

	anySourceDegraded := false
	anyDegradedIncomplete := false
	for si := range sources {
		if sources[si].metaOnly && !sources[si].exhausted {
			continue
		}
		if !sources[si].ok || sources[si].failed || sources[si].timedOut {
			anySourceDegraded = true
		}
		if !sources[si].ok {
			anyDegradedIncomplete = true
			continue
		}
		if (sources[si].failed || sources[si].timedOut) && hasMoreBySource[si] {
			if len(pageMerged) == 0 || !boundAfterCutoff(lastBoundBySource[si], sources[si].machineID, &pageMerged[len(pageMerged)-1]) {
				anyDegradedIncomplete = true
			}
		}
	}
	for m, sb := range cur.SourceBounds {
		if !inSources[m] && !sb.Exhausted {
			anyDegradedIncomplete = true
		}
	}

	hasMore := len(deduped) > start+len(pageMerged) || (len(pageMerged) > 0 && anyHealthySourceHasMore)

	buildMachineTier := func() map[string]int {
		if !anySourceDegraded && !anyDegradedIncomplete && !anyKeysBudgetDegraded && len(cur.MachineTier) == 0 {
			return nil
		}
		nextTier := make(map[string]int, len(cur.MachineTier)+len(sources))
		maxTier := 0
		for m, t := range cur.MachineTier {
			if t > 0 {
				nextTier[m] = t
				if t > maxTier {
					maxTier = t
				}
			}
		}
		newTier := maxTier + 1
		for si := range sources {
			if sources[si].metaOnly && !sources[si].exhausted {
				continue
			}
			if !sources[si].ok || sources[si].failed || sources[si].timedOut {
				continue
			}
			if len(overlapBySource[si]) > 0 && !keysOK[si] {
				continue
			}
			m := sources[si].machineID
			if nextTier[m] == 0 {
				nextTier[m] = newTier
			}
		}
		if len(nextTier) == 0 {
			return nil
		}
		return nextTier
	}

	buildRecoveryState := func() (map[string]int, string) {
		nextTier := buildMachineTier()
		// Full KeysOnly can choose a different replica from a later degraded
		// page. Record the emitted identities as soon as replicas overlap.
		if len(overlapList) == 0 && !anySourceDegraded && !anyDegradedIncomplete && len(nextTier) == 0 && len(emittedTurns) == 0 {
			return nil, ""
		}
		newRefs := make([]emittedTurnRef, 0, len(pageMerged))
		seenNew := make(map[uint64]bool, len(pageMerged))
		seenNewRaw := make(map[uint64]bool, len(pageMerged))
		for _, mh := range pageMerged {
			if mh.turnKey == "" && mh.rawTurnKey == "" {
				continue
			}
			kh := uint64(0)
			if mh.turnKey != "" {
				kh = fnv64a(mh.turnKey)
			}
			rkh := uint64(0)
			if mh.rawTurnKey != "" && mh.rawTurnKey != mh.turnKey {
				rkh = fnv64a(mh.rawTurnKey)
			}
			if (kh == 0 || emittedByKey[kh] || seenNew[kh]) && (rkh == 0 || emittedByRawKey[rkh] || emittedByKey[rkh] || seenNewRaw[rkh]) {
				continue
			}
			if kh != 0 {
				seenNew[kh] = true
			}
			if rkh != 0 {
				seenNewRaw[rkh] = true
			}
			ref := emittedTurnRef{KeyHash: kh, RawKeyHash: rkh}
			cs := canonicalSessionIdentity(mh.hit.Kind, mh.hit.Session, mh.hit.SessionKey)
			if !strings.HasPrefix(mh.turnKey, "ambig:") && !anyKeysBudgetDegraded && !incompleteOverlapSessions[cs] {
				p := parseTurnKey(mh.turnKey)
				ref.CompatHash = fnv64a(p.compat)
				ref.HasFP = p.hasFP
				ref.HasMsgTS = p.hasMsgTS
				ref.MsgTS = p.msgTS
			}
			newRefs = append(newRefs, ref)
			// A later incomplete page can expose a raw key from a replica
			// that full KeysOnly already matched to this emitted turn.
			for _, alias := range rawAliasesByLogicalKey[mh.turnKey] {
				aliasHash := fnv64a(alias)
				if emittedByKey[aliasHash] || emittedByRawKey[aliasHash] || seenNewRaw[aliasHash] {
					continue
				}
				seenNewRaw[aliasHash] = true
				newRefs = append(newRefs, emittedTurnRef{RawKeyHash: aliasHash})
			}
		}
		nextRecoveryID, _ := idx.storeRecoveryEmitted(cur.RecoveryStateID, cur.EmittedTurns, newRefs)
		return nextTier, nextRecoveryID
	}

	laterBound := func(a, b sourceCursorBound) sourceCursorBound {
		if boundStrictlyEarlier(a, b) {
			return b
		}
		return a
	}

	pageHits := make([]sessionSearchHit, len(pageMerged))
	for i, mh := range pageMerged {
		pageHits[i] = mh.hit
	}
	nextCursor := ""
	if (hasMore || anyDegradedIncomplete) && len(pageMerged) > 0 {
		last := pageMerged[len(pageMerged)-1]
		nextSB := map[string]sourceCursorBound{}
		// Preserve any per-source recovery bounds for machines temporarily absent from sources.
		for m, sb := range cur.SourceBounds {
			if !inSources[m] {
				nextSB[m] = sb
			}
		}
		for si := range sources {
			m := sources[si].machineID
			if sources[si].exhausted {
				nextSB[m] = sourceCursorBound{Exhausted: true}
				continue
			}
			if sources[si].metaOnly {
				continue
			}
			globalForSource := sourceCursorBound{
				Score:     last.hit.Score,
				At:        last.hit.At,
				DocID:     last.rawDocID,
				Inclusive: m < last.hit.Machine,
			}
			switch {
			case !sources[si].ok:
				// Phase 1 failed/timed out on this source: preserve its incoming
				// boundary so when it recovers on a later page, zero hits are skipped.
				nextSB[m] = inBounds[si]
			case hasMoreBySource[si] && !boundAfterCutoff(lastBoundBySource[si], m, &last):
				// Phase 3 refill failed/timed out or did not finish scanning past
				// last: resume strictly after the last row inspected on this source.
				if b := lastBoundBySource[si]; b != nil {
					nextSB[m] = sourceCursorBound{
						Score:     b.Score,
						At:        b.At,
						DocID:     b.DocID,
						Inclusive: false,
					}
				} else {
					nextSB[m] = inBounds[si]
				}
			case !hasMoreBySource[si] && lastBoundBySource[si] == nil:
				// Source returned 0 hits and reached EOF: mark exhausted if started
				// from start, otherwise preserve its already-consumed boundary.
				if inBounds[si].FromStart {
					nextSB[m] = sourceCursorBound{Exhausted: true}
				} else {
					nextSB[m] = inBounds[si]
				}
			case !hasMoreBySource[si] && !boundAfterCutoff(lastBoundBySource[si], m, &last):
				// Source hit EOF and every row it returned is at or before last.
				// Record a strict exclusive boundary past its last hit (rather than
				// Exhausted) so on recovery pages it returns 0 new hits while still
				// reporting MatchedSessionCounts for cross-node dedup.
				b := lastBoundBySource[si]
				afterLast := sourceCursorBound{
					Score:     b.Score,
					At:        b.At,
					DocID:     b.DocID,
					Inclusive: false,
				}
				eff := laterBound(laterBound(globalForSource, afterLast), inBounds[si])
				if eff != globalForSource || anyDegradedIncomplete {
					nextSB[m] = eff
				}
			default:
				// Source finished scanning past last (or still has buffered rows
				// ranked after last): enforce monotonic non-rewinding progress.
				if boundStrictlyEarlier(globalForSource, inBounds[si]) {
					nextSB[m] = inBounds[si]
				}
			}
		}
		if len(nextSB) == 0 {
			nextSB = nil
		}
		nextTier, nextRecoveryID := buildRecoveryState()
		nextCursor = encodeSessionSearchCursor(sessionSearchCursor{
			NowMS:           nowMS,
			Score:           last.hit.Score,
			At:              last.hit.At,
			DocID:           last.rawDocID,
			Machine:         last.hit.Machine,
			Browse:          q == "",
			SourceBounds:    nextSB,
			MachineTier:     nextTier,
			RecoveryStateID: nextRecoveryID,
		})
	} else if len(pageMerged) == 0 && ((anyHealthySourceHasMore && advanceBound != nil) || anyDegradedIncomplete) {
		// Either a healthy replica hit the refill cap scanning suppressed duplicates,
		// or all healthy sources returned 0 hits while one or more sources degraded
		// and still hold unconsumed boundaries for recovery.
		nextSB := map[string]sourceCursorBound{}
		for m, sb := range cur.SourceBounds {
			if !inSources[m] {
				nextSB[m] = sb
			}
		}
		for si := range sources {
			m := sources[si].machineID
			if sources[si].exhausted {
				nextSB[m] = sourceCursorBound{Exhausted: true}
				continue
			}
			if sources[si].metaOnly {
				continue
			}
			if !sources[si].ok {
				nextSB[m] = inBounds[si]
			} else if lastBoundBySource[si] != nil {
				b := lastBoundBySource[si]
				nextSB[m] = sourceCursorBound{Score: b.Score, At: b.At, DocID: b.DocID, Inclusive: false}
			} else if !hasMoreBySource[si] {
				if inBounds[si].FromStart {
					nextSB[m] = sourceCursorBound{Exhausted: true}
				} else {
					nextSB[m] = inBounds[si]
				}
			}
		}
		if len(nextSB) == 0 {
			nextSB = nil
		}
		nextTier, nextRecoveryID := buildRecoveryState()
		nextCur := sessionSearchCursor{
			NowMS:           nowMS,
			Browse:          q == "",
			SourceBounds:    nextSB,
			MachineTier:     nextTier,
			RecoveryStateID: nextRecoveryID,
		}
		if anyHealthySourceHasMore && advanceBound != nil {
			nextCur.Score = advanceBound.hit.Score
			nextCur.At = advanceBound.hit.At
			nextCur.DocID = advanceBound.rawDocID
			nextCur.Machine = advanceBound.hit.Machine
		}
		candCursor := encodeSessionSearchCursor(nextCur)
		if anyHealthySourceHasMore && advanceBound != nil {
			if candCursor != "" && candCursor != strings.TrimSpace(req.Cursor) {
				hasMore = true
				nextCursor = candCursor
			}
		} else if anyDegradedIncomplete && candCursor != "" {
			nextCursor = candCursor
		}
	}
	if totalHits < len(deduped) {
		totalHits = len(deduped)
	}

	// Persist lightweight refs so clicking #/h/s-... resolves without 404.
	s.upsertSearchSessionRefs(ctx, pageHits, sessions)

	resp.Results = pageHits
	resp.Sessions = sessions
	resp.Total = totalHits
	resp.TotalCapped = totalCapped
	resp.HasMore = hasMore
	resp.NextCursor = nextCursor
	resp.Coverage = buildCoverage(totalMatchedSessions, countUncertain)
	return resp, nil
}

// sessionSearchToSuperResult adapts cross-session fan-out results to the
// SearchResult shape returned by GET /api/super/search?scope=session.
func sessionSearchToSuperResult(res sessionSearchResponse) SearchResult {
	hits := make([]SearchHit, 0, len(res.Results))
	for _, h := range res.Results {
		rt, _ := json.Marshal(sessionSearchRoute{
			Scope:      searchScopeSession,
			SessionKey: h.SessionKey,
			SessionRef: h.SessionRef,
			SourceType: h.SourceType,
			PaneID:     h.PaneID,
			ExtID:      h.ExtID,
			HistoryID:  h.HistoryID,
			Machine:    h.Machine,
			Kind:       h.Kind,
			Session:    h.Session,
			Cwd:        h.Cwd,
			Title:      h.Title,
			At:         h.Loc.At,
			Part:       h.Loc.Part,
			Slot:       h.Loc.Slot,
			Role:       h.Role,
			ToolName:   h.ToolName,
			Turn:       h.Turn,
			Generation: h.Generation,
			Archived:   h.Archived,
		})
		hits = append(hits, SearchHit{
			ID:      h.DocID,
			Role:    h.Role,
			At:      time.UnixMilli(h.At),
			Snippet: h.Snippet,
			Kind:    searchKindSessionTurn,
			Title:   h.Title,
			Score:   h.Score,
			Route:   json.RawMessage(rt),
		})
	}
	return SearchResult{
		Query:      res.Query,
		Results:    hits,
		Total:      res.Total,
		Scope:      searchScopeSession,
		HasMore:    res.HasMore,
		NextCursor: res.NextCursor,
	}
}
