package duomu

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

// WorkerSearchHit points to an open pane or a remembered transcript. Only
// snippets for this query go over the wire.
type WorkerSearchHit struct {
	Name      string    `json:"name"`
	Title     string    `json:"title"`
	Snippet   string    `json:"snippet"`
	At        time.Time `json:"at"`
	PaneID    string    `json:"pane_id,omitempty"`
	Session   string    `json:"session,omitempty"`
	HistoryID string    `json:"history_id,omitempty"`
	Archived  bool      `json:"archived,omitempty"`
}

type workerSessionKey struct{ machine, kind, session string }

type workerLifecycleMatch struct {
	id       string
	title    string
	ended    time.Time
	archived bool
}

func (w *Worker) searchableTask() bool {
	return w.Conv == "" && (w.Thread == mainThread || w.Thread == "")
}

func (s *Server) lookupWorkerLifecycle(keys []string) map[string]workerLifecycleMatch {
	curSup := s.currentSuper()
	out := map[string]workerLifecycleMatch{}
	if s == nil || curSup == nil || s.currentSuper().db == nil || len(keys) == 0 {
		return out
	}
	const batchSize = 200
	for start := 0; start < len(keys); start += batchSize {
		end := min(len(keys), start+batchSize)
		batch := keys[start:end]
		marks := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		args := make([]any, len(batch))
		for i, k := range batch {
			args[i] = k
		}
		rows, err := curSup.db.Query(
			`SELECT key, id, title, stopped, archived, native FROM session_lifecycle WHERE (stopped > 0 OR archived > 0 OR native > 0) AND key IN (`+marks+`)`,
			args...,
		)
		if err != nil {
			continue
		}
		for rows.Next() {
			var key, id, title string
			var stopped, archived, native int64
			if rows.Scan(&key, &id, &title, &stopped, &archived, &native) != nil {
				continue
			}
			out[key] = workerLifecycleMatch{
				id:       id,
				title:    title,
				ended:    lifecycleTime(max(stopped, archived, native)),
				archived: archived > 0 || native > 0,
			}
		}
		rows.Close()
	}
	return out
}

type workerSearchMode int

const (
	workerSearchQuery      workerSearchMode = iota // explicit query or task_q filter
	workerSearchBrowse                             // browse=1: active + archived ordered uniformly by time
	workerSearchLegacyOnly                         // legacy q=""&workers=1 without browse=1: ended tasks only
)

func workerSearchTime(w Worker, endedAt time.Time) time.Time {
	at := w.CreatedAt
	for _, candidate := range []time.Time{w.ReportAt, w.BusySince, w.TurnAt, w.EndedAt, endedAt} {
		if !candidate.IsZero() && candidate.After(at) {
			at = candidate
		}
	}
	return at
}

func workerSearchEffectiveStatus(w Worker) string {
	status := workerDisplayStatus(&w)
	if status == "blocked" && w.quietAsk {
		return "working"
	}
	if status == "blocked" && w.askMuted {
		return "muted-wait"
	}
	if rec := w.recovery(); rec != "" && (status == "idle" || status == "done" || status == "unknown") {
		return rec
	}
	return status
}

func workerSearchMatchesStatus(filter string, w Worker, hasHistoryID bool) bool {
	switch strings.ToLower(strings.TrimSpace(filter)) {
	case "":
		return true
	case "history":
		return hasHistoryID
	case "ended":
		if w.Ended || hasHistoryID {
			return true
		}
		switch workerSearchEffectiveStatus(w) {
		case "done", "gone", "failed":
			return true
		default:
			return false
		}
	case "blocked":
		if w.Ended || hasHistoryID {
			return false
		}
		st := workerSearchEffectiveStatus(w)
		return st == "blocked" || st == "muted-wait"
	case "active":
		if w.Ended || hasHistoryID {
			return false
		}
		switch workerSearchEffectiveStatus(w) {
		case "done", "gone", "failed", "blocked", "muted-wait":
			return false
		default:
			return true
		}
	default:
		return true
	}
}

func (s *Server) searchWorkerTasks(q string, mode workerSearchMode, statusFilter string) []WorkerSearchHit {
	return s.searchWorkerTasksFiltered(q, mode, statusFilter, "", false)
}

