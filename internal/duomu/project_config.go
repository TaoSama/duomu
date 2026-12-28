package duomu

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	projectScopeConfigsKVKey    = "project_scope_configs"
	maxProjectInstructionsBytes = 2048
	directNoteMaxBytes          = 2048
	autoRecallBudgetBytes       = 1536
	maxScopeCwdBytes            = 4096
)

// ProjectScopeConfig stores standing instructions, default working directory,
// and strict isolation settings for one project or topic scope.
type ProjectScopeConfig struct {
	Key                string    `json:"key"`
	Kind               string    `json:"kind"` // "project" | "topic"
	Name               string    `json:"name"`
	Project            string    `json:"project,omitempty"`
	Cwd                string    `json:"cwd,omitempty"`
	Instructions       string    `json:"instructions,omitempty"`
	StrictProjectScope *bool     `json:"strict_project_scope,omitempty"`
	UpdatedAt          time.Time `json:"updated_at,omitzero"`
}

// ResolvedProjectScopeConfig is the effective configuration for a scope after
// applying topic-overrides-project inheritance and fallback.
type ResolvedProjectScopeConfig struct {
	Key                string `json:"key"`
	Kind               string `json:"kind"`
	Name               string `json:"name"`
	Project            string `json:"project,omitempty"`
	Cwd                string `json:"cwd,omitempty"`
	Instructions       string `json:"instructions,omitempty"`
	InstructionsSource string `json:"instructions_source,omitempty"` // "topic" | "project" | ""
	StrictProjectScope bool   `json:"strict_project_scope"`
	StrictSource       string `json:"strict_source,omitempty"` // "topic" | "project" | ""
	HasOwnConfig       bool   `json:"has_own_config"`
}

// ProjectNoteStatus summarizes memory/notes/<project>.md for UI display and
// direct-injection eligibility checks.
type ProjectNoteStatus struct {
	Project   string    `json:"project"`
	Path      string    `json:"path"`
	Exists    bool      `json:"exists"`
	SizeBytes int64     `json:"size_bytes"`
	Mode      string    `json:"mode"` // "missing" | "direct" | "direct_truncated" | "fts_only"
	Preview   string    `json:"preview,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitzero"`
}

var (
	errInvalidScopeKey        = errors.New("invalid project or topic scope")
	errInstructionsTooLong    = fmt.Errorf("standing instructions exceed %d bytes", maxProjectInstructionsBytes)
	errInvalidScopeCwd        = errors.New("invalid working directory")
	errInvalidProjectNoteName = errors.New("invalid project name")
	projectNoteSlugRe         = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

func cloneProjectScopeConfig(c *ProjectScopeConfig) *ProjectScopeConfig {
	if c == nil {
		return nil
	}
	cp := *c
	if c.StrictProjectScope != nil {
		v := *c.StrictProjectScope
		cp.StrictProjectScope = &v
	}
	return &cp
}

func cleanScopeName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 160 || strings.IndexFunc(s, unicode.IsControl) >= 0 {
		return ""
	}
	return s
}

