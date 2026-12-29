package duomu

import (
	"database/sql"
	"errors"
	"net/http"
	"os"
	"strings"
)

// kbBrowserRoutes registers the browser-facing archive routes added for the
// knowledge-base UI redo. Every route stays behind kbOnly, so while the
// knowledge base is off, starting or in error state they answer 409 like the
// rest of the resource surface.
func (s *Server) kbBrowserRoutes(mux *http.ServeMux) {
	api := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.kbResourceRoute(h, false)) }
	human := func(pattern string, h http.HandlerFunc) {
		mux.Handle(pattern, s.kbResourceRoute(func(w http.ResponseWriter, r *http.Request) {
			if !s.kbHumanAction(w, r) {
				return
			}
			h(w, r)
		}, false))
	}

	human("POST /api/kb/trash", s.kbMoveToTrash)
	api("GET /api/kb/search", s.kbBrowserSearch)
	api("GET /api/kb/map", s.kbMap)
	api("GET /api/kb/entries/{id}/summary", s.kbEntrySummary)
	api("GET /api/kb/entries/{id}/timeline", s.kbEntryTimeline)
	api("GET /api/kb/entries/{id}/sources", s.kbGeneratedSources)
	api("GET /api/kb/entries/{id}/material", s.kbArchivedMaterial)
	human("POST /api/kb/entries/{id}/sources/recover", s.kbRecoverSources)
}

// kbMoveToTrash soft-deletes one archive object. The row and every materialized
// artifact stay recoverable through POST /api/kb/trash/restore.
func (s *Server) kbMoveToTrash(w http.ResponseWriter, r *http.Request) {
	var b struct {
		ObjectID string `json:"object_id"`
	}
	if !decode(w, r, &b) {
		return
	}
	if strings.TrimSpace(b.ObjectID) == "" {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "object_id 不能为空"})
		return
	}
	if err := s.kbCorrect().moveToTrash(b.ObjectID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "没有这个档案"})
			return
		}
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// kbBrowserSearch serves the archive search box. scope=public restricts hits
// to the sanitized public index exactly like an external caller, while the
// default scope searches the internal index so private raw material stays
// reachable from the authenticated browser.
func (s *Server) kbBrowserSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	external := r.URL.Query().Get("scope") == "public"
	hits, err := s.kbResourceEngine().kbSearch(r.Context(), q, kind, kbSearchDefaultLimit, external)
	if err != nil {
		fail(w, err)
		return
	}
	targets := make([]kbPortraitTarget, len(hits))
	for i, hit := range hits {
		targets[i] = kbPortraitTarget{hit.ID, hit.Kind}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"query":     q,
		"results":   hits,
		"portraits": s.kbPortraits(r.Context(), targets),
		"scope":     map[bool]string{true: "public", false: "all"}[external],
	})
}

// kbEntrySummary returns the model-generated summary materialized next to the
// object's source files. A missing summary is a normal empty response rather
// than a 404: freshly ingested objects may not have been processed yet.
func (s *Server) kbEntrySummary(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	store := &kbObjectStore{db: s.kbResourceEngine().db}
	obj, err := store.getVisible(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	summary, err := s.kbReadSummary(obj)
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"object_id": id, "summary": summary})
}

