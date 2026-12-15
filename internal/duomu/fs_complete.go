package duomu

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// fsCompletePath powers the "@" file mention in the main conversation. The
// anchor is the Router session's working directory (its router/ folder), never
// a path supplied by the browser; the client only sends a relative prefix.
const fsCompletePath = "/api/fs/complete"

const (
	fsCompleteDefaultLimit = 30
	fsCompleteMaxLimit     = 100
	fsCompleteMaxDepth     = 12
	fsCompleteMaxEntries   = 20000
	fsCompleteTimeout      = 8 * time.Second
)

const (
	fsModeBrowse = "browse"
	fsModeFuzzy  = "fuzzy"
	fsKindDir    = "directory"
	fsKindFile   = "file"
)

// Fuzzy scans never descend into these trees, even when the query starts with a dot.
var fsAlwaysSkipDirs = map[string]bool{".git": true, "node_modules": true, "vendor": true}

var (
	errFsAbsolute    = errors.New("absolute paths are not allowed")
	errFsParent      = errors.New("parent directory components are not allowed")
	errFsInvalidPath = errors.New("invalid path")
	errFsOutsideRoot = errors.New("path resolves outside the working directory")
	errFsRootMissing = errors.New("working directory does not exist yet")
	errFsStopScan    = errors.New("fs scan stopped at a bound")
)

type fsCompleteItem struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Kind string `json:"kind"`
	Size int64  `json:"size,omitempty"`
}

type fsCompleteResponse struct {
	Root      string           `json:"root"`
	Display   string           `json:"display"`
	Mode      string           `json:"mode"`
	Items     []fsCompleteItem `json:"items"`
	Truncated bool             `json:"truncated"`
}

type fsCompleteOptions struct {
	limit      int
	maxDepth   int
	maxEntries int
}

func fsDefaultCompleteOptions(limit int) fsCompleteOptions {
	return fsCompleteOptions{limit: limit, maxDepth: fsCompleteMaxDepth, maxEntries: fsCompleteMaxEntries}
}

// fsScope is the validated anchor plus the requested prefix, in both lexical
// and symlink-resolved form. rootReal is the containment boundary.
type fsScope struct {
	rootLex    string
	rootReal   string
	relSlash   string
	targetLex  string
	targetReal string
}

// fsAnchorDir is the main Router session's working directory. The hub keeps
// its Super; a node has no Super and anchors at its own router folder.
func (s *Server) fsAnchorDir() string {
	if s.sup != nil {
		return s.sup.routerDir()
	}
	return nodeRouterDir()
}

// cleanFsRelative validates a client slash path as a relative prefix: no
// leading slash, no Windows drive, no ".." component and no NUL byte.
func cleanFsRelative(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if strings.IndexByte(raw, 0) >= 0 {
		return "", errFsInvalidPath
	}
	if strings.HasPrefix(raw, "/") {
		return "", errFsAbsolute
	}
	if len(raw) >= 2 && raw[1] == ':' && isASCIIAlpha(raw[0]) && (len(raw) == 2 || raw[2] == '/' || raw[2] == '\\') {
		return "", errFsAbsolute
	}
	for _, part := range strings.Split(raw, "/") {
		if part == ".." {
			return "", errFsParent
		}
	}
	if clean := path.Clean(raw); clean != "." && !path.IsAbs(clean) {
		return clean, nil
	}
	return "", nil
}

// resolveFsScope evaluates anchor and prefix. Homes can themselves be
// symlinks (e.g. /home pointing at a data volume), so containment compares
// resolved paths rather than lexical ones.
func resolveFsScope(anchor, relSlash string) (fsScope, error) {
	rootLex := filepath.Clean(anchor)
	if !filepath.IsAbs(rootLex) {
		abs, err := filepath.Abs(rootLex)
		if err != nil {
			return fsScope{}, err
		}
		rootLex = abs
	}
	rootReal, err := filepath.EvalSymlinks(rootLex)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fsScope{rootLex: rootLex}, errFsRootMissing
		}
		return fsScope{rootLex: rootLex}, err
	}
	sc := fsScope{rootLex: rootLex, rootReal: rootReal, relSlash: relSlash}
	if relSlash == "" {
		sc.targetLex, sc.targetReal = rootLex, rootReal
		return sc, nil
	}
	sc.targetLex = filepath.Join(rootLex, filepath.FromSlash(relSlash))
	if sc.targetReal, err = filepath.EvalSymlinks(sc.targetLex); err != nil {
		return sc, err
	}
	if !pathWithin(rootReal, sc.targetReal) {
		return sc, errFsOutsideRoot
	}
	return sc, nil
}

