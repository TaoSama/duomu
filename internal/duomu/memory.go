package duomu

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Duomu's memory is a directory, split by kind so that each session loads
// only what it needs: standing instructions, an index of notes, open tasks and
// what it recently said. Everything else is read on demand.

const memoryLayout = `memory/
  instructions.md   the human's standing instructions and preferences. Read every session.
  notes/index.md    one line per note file saying what it holds. Read every session.
  notes/<topic>.md  what you learned about people, projects, machines, recurring how-tos,
                    and what finished work taught: where data lives, the command or query
                    that worked, pitfalls, where results are. One file per project or
                    data set (book-df.md, shop-api.md) by default; machines.md for
                    computers; agents.md for agent/model availability, machine-specific
                    workarounds and explicit user preferences; a how-to that spans
                    projects gets its own. Facts that change (quotas, outages, how far a job has got)
                    carry a date: "（截至 11-19）". Read when relevant; add a line to
                    index.md for each new file.
  tasks/<slug>.md   one file per piece of open work: goal, thread id, agents on it,
                    what's done, what's left, next step. Read every session.
  tasks/done/       finished or abandoned tasks, moved here with a last line on how they ended.
  messages.md       what you recently told the human, kept up to date by the hub. Read
                    every session, to build on what you already said.
  ledger.json       unfinished human requests and decisions they settled. Read on demand
                    through the ledger CLI; never loaded up front.
Store only what can't be looked up again: pointers (paths, thread ids, URLs), not copies.`

func (sp *Super) memDir() string { return filepath.Join(sp.routerDir(), "memory") }

