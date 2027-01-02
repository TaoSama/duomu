package duomu

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Duomu's memory files, readable and editable from the web UI.

type memFile struct {
	Name     string        `json:"name"`
	Text     string        `json:"text"`
	Size     int64         `json:"size"`
	Mod      time.Time     `json:"mod"`
	Projects []taskProject `json:"projects,omitempty"`
	// The old single-file memory, waiting to be moved into memory/.
	Legacy bool `json:"legacy,omitempty"`
	// Search-only fields. SummaryOnly results carry snippets instead of bodies
	// so remote memory searches stay lightweight; full text loads on demand.
	Title       string `json:"title,omitempty"`
	Preview     string `json:"preview,omitempty"`
	Snippet     string `json:"snippet,omitempty"`
	Hits        int    `json:"hits,omitempty"`
	SummaryOnly bool   `json:"summary_only,omitempty"`
}

type closedTaskFile struct {
	memFile
	ClosedAt time.Time `json:"closed_at,omitzero"`
	Detail   string    `json:"detail,omitempty"`
	archived bool
}

func (f closedTaskFile) date() time.Time {
	if !f.ClosedAt.IsZero() {
		return f.ClosedAt
	}
	return f.Mod
}

func readMemFile(path string) *memFile {
	fi, err := os.Stat(path)
	if err != nil {
		return nil
	}
	b, _ := os.ReadFile(path)
	return &memFile{Name: filepath.Base(path), Title: memTitleFromText(string(b)), Text: string(b), Size: fi.Size(), Mod: fi.ModTime()}
}

func (s *Server) superMemory(w http.ResponseWriter, r *http.Request) {
	sp := s.sup
	switch r.URL.Query().Get("area") {
	case "tasks":
		if r.Context().Err() != nil {
			return
		}
		files, followup := sp.taskPanel()
		if r.Context().Err() != nil {
			return
		}
		s.enrichTaskPanelProjects(r.Context(), files)
		if r.Context().Err() != nil {
			return
		}
		machines := s.receiptMachines()
		sp.mu.Lock()
		deliveries := sp.findFollowupDeliveriesLocked(machines)
		sp.mu.Unlock()
		if r.Context().Err() != nil {
			return
		}
		writeJSON(w, 200, map[string]any{"files": files, "followup": followup,
			"followup_deliveries": deliveries, "timezone": time.Local.String()})
		return
	case "goals":
		files, err := sp.goalFiles()
		if err != nil {
			fail(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, map[string]any{"files": files})
		return
	case "closed-tasks":
		w.Header().Set("Cache-Control", "no-store")
		files, err := sp.recentClosedTasks(time.Now())
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"files": files})
		return
	}
	s.serveMemorySummary(w, r)
}

