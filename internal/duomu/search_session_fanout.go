package duomu

import (
	"context"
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

type nodeFanoutOutcome struct {
	machineID   string
	machineName string
	resp        sessionSearchResponse
	ok          bool
	timedOut    bool
	failed      bool
}

// SearchSessions queries cross-session Agent transcript turns locally and, on
// the Hub, fans out in parallel to all online Nodes that maintain a local FTS5
// index, merging, deduplicating, and paginating results with single-node
// timeout and error isolation.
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
		return s.searchLocalSessionIndex(ctx, req, nil, nil, true)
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
	offset := decodeSearchCursor(req.Cursor)

	// Identify online remote nodes that support local FTS5 session search.
	targetMachine, scopedMachine := targetMachineForSessionFilter(req.Session)
	type fanoutTarget struct {
		id       string
		name     string
		client   *http.Client
		metaOnly bool // true when req.Session targets another machine; fetches Sessions/Coverage without running FTS
	}
	var targets []fanoutTarget
	if s.herdr != nil {
		s.herdr.mu.RLock()
		for id, m := range s.herdr.remote {
			if m == nil || !m.Online || !m.sessionSearch || m.client == nil {
				continue
			}
			targets = append(targets, fanoutTarget{
				id:       id,
				name:     firstNonEmpty(m.Name, id),
				client:   m.client,
				metaOnly: scopedMachine && id != targetMachine,
			})
		}
		s.herdr.mu.RUnlock()
		sort.Slice(targets, func(i, j int) bool { return targets[i].id < targets[j].id })
	}

	// Fast path: no online remote FTS nodes to fan out to — query local Hub DB directly.
	if len(targets) == 0 {
		return s.searchLocalSessionIndex(ctx, req, nil, nil, false)
	}

	blocked := s.collectSearchBlockedKeys()
	fanoutLimit := min(nodeSessionSearchFanoutMaxLimit, offset+limit+1)

	outcomes := make([]nodeFanoutOutcome, len(targets))
	var wg sync.WaitGroup
	for i, tgt := range targets {
		wg.Add(1)
		go func(i int, tgt fanoutTarget) {
			defer wg.Done()
			nodeCtx, cancel := context.WithTimeout(ctx, nodeSessionSearchTimeout)
			defer cancel()
			nodeReq := nodeSessionSearchRequest{
				ExcludeKeys: machineExcludeKeysForNode(blocked, tgt.id),
			}
			if !tgt.metaOnly {
				nodeReq.sessionSearchRequest = sessionSearchRequest{
					Query:         q,
					Engine:        req.Engine,
					Role:          req.Role,
					Since:         req.Since,
					Session:       rewriteSessionFilterForNode(req.Session, tgt.id),
					CaseSensitive: req.CaseSensitive,
					Limit:         fanoutLimit,
				}
			}
			var nodeResp sessionSearchResponse
			err := nodeJSON(nodeCtx, tgt.client, http.MethodPost, nodeSessionSearchPath, nodeReq, &nodeResp)
			out := nodeFanoutOutcome{
				machineID:   tgt.id,
				machineName: tgt.name,
			}
			if err == nil {
				out.ok = true
				out.resp = nodeResp
			} else if ctx.Err() == nil {
				if errors.Is(err, context.DeadlineExceeded) || errors.Is(nodeCtx.Err(), context.DeadlineExceeded) {
					out.timedOut = true
				} else {
					out.failed = true
				}
			}
			outcomes[i] = out
		}(i, tgt)
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return resp, err
	}

	succeededMachines := map[string]bool{}
	var timedOutNames, failedNames []string
	anyIndexing := idx.indexing.Load()
	for _, out := range outcomes {
		switch {
		case out.ok:
			succeededMachines[out.machineID] = true
			if out.resp.Coverage.Indexing {
				anyIndexing = true
			}
		case out.timedOut:
			timedOutNames = append(timedOutNames, out.machineName)
		case out.failed:
			failedNames = append(failedNames, out.machineName)
		}
	}

	// Query Hub's local DB for the Hub's own machine plus cached fallback rows
	// of offline, legacy, or degraded remote nodes (disjoint from succeededMachines).
	localReq := req
	localReq.Limit = fanoutLimit
	localReq.Cursor = ""
	localResp, err := s.searchLocalSessionIndex(ctx, localReq, blocked, succeededMachines, false)
	if err != nil {
		return resp, err
	}

	enrich := s.loadHubSessionEnrichment(ctx)

	// Merge session dropdown options across local Hub + all succeeded nodes.
	optByKey := make(map[string]sessionSearchOption, len(localResp.Sessions))
	for _, o := range localResp.Sessions {
		if blocked[o.SessionKey] {
			continue
		}
		if enrich.archivedKeys[o.SessionKey] {
			o.Archived = true
		}
		if hid := enrich.historyIDs[o.SessionKey]; hid != "" && o.SourceType == "history" {
			o.HistoryID = hid
			o.SessionRef = canonicalSessionRef(o.SourceType, o.PaneID, o.ExtID, o.HistoryID)
		}
		optByKey[o.SessionKey] = o
	}

	totalIndexed := localResp.Coverage.IndexedSessions
	totalMatchedSessions := localResp.Coverage.MatchedSessions
	totalHits := localResp.Total
	totalCapped := localResp.TotalCapped

	type hitDedupKey struct {
		sessionKey string
		at         int64
		part       int
		slot       string
	}
	mergedHits := make([]sessionSearchHit, 0, len(localResp.Results))
	seenDoc := make(map[string]bool, len(localResp.Results))
	seenLoc := make(map[hitDedupKey]bool, len(localResp.Results))
	addHit := func(h sessionSearchHit) bool {
		if h.SessionKey != "" && blocked[h.SessionKey] {
			return false
		}
		if h.DocID != "" && seenDoc[h.DocID] {
			return false
		}
		dk := hitDedupKey{h.SessionKey, h.Loc.At, h.Loc.Part, h.Loc.Slot}
		if h.SessionKey != "" && seenLoc[dk] {
			return false
		}
		if h.DocID != "" {
			seenDoc[h.DocID] = true
		}
		if h.SessionKey != "" {
			seenLoc[dk] = true
		}
		mergedHits = append(mergedHits, h)
		return true
	}

	// Add live remote node hits first (authoritative for their machines).
	for _, out := range outcomes {
		if !out.ok {
			continue
		}
		m := out.machineID
		totalIndexed += out.resp.Coverage.IndexedSessions
		totalMatchedSessions += out.resp.Coverage.MatchedSessions
		totalHits += out.resp.Total
		if out.resp.TotalCapped {
			totalCapped = true
		}

		for _, o := range out.resp.Sessions {
			qKey := qualifyRemoteSessionKey(m, o.Kind, o.Session, o.SessionKey, o.PaneID, o.ExtID)
			if qKey == "" || blocked[qKey] {
				continue
			}
			o.Machine = m
			o.SessionKey = qKey
			if o.PaneID != "" {
				o.PaneID = join(o.PaneID, m)
			}
			if o.ExtID != "" {
				o.ExtID = join(o.ExtID, m)
			}
			if hid := enrich.historyIDs[qKey]; hid != "" && o.SourceType == "history" {
				o.HistoryID = hid
			}
			if enrich.archivedKeys[qKey] {
				o.Archived = true
			}
			o.SessionRef = canonicalSessionRef(o.SourceType, o.PaneID, o.ExtID, o.HistoryID)
			o.Title = sessionDisplayTitle(o.Title, o.Cwd, o.Kind)
			optByKey[qKey] = o
		}

		for _, h := range out.resp.Results {
			qKey := qualifyRemoteSessionKey(m, h.Kind, h.Session, h.SessionKey, h.PaneID, h.ExtID)
			if qKey != "" && blocked[qKey] {
				continue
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
			if hid := enrich.historyIDs[qKey]; hid != "" && h.SourceType == "history" {
				h.HistoryID = hid
			}
			if enrich.archivedKeys[qKey] {
				h.Archived = true
			}
			h.SessionRef = canonicalSessionRef(h.SourceType, h.PaneID, h.ExtID, h.HistoryID)
			h.Title = sessionDisplayTitle(h.Title, h.Cwd, h.Kind)
			addHit(h)
		}
	}

	// Add Hub local & fallback cached hits.
	for _, h := range localResp.Results {
		if enrich.archivedKeys[h.SessionKey] {
			h.Archived = true
		}
		if hid := enrich.historyIDs[h.SessionKey]; hid != "" && h.SourceType == "history" {
			h.HistoryID = hid
			h.SessionRef = canonicalSessionRef(h.SourceType, h.PaneID, h.ExtID, h.HistoryID)
		}
		addHit(h)
	}

	// Build sorted session dropdown list (capped at 200).
	sessions := make([]sessionSearchOption, 0, len(optByKey))
	for _, o := range optByKey {
		sessions = append(sessions, o)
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

	// Merge-sort all hits deterministically by (Score DESC, At DESC, DocID DESC).
	sort.Slice(mergedHits, func(i, j int) bool {
		if mergedHits[i].Score != mergedHits[j].Score {
			return mergedHits[i].Score > mergedHits[j].Score
		}
		if mergedHits[i].At != mergedHits[j].At {
			return mergedHits[i].At > mergedHits[j].At
		}
		return mergedHits[i].DocID > mergedHits[j].DocID
	})

	var pageHits []sessionSearchHit
	hasMore := false
	nextCursor := ""
	if q != "" && offset < len(mergedHits) {
		end := min(len(mergedHits), offset+limit)
		pageHits = mergedHits[offset:end]
		if len(mergedHits) > end || totalHits > offset+len(pageHits) {
			hasMore = true
			nextCursor = encodeSearchCursor(offset + len(pageHits))
		}
	}
	if pageHits == nil {
		pageHits = []sessionSearchHit{}
	}

	cachedMachines := s.cachedMachinesMap(ctx, s.sup.db, blocked)
	cov := s.sessionSearchCoverageInfo(totalIndexed, totalMatchedSessions, cachedMachines)
	cov.Indexing = anyIndexing
	if len(timedOutNames) > 0 {
		cov.TimedOutMachines = len(timedOutNames)
		cov.TimedOutMachineNames = timedOutNames
	}
	if len(failedNames) > 0 {
		cov.FailedMachines = len(failedNames)
		cov.FailedMachineNames = failedNames
	}

	resp.Results = pageHits
	resp.Sessions = sessions
	resp.Total = totalHits
	resp.TotalCapped = totalCapped
	resp.HasMore = hasMore
	resp.NextCursor = nextCursor
	resp.Coverage = cov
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