// ensureMemory creates the skeleton (keeping whatever is there) and refreshes messages.md.
func (sp *Super) ensureMemory() error {
	if err := sp.checkRouterWritable(); err != nil {
		return err
	}
	dir := sp.memDir()
	if err := os.MkdirAll(filepath.Join(dir, "notes"), 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(dir, "tasks", "done"), 0o700); err != nil {
		return err
	}
	seed := map[string]string{
		"instructions.md":  "# Instructions from the human\n",
		"notes/index.md":   "# Notes\n\nOne line per file in this folder.\n",
		"tasks/.keep":      "",
		"tasks/done/.keep": "",
	}
	for name, body := range seed {
		p := filepath.Join(dir, name)
		if _, err := os.Stat(p); os.IsNotExist(err) {
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
	}
	sp.writeMessages()
	sp.refreshTaskIndex()
	return nil
}

// openTasks lists memory/tasks/*.md (not done/).
func (sp *Super) openTasks() []string {
	m, _ := filepath.Glob(filepath.Join(sp.memDir(), "tasks", "*.md"))
	out := []string{}
	for _, p := range m {
		if !strings.EqualFold(filepath.Base(p), filepath.Base(taskIndexPath)) || !sp.hasGeneratedTaskIndex(filepath.Join("tasks", filepath.Base(p))) {
			out = append(out, filepath.Base(p))
		}
	}
	sort.Strings(out)
	return out
}

// upFrontSize is what Duomu writes and every session reads up front, in bytes:
// instructions.md, notes/index.md, open tasks (and legacy memory.md until migrated).
func (sp *Super) upFrontSize() int64 {
	var n int64
	add := func(p string) {
		if fi, err := os.Stat(p); err == nil {
			n += fi.Size()
		}
	}
	dir := sp.memDir()
	add(filepath.Join(dir, "instructions.md"))
	add(filepath.Join(dir, "notes", "index.md"))
	for _, t := range sp.openTasks() {
		add(filepath.Join(dir, "tasks", t))
	}
	add(filepath.Join(sp.routerDir(), "memory.md")) // the old single file, until migrated
	return n
}

// messagesSize is the size of memory/messages.md (written automatically by the hub).
func (sp *Super) messagesSize() int64 {
	if fi, err := os.Stat(filepath.Join(sp.memDir(), "messages.md")); err == nil {
		return fi.Size()
	}
	return 0
}

func (sp *Super) legacyMemory() bool {
	return isFile(filepath.Join(sp.routerDir(), "memory.md"))
}

// sessionStart is the preamble of a fresh session's first prompt.
func (sp *Super) sessionStart() string {
	return sessionStartText(sp.openTasks(), sp.legacyMemory(), sp.upFrontSize())
}

func (sp *Super) sessionStartWithTail(tail coldDeliveryTail) string {
	start := sp.sessionStart()
	if tail.gen == 0 {
		return start
	}
	if tail.text == "" {
		return start + "\n\nNo conversation excerpt is available for this handoff."
	}
	return start + coldTailIntro + indent(tail.text, coldTailQuote)
}

func missingMemRoot(root string, err error) bool {
	var pathErr *fs.PathError
	return errors.As(err, &pathErr) && pathErr.Path == root && errors.Is(err, fs.ErrNotExist)
}

type memReadError struct {
	Path  string `json:"path"`
	Error string `json:"error"`
}

func memWalkFailure(root, path string, walkErr error) (memReadError, error) {
	relRaw, err := filepath.Rel(root, path)
	if err != nil {
		return memReadError{}, err
	}
	rel := filepath.ToSlash(relRaw)
	if rel == "." || rel == "tasks" || isTaskMemRel(rel) {
		return memReadError{}, walkErr
	}
	log.Printf("duomu: read memory %s: %v", rel, walkErr)
	return memReadError{Path: rel, Error: fmt.Sprintf("无法读取 %s 目录，请重试", rel)}, nil
}

// memFiles lists the memory directory for the web UI (relative paths).
func (sp *Super) memFiles() (out []*memFile, readErrors []memReadError, err error) {
	root := sp.memDir()
	walkErr := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			failure, fatal := memWalkFailure(root, p, err)
			if fatal != nil {
				return fatal
			}
			readErrors = append(readErrors, failure)
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, ".md") {
			return nil
		}
		if f := readMemFile(p); f != nil {
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			f.Name = filepath.ToSlash(rel)
			if !isGeneratedTaskIndex(f.Name, f.Text) {
				out = append(out, f)
			}
		}
		return nil
	})
	if walkErr != nil && !missingMemRoot(root, walkErr) {
		return nil, nil, walkErr
	}
	for _, name := range []string{"memory.md", "memory-archive.md"} {
		if f := readMemFile(filepath.Join(sp.routerDir(), name)); f != nil {
			f.Name, f.Legacy = name, true
			out = append(out, f)
		}
	}
	return out, readErrors, nil
}

// memoryRules lets Duomu (and its dream session, which nobody watches) keep
// memory/ without asking: by relative and absolute path, plus read-only looks.
func memoryRules(dir string) []string {
	abs := "/" + strings.TrimPrefix(dir, "/") // Claude Code writes absolute paths as //path
	var r []string
	for _, p := range []string{"memory/**", "dreams/**", "memory.md", "memory-archive.md"} {
		r = append(r, "Read("+p+")", "Edit("+p+")", "Write("+p+")", "Read(/"+abs+"/"+p+")", "Edit(/"+abs+"/"+p+")", "Write(/"+abs+"/"+p+")")
	}
	r = append(r, "Read(dream/**)", "Read(/"+abs+"/dream/**)")
	for _, base := range []string{"", dir + "/"} {
		r = append(r, "Bash(mkdir -p "+base+"memory:*)", "Bash(mv "+base+"memory:*)", "Bash(rm "+base+"memory.md:*)", "Bash(rm "+base+"memory-archive.md:*)")
	}
	for _, c := range []string{"ls", "find", "du", "wc", "cat", "head", "tail", "sort", "grep", "stat", "echo", "date"} {
		r = append(r, "Bash("+c+":*)")
	}
	return r
}