func (s *Server) searchWorkerTasksFiltered(q string, mode workerSearchMode, statusFilter, project string, strict bool) []WorkerSearchHit {
	strictProject := ""
	if strict {
		strictProject = normalizeProjectName(project)
		if strictProject == "" {
			return []WorkerSearchHit{}
		}
	}
	sup := s.currentSuper()
	sup.mu.Lock()
	var projResolver searchProjectResolver
	if strictProject != "" {
		projResolver = sup.snapshotSearchProjectResolverLocked()
	}
	var candidates []Worker
	for _, worker := range sup.st.Workers {
		if !worker.searchableTask() {
			continue
		}
		if strictProject != "" && !strings.EqualFold(projResolver.forWorker(worker), strictProject) {
			continue
		}
		candidates = append(candidates, *sup.snapshotWorkerLocked(worker))
	}
	sup.mu.Unlock()

	history.Lock()
	s.loadHistory()
	ended := append([]*Ended(nil), history.list...)
	history.Unlock()
	bySession := make(map[workerSessionKey]*Ended, len(ended))
	for _, h := range s.withoutArchived(ended) {
		if h.Session != "" && !h.isRouter() {
			bySession[workerSessionKey{h.Machine, kinds[h.Kind], h.Session}] = h
		}
	}

	// Supplement history.list (capped at 40) with session_lifecycle so older
	// ended/archived workers remain searchable in main-chat quick search.
	var missingKeys []string
	seenMissing := map[string]bool{}
	for _, w := range candidates {
		if !w.Ended || w.Session == "" {
			continue
		}
		if bySession[workerSessionKey{w.Machine, kinds[w.Kind], w.Session}] != nil {
			continue
		}
		ek := externalKinds[kinds[w.Kind]]
		if ek == "" {
			ek = externalKinds[w.Kind]
		}
		if ek == "" {
			continue
		}
		k := sessionKey(w.Machine, ek, w.Session)
		if !seenMissing[k] {
			seenMissing[k] = true
			missingKeys = append(missingKeys, k)
		}
	}
	byLifecycle := s.lookupWorkerLifecycle(missingKeys)

	var terms [][]rune
	for _, term := range strings.Fields(q) {
		terms = append(terms, toLowerRunes(term))
	}
	hits := make([]WorkerSearchHit, 0)
	for _, w := range candidates {
		if mode == workerSearchLegacyOnly && !w.Ended {
			continue
		}
		hit := WorkerSearchHit{Name: w.Name, Title: w.Name, Session: w.Session}
		var endedAt time.Time
		switch {
		case w.Ended:
			if h := bySession[workerSessionKey{w.Machine, kinds[w.Kind], w.Session}]; h != nil && !h.Ended.Before(w.CreatedAt) {
				hit.Title, hit.HistoryID = cmp.Or(h.Title, w.Name), h.ID
				endedAt = h.Ended
			} else {
				ek := externalKinds[kinds[w.Kind]]
				if ek == "" {
					ek = externalKinds[w.Kind]
				}
				lc, ok := byLifecycle[sessionKey(w.Machine, ek, w.Session)]
				if !ok || lc.id == "" || (!lc.ended.IsZero() && lc.ended.Before(w.CreatedAt)) {
					continue
				}
				hit.Title, hit.HistoryID, hit.Archived = cmp.Or(lc.title, w.Name), lc.id, lc.archived
				endedAt = lc.ended
			}
		case w.PaneID != "":
			hit.Title, hit.PaneID = cmp.Or(workerSearchTitle(w), w.Name), w.PaneID
		default:
			continue
		}
		if !workerSearchMatchesStatus(statusFilter, w, hit.HistoryID != "") {
			continue
		}
		hit.At = workerSearchTime(w, endedAt)
		if snippet, matched := workerSearchSnippet(hit.Title, w.Name, w.Task, terms); matched {
			hit.Snippet = snippet
			hits = append(hits, hit)
		}
	}
	slices.SortFunc(hits, func(a, b WorkerSearchHit) int {
		aZero, bZero := a.At.IsZero(), b.At.IsZero()
		if aZero != bZero {
			if aZero {
				return 1
			}
			return -1
		}
		if order := b.At.Compare(a.At); order != 0 {
			return order
		}
		if order := cmp.Compare(a.Name, b.Name); order != 0 {
			return order
		}
		if order := cmp.Compare(a.HistoryID, b.HistoryID); order != 0 {
			return order
		}
		return cmp.Compare(a.PaneID, b.PaneID)
	})
	return hits[:min(len(hits), maxSearchLimit)]
}

func workerSearchSnippet(title, name, task string, terms [][]rune) (string, bool) {
	brief := oneLine(task)
	if title != name && brief != "" {
		brief = name + " · " + brief
	}
	if brief == "" {
		brief = name
	}
	if len(terms) == 0 {
		return clip(brief, searchSnippetRunes), true
	}
	if snippet, ok := matchTermsSnippet(brief, terms); ok {
		return snippet, true
	}
	if _, ok := matchTermsSnippet(title+" "+brief, terms); !ok {
		return "", false
	}

	// The title is already displayed. Locate the snippet using terms that
	// also appear in the brief, so a title match cannot mask a late task match.
	var briefTerms [][]rune
	lower := toLowerRunes(brief)
	for _, term := range terms {
		if runesIndexFold(lower, term) >= 0 {
			briefTerms = append(briefTerms, term)
		}
	}
	if len(briefTerms) > 0 {
		return matchTermsSnippet(brief, briefTerms)
	}
	return clip(brief, searchSnippetRunes), true
}

// Reuse titles seen by the pane list without asking all machines to refresh
// for every keystroke.
func workerSearchTitle(w Worker) string {
	session := cachedPaneSession(w.PaneID)
	if w.Session == "" || session.Session == "" || w.Session == session.Session {
		return session.Title
	}
	return ""
}