// serveMemorySummary serves the default memory listing in slim summary mode,
// with ?full=1 restoring full bodies, ?meta=1 returning metadata only, and
// ?file=<path> returning one file with ETag/304 support.
func (s *Server) serveMemorySummary(w http.ResponseWriter, r *http.Request) {
	sp := s.sup
	q := r.URL.Query()
	if rawFile := strings.TrimSpace(q.Get("file")); rawFile != "" {
		s.serveMemoryFile(w, r, rawFile)
		return
	}
	metaMode := q.Get("meta") == "1" || q.Get("meta") == "true"
	fullExplicit := q.Get("full") == "1" || q.Get("full") == "true" ||
		q.Get("summary") == "0" || q.Get("summary") == "false" ||
		q.Get("meta") == "0" || q.Get("meta") == "false"
	summaryMode := metaMode || !fullExplicit
	includeDone := fullExplicit
	if raw := strings.TrimSpace(q.Get("include_done")); raw != "" {
		includeDone = raw != "0" && raw != "false"
	}

	dir := sp.routerDir()
	upFront := sp.upFrontSize()
	msgs := sp.messagesSize()
	dreaming := sp.dreaming()
	lastDream := sp.lastDream()
	nextDream := sp.nextDream(time.Now())
	dreamPaths := sp.listDreamPaths()

	var files []*memFile
	var doneCount int
	var doneSig string
	var readErrors []memReadError
	var err error
	if summaryMode {
		files, doneCount, doneSig, readErrors, err = sp.memSummaryFiles(metaMode, includeDone)
	} else {
		// Full responses carry the same digest summaries do, so clients can
		// keep comparing one signature regardless of which mode populated it.
		_, doneSig, err = doneMemDirDigest(sp.memDir())
		if err == nil {
			files, readErrors, err = sp.memFiles()
			if files == nil {
				files = []*memFile{}
			}
			for _, f := range files {
				if strings.HasPrefix(f.Name, "tasks/done/") {
					doneCount++
				}
			}
		}
	}
	if err != nil {
		log.Printf("duomu: read completed tasks: %v", err)
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "无法读取已完成任务，请重试"})
		return
	}

	// Deterministic version tag built from metadata only, so unchanged listings
	// answer 304 without re-reading deferred dream bodies.
	h := sha256.New()
	fmt.Fprintf(h, "v1|s=%v|meta=%v|d=%v|u=%d|m=%d|dr=%v|ld=%d|nd=%d|dc=%d|ds=%s\n",
		summaryMode, metaMode, includeDone, upFront, msgs, dreaming,
		lastDream.UnixNano(), nextDream.UnixNano(), doneCount, doneSig)
	for _, readErr := range readErrors {
		fmt.Fprintf(h, "e|%s|%s\n", readErr.Path, readErr.Error)
	}
	for _, f := range files {
		fmt.Fprintf(h, "f|%s|%d|%d|%v\n", f.Name, f.Size, f.Mod.UnixNano(), f.SummaryOnly)
	}
	dreamInfos := make([]os.FileInfo, len(dreamPaths))
	for i, p := range dreamPaths {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			dreamInfos[i] = fi
			fmt.Fprintf(h, "r|%s|%d|%d\n", filepath.Base(p), fi.Size(), fi.ModTime().UnixNano())
		}
	}
	etag := etagOf(h.Sum(nil))
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-cache")
	if etagMatches(r, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	dreams := make([]*memFile, 0, len(dreamPaths))
	for i, p := range dreamPaths {
		fi := dreamInfos[i]
		if fi == nil {
			continue
		}
		if metaMode || (summaryMode && i > 0) {
			title, preview := sp.memMetaFor(p, fi)
			dreams = append(dreams, &memFile{
				Name:        filepath.Base(p),
				Title:       title,
				Preview:     preview,
				SummaryOnly: true,
				Size:        fi.Size(),
				Mod:         fi.ModTime(),
			})
		} else if f := readMemFile(p); f != nil {
			dreams = append(dreams, f)
		}
	}

	out := map[string]any{
		"dir":        s.tilde(dir),
		"files":      files,
		"dreams":     dreams,
		"up_front":   upFront,
		"messages":   msgs,
		"loaded":     upFront + msgs,
		"budget":     upFrontBudget,
		"dreaming":   dreaming,
		"next_dream": nil,
		"last_dream": nil,
		"done_count": doneCount,
		"done_sig":   doneSig,
	}
	if len(readErrors) != 0 {
		out["read_errors"] = readErrors
	}
	if summaryMode {
		out["summary_mode"] = true
	}
	if metaMode {
		out["meta_mode"] = true
	}
	if !lastDream.IsZero() {
		out["last_dream"] = lastDream
	}
	if !nextDream.IsZero() {
		out["next_dream"] = nextDream
	}
	writeJSON(w, 200, out)
}

// serveMemoryFile returns one memory/dream/legacy file by validated relative
// path with a content-derived ETag and 304 handling.
func (s *Server) serveMemoryFile(w http.ResponseWriter, r *http.Request, rawPath string) {
	sp := s.sup
	absPath, normName, ok := sp.resolveMemoryReadPath(rawPath)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "memory file not found"})
		return
	}
	b, err := os.ReadFile(absPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "memory file not found"})
			return
		}
		fail(w, err)
		return
	}
	etag := etagOf(b)
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-cache")
	if etagMatches(r, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	fi, err := os.Stat(absPath)
	if err != nil {
		fail(w, err)
		return
	}
	title, preview := sp.memMetaFor(absPath, fi)
	writeJSON(w, 200, map[string]any{
		"file": &memFile{
			Name:        normName,
			Text:        string(b),
			Title:       title,
			Preview:     preview,
			Size:        fi.Size(),
			Mod:         fi.ModTime(),
			Legacy:      normName == "memory.md" || normName == "memory-archive.md",
			SummaryOnly: false,
		},
	})
}

