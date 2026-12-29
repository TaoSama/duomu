package duomu

import (
	"database/sql"
	"errors"
	"net/http"
)

// kbCorrectRoutes expose the human-directed corrections. Writes require a
// browser/master identity; reads stay available to any authenticated caller
// behind kbOnly, with private material filtered at the object level.
func (s *Server) kbCorrectRoutes(mux *http.ServeMux) {
	api := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.kbResourceRoute(h, false)) }
	human := func(pattern string, h http.HandlerFunc) {
		mux.Handle(pattern, s.kbResourceRoute(func(w http.ResponseWriter, r *http.Request) {
			if !s.kbHumanAction(w, r) {
				return
			}
			h(w, r)
		}, false))
	}

	human("POST /api/kb/links/exclude", s.kbExcludeLink)
	human("POST /api/kb/links/reallow", s.kbReallowLink)
	human("GET /api/kb/trash", s.kbTrashList)
	human("POST /api/kb/trash/restore", s.kbTrashRestore)
	human("POST /api/kb/projects/parent", s.kbSetParent)
	api("GET /api/kb/tree", s.kbTree)
	human("POST /api/kb/merge", s.kbMerge)
	human("POST /api/kb/merges/unmerge", s.kbUnmerge)
	human("POST /api/kb/sources/forget", s.kbForgetSource)
	human("POST /api/kb/entries/private", s.kbSetPrivate)
	human("POST /api/kb/entries/promote", s.kbPromote)
}

func (s *Server) kbCorrect() *kbCorrect {
	e := s.kbResourceEngine()
	return &kbCorrect{db: e.db, engine: e}
}

func (s *Server) kbExcludeLink(w http.ResponseWriter, r *http.Request) {
	var b struct {
		FromID   string `json:"from_id"`
		ToID     string `json:"to_id"`
		Relation string `json:"relation"`
		Evidence string `json:"evidence"`
	}
	if !decode(w, r, &b) {
		return
	}
	if err := s.kbCorrect().excludeLink(b.FromID, b.ToID, b.Relation, kbWriterUser, b.Evidence); err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) kbReallowLink(w http.ResponseWriter, r *http.Request) {
	var b struct {
		FromID   string `json:"from_id"`
		ToID     string `json:"to_id"`
		Relation string `json:"relation"`
	}
	if !decode(w, r, &b) {
		return
	}
	if err := s.kbCorrect().reallowLink(b.FromID, b.ToID, b.Relation); err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) kbTrashList(w http.ResponseWriter, _ *http.Request) {
	items, err := s.kbCorrect().trash()
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": items})
}

func (s *Server) kbTrashRestore(w http.ResponseWriter, r *http.Request) {
	var b struct {
		ObjectID string `json:"object_id"`
	}
	if !decode(w, r, &b) {
		return
	}
	if err := s.kbCorrect().restore(b.ObjectID); err != nil {
		if errors.Is(err, errKBMergedRestore) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "没有这个档案"})
			return
		}
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) kbSetParent(w http.ResponseWriter, r *http.Request) {
	var b struct {
		ObjectID string `json:"object_id"`
		ParentID string `json:"parent_id"`
	}
	if !decode(w, r, &b) {
		return
	}
	if err := s.kbCorrect().setParent(b.ObjectID, b.ParentID); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) kbTree(w http.ResponseWriter, _ *http.Request) {
	adjacency, nodes, err := s.kbCorrect().treeSnapshot()
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tree": adjacency, "nodes": nodes})
}

func (s *Server) kbMerge(w http.ResponseWriter, r *http.Request) {
	var b struct {
		PrimaryID string `json:"primary_id"`
		MergedID  string `json:"merged_id"`
		Kind      string `json:"kind"`
	}
	if !decode(w, r, &b) {
		return
	}
	mergeID, err := s.kbResourceEngine().mergeObjects(b.PrimaryID, b.MergedID, b.Kind)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"merge_id": mergeID})
}

func (s *Server) kbUnmerge(w http.ResponseWriter, r *http.Request) {
	var b struct {
		MergeID string `json:"merge_id"`
	}
	if !decode(w, r, &b) {
		return
	}
	if err := s.kbResourceEngine().unmerge(b.MergeID); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) kbForgetSource(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Source string `json:"source"`
	}
	if !decode(w, r, &b) {
		return
	}
	report, err := s.kbResourceEngine().forgetSource(b.Source)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": report})
}

func (s *Server) kbSetPrivate(w http.ResponseWriter, r *http.Request) {
	var b struct {
		ObjectID string `json:"object_id"`
		Private  bool   `json:"private"`
	}
	if !decode(w, r, &b) {
		return
	}
	if err := s.kbCorrect().setPrivate(b.ObjectID, b.Private); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// kbPromote turns a raw chat/doc object into a human-curated derived object,
// opening the production path from real ingestion to the public index.
func (s *Server) kbPromote(w http.ResponseWriter, r *http.Request) {
	var b kbPromoteInput
	if !decode(w, r, &b) {
		return
	}
	derived, err := s.kbCorrect().promoteObject(b.ObjectID, b.Kind, b.Title)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "entry": derived})
}