func fsParseLimit(raw string) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fsCompleteDefaultLimit
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return fsCompleteDefaultLimit
	}
	return min(n, fsCompleteMaxLimit)
}

func (s *Server) fsComplete(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rel, err := cleanFsRelative(q.Get("path"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": fsPathErrorMessage(err)})
		return
	}
	query, limit := q.Get("q"), fsParseLimit(q.Get("limit"))
	sc, err := resolveFsScope(s.fsAnchorDir(), rel)
	if err != nil {
		switch {
		case errors.Is(err, errFsRootMissing):
			fsWriteComplete(w, s, sc.rootLex, fsModeFor(query), []fsCompleteItem{}, false)
		case errors.Is(err, errFsOutsideRoot):
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "路径超出允许的工作目录"})
		case errors.Is(err, os.ErrNotExist):
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "目录不存在"})
		default:
			log.Printf("fs complete: resolve scope: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "文件读取失败，请查看服务端日志"})
		}
		return
	}

	var items []fsCompleteItem
	var truncated bool
	if query == "" {
		items, err = fsBrowse(sc, limit)
	} else {
		ctx, cancel := context.WithTimeout(r.Context(), fsCompleteTimeout)
		defer cancel()
		items, truncated, err = fsFuzzy(ctx, sc, query, fsDefaultCompleteOptions(limit))
	}
	if err != nil {
		log.Printf("fs complete: scan: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "文件读取失败，请查看服务端日志"})
		return
	}
	fsWriteComplete(w, s, sc.rootLex, fsModeFor(query), items, truncated)
}

func fsModeFor(query string) string {
	if query == "" {
		return fsModeBrowse
	}
	return fsModeFuzzy
}

func fsPathErrorMessage(err error) string {
	switch {
	case errors.Is(err, errFsAbsolute):
		return "path 必须是相对于工作目录的相对路径"
	case errors.Is(err, errFsParent):
		return "path 不能包含 .. 组件"
	default:
		return "path 不合法"
	}
}

func fsWriteComplete(w http.ResponseWriter, s *Server, rootLex, mode string, items []fsCompleteItem, truncated bool) {
	if items == nil {
		items = []fsCompleteItem{}
	}
	display := rootLex
	if s.home != "" {
		display = s.tilde(rootLex)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, fsCompleteResponse{Root: rootLex, Display: display, Mode: mode, Items: items, Truncated: truncated})
}

// fsBrowse lists direct children: directories first, then names ascending.
// Hidden entries never appear in browse; a symlink appears only when its
// resolved target stays inside the anchor.
func fsBrowse(sc fsScope, limit int) ([]fsCompleteItem, error) {
	entries, err := os.ReadDir(sc.targetLex)
	if err != nil {
		return nil, err
	}
	items := make([]fsCompleteItem, 0, len(entries))
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		if item, ok := fsBrowseEntry(sc, entry); ok {
			items = append(items, item)
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if (items[i].Kind == fsKindDir) != (items[j].Kind == fsKindDir) {
			return items[i].Kind == fsKindDir
		}
		return items[i].Name < items[j].Name
	})
	return items[:min(len(items), limit)], nil
}

func fsBrowseEntry(sc fsScope, entry os.DirEntry) (fsCompleteItem, bool) {
	item := fsCompleteItem{Name: entry.Name()}
	full := filepath.Join(sc.targetLex, entry.Name())
	rel, err := filepath.Rel(sc.rootLex, full)
	if err != nil {
		return item, false
	}
	item.Path = filepath.ToSlash(rel)

	if entry.Type()&os.ModeSymlink != 0 {
		real, err := filepath.EvalSymlinks(full)
		if err != nil || !pathWithin(sc.rootReal, real) {
			return item, false // dangling or escaping link
		}
		info, err := os.Stat(full)
		if err != nil {
			return item, false
		}
		if info.IsDir() {
			item.Kind, item.Path = fsKindDir, item.Path+"/"
		} else {
			item.Kind, item.Size = fsKindFile, info.Size()
		}
		return item, true
	}
	if entry.IsDir() {
		item.Kind, item.Path = fsKindDir, item.Path+"/"
		return item, true
	}
	info, err := entry.Info()
	if err != nil {
		return item, false // vanished between readdir and stat
	}
	item.Kind, item.Size = fsKindFile, info.Size()
	return item, true
}

type fsScoredItem struct {
	item  fsCompleteItem
	score int
}

