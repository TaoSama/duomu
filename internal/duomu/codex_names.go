package duomu

import (
	"bufio"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Codex keeps thread names in session_index.jsonl. Multiple Codex homes
// (the primary ~/.codex and ~/.codex-* variants) each contribute an index;
// the merged cache below keeps the primary home's names authoritative.

const codexTitlePrefixRunes = 16

// codexNameFile is one session_index.jsonl participating in the merged
// Codex name cache. The ordered slice is the cache invalidation signature:
// every file's path, mtime and size must match before the merged map is reused.
type codexNameFile struct {
	path string
	mod  time.Time
	size int64
}

var codexNames struct {
	sync.Mutex
	files  []codexNameFile
	m      map[string]string
	byName map[string]string
}

func (s *Server) codexThreadName(id string) string {
	if !s.loadCodexNames() {
		return ""
	}
	codexNames.Lock()
	defer codexNames.Unlock()
	return codexNames.m[id]
}

func (s *Server) codexIDByTitle(title, cwd string) string {
	if i := strings.LastIndex(title, " | "); i > 0 {
		title = title[:i]
	}
	title = strings.TrimSpace(title)
	cleaned := strings.TrimSpace(strings.TrimLeftFunc(title, spinnerGlyph))
	if cwd == "" || genericTitles[strings.ToLower(cleaned)] || !s.loadCodexNames() {
		return ""
	}
	codexNames.Lock()
	id := codexNames.byName[title]
	if id == "" && cleaned != title {
		id = codexNames.byName[cleaned]
	}
	var truncated []string
	if id == "" {
		prefix := strings.TrimSuffix(strings.TrimSuffix(cleaned, "..."), "…")
		if prefix != cleaned && utf8.RuneCountInString(strings.TrimRight(prefix, ".… ")) >= codexTitlePrefixRunes {
			for candidate, name := range codexNames.m {
				if strings.HasPrefix(name, prefix) {
					truncated = append(truncated, candidate)
				}
			}
		}
	}
	codexNames.Unlock()
	if id != "" {
		if s.codexTitleInDir(id, cwd) {
			return id
		}
		return ""
	}
	for _, candidate := range truncated {
		if s.codexTitleInDir(candidate, cwd) {
			if id != "" {
				return "" // more than one session in this directory
			}
			id = candidate
		}
	}
	return id
}

func (s *Server) codexTitleInDir(id, cwd string) bool {
	path := codexSessionLogInRoots(s.codexRoots(), id)
	root := codexRolloutCwd(path)
	if root == "" {
		return false
	}
	if filepath.Clean(root) == filepath.Clean(cwd) {
		return true
	}
	real := realDir(root)
	return real != "" && real == realDir(cwd)
}

func (s *Server) loadCodexNames() bool {
	// Gather every existing index in root priority order. A missing index in
	// a variant home is skipped; when no index exists anywhere the load fails
	// exactly as it did for the primary-only layout.
	var files []codexNameFile
	for _, root := range s.codexRoots() {
		path := filepath.Join(root, "session_index.jsonl")
		fi, err := os.Stat(path)
		if err != nil || fi.IsDir() {
			continue
		}
		files = append(files, codexNameFile{path: path, mod: fi.ModTime(), size: fi.Size()})
	}
	if len(files) == 0 {
		return false
	}
	codexNames.Lock()
	defer codexNames.Unlock()
	if sameCodexNameFiles(codexNames.files, files) {
		return true
	}
	m, byName := map[string]string{}, map[string]string{}
	loaded := 0
	for _, file := range files {
		// Within one index later lines rename the same id, so build that
		// file's map first; across homes the primary home wins and a later
		// home never overwrites an id already seen.
		home := map[string]string{}
		f, err := os.Open(file.path)
		if err != nil {
			// One unreadable variant index must not discard names already
			// loaded from other homes; skip it and keep the partial merge.
			log.Printf("load codex thread names from %s: %v", file.path, err)
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			var e struct {
				ID   string `json:"id"`
				Name string `json:"thread_name"`
			}
			if json.Unmarshal(sc.Bytes(), &e) == nil && e.ID != "" {
				home[e.ID] = e.Name
			}
		}
		scanErr := sc.Err()
		f.Close()
		if scanErr != nil {
			log.Printf("load codex thread names from %s: %v", file.path, scanErr)
			continue
		}
		loaded++
		for id, name := range home {
			if _, exists := m[id]; !exists {
				m[id] = name
			}
		}
	}
	if loaded == 0 {
		return false
	}
	for id, name := range m {
		if _, exists := byName[name]; exists {
			byName[name] = "" // duplicate title
		} else {
			byName[name] = id
		}
	}
	codexNames.files, codexNames.m, codexNames.byName = files, m, byName
	return true
}

func sameCodexNameFiles(a, b []codexNameFile) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].path != b[i].path || a[i].size != b[i].size || !a[i].mod.Equal(b[i].mod) {
			return false
		}
	}
	return true
}
