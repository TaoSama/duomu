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
}

type workerSessionKey struct{ machine, kind, session string }

func (w *Worker) searchableTask() bool {
	return w.Conv == "" && (w.Thread == mainThread || w.Thread == "")
}

type workerSearchMode int

const (
	workerSearchQuery      workerSearchMode = iota // explicit query or task_q filter
	workerSearchBrowse                             // browse=1: active + archived with per-group caps
	workerSearchLegacyOnly                         // legacy q=""&workers=1 without browse=1: ended tasks only
)

func (s *Server) searchWorkerTasks(q string, mode workerSearchMode) []WorkerSearchHit {
	s.sup.mu.Lock()
	var candidates []Worker
	for _, worker := range s.sup.st.Workers {
		if worker.searchableTask() {
			candidates = append(candidates, *worker)
		}
	}
	s.sup.mu.Unlock()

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

	var terms [][]rune
	for _, term := range strings.Fields(q) {
		terms = append(terms, toLowerRunes(term))
	}
	useEndedTime := mode == workerSearchBrowse || mode == workerSearchLegacyOnly
	hits := make([]WorkerSearchHit, 0)
	for _, w := range candidates {
		if mode == workerSearchLegacyOnly && !w.Ended {
			continue
		}
		hit := WorkerSearchHit{Name: w.Name, Title: w.Name, At: w.CreatedAt, Session: w.Session}
		switch {
		case w.Ended:
			h := bySession[workerSessionKey{w.Machine, kinds[w.Kind], w.Session}]
			if h == nil || h.Ended.Before(w.CreatedAt) {
				continue
			}
			hit.Title, hit.HistoryID = cmp.Or(h.Title, w.Name), h.ID
			if useEndedTime && !h.Ended.IsZero() {
				hit.At = h.Ended
			}
		case w.PaneID != "":
			hit.Title, hit.PaneID = cmp.Or(workerSearchTitle(w), w.Name), w.PaneID
		default:
			continue
		}
		if snippet, matched := workerSearchSnippet(hit.Title, w.Name, w.Task, terms); matched {
			hit.Snippet = snippet
			hits = append(hits, hit)
		}
	}
	sortByRecency := func(list []WorkerSearchHit) {
		slices.SortFunc(list, func(a, b WorkerSearchHit) int {
			if order := b.At.Compare(a.At); order != 0 {
				return order
			}
			return cmp.Compare(a.Name, b.Name)
		})
	}
	if mode == workerSearchBrowse {
		var live, archived []WorkerSearchHit
		for _, h := range hits {
			if h.HistoryID != "" {
				archived = append(archived, h)
			} else {
				live = append(live, h)
			}
		}
		sortByRecency(live)
		sortByRecency(archived)
		perGroup := maxSearchLimit / 2
		live = live[:min(len(live), perGroup)]
		archived = archived[:min(len(archived), perGroup)]
		return append(live, archived...)
	}
	sortByRecency(hits)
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
