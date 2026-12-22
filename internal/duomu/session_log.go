package duomu

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// sessionLogs remembers where each session's log is, so every explicit ID
// lookup shares the same O(1) path check instead of scanning the tree again.
var sessionLogs sync.Map

func sessionLogCacheKey(kind, root, session string) string {
	return kind + "\x00" + filepath.Clean(root) + "\x00" + session
}

func cachedSessionLog(kind, root, session string, find func() string) string {
	key := sessionLogCacheKey(kind, root, session)
	known, _ := sessionLogs.Load(key)
	path, _ := known.(string)
	if compressedCodex(path, kind) {
		path = codexRollout(strings.TrimSuffix(path, codexZstSuffix))
	}
	if !isFile(path) {
		path = find()
		if path == "" {
			if known != nil {
				sessionLogs.CompareAndDelete(key, known)
			}
			return ""
		}
		sessionLogs.Store(key, path)
	}
	return path
}

// sessionLog is where a session's log is ("" when it can't be found).
func (s *Server) sessionLog(kind, root, session string) string {
	switch kind {
	case "claude":
		return claudeSessionLog(root, session)
	case "codex":
		return codexSessionLog(root, session)
	case "agy":
		return cachedSessionLog(kind, root, session, func() string { return s.agyLog(session) })
	default:
		return ""
	}
}

func validSessionLogID(session string) bool {
	return session != "" && !strings.ContainsAny(session, "/*?[\\")
}

func claudeSessionLog(root, session string) string {
	if !validSessionLogID(session) {
		return ""
	}
	return cachedSessionLog("claude", root, session, func() string {
		if paths, _ := filepath.Glob(filepath.Join(root, "projects", "*", session+".jsonl")); len(paths) > 0 {
			return paths[0]
		}
		return ""
	})
}

func codexSessionLog(root, session string) string {
	if !validSessionLogID(session) {
		return ""
	}
	return cachedSessionLog("codex", root, session, func() string {
		return findCodexSessionLog(root, session, time.Time{})
	})
}

// codexSessionLogInRoots searches Codex roots in priority order and returns
// the first transcript found. Each root goes through codexSessionLog with a
// cache key containing that root, so a hit in a later home can never collide
// with the primary home's entry; the primary is always scanned first.
func codexSessionLogInRoots(roots []string, session string) string {
	if !validSessionLogID(session) {
		return ""
	}
	for _, root := range roots {
		if path := codexSessionLog(root, session); path != "" {
			return path
		}
	}
	return ""
}

func fixedDatePart(s string, length int) bool {
	if len(s) != length {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func reverseDirNames(entries []os.DirEntry) {
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() > entries[j].Name() })
}

func datedDir(entry os.DirEntry) bool {
	return entry.IsDir() || entry.Type()&os.ModeSymlink != 0
}

// walkCodexDatedLogs visits rollout files newest first. A non-zero since skips
// date directories more than a day before it, covering filename/local-time
// differences while avoiding descents into historical trees.
func walkCodexDatedLogs(sessionsRoot string, since time.Time, visit func(string, os.DirEntry) bool) {
	if sessionsRoot == "" || visit == nil {
		return
	}
	years, err := os.ReadDir(sessionsRoot)
	if err != nil {
		return
	}
	hasFloor := !since.IsZero()
	floor := since.UTC().Add(-24 * time.Hour)
	minYear, minMonth, minDay := floor.Format("2006"), floor.Format("01"), floor.Format("02")
	reverseDirNames(years)
	for _, year := range years {
		if !datedDir(year) || hasFloor && fixedDatePart(year.Name(), 4) && year.Name() < minYear {
			continue
		}
		yearDir := filepath.Join(sessionsRoot, year.Name())
		months, err := os.ReadDir(yearDir)
		if err != nil {
			continue
		}
		reverseDirNames(months)
		for _, month := range months {
			if !datedDir(month) || hasFloor && year.Name() == minYear && fixedDatePart(month.Name(), 2) && month.Name() < minMonth {
				continue
			}
			monthDir := filepath.Join(yearDir, month.Name())
			days, err := os.ReadDir(monthDir)
			if err != nil {
				continue
			}
			reverseDirNames(days)
			for _, day := range days {
				if !datedDir(day) || hasFloor && year.Name() == minYear && month.Name() == minMonth && fixedDatePart(day.Name(), 2) && day.Name() < minDay {
					continue
				}
				dayDir := filepath.Join(monthDir, day.Name())
				files, err := os.ReadDir(dayDir)
				if err != nil {
					continue
				}
				reverseDirNames(files)
				for _, file := range files {
					name := file.Name()
					if file.IsDir() || !strings.HasPrefix(name, "rollout-") ||
						!strings.HasSuffix(name, ".jsonl") && !strings.HasSuffix(name, ".jsonl"+codexZstSuffix) {
						continue
					}
					if !visit(filepath.Join(dayDir, name), file) {
						return
					}
				}
			}
		}
	}
}

func findCodexSessionLog(root, session string, since time.Time) string {
	plainSuffix := "-" + session + ".jsonl"
	compressedSuffix := plainSuffix + codexZstSuffix
	plain, compressed := "", ""
	visit := func(path string, entry os.DirEntry) bool {
		name := entry.Name()
		switch {
		case strings.HasSuffix(name, compressedSuffix):
			if compressed == "" {
				compressed = codexRollout(strings.TrimSuffix(path, codexZstSuffix))
			}
		case strings.HasSuffix(name, plainSuffix):
			plain = codexRollout(path)
			return plain == ""
		}
		return true
	}
	walkCodexDatedLogs(filepath.Join(root, "sessions"), since, visit)
	if plain != "" {
		return plain
	}

	archiveRoot := filepath.Join(root, "archived_sessions")
	_ = filepath.WalkDir(archiveRoot, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		name := d.Name()
		if !strings.HasPrefix(name, "rollout-") {
			return nil
		}
		switch {
		case strings.HasSuffix(name, compressedSuffix):
			if compressed == "" {
				compressed = codexRollout(strings.TrimSuffix(path, codexZstSuffix))
			}
		case strings.HasSuffix(name, plainSuffix):
			if plain = codexRollout(path); plain != "" {
				return filepath.SkipAll
			}
		}
		return nil
	})
	if plain != "" {
		return plain
	}
	// One scan retains the first compressed hit while preferring any plain log.
	return compressed
}