func normalizeProjectName(raw string) string {
	s := cleanScopeName(raw)
	if s == "" || s == "." || s == ".." || strings.ContainsAny(s, `/\`) {
		return ""
	}
	return s
}

func parseProjectScopeKey(rawKey, rawKind, rawName string) (key, kind, name string, ok bool) {
	k := strings.TrimSpace(rawKey)
	if k != "" {
		if rest, cut := strings.CutPrefix(k, "project:"); cut {
			name = normalizeProjectName(rest)
			if name == "" {
				return "", "", "", false
			}
			return "project:" + strings.ToLower(name), "project", name, true
		}
		if rest, cut := strings.CutPrefix(k, "topic:"); cut {
			name = cleanTopic(rest)
			if name == "" {
				return "", "", "", false
			}
			return "topic:" + strings.ToLower(name), "topic", name, true
		}
	}
	switch strings.ToLower(strings.TrimSpace(rawKind)) {
	case "project":
		name = normalizeProjectName(rawName)
		if name == "" {
			return "", "", "", false
		}
		return "project:" + strings.ToLower(name), "project", name, true
	case "topic":
		name = cleanTopic(rawName)
		if name == "" {
			return "", "", "", false
		}
		return "topic:" + strings.ToLower(name), "topic", name, true
	default:
		return "", "", "", false
	}
}

func projectScopeKeyFor(kind, name string) string {
	key, _, _, ok := parseProjectScopeKey("", kind, name)
	if !ok {
		return ""
	}
	return key
}

func cleanScopeCwd(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if len(s) > maxScopeCwdBytes || strings.IndexFunc(s, unicode.IsControl) >= 0 {
		return "", errInvalidScopeCwd
	}
	return s, nil
}

func projectNameFromCwd(cwd string) string {
	s := strings.TrimSpace(cwd)
	if s == "" || s == "~" || s == "/" || s == "." {
		return ""
	}
	s = strings.ReplaceAll(s, "\\", "/")
	s = strings.TrimRight(s, "/")
	if s == "" || s == "~" {
		return ""
	}
	base := path.Base(s)
	if base == "" || base == "." || base == "/" || base == "~" {
		return ""
	}
	return normalizeProjectName(base)
}

func projectNoteRelPath(project string) (string, bool) {
	slug := normalizeProjectName(project)
	if slug == "" || !projectNoteSlugRe.MatchString(slug) {
		return "", false
	}
	return "notes/" + slug + ".md", true
}

func projectFromMemoryRoutePath(routePath string) string {
	p := filepath.ToSlash(strings.TrimSpace(routePath))
	p = strings.TrimPrefix(p, "memory/")
	rest, ok := strings.CutPrefix(p, "notes/")
	if !ok || strings.Contains(rest, "/") || !strings.HasSuffix(rest, ".md") {
		return ""
	}
	return normalizeProjectName(strings.TrimSuffix(rest, ".md"))
}

// ---------------------------------------------------------------- persistence

func (sp *Super) loadProjectScopeConfigs() error {
	if sp == nil {
		return nil
	}
	loaded := map[string]*ProjectScopeConfig{}
	if sp.db != nil {
		var raw string
		err := sp.db.QueryRow(`SELECT v FROM kv WHERE k=?`, projectScopeConfigsKVKey).Scan(&raw)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if strings.TrimSpace(raw) != "" {
			var list []*ProjectScopeConfig
			if err := json.Unmarshal([]byte(raw), &list); err != nil {
				// Accept map format as well for forward/backward flexibility.
				var asMap map[string]*ProjectScopeConfig
				if err2 := json.Unmarshal([]byte(raw), &asMap); err2 != nil {
					return err
				}
				for _, c := range asMap {
					list = append(list, c)
				}
			}
			for _, c := range list {
				if c == nil {
					continue
				}
				key, kind, name, ok := parseProjectScopeKey(c.Key, c.Kind, c.Name)
				if !ok {
					continue
				}
				cp := cloneProjectScopeConfig(c)
				cp.Key, cp.Kind, cp.Name = key, kind, name
				if cp.Kind == "project" {
					cp.Project = name
				} else {
					cp.Project = normalizeProjectName(cp.Project)
				}
				loaded[key] = cp
			}
		}
	}
	sp.mu.Lock()
	sp.projectScopes = loaded
	sp.mu.Unlock()
	return nil
}

func (sp *Super) saveProjectScopeConfigsLocked() error {
	if sp == nil || sp.db == nil {
		return nil
	}
	list := make([]*ProjectScopeConfig, 0, len(sp.projectScopes))
	for _, c := range sp.projectScopes {
		if c != nil {
			list = append(list, cloneProjectScopeConfig(c))
		}
	}
	slices.SortFunc(list, func(a, b *ProjectScopeConfig) int {
		return cmp.Compare(a.Key, b.Key)
	})
	raw, err := json.Marshal(list)
	if err != nil {
		return err
	}
	_, err = sp.db.Exec(
		`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`,
		projectScopeConfigsKVKey, string(raw),
	)
	return err
}

// ---------------------------------------------------------------- CRUD & resolution

func (sp *Super) GetProjectScopeConfig(key string) (*ProjectScopeConfig, bool) {
	if sp == nil {
		return nil, false
	}
	normKey, _, _, ok := parseProjectScopeKey(key, "", "")
	if !ok {
		return nil, false
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	cfg, exists := sp.projectScopes[normKey]
	if !exists || cfg == nil {
		return nil, false
	}
	return cloneProjectScopeConfig(cfg), true
}

func (sp *Super) ListProjectScopeConfigs() []*ProjectScopeConfig {
	if sp == nil {
		return nil
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	out := make([]*ProjectScopeConfig, 0, len(sp.projectScopes))
	for _, c := range sp.projectScopes {
		if c != nil {
			out = append(out, cloneProjectScopeConfig(c))
		}
	}
	slices.SortFunc(out, func(a, b *ProjectScopeConfig) int {
		if a.Kind != b.Kind {
			if a.Kind == "project" {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Key, b.Key)
	})
	return out
}

func (sp *Super) SetProjectScopeConfig(in ProjectScopeConfig) (*ProjectScopeConfig, error) {
	if sp == nil {
		return nil, errInvalidScopeKey
	}
	key, kind, name, ok := parseProjectScopeKey(in.Key, in.Kind, in.Name)
	if !ok {
		return nil, errInvalidScopeKey
	}
	inst := strings.ReplaceAll(in.Instructions, "\r\n", "\n")
	inst = strings.TrimRight(inst, " \t\n")
	if len(inst) > maxProjectInstructionsBytes {
		return nil, errInstructionsTooLong
	}
	cwd, err := cleanScopeCwd(in.Cwd)
	if err != nil {
		return nil, err
	}
	project := name
	if kind == "topic" {
		project = normalizeProjectName(in.Project)
	}
	cfg := &ProjectScopeConfig{
		Key:          key,
		Kind:         kind,
		Name:         name,
		Project:      project,
		Cwd:          cwd,
		Instructions: inst,
		UpdatedAt:    sp.now(),
	}
	if in.StrictProjectScope != nil {
		v := *in.StrictProjectScope
		cfg.StrictProjectScope = &v
	}

	sp.mu.Lock()
	ensureMap(&sp.projectScopes)
	prev := sp.projectScopes[key]
	sp.projectScopes[key] = cfg
	if err := sp.saveProjectScopeConfigsLocked(); err != nil {
		if prev == nil {
			delete(sp.projectScopes, key)
		} else {
			sp.projectScopes[key] = prev
		}
		sp.mu.Unlock()
		return nil, err
	}
	// Re-sync existing search_docs rows for this topic so strict project search
	// immediately reflects the updated topic->project association.
	if kind == "topic" && sp.db != nil && (prev == nil || !strings.EqualFold(prev.Project, cfg.Project)) {
		_, _ = sp.db.Exec(
			`UPDATE search_docs SET project=? WHERE (kind='entry' AND LOWER(title)=LOWER(?)) OR doc_id=?`,
			cfg.Project, cfg.Name, "topic:"+strings.ToLower(cfg.Name),
		)
		sp.searchHashesInit = false
		sp.searchHashes = map[string]string{}
	}
	sp.notifySubscribersLocked()
	out := cloneProjectScopeConfig(cfg)
	sp.mu.Unlock()
	return out, nil
}

func (sp *Super) DeleteProjectScopeConfig(key string) (bool, error) {
	if sp == nil {
		return false, errInvalidScopeKey
	}
	normKey, kind, _, ok := parseProjectScopeKey(key, "", "")
	if !ok {
		return false, errInvalidScopeKey
	}
	sp.mu.Lock()
	prev, exists := sp.projectScopes[normKey]
	if !exists {
		sp.mu.Unlock()
		return false, nil
	}
	delete(sp.projectScopes, normKey)
	if err := sp.saveProjectScopeConfigsLocked(); err != nil {
		sp.projectScopes[normKey] = prev
		sp.mu.Unlock()
		return false, err
	}
	if kind == "topic" && sp.db != nil {
		fallbackProj := sp.inferTopicProjectLocked(prev.Name)
		_, _ = sp.db.Exec(
			`UPDATE search_docs SET project=? WHERE (kind='entry' AND LOWER(title)=LOWER(?)) OR doc_id=?`,
			fallbackProj, prev.Name, "topic:"+strings.ToLower(prev.Name),
		)
		sp.searchHashesInit = false
		sp.searchHashes = map[string]string{}
	}
	sp.notifySubscribersLocked()
	sp.mu.Unlock()
	return true, nil
}

func (sp *Super) strictProjectsLocked() []string {
	if sp == nil || len(sp.projectScopes) == 0 {
		return nil
	}
	var out []string
	for _, c := range sp.projectScopes {
		if c != nil && c.Kind == "project" && c.StrictProjectScope != nil && *c.StrictProjectScope {
			out = append(out, c.Name)
		}
	}
	slices.Sort(out)
	return out
}

func (sp *Super) inferTopicProjectLocked(topic string) string {
	t := cleanTopic(topic)
	if t == "" || sp == nil {
		return ""
	}
	if tc := sp.projectScopes["topic:"+strings.ToLower(t)]; tc != nil && tc.Project != "" {
		return tc.Project
	}
	if sp.st == nil {
		return ""
	}
	var bestProj string
	var bestAt time.Time
	for _, w := range sp.st.Workers {
		if w == nil || !strings.EqualFold(cleanTopic(w.Topic), t) {
			continue
		}
		if p := projectNameFromCwd(w.Cwd); p != "" {
			if bestProj == "" || w.CreatedAt.After(bestAt) {
				bestProj, bestAt = p, w.CreatedAt
			}
		}
	}
	if bestProj != "" {
		return bestProj
	}
	for i := len(sp.st.Entries) - 1; i >= 0; i-- {
		e := sp.st.Entries[i]
		if e == nil || e.Removed || !strings.EqualFold(cleanTopic(e.Topic), t) {
			continue
		}
		if p := projectNameFromCwd(e.Cwd); p != "" {
			return p
		}
	}
	return ""
}

func (sp *Super) inferWorkerProjectLocked(w *Worker) string {
	if w == nil {
		return ""
	}
	if w.Topic != "" {
		if p := sp.inferTopicProjectLocked(w.Topic); p != "" {
			return p
		}
	}
	return projectNameFromCwd(w.Cwd)
}

func (sp *Super) inferEntryProjectLocked(e *Entry) string {
	if e == nil {
		return ""
	}
	if e.Topic != "" {
		if p := sp.inferTopicProjectLocked(e.Topic); p != "" {
			return p
		}
	}
	return projectNameFromCwd(e.Cwd)
}

// ResolveProjectScopeConfig resolves effective configuration for a scope
// ("project:<name>", "topic:<name>", or a bare topic name) with optional parent
// project hint. Topic settings override project settings; unset topic fields
// fall back to the parent project.
func (sp *Super) ResolveProjectScopeConfig(scope, project string) ResolvedProjectScopeConfig {
	if sp == nil {
		return ResolvedProjectScopeConfig{}
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.resolveProjectScopeConfigLocked(scope, project)
}

func (sp *Super) resolveProjectScopeConfigLocked(scope, project string) ResolvedProjectScopeConfig {
	var kind, name, key string
	if k, knd, nm, ok := parseProjectScopeKey(scope, "", ""); ok {
		key, kind, name = k, knd, nm
	} else if t := cleanTopic(scope); t != "" {
		kind, name = "topic", t
		key = "topic:" + strings.ToLower(t)
	} else if p := normalizeProjectName(project); p != "" {
		kind, name = "project", p
		key = "project:" + strings.ToLower(p)
	} else {
		return ResolvedProjectScopeConfig{}
	}

	res := ResolvedProjectScopeConfig{
		Key:  key,
		Kind: kind,
		Name: name,
	}
	if kind == "project" {
		res.Project = name
		if pc := sp.projectScopes[key]; pc != nil {
			res.HasOwnConfig = true
			res.Cwd = pc.Cwd
			if strings.TrimSpace(pc.Instructions) != "" {
				res.Instructions = pc.Instructions
				res.InstructionsSource = "project"
			}
			if pc.StrictProjectScope != nil {
				res.StrictProjectScope = *pc.StrictProjectScope
				res.StrictSource = "project"
			}
		}
		return res
	}

	// Topic scope: inherit from parent project and let explicit topic fields override.
	tc := sp.projectScopes[key]
	parentProject := normalizeProjectName(project)
	if tc != nil && tc.Project != "" {
		parentProject = tc.Project
	}
	if parentProject == "" {
		parentProject = sp.inferTopicProjectLocked(name)
	}
	res.Project = parentProject
	var pc *ProjectScopeConfig
	if parentProject != "" {
		pc = sp.projectScopes["project:"+strings.ToLower(parentProject)]
	}
	if pc != nil {
		res.Cwd = pc.Cwd
		if strings.TrimSpace(pc.Instructions) != "" {
			res.Instructions = pc.Instructions
			res.InstructionsSource = "project"
		}
		if pc.StrictProjectScope != nil {
			res.StrictProjectScope = *pc.StrictProjectScope
			res.StrictSource = "project"
		}
	}
	if tc != nil {
		res.HasOwnConfig = true
		if tc.Cwd != "" {
			res.Cwd = tc.Cwd
		}
		if strings.TrimSpace(tc.Instructions) != "" {
			res.Instructions = tc.Instructions
			res.InstructionsSource = "topic"
		}
		if tc.StrictProjectScope != nil {
			res.StrictProjectScope = *tc.StrictProjectScope
			res.StrictSource = "topic"
		}
	}
	return res
}

// FormatProjectInstructionsBlock formats the standing instructions and strict
// isolation directives to prepend/inject for a delivery turn. Returns "" when
// no instructions and no strict isolation apply.
func (sp *Super) FormatProjectInstructionsBlock(scope, project string) string {
	res := sp.ResolveProjectScopeConfig(scope, project)
	inst := strings.TrimSpace(res.Instructions)
	if inst == "" && !res.StrictProjectScope {
		return ""
	}
	label := res.Name
	if res.Kind == "topic" && res.Project != "" {
		label = res.Project + " / " + res.Name
	}
	if label == "" {
		label = res.Project
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[项目常驻指令 · %s]\n", label)
	if res.Cwd != "" {
		fmt.Fprintf(&b, "默认目录: %s\n", res.Cwd)
	}
	if res.StrictProjectScope {
		scopeName := cmp.Or(res.Project, res.Name)
		fmt.Fprintf(&b, "严格项目隔离: 仅在项目「%s」范围内检索与引用历史对话、任务、记忆与指令，不得混入其他项目内容。\n", scopeName)
	}
	if inst != "" {
		b.WriteString(inst)
		b.WriteByte('\n')
	}
	return b.String()
}

// ---------------------------------------------------------------- project notes

func (sp *Super) projectNoteStatus(project string) ProjectNoteStatus {
	slug := normalizeProjectName(project)
	rel, ok := projectNoteRelPath(slug)
	status := ProjectNoteStatus{
		Project: slug,
		Path:    rel,
		Mode:    "missing",
	}
	if !ok || sp == nil {
		return status
	}
	root, err := os.OpenRoot(sp.memDir())
	if err != nil {
		return status
	}
	defer root.Close()
	fi, err := root.Lstat(rel)
	if err != nil || !fi.Mode().IsRegular() {
		return status
	}
	status.Exists = true
	status.SizeBytes = fi.Size()
	status.UpdatedAt = fi.ModTime()
	switch {
	case fi.Size() <= 0:
		status.Mode = "missing"
	case fi.Size() <= autoRecallBudgetBytes:
		status.Mode = "direct"
	case fi.Size() <= directNoteMaxBytes:
		status.Mode = "direct_truncated"
	default:
		status.Mode = "fts_only"
	}
	f, err := root.Open(rel)
	if err == nil {
		body, _ := io.ReadAll(io.LimitReader(f, 512))
		_ = f.Close()
		status.Preview = clip(oneLine(strings.ToValidUTF8(string(body), "")), 140)
	}
	return status
}

func (sp *Super) readProjectNote(project string) (string, ProjectNoteStatus, error) {
	status := sp.projectNoteStatus(project)
	if status.Path == "" {
		return "", status, errInvalidProjectNoteName
	}
	if !status.Exists {
		return "", status, fs.ErrNotExist
	}
	root, err := os.OpenRoot(sp.memDir())
	if err != nil {
		return "", status, err
	}
	defer root.Close()
	f, err := root.Open(status.Path)
	if err != nil {
		return "", status, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxGoalBytes))
	if err != nil {
		return "", status, err
	}
	return strings.ToValidUTF8(string(b), ""), status, nil
}

func (sp *Super) writeProjectNote(project, text string) (ProjectNoteStatus, error) {
	rel, ok := projectNoteRelPath(project)
	if !ok || sp == nil {
		return ProjectNoteStatus{}, errInvalidProjectNoteName
	}
	memDir := sp.memDir()
	notesDir := filepath.Join(memDir, "notes")
	if err := os.MkdirAll(notesDir, 0o700); err != nil {
		return ProjectNoteStatus{}, err
	}
	target := filepath.Join(memDir, filepath.FromSlash(rel))
	if strings.TrimSpace(text) == "" {
		text = fmt.Sprintf("# %s\n\n- 关键约定与背景写在这里（≤ 2 KB 可直接注入对话）。\n", normalizeProjectName(project))
	}
	if err := os.WriteFile(target, []byte(text), 0o600); err != nil {
		return ProjectNoteStatus{}, err
	}
	sp.invalidateMemorySearchFile(rel)
	return sp.projectNoteStatus(project), nil
}

// buildProjectResolver builds a lightweight project-inference snapshot for
// search indexing outside sp.mu.
type searchProjectResolver struct {
	topicToProject  map[string]string // lowercase topic -> project
	workerToProject map[string]string
}

func buildSearchProjectResolver(st *State, configs map[string]*ProjectScopeConfig) searchProjectResolver {
	r := searchProjectResolver{
		topicToProject:  map[string]string{},
		workerToProject: map[string]string{},
	}
	if st != nil {
		for _, w := range st.Workers {
			if w == nil {
				continue
			}
			p := projectNameFromCwd(w.Cwd)
			if p != "" {
				r.workerToProject[w.Name] = p
				if t := strings.ToLower(cleanTopic(w.Topic)); t != "" && r.topicToProject[t] == "" {
					r.topicToProject[t] = p
				}
			}
		}
		for i := len(st.Entries) - 1; i >= 0; i-- {
			e := st.Entries[i]
			if e == nil || e.Removed {
				continue
			}
			if t := strings.ToLower(cleanTopic(e.Topic)); t != "" && r.topicToProject[t] == "" {
				if p := projectNameFromCwd(e.Cwd); p != "" {
					r.topicToProject[t] = p
				}
			}
		}
	}
	for _, c := range configs {
		if c != nil && c.Kind == "topic" && c.Project != "" {
			r.topicToProject[strings.ToLower(c.Name)] = c.Project
		}
	}
	if st != nil {
		for _, w := range st.Workers {
			if w == nil || w.Topic == "" {
				continue
			}
			if p := r.topicToProject[strings.ToLower(cleanTopic(w.Topic))]; p != "" {
				r.workerToProject[w.Name] = p
			}
		}
	}
	return r
}

func loadSearchProjectResolverTx(ex sqlExecer, st *State) searchProjectResolver {
	configs := map[string]*ProjectScopeConfig{}
	if ex != nil {
		var raw string
		if err := ex.QueryRow(`SELECT v FROM kv WHERE k=?`, projectScopeConfigsKVKey).Scan(&raw); err == nil && raw != "" {
			var list []ProjectScopeConfig
			if json.Unmarshal([]byte(raw), &list) == nil {
				for i := range list {
					c := list[i]
					if key, kind, name, ok := parseProjectScopeKey(c.Key, c.Kind, c.Name); ok {
						cp := c
						cp.Key = key
						cp.Kind = kind
						cp.Name = name
						if cp.Kind == "project" {
							cp.Project = name
						} else {
							cp.Project = normalizeProjectName(cp.Project)
						}
						configs[key] = &cp
					}
				}
			}
		}
	}
	return buildSearchProjectResolver(st, configs)
}

func (sp *Super) snapshotSearchProjectResolverLocked() searchProjectResolver {
	if sp == nil {
		return buildSearchProjectResolver(nil, nil)
	}
	return buildSearchProjectResolver(sp.st, sp.projectScopes)
}

func (r searchProjectResolver) forEntry(e *Entry) string {
	if e == nil {
		return ""
	}
	if t := strings.ToLower(cleanTopic(e.Topic)); t != "" {
		if p := r.topicToProject[t]; p != "" {
			return p
		}
	}
	return projectNameFromCwd(e.Cwd)
}

func (r searchProjectResolver) forWorker(w *Worker) string {
	if w == nil {
		return ""
	}
	if p := r.workerToProject[w.Name]; p != "" {
		return p
	}
	if t := strings.ToLower(cleanTopic(w.Topic)); t != "" {
		if p := r.topicToProject[t]; p != "" {
			return p
		}
	}
	return projectNameFromCwd(w.Cwd)
}

func (r searchProjectResolver) forTopic(topic string) string {
	if t := strings.ToLower(cleanTopic(topic)); t != "" {
		return r.topicToProject[t]
	}
	return ""
}