// fsFuzzy bounded recursive match. WalkDir never follows symlinks and symlink
// entries are skipped, so an in-anchor link cannot lead the scan outside.
func fsFuzzy(ctx context.Context, sc fsScope, query string, opts fsCompleteOptions) ([]fsCompleteItem, bool, error) {
	showHidden := strings.HasPrefix(query, ".")
	matches := make([]fsScoredItem, 0)
	entries, truncated := 0, false

	walkErr := filepath.WalkDir(sc.targetReal, func(p string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			truncated = true // unreadable subtree: continue with the rest
			if entry != nil && entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if err := ctx.Err(); err != nil {
			truncated = true
			return errFsStopScan
		}
		if p != sc.targetReal {
			entries++
			if entries > opts.maxEntries {
				truncated = true
				return errFsStopScan
			}
		}
		relReal, err := filepath.Rel(sc.targetReal, p)
		if err != nil {
			return err
		}
		if relReal == "." {
			return nil // scope itself is not a result
		}
		relSlash, name := filepath.ToSlash(relReal), entry.Name()
		depth := strings.Count(relSlash, "/") + 1
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if (strings.HasPrefix(name, ".") && !showHidden) || fsAlwaysSkipDirs[name] {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		score, ok := fsFuzzyScore(query, relSlash, name)
		if entry.IsDir() && depth >= opts.maxDepth {
			truncated = true
			if !ok {
				return filepath.SkipDir
			}
		}
		if !ok {
			return nil
		}

		item := fsCompleteItem{Name: name, Path: fsClientPath(sc.relSlash, relSlash)}
		if entry.IsDir() {
			item.Kind, item.Path = fsKindDir, item.Path+"/"
		} else {
			item.Kind = fsKindFile
			info, infoErr := entry.Info()
			if infoErr != nil {
				return nil // entry vanished between readdir and stat; skip it
			}
			item.Size = info.Size()
		}
		matches = append(matches, fsScoredItem{item: item, score: score})
		if entry.IsDir() && depth >= opts.maxDepth {
			return filepath.SkipDir
		}
		return nil
	})
	if errors.Is(walkErr, errFsStopScan) {
		walkErr = nil
	}
	if walkErr != nil {
		return nil, truncated, walkErr
	}

	sort.SliceStable(matches, func(i, j int) bool { return matches[i].score > matches[j].score })
	matches = matches[:min(len(matches), opts.limit)]
	items := make([]fsCompleteItem, 0, len(matches))
	for _, match := range matches {
		items = append(items, match.item)
	}
	return items, truncated, nil
}

// fsClientPath maps a path relative to the resolved scope back to the lexical
// anchor-relative path the client sends next, preserving a symlinked scope name.
func fsClientPath(scopeRelSlash, relWithinScope string) string {
	if scopeRelSlash == "" {
		return relWithinScope
	}
	return path.Join(scopeRelSlash, relWithinScope)
}

const (
	fsScoreSubstring   = 1_000_000
	fsScoreSubsequence = 100_000
)

// fsFuzzyScore: every contiguous substring outranks every subsequence; exact
// and prefix/base-name hits rank first within the substring band.
func fsFuzzyScore(query, relPath, name string) (int, bool) {
	q, hayPath, hayName := strings.ToLower(query), strings.ToLower(relPath), strings.ToLower(name)
	if idx := strings.Index(hayPath, q); idx >= 0 {
		score := fsScoreSubstring
		switch {
		case hayName == q:
			score += 500_000
		case strings.HasPrefix(hayName, q):
			score += 400_000
		default:
			if nameIdx := strings.Index(hayName, q); nameIdx >= 0 {
				score += 300_000 - nameIdx*100
			} else {
				score -= idx * 10
			}
		}
		return score, true
	}
	if span, ok := fsSubsequenceSpan([]rune(q), []rune(hayPath)); ok {
		return fsScoreSubsequence - span, true
	}
	return 0, false
}

// fsSubsequenceSpan greedily matches q as a subsequence and returns the span
// from the first to the last matched rune, so tighter matches rank higher.
func fsSubsequenceSpan(q, haystack []rune) (int, bool) {
	if len(q) == 0 {
		return 0, true
	}
	matched, first, last := 0, -1, 0
	for i, r := range haystack {
		if matched < len(q) && r == q[matched] {
			if matched == 0 {
				first = i
			}
			matched++
			last = i
		}
	}
	if matched != len(q) {
		return 0, false
	}
	return last - first, true
}
