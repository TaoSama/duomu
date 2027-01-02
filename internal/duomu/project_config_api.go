package duomu

import (
	"cmp"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type projectScopeItemView struct {
	Key       string                     `json:"key"`
	Kind      string                     `json:"kind"`
	Name      string                     `json:"name"`
	Project   string                     `json:"project,omitempty"`
	Cwd       string                     `json:"cwd,omitempty"`
	Closed    bool                       `json:"closed,omitempty"`
	Config    *ProjectScopeConfig        `json:"config"`
	Effective ResolvedProjectScopeConfig `json:"effective"`
	Note      *ProjectNoteStatus         `json:"note,omitempty"`
}

func (s *Server) discoverProjectNames() map[string]string {
	// lowercase name -> {display name, cwd}
	out := map[string]string{}
	cwdByProj := map[string]string{}
	add := func(name, cwd string) {
		name = normalizeProjectName(name)
		if name == "" {
			return
		}
		low := strings.ToLower(name)
		if _, ok := out[low]; !ok {
			out[low] = name
		}
		if cwd != "" && cwdByProj[low] == "" {
			cwdByProj[low] = cwd
		}
	}
	sp := s.currentSuper()
	sp.mu.Lock()
	for _, c := range sp.projectScopes {
		if c == nil {
			continue
		}
		if c.Kind == "project" {
			add(c.Name, c.Cwd)
		} else if c.Project != "" {
			add(c.Project, "")
		}
	}
	if sp.st != nil {
		for _, w := range sp.st.Workers {
			if w == nil || w.Cwd == "" {
				continue
			}
			if p := projectNameFromCwd(w.Cwd); p != "" {
				add(p, s.tilde(w.Cwd))
			}
		}
		for _, e := range sp.st.Entries {
			if e == nil || e.Removed || e.Cwd == "" {
				continue
			}
			if p := projectNameFromCwd(e.Cwd); p != "" {
				add(p, s.tilde(e.Cwd))
			}
		}
	}
	sp.mu.Unlock()

	// Include existing memory/notes/*.md project notes.
	if entries, err := os.ReadDir(filepath.Join(sp.memDir(), "notes")); err == nil {
		for _, de := range entries {
			if de.IsDir() || !strings.HasSuffix(de.Name(), ".md") {
				continue
			}
			slug := normalizeProjectName(strings.TrimSuffix(de.Name(), ".md"))
			if slug != "" {
				add(slug, "")
			}
		}
	}

	// Include live/ended session cwds when available.
	for _, dir := range s.endedProjectDirsOn("") {
		if p := projectNameFromCwd(dir); p != "" {
			add(p, s.tilde(dir))
		}
	}

	// Pack display name and cwd together using NUL separator for caller.
	packed := make(map[string]string, len(out))
	for low, display := range out {
		packed[low] = display + "\x00" + cwdByProj[low]
	}
	return packed
}

func (s *Server) superProjectScopes(w http.ResponseWriter, r *http.Request) {
	sp := s.currentSuper()
	discovered := s.discoverProjectNames()

	sp.mu.Lock()
	// Collect known topics from snapshot topics + saved topic configs.
	topicMap := map[string]struct {
		name   string
		closed bool
	}{}
	for _, tv := range sp.topicViewsLocked(nil) {
		low := strings.ToLower(tv.Name)
		topicMap[low] = struct {
			name   string
			closed bool
		}{name: tv.Name, closed: tv.State == topicDone}
	}
	for _, c := range sp.projectScopes {
		if c == nil || c.Kind != "topic" {
			continue
		}
		low := strings.ToLower(c.Name)
		if _, ok := topicMap[low]; !ok {
			topicMap[low] = struct {
				name   string
				closed bool
			}{name: c.Name}
		}
	}

	projects := make([]projectScopeItemView, 0, len(discovered))
	for low, val := range discovered {
		name, cwd, _ := strings.Cut(val, "\x00")
		key := "project:" + low
		cfg := cloneProjectScopeConfig(sp.projectScopes[key])
		eff := sp.resolveProjectScopeConfigLocked(key, name)
		if eff.Cwd == "" && cwd != "" {
			eff.Cwd = cwd
		}
		projects = append(projects, projectScopeItemView{
			Key:       key,
			Kind:      "project",
			Name:      name,
			Project:   name,
			Cwd:       cmp.Or(eff.Cwd, cwd),
			Config:    cfg,
			Effective: eff,
		})
	}

	topics := make([]projectScopeItemView, 0, len(topicMap))
	for low, info := range topicMap {
		key := "topic:" + low
		cfg := cloneProjectScopeConfig(sp.projectScopes[key])
		eff := sp.resolveProjectScopeConfigLocked(key, "")
		topics = append(topics, projectScopeItemView{
			Key:       key,
			Kind:      "topic",
			Name:      info.name,
			Project:   eff.Project,
			Cwd:       eff.Cwd,
			Closed:    info.closed,
			Config:    cfg,
			Effective: eff,
		})
	}
	sp.mu.Unlock()

	// Fill note statuses outside sp.mu (filesystem I/O).
	for i := range projects {
		ns := sp.projectNoteStatus(projects[i].Name)
		projects[i].Note = &ns
	}
	slices.SortFunc(projects, func(a, b projectScopeItemView) int {
		return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	slices.SortFunc(topics, func(a, b projectScopeItemView) int {
		if a.Closed != b.Closed {
			if !a.Closed {
				return -1
			}
			return 1
		}
		return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})

	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"max_instructions_bytes":   maxProjectInstructionsBytes,
		"direct_note_max_bytes":    directNoteMaxBytes,
		"auto_recall_budget_bytes": autoRecallBudgetBytes,
		"projects":                 projects,
		"topics":                   topics,
		"last_auto_recall":         sp.LastAutoRecallMeta(),
	})
}

func (s *Server) superSaveProjectScope(w http.ResponseWriter, r *http.Request) {
	curSup := s.currentSuper()
	var body struct {
		Key                string `json:"key"`
		Kind               string `json:"kind"`
		Name               string `json:"name"`
		Project            string `json:"project"`
		Cwd                string `json:"cwd"`
		Instructions       string `json:"instructions"`
		StrictProjectScope *bool  `json:"strict_project_scope"`
	}
	if !decode(w, r, &body) {
		return
	}
	saved, err := curSup.SetProjectScopeConfig(ProjectScopeConfig{
		Key:                body.Key,
		Kind:               body.Kind,
		Name:               body.Name,
		Project:            body.Project,
		Cwd:                body.Cwd,
		Instructions:       body.Instructions,
		StrictProjectScope: body.StrictProjectScope,
	})
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, errInvalidScopeKey) || errors.Is(err, errInstructionsTooLong) || errors.Is(err, errInvalidScopeCwd) {
			status = http.StatusBadRequest
		}
		writeJSON(w, status, map[string]any{"error": err.Error()})
		return
	}
	eff := curSup.ResolveProjectScopeConfig(saved.Key, saved.Project)
	resp := map[string]any{
		"ok":        true,
		"config":    saved,
		"effective": eff,
	}
	if saved.Kind == "project" {
		resp["note"] = curSup.projectNoteStatus(saved.Name)
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) superDeleteProjectScope(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Key  string `json:"key"`
		Kind string `json:"kind"`
		Name string `json:"name"`
	}
	if !decode(w, r, &body) {
		return
	}
	key := strings.TrimSpace(body.Key)
	if key == "" {
		key = projectScopeKeyFor(body.Kind, body.Name)
	}
	deleted, err := s.currentSuper().DeleteProjectScopeConfig(key)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, errInvalidScopeKey) {
			status = http.StatusBadRequest
		}
		writeJSON(w, status, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": deleted})
}

func (s *Server) superProjectScopeNote(w http.ResponseWriter, r *http.Request) {
	project := normalizeProjectName(r.URL.Query().Get("project"))
	if project == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": errInvalidProjectNoteName.Error()})
		return
	}
	text, status, err := s.currentSuper().readProjectNote(project)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		httpStatus := http.StatusInternalServerError
		if errors.Is(err, errInvalidProjectNoteName) {
			httpStatus = http.StatusBadRequest
		}
		writeJSON(w, httpStatus, map[string]any{"error": err.Error()})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"note": status,
		"text": text,
	})
}

func (s *Server) superSaveProjectScopeNote(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Project string `json:"project"`
		Text    string `json:"text"`
	}
	if !decode(w, r, &body) {
		return
	}
	status, err := s.currentSuper().writeProjectNote(body.Project, body.Text)
	if err != nil {
		httpStatus := http.StatusInternalServerError
		if errors.Is(err, errInvalidProjectNoteName) || errors.Is(err, errUnsafeNoteTarget) {
			httpStatus = http.StatusBadRequest
		}
		writeJSON(w, httpStatus, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "note": status})
}
