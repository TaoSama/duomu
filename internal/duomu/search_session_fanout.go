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

func (s *Server) machineHasLocalSessionSearch(machine string) bool {
	if s == nil || s.herdr == nil || machine == "" {
		return false
	}
	m, err := s.herdr.machine(machine)
	return err == nil && m != nil && m.sessionSearch
}

type sessionSearchCursor struct {
	NowMS   int64   `json:"n,omitempty"`
	Score   float64 `json:"s,omitempty"`
	At      int64   `json:"a,omitempty"`
	DocID   string  `json:"d,omitempty"`
	Machine string  `json:"m,omitempty"`
	Browse  bool    `json:"b,omitempty"`
	Offset  int     `json:"o,omitempty"`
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
			if json.Unmarshal(b, &c) == nil && (c.DocID != "" || c.At != 0 || c.NowMS != 0) {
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
	if s.sup != nil && s.sup.db != nil {
		rows, err := s.sup.db.QueryContext(ctx, `SELECT key, id, archived, native FROM session_lifecycle`)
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
	if s == nil || s.node || s.sup == nil || s.sup.db == nil {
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
	tx, err := s.sup.db.BeginTx(ctx, nil)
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
	if s == nil || s.sup == nil || s.sup.db == nil || !strings.HasPrefix(id, "s-") {
		return sessionLifecycle{}, false
	}
	var key, machine, kind, session, title, cwd string
	var archived int
	var lastMsgAt int64
	err := s.sup.db.QueryRowContext(ctx,
		`SELECT session_key, machine, kind, session, title, cwd, archived, last_msg_at FROM search_session_refs WHERE id = ?`, id).
		Scan(&key, &machine, &kind, &session, &title, &cwd, &archived, &lastMsgAt)
	if errors.Is(err, sql.ErrNoRows) {
		// Also check Hub's own local search_session_state for local disk sessions.
		err = s.sup.db.QueryRowContext(ctx,
			`SELECT session_key, machine, kind, session_id, title, cwd, archived, last_msg_at FROM search_session_state WHERE history_id = ? AND machine = '' LIMIT 1`, id).
			Scan(&key, &machine, &kind, &session, &title, &cwd, &archived, &lastMsgAt)
	}
	if err != nil || key == "" || kind == "" || session == "" {
		return sessionLifecycle{}, false
	}
	// Never resolve tombstoned/deleted sessions.
	if s.isSessionSearchDeleted(key) || isSessionSearchTombstonedDB(ctx, s.sup.db, key) {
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
	hit      sessionSearchHit
	rawDocID string
	turnKey  string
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
	if s.sup == nil || s.sup.db == nil {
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
	nowMS := time.Now().UnixMilli()
	if isKeyset && cur.NowMS > 0 {
		nowMS = cur.NowMS
	}
	hasQuery := q != "" || req.Browse

	// Classify online remote nodes: FTS-capable vs init-failed vs legacy unsupported.
	targetMachine, scopedMachine := targetMachineForSessionFilter(req.Session)
	var targets []fanoutTarget
	var failedNames, unsupportedNames []string
	machineErrors := map[string]string{}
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
				failedNames = append(failedNames, name)
				machineErrors[name] = m.sessionSearchErr
			default:
				// Legacy online node without local FTS5 indexing: never tap
				// bodies into Hub DB; report explicitly as unsupported.
				unsupportedNames = append(unsupportedNames, name)
			}
		}
		s.herdr.mu.RUnlock()
		sort.Slice(targets, func(i, j int) bool { return targets[i].id < targets[j].id })
		sort.Strings(failedNames)
		sort.Strings(unsupportedNames)
	}

	blocked := s.collectSearchBlockedKeys()
	initialFetchLimit := limit + 1
	if !isKeyset && cur.Offset > 0 {
		initialFetchLimit = min(nodeSessionSearchFanoutMaxLimit, cur.Offset+limit+1)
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
			opts.After = &searchKeysetBound{
				Score:     cur.Score,
				At:        cur.At,
				DocID:     cur.DocID,
				Inclusive: "" < cur.Machine,
			}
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
			nodeCtx, cancel := context.WithTimeout(ctx, nodeSessionSearchTimeout)
			defer cancel()
			nodeReq := nodeSessionSearchRequest{
				ExcludeKeys: machineExcludeKeysForNode(blocked, tgt.id),
				NowMS:       nowMS,
				IncludeMeta: true,
			}
			if !tgt.metaOnly {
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
					nodeReq.After = &searchKeysetBound{
						Score:     cur.Score,
						At:        cur.At,
						DocID:     cur.DocID,
						Inclusive: tgt.id < cur.Machine,
					}
				}
			}
			var nodeResp nodeSessionSearchResponse
			err := nodeJSON(nodeCtx, tgt.client, http.MethodPost, nodeSessionSearchPath, nodeReq, &nodeResp)
			if err == nil {
				sources[slot].ok = true
				sources[slot].resp = nodeResp
			} else if ctx.Err() == nil {
				if errors.Is(err, context.DeadlineExceeded) || errors.Is(nodeCtx.Err(), context.DeadlineExceeded) {
					sources[slot].timedOut = true
				} else {
					sources[slot].failed = true
					sources[slot].errMsg = sanitizeSingleLineHeader(err.Error(), 200)
				}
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

	var timedOutNames []string
	anyIndexing := idx.isBackfilling()
	for i := 1; i < len(sources); i++ {
		st := &sources[i]
		switch {
		case st.ok:
			if st.resp.Coverage.Indexing {
				anyIndexing = true
			}
		case st.timedOut:
			timedOutNames = append(timedOutNames, st.machineName)
		case st.failed:
			failedNames = append(failedNames, st.machineName)
			if st.errMsg != "" {
				machineErrors[st.machineName] = st.errMsg
			}
		}
	}
	sort.Strings(timedOutNames)
	sort.Strings(failedNames)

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
			}
			if o.ExtID != "" {
				o.ExtID = join(o.ExtID, m)
			}
		} else if blocked[qKey] {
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

	// Build base coverage helper so metadata-only queries return immediately.
	buildCoverage := func(matchedSessions int) sessionSearchCoverage {
		cov := s.sessionSearchCoverageInfo(totalIndexed, matchedSessions)
		cov.Indexing = anyIndexing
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
		resp.Coverage = buildCoverage(0)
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

	var overlapList []string
	overlapBySource := make([][]string, len(sources))
	for cs, owners := range sessionOwners {
		if len(owners) > 1 {
			overlapList = append(overlapList, cs)
			// Order owning sources deterministically by priority.
			sort.Slice(owners, func(i, j int) bool {
				si, sj := owners[i], owners[j]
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
	totalHits := 0
	suppressedTurnKeys := make([]map[string]bool, len(sources))
	fullyShadowedSessions := make([][]string, len(sources))

	if len(overlapList) == 0 {
		for si := range sources {
			if sources[si].ok && !sources[si].metaOnly {
				totalHits += sources[si].resp.Total
			}
		}
	} else {
		// Fetch compact TurnKeys in parallel ONLY for the overlapping canonical sessions.
		turnKeysBySource := make([]map[string]bool, len(sources))
		var keyWG sync.WaitGroup
		for si := range sources {
			if len(overlapBySource[si]) == 0 {
				continue
			}
			sort.Strings(overlapBySource[si])
			keyWG.Add(1)
			go func(si int, sf []string) {
				defer keyWG.Done()
				var keys []string
				if si == 0 {
					localReq := req
					localReq.Cursor = ""
					r, err := s.searchLocalSessionIndex(ctx, localReq, localSearchOptions{
						ExtraBlocked:   blocked,
						NowMS:          nowMS,
						KeysOnly:       true,
						SessionsFilter: sf,
					})
					if err == nil {
						keys = r.TurnKeys
					}
				} else {
					nodeCtx, cancel := context.WithTimeout(ctx, nodeSessionSearchTimeout)
					defer cancel()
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
						SessionsFilter: sf,
					}
					var r nodeSessionSearchResponse
					if err := nodeJSON(nodeCtx, sources[si].client, http.MethodPost, nodeSessionSearchPath, nodeReq, &r); err == nil {
						keys = r.TurnKeys
					}
				}
				m := make(map[string]bool, len(keys))
				for _, tk := range keys {
					m[tk] = true
				}
				turnKeysBySource[si] = m
			}(si, overlapBySource[si])
		}
		keyWG.Wait()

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

		// For each overlapping canonical session, assign each turn key to its
		// highest-priority owning source and suppress it on all lower-priority replicas.
		for _, cs := range overlapList {
			owners := sessionOwners[cs]
			prefix := cs + "|"
			ownedByHigher := map[string]bool{}
			for oi, si := range owners {
				uniqueHere := 0
				for tk := range turnKeysBySource[si] {
					if !strings.HasPrefix(tk, prefix) {
						continue
					}
					if ownedByHigher[tk] {
						if suppressedTurnKeys[si] == nil {
							suppressedTurnKeys[si] = map[string]bool{}
						}
						suppressedTurnKeys[si][tk] = true
					} else {
						ownedByHigher[tk] = true
						uniqueHere++
					}
				}
				if oi > 0 && uniqueHere == 0 {
					fullyShadowedSessions[si] = append(fullyShadowedSessions[si], cs)
				}
			}
			totalHits += len(ownedByHigher)
		}
	}

	qualifyHit := func(m string, h sessionSearchHit, rawDocID string) (mergedSearchHit, bool) {
		if rawDocID == "" {
			rawDocID = h.DocID
		}
		qKey := h.SessionKey
		if m != "" {
			qKey = qualifyRemoteSessionKey(m, h.Kind, h.Session, h.SessionKey, h.PaneID, h.ExtID)
			if qKey != "" && blocked[qKey] {
				return mergedSearchHit{}, false
			}
			h.Machine = m
			h.SessionKey = qKey
			h.DocID = qualifyRemoteDocID(h.DocID, qKey, h.Loc)
			if h.PaneID != "" {
				h.PaneID = join(h.PaneID, m)
			}
			if h.ExtID != "" {
				h.ExtID = join(h.ExtID, m)
			}
		} else if qKey != "" && blocked[qKey] {
			return mergedSearchHit{}, false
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
		tk := canonicalTurnKey(h.Kind, h.Session, qKey, h.Loc, h.At, h.Turn, h.Role)
		return mergedSearchHit{hit: h, rawDocID: rawDocID, turnKey: tk}, true
	}

	// Collect valid hits from each source, refilling any source whose initial
	// page lost rows to cross-node replica suppression.
	needPerSource := limit + 1
	if !isKeyset && cur.Offset > 0 {
		needPerSource = cur.Offset + limit + 1
	}

	validBySource := make([][]mergedSearchHit, len(sources))
	hasMoreBySource := make([]bool, len(sources))
	for si := range sources {
		if !sources[si].ok || sources[si].metaOnly {
			continue
		}
		m := sources[si].machineID
		sup := suppressedTurnKeys[si]
		hasMoreBySource[si] = sources[si].resp.HasMore
		var lastBound *searchKeysetBound
		ingestBatch := func(r nodeSessionSearchResponse) {
			hasMoreBySource[si] = r.HasMore
			for idxHit, h := range r.Results {
				rawID := h.DocID
				if idxHit < len(r.RawDocIDs) && r.RawDocIDs[idxHit] != "" {
					rawID = r.RawDocIDs[idxHit]
				}
				lastBound = &searchKeysetBound{Score: h.Score, At: h.At, DocID: rawID, Inclusive: false}
				mh, ok := qualifyHit(m, h, rawID)
				if !ok {
					continue
				}
				if sup != nil && sup[mh.turnKey] {
					continue
				}
				validBySource[si] = append(validBySource[si], mh)
			}
		}
		ingestBatch(sources[si].resp)

		// Refill only if replica suppression depleted this source while it still has more rows.
		if len(sup) > 0 && hasMoreBySource[si] && len(validBySource[si]) < needPerSource && lastBound != nil {
			refillLim := min(nodeSessionSearchFanoutMaxLimit, max(limit+1, 100))
			for attempt := 0; attempt < 16 && hasMoreBySource[si] && len(validBySource[si]) < needPerSource; attempt++ {
				if ctx.Err() != nil {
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
						After:           lastBound,
						ExcludeSessions: fullyShadowedSessions[si],
					})
				} else {
					nodeCtx, cancel := context.WithTimeout(ctx, nodeSessionSearchTimeout)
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
						After:           lastBound,
						ExcludeSessions: fullyShadowedSessions[si],
					}
					err = nodeJSON(nodeCtx, sources[si].client, http.MethodPost, nodeSessionSearchPath, nodeReq, &nextResp)
					cancel()
				}
				if err != nil {
					break
				}
				if len(nextResp.Results) == 0 {
					hasMoreBySource[si] = false
					break
				}
				ingestBatch(nextResp)
				if refillLim < nodeSessionSearchFanoutMaxLimit {
					refillLim = min(nodeSessionSearchFanoutMaxLimit, refillLim*2)
				}
			}
		}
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

	start := 0
	if !isKeyset && cur.Offset > 0 {
		start = cur.Offset
	}
	var pageMerged []mergedSearchHit
	if start < len(deduped) {
		end := min(len(deduped), start+limit)
		pageMerged = deduped[start:end]
	}

	anySourceHasMore := false
	for _, hm := range hasMoreBySource {
		if hm {
			anySourceHasMore = true
			break
		}
	}
	hasMore := len(deduped) > start+len(pageMerged) || (len(pageMerged) == limit && anySourceHasMore)

	pageHits := make([]sessionSearchHit, len(pageMerged))
	for i, mh := range pageMerged {
		pageHits[i] = mh.hit
	}
	nextCursor := ""
	if hasMore && len(pageMerged) > 0 {
		last := pageMerged[len(pageMerged)-1]
		nextCursor = encodeSessionSearchCursor(sessionSearchCursor{
			NowMS:   nowMS,
			Score:   last.hit.Score,
			At:      last.hit.At,
			DocID:   last.rawDocID,
			Machine: last.hit.Machine,
			Browse:  q == "",
		})
	}

	// Persist lightweight refs so clicking #/h/s-... resolves without 404.
	s.upsertSearchSessionRefs(ctx, pageHits, sessions)

	resp.Results = pageHits
	resp.Sessions = sessions
	resp.Total = totalHits
	resp.TotalCapped = totalCapped
	resp.HasMore = hasMore
	resp.NextCursor = nextCursor
	resp.Coverage = buildCoverage(totalMatchedSessions)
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