func (s *Server) kbReadSummary(obj *kbObject) (string, error) {
	eng := s.kbResourceEngine()
	store := eng.store
	if obj.Kind == kbKindDoc {
		summary, _, err := eng.ingest.renderItemSummary(eng.db, obj)
		if !errors.Is(err, sql.ErrNoRows) {
			return summary, err
		}
	}
	if obj.Kind == kbKindTopic {
		summary, _, err := kbTopicSummary(eng.db, obj, eng.clock().Unix())
		return summary, err
	}
	if obj.Kind == kbKindProject || obj.Kind == kbKindPerson {
		safe, err := kbDerivedVisible(eng.db, obj.ID)
		if err != nil {
			return "", err
		}
		if !safe {
			if obj.Kind == kbKindPerson {
				return eng.ingest.kbPersonSummary(obj.ID)
			}
			return kbVisibleProjectSummary(eng.db, obj.ID)
		}
		if b, err := store.readText(summaryPathFor(obj)); err == nil && strings.TrimSpace(string(b)) != "" {
			return string(b), nil
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	generated, err := s.kbGeneratedSummary(obj.ID)
	if err != nil || generated != "" || obj.OutputHash == kbSummaryInvalidated {
		return generated, err
	}
	b, err := store.readText(summaryPathFor(obj))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return string(b), err
}

// kbProjectLogView is one chronological update on a project's timeline.
type kbProjectLogView struct {
	LogID      int64  `json:"log_id"`
	CreatedAt  int64  `json:"created_at"`
	SourceID   string `json:"source_id,omitempty"`
	SourceName string `json:"source_name,omitempty"`
	SourceKind string `json:"source_kind,omitempty"`
	SourceExt  string `json:"source_ext,omitempty"`
	EntryText  string `json:"entry_text"`
}

// kbEntryTimeline returns the chronological progress log for a project archive,
// newest entries first.
func (s *Server) kbEntryTimeline(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	db := s.kbResourceEngine().db
	obj, err := (&kbObjectStore{db: db}).getVisible(id)
	if err != nil || obj.Kind != kbKindProject {
		http.NotFound(w, r)
		return
	}
	rows, err := db.Query(`SELECT l.log_id, l.created_at, l.source_id, l.source_name, l.entry_text,
			COALESCE(o.title,''), COALESCE(o.kind,''), COALESCE(o.path,'')
		FROM kb_project_log l
		LEFT JOIN kb_objects o ON o.object_id = l.source_id
		WHERE l.project_id = ? AND `+kbVisibleProjectLog+`
		ORDER BY l.created_at DESC, l.log_id DESC
		LIMIT 100`, id)
	if err != nil {
		fail(w, err)
		return
	}
	defer rows.Close()
	entries := []kbProjectLogView{}
	var targets []kbPortraitTarget
	for rows.Next() {
		var row kbProjectLogView
		var objTitle, objKind, objPath string
		if err := rows.Scan(&row.LogID, &row.CreatedAt, &row.SourceID, &row.SourceName, &row.EntryText,
			&objTitle, &objKind, &objPath); err != nil {
			fail(w, err)
			return
		}
		if strings.TrimSpace(row.SourceName) == "" {
			row.SourceName = objTitle
		}
		row.SourceKind = objKind
		row.SourceExt = strings.TrimPrefix(kbInferSourceFromPath(objPath), "ext:")
		entries = append(entries, row)
		targets = append(targets, kbPortraitTarget{row.SourceID, row.SourceKind})
	}
	if err := rows.Err(); err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"object_id": id, "entries": entries, "portraits": s.kbPortraits(r.Context(), targets)})
}

// Source labels and material are only served inside the existing authenticated
// archive surface. No connector is called to resolve a link.
func (s *Server) kbGeneratedSources(w http.ResponseWriter, r *http.Request) {
	db := s.kbResourceEngine().db
	obj, err := (&kbObjectStore{db: db}).getVisible(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	rows, err := db.Query(`SELECT o.object_id, o.title, o.kind,
		CASE WHEN l.holder='pipeline' THEN l.evidence ELSE '' END
		FROM kb_links l
		JOIN kb_objects o ON o.object_id=l.to_id
		WHERE l.from_id=? AND l.relation=? AND l.state=?
			AND o.kind IN ('chat','doc') AND `+kbVisibleObjectSQL+` AND `+kbUnblockedLink+`
		ORDER BY o.updated_at DESC, o.object_id LIMIT ?`,
		obj.ID, kbDerivedLinkRelation, kbLinkActive, kbSearchDefaultLimit)
	if err != nil {
		fail(w, err)
		return
	}
	defer rows.Close()
	type source struct {
		ID       string `json:"id"`
		Title    string `json:"title"`
		Kind     string `json:"kind"`
		Evidence string `json:"evidence,omitempty"`
	}
	sources := []source{}
	var targets []kbPortraitTarget
	for rows.Next() {
		var entry source
		if err := rows.Scan(&entry.ID, &entry.Title, &entry.Kind, &entry.Evidence); err != nil {
			fail(w, err)
			return
		}
		sources = append(sources, entry)
		targets = append(targets, kbPortraitTarget{entry.ID, entry.Kind})
	}
	if err := rows.Err(); err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"sources": sources, "portraits": s.kbPortraits(r.Context(), targets)})
}

func (s *Server) kbArchivedMaterial(w http.ResponseWriter, r *http.Request) {
	obj, err := (&kbObjectStore{db: s.kbResourceEngine().db}).getVisible(r.PathValue("id"))
	if err != nil || !kbRawKinds[obj.Kind] {
		http.NotFound(w, r)
		return
	}
	material, err := s.kbResourceEngine().ingest.objectBody(obj)
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"material": material})
}

func (s *Server) kbGeneratedSummary(id string) (string, error) {
	return kbGeneratedSummaryWith(s.kbResourceEngine().db, id)
}

func kbGeneratedSummaryWith(q kbQuerier, id string) (string, error) {
	window, args := kbContributionWindow("?", id)
	rows, err := q.Query(window+`SELECT body FROM windowed GROUP BY rn ORDER BY rn`, args...)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var sections []string
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return "", err
		}
		sections = append(sections, body)
	}
	return strings.Join(sections, "\n\n"), rows.Err()
}