// The workbench shows nearby dates in the browser's time zone. Leave a
// three-day window so browsers ahead of or behind the hub can show yesterday.
func (sp *Super) recentClosedTasks(now time.Time) ([]closedTaskFile, error) {
	root, err := os.OpenRoot(sp.memDir())
	if errors.Is(err, fs.ErrNotExist) {
		return []closedTaskFile{}, nil
	}
	if err != nil {
		return nil, err
	}
	files, err := sp.readClosedTasks(root, now.AddDate(0, 0, -3))
	return files, errors.Join(err, root.Close())
}

const (
	maxClosedTasks     = 32
	maxClosedTaskBytes = 8 << 10 // At most 256 KiB of task text per response.
)

func (sp *Super) readClosedTasks(root *os.Root, since time.Time) ([]closedTaskFile, error) {
	const doneDir = "tasks/done"
	entries, err := fs.ReadDir(root.FS(), doneDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	names := make(map[string]string)
	for _, entry := range entries {
		name := entry.Name()
		if entry.Type().IsRegular() && validTaskPath("tasks/"+name) {
			names[name] = doneDir + "/" + name
		}
	}
	closed := sp.closedTaskDetails()
	var newlyArchived []string
	for name := range names {
		if task, ok := closed[name]; ok && !task.archived {
			if _, err := root.Lstat("tasks/" + name); errors.Is(err, fs.ErrNotExist) {
				newlyArchived = append(newlyArchived, "tasks/"+name)
			}
		}
	}
	if len(newlyArchived) > 0 {
		_ = sp.markTasksArchived(newlyArchived, time.Now())
	}
	for name, task := range closed {
		if _, archived := names[name]; !archived && !task.archived && !task.ClosedAt.Before(since) {
			// The user's task closes before the Router moves its Markdown file.
			names[name] = "tasks/" + name
		}
	}

	files := make([]closedTaskFile, 0, len(names))
	for name, rel := range names {
		info, err := root.Lstat(rel)
		if errors.Is(err, fs.ErrNotExist) {
			continue // a rename or removal raced the directory listing
		}
		if err != nil {
			return nil, err
		}
		task := closed[name]
		file := closedTaskFile{
			memFile:  memFile{Name: rel, Size: info.Size(), Mod: info.ModTime()},
			ClosedAt: task.ClosedAt, Detail: task.Detail,
		}
		if info.Mode().IsRegular() && !file.date().Before(since) {
			files = append(files, file)
		}
	}
	sort.Slice(files, func(i, j int) bool {
		if order := files[i].date().Compare(files[j].date()); order != 0 {
			return order > 0
		}
		return files[i].Name < files[j].Name
	})
	list := files[:0]
	for _, file := range files {
		body, err := readClosedTaskText(root, file)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		file.Text = body
		list = append(list, file)
		if len(list) == maxClosedTasks {
			break
		}
	}
	return list, nil
}

// Keep the heading and final summary of large archives. The file list's size
// is a snapshot, so the readers must stay bounded if the file grows meanwhile.
func readClosedTaskText(root *os.Root, file closedTaskFile) (text string, err error) {
	f, err := root.Open(file.Name)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	if file.Size <= maxClosedTaskBytes {
		body, err := io.ReadAll(io.LimitReader(f, maxClosedTaskBytes))
		return strings.ToValidUTF8(string(body), ""), err
	}
	const headBytes = maxClosedTaskBytes / 2
	const tailBytes = maxClosedTaskBytes - headBytes - 1 // Leave room for the separating newline.
	head, err := io.ReadAll(io.LimitReader(f, headBytes))
	if err != nil {
		return "", err
	}
	tail, err := io.ReadAll(io.NewSectionReader(f, file.Size-tailBytes, tailBytes))
	if err != nil {
		return "", err
	}
	summary := strings.TrimSpace(string(tail))
	summary = summary[strings.LastIndexByte(summary, '\n')+1:]
	return strings.ToValidUTF8(string(head)+"\n"+summary, ""), nil
}

func (sp *Super) closedTaskDetails() map[string]closedTaskFile {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	closed := make(map[string]closedTaskFile)
	if sp.st != nil {
		for path, task := range sp.st.TaskFollowups {
			if !task.ClosedAt.IsZero() && validTaskPath(path) {
				closed[filepath.Base(path)] = closedTaskFile{ClosedAt: task.ClosedAt, Detail: task.Detail, archived: !task.ArchivedAt.IsZero()}
			}
		}
	}
	return closed
}

func (sp *Super) taskMemFiles() []*memFile {
	return sp.readTaskMemFiles(true)
}

func (sp *Super) readTaskMemFiles(includeText bool) []*memFile {
	dir := filepath.Join(sp.memDir(), "tasks")
	files := []*memFile{}
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != dir {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(p, ".md") {
			name := "tasks/" + d.Name()
			// Counters only need the path. The conventional index needs its
			// content checked because it can also be a user-authored task.
			if !includeText {
				if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() &&
					(!strings.EqualFold(name, taskIndexPath) || !sp.hasGeneratedTaskIndex(name)) {
					files = append(files, &memFile{Name: name})
				}
				return nil
			}
			if f := readMemFile(p); f != nil {
				f.Name = "tasks/" + f.Name
				if !isGeneratedTaskIndex(f.Name, f.Text) {
					files = append(files, f)
				}
			}
		}
		return nil
	})
	return files
}

func (sp *Super) allowRouterWrite(w http.ResponseWriter) bool {
	if err := sp.checkRouterWritable(); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return false
	}
	return true
}

func (s *Server) superSaveMemory(w http.ResponseWriter, r *http.Request) {
	if !s.sup.allowRouterWrite(w) {
		return
	}
	var body struct {
		Path string `json:"path"`
		Text string `json:"text"`
	}
	if !decode(w, r, &body) {
		return
	}
	rel, ok := memRel(body.Path)
	if !ok {
		writeJSON(w, 400, map[string]any{"error": "只能改 memory/ 里的 .md 文件"})
		return
	}
	heldLock := false
	if strings.EqualFold(filepath.ToSlash(rel), taskIndexPath) {
		sup := s.currentSuper()
		sup.mu.Lock()
		defer sup.mu.Unlock()
		heldLock = true
		if sup.hasGeneratedTaskIndex(rel) {
			writeJSON(w, 400, map[string]any{"error": "任务索引由 Duomu 生成"})
			return
		}
	}
	if len(body.Text) > 256<<10 {
		writeJSON(w, 400, map[string]any{"error": "太长了"})
		return
	}
	p := filepath.Join(s.sup.memDir(), rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		fail(w, err)
		return
	}
	text := strings.TrimRight(body.Text, "\n") + "\n"
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		fail(w, err)
		return
	}
	s.sup.invalidateMemorySearchFile(rel)
	s.sup.invalidateMemMeta()
	if isTaskMemRel(rel) {
		if heldLock {
			s.sup.bumpTasksVersionLocked()
		} else {
			s.sup.bumpTasksVersion()
		}
	} else if isGoalMemRel(rel) {
		if heldLock {
			s.sup.bumpGoalsVersionLocked()
		} else {
			s.sup.bumpGoalsVersion()
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func isTaskMemRel(rel string) bool {
	return strings.HasPrefix(filepath.ToSlash(rel), "tasks/")
}

func isGoalMemRel(rel string) bool {
	p := filepath.ToSlash(rel)
	return p == goalsFile || p == goalsDoneFile
}

// memRel is a memory file's path relative to memory/, if the page may change it.
func memRel(path string) (string, bool) {
	rel := filepath.Clean(filepath.FromSlash(path))
	ok := strings.HasSuffix(rel, ".md") && !filepath.IsAbs(rel) && !strings.HasPrefix(rel, "..") && rel != "messages.md"
	return rel, ok
}

// superDeleteMemory removes a memory file, and a note's line in notes/index.md.
func (s *Server) superDeleteMemory(w http.ResponseWriter, r *http.Request) {
	if !s.sup.allowRouterWrite(w) {
		return
	}
	var body struct {
		Path string `json:"path"`
	}
	if !decode(w, r, &body) {
		return
	}
	rel, ok := memRel(body.Path)
	if !ok {
		writeJSON(w, 400, map[string]any{"error": "只能删 memory/ 里的 .md 文件"})
		return
	}
	heldLock := false
	if strings.EqualFold(filepath.ToSlash(rel), taskIndexPath) {
		sup := s.currentSuper()
		sup.mu.Lock()
		defer sup.mu.Unlock()
		heldLock = true
		if sup.hasGeneratedTaskIndex(rel) {
			writeJSON(w, 400, map[string]any{"error": "任务索引由 Duomu 生成"})
			return
		}
	}
	dir := s.sup.memDir()
	if err := purgeRouterFile(s.sup.routerDir(), filepath.Join(dir, rel)); err != nil {
		fail(w, err)
		return
	}
	s.sup.deleteMemorySearchFile(rel)
	s.sup.invalidateMemMeta()
	if index := filepath.Join("notes", "index.md"); filepath.Dir(rel) == "notes" && rel != index {
		if err := dropIndexLine(filepath.Join(dir, index), filepath.Base(rel)); err != nil {
			fail(w, err)
			return
		}
		s.sup.invalidateMemorySearchFile(index)
	}
	if isTaskMemRel(rel) {
		if heldLock {
			s.sup.bumpTasksVersionLocked()
		} else {
			s.sup.bumpTasksVersion()
		}
	} else if isGoalMemRel(rel) {
		if heldLock {
			s.sup.bumpGoalsVersionLocked()
		} else {
			s.sup.bumpGoalsVersion()
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// dropIndexLine removes the lines of an index that name file ("agents.md",
// "notes/agents.md", "[x](agents.md)"), not ones naming "codex-agents.md".
func dropIndexLine(index, file string) error {
	b, err := os.ReadFile(index)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	re := regexp.MustCompile(`(^|[^\w.-])` + regexp.QuoteMeta(file) + `($|[^\w-])`)
	lines := strings.Split(string(b), "\n")
	kept := lines[:0]
	for _, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "#") || !re.MatchString(l) {
			kept = append(kept, l)
		}
	}
	if len(kept) == len(lines) {
		return nil
	}
	return os.WriteFile(index, []byte(strings.Join(kept, "\n")), 0o600)
}

func (s *Server) superDream(w http.ResponseWriter, r *http.Request) {
	if err := s.sup.StartDream(r.Context(), "manual"); err != nil {
		writeJSON(w, 409, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func parseBoolQueryParam(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

// superMemorySearch serves memory-note and dream searches from the unified
// FTS5 index. By default hits return compact snippets without file bodies;
// include_text=1 (or full=1) opts into full text for inline expansion.
func (s *Server) superMemorySearch(w http.ResponseWriter, r *http.Request) {
	sp := s.sup
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	limit, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit")))
	if limit <= 0 {
		limit = 60
	}
	if limit > 200 {
		limit = 200
	}
	includeText := parseBoolQueryParam(r.URL.Query().Get("include_text")) ||
		parseBoolQueryParam(r.URL.Query().Get("full"))
	files, dreams, totalFiles, totalHits, truncated := sp.memorySearchFTS(q, limit, includeText)
	writeJSON(w, 200, map[string]any{
		"query":       q,
		"files":       files,
		"dreams":      dreams,
		"total_files": totalFiles,
		"total_hits":  totalHits,
		"truncated":   truncated,
	})
}

// memorySearchFTS queries memory notes and dreams through the FTS5 index.
// Bodies come from the index, so no disk walk runs on the request path beyond
// the watermark reconciliation inside syncMemorySearchDocs. Default results
// hold snippets only (SummaryOnly=true, Text=""); includeText adds the body.
func (sp *Super) memorySearchFTS(q string, limit int, includeText bool) (outFiles, outDreams []*memFile, totalFiles, totalHits int, truncated bool) {
	outFiles, outDreams = []*memFile{}, []*memFile{}
	q = strings.TrimSpace(q)
	if q == "" || sp == nil || sp.db == nil {
		return
	}
	terms := searchQueryTerms(q)
	match, groups := buildFTSQuery(q)
	if match == "" {
		return
	}
	sp.syncMemorySearchDocs()

	countSQL := `SELECT COUNT(*) FROM search_fts JOIN search_docs d NOT INDEXED ON d.id = search_fts.rowid
		WHERE search_fts MATCH ? AND d.kind IN ('memory','dream')`
	n, err := sp.searchCount(countSQL, []any{match})
	if err != nil {
		log.Printf("search: memory count: %v", err)
		return
	}
	totalFiles = n
	if totalFiles == 0 {
		// Partial Latin/camel queries (e.g. "zet" for "zeta7781") need a
		// prefix expansion before the looser CJK bigram fallbacks.
		if pm := ftsPrefixQuery(groups); pm != "" && pm != match {
			n, err := sp.searchCount(countSQL, []any{pm})
			if err != nil {
				log.Printf("search: memory prefix count: %v", err)
				return
			}
			totalFiles = n
			if totalFiles > 0 {
				match = pm
			}
		}
	}
	if totalFiles == 0 {
		for _, fb := range ftsFallbackQueries(groups) {
			if fb.query == "" || fb.query == match {
				continue
			}
			n, err := sp.searchCount(countSQL, []any{fb.query})
			if err != nil {
				log.Printf("search: memory fallback count: %v", err)
				return
			}
			if n > 0 {
				match, totalFiles = fb.query, n
				break
			}
		}
	}
	if totalFiles == 0 {
		return
	}
	const capRows = 5000
	pageSQL := `SELECT d.doc_id,d.kind,d.title,d.body,d.meta,d.route_json,d.ts,d.boost,
		(-bm25(search_fts,0.0,0.0,3.0,2.0,1.0)) AS rank
		FROM search_fts JOIN search_docs d NOT INDEXED ON d.id = search_fts.rowid
		WHERE search_fts MATCH ? AND d.kind IN ('memory','dream')
		ORDER BY ` + searchRankExpr() + ` DESC, d.ts DESC
		LIMIT ?`
	rows, err := sp.searchRows(pageSQL, []any{match, time.Now().UnixMilli(), capRows})
	if err != nil {
		return
	}

	var active, done, dreams []*memFile
	doneMod := map[*memFile]time.Time{}
	for _, r := range rows {
		var route struct {
			Rel  string `json:"rel"`
			Path string `json:"path"`
			Kind string `json:"kind"`
		}
		_ = json.Unmarshal([]byte(r.routeJSON), &route)
		rel := route.Rel
		if rel == "" {
			rel = strings.TrimPrefix(strings.TrimPrefix(r.docID, "memory:"), "dream:")
		}
		low := strings.ToLower(r.body)
		hits := 0
		for _, term := range terms {
			hits += strings.Count(low, strings.ToLower(string(term)))
		}
		if hits < 1 {
			hits = 1
		}
		snippet := bodySearchSnippet(r.body, terms)
		f := &memFile{
			Title:       r.title,
			Preview:     snippet,
			Snippet:     snippet,
			Hits:        hits,
			SummaryOnly: !includeText,
			Size:        int64(len(r.body)),
			Mod:         time.UnixMilli(r.ts),
		}
		if includeText {
			f.Text = r.body
		}
		// Count hits before the dream/active split so dream journals feed
		// total_hits just like memory notes do.
		totalHits += hits
		if r.kind == searchKindDream {
			f.Name = filepath.Base(rel)
			dreams = append(dreams, f)
			continue
		}
		f.Name = strings.TrimPrefix(rel, "memory/")
		if f.Name == "memory.md" || f.Name == "memory-archive.md" {
			f.Legacy = true
		}
		if strings.HasPrefix(f.Name, "tasks/done/") {
			done = append(done, f)
			doneMod[f] = f.Mod
		} else {
			active = append(active, f)
		}
	}
	sort.SliceStable(done, func(i, j int) bool {
		if !doneMod[done[i]].Equal(doneMod[done[j]]) {
			return doneMod[done[i]].After(doneMod[done[j]])
		}
		return done[i].Name > done[j].Name
	})

	rem := limit
	take := func(list []*memFile, dst *[]*memFile) {
		for _, f := range list {
			if rem <= 0 {
				return
			}
			*dst = append(*dst, f)
			rem--
		}
	}
	take(active, &outFiles)
	take(dreams, &outDreams)
	take(done, &outFiles)
	truncated = len(outFiles)+len(outDreams) < totalFiles
	return
}
