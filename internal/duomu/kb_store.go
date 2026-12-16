package duomu

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// kbStore owns the authoritative file tree under DUOMU_HOME/kb. This tree is
// never placed under router/: that directory is mirrored whole to every node,
// which would leak raw material and bloat sync traffic. Directories are 0700
// and files 0600; every write is a temp file plus an atomic rename.
type kbStore struct {
	root string
	// fileLocks serializes read-modify-write append operations per absolute
	// path, so concurrent notes on the same file cannot interleave and let the
	// later rename clobber the earlier write.
	fileLocks sync.Map // map[string]*sync.Mutex
	// gcMu serializes the durable pending-delete log's read-modify-write.
	gcMu sync.Mutex
}

func newKBStore(home string) *kbStore {
	return &kbStore{root: filepath.Join(home, "kb")}
}

// lockFor returns the dedicated mutex for one materialized file.
func (s *kbStore) lockFor(full string) *sync.Mutex {
	m, _ := s.fileLocks.LoadOrStore(full, &sync.Mutex{})
	return m.(*sync.Mutex)
}

// kbManifest is the small header written once at the tree root.
type kbManifest struct {
	SchemaVersion int    `json:"schema_version"`
	Revision      uint64 `json:"revision"`
	Zone          string `json:"zone"`
}

func (s *kbStore) mkdir(rel string) (string, error) {
	dir := s.path(rel)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

// path resolves a relative KB path and rejects traversal outside the root.
func (s *kbStore) path(rel string) string {
	clean := filepath.Clean(string(filepath.Separator) + rel)
	return filepath.Join(s.root, clean)
}

// kbSafeID reduces an arbitrary identifier to a stable, filesystem-safe token.
// Callers that already hold a random ID may pass it through unchanged. When
// the input contains no safe character at all (e.g. a fully non-ASCII name),
// a domain-separated content hash keeps the mapping stable instead of drawing
// a fresh random value on every call. When the sanitized name exceeds the
// length budget it is truncated and suffixed with a content hash, so two long
// identifiers sharing a prefix cannot collapse onto the same path or object.
func kbSafeID(raw string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		case r == ' ', r == '/', r == ':', r == '.':
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-_")
	if out == "" {
		return "h" + kbHash("kb-safe-id", raw)[:16]
	}
	if len(out) > 80 {
		return out[:64] + "-" + kbHash("kb-safe-id", raw)[:15]
	}
	return out
}

// tmpPath gives each write a process-unique temp name so concurrent writers
// of the same destination can never overwrite each other's temp file.
func (s *kbStore) tmpPath(full string) string {
	return full + ".tmp-" + randomToken()[:12]
}

// writeText atomically replaces a UTF-8 file with 0600 permissions.
func (s *kbStore) writeText(rel, content string) error {
	full := s.path(rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		return err
	}
	tmp := s.tmpPath(full)
	if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, full)
}

func (s *kbStore) writeJSON(rel string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return s.writeText(rel, string(b)+"\n")
}

func (s *kbStore) readJSON(rel string, v any) error {
	b, err := os.ReadFile(s.path(rel))
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// readText loads a materialized text file. A missing file is reported through
// the normal os error so callers can distinguish "absent" from "unreadable".
func (s *kbStore) readText(rel string) ([]byte, error) {
	return os.ReadFile(s.path(rel))
}

func (s *kbStore) exists(rel string) bool {
	_, err := os.Stat(s.path(rel))
	return err == nil
}

// appendText adds a line to an existing file (or creates it) atomically.
// Only a missing file is treated as empty; every other read error surfaces.
// The whole read-modify-write is serialized per destination so concurrent
// appenders never lose each other's lines.
func (s *kbStore) appendText(rel, line string) error {
	full := s.path(rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		return err
	}
	mu := s.lockFor(full)
	mu.Lock()
	defer mu.Unlock()
	var existing []byte
	if b, err := os.ReadFile(full); err == nil {
		existing = b
	} else if !os.IsNotExist(err) {
		return err
	}
	tmp := s.tmpPath(full)
	if err := os.WriteFile(tmp, append(existing, []byte(line)...), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, full)
}

func (s *kbStore) remove(rel string) error {
	return os.RemoveAll(s.path(rel))
}

// objectProductRelPaths enumerates every on-disk artifact one object owns.
// Chat/doc objects own a source/ref-keyed directory exclusively (raw material
// plus its generated summary), so the whole directory is removable. An agent
// note may still be attached to raw material through the agent API, so the
// object's own notes path is enumerated as well even though the source
// directory removal normally subsumes it. Derived objects only own individual
// files under shared projects/ folders, which must never be removed
// wholesale. Every path stays relative to the KB root, so inbox/task/
// workbench files are unreachable.
func objectProductRelPaths(obj *kbObject) []string {
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		p = filepath.ToSlash(filepath.Clean(p))
		if p == "." || p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	if obj.Kind == kbKindChat || obj.Kind == kbKindDoc {
		add(filepath.Dir(obj.Path))
	} else {
		add(obj.Path)
		add(summaryPathFor(obj))
		if obj.Kind == kbKindPerson {
			add(kbPersonHandlesPath(obj.ID))
		}
		if obj.Kind == kbKindProject {
			add(kbProjectLogPath(obj.ID))
		}
	}
	// Every kind can receive an agent note, so every kind must enumerate its
	// own notes for forget/purge; the path never leaks outside the KB root.
	add(kbNotePath(obj.ID))
	return out
}

// removeObjectProducts deletes every materialized artifact of one object and
// reports how many existing paths were removed. A failed path is recorded and
// retried later through the durable GC log instead of inflating the success
// count, so the report never overstates what actually disappeared.
func (s *kbStore) removeObjectProducts(obj *kbObject) (int, error) {
	removed := 0
	var failed []string
	var firstErr error
	for _, rel := range objectProductRelPaths(obj) {
		if !s.exists(rel) {
			continue
		}
		if err := s.remove(rel); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			failed = append(failed, rel)
			continue
		}
		removed++
	}
	if len(failed) > 0 {
		// Persist the retry set independently of the DB transaction that
		// already deleted the object: a later maintenance pass can finish the
		// file cleanup even though the orphan row is no longer queryable.
		if err := s.appendPendingDeletes(failed); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return removed, firstErr
}

// kbPendingDeletePath is the durable GC log of file removals that could not
// finish in the same call that removed their database rows.
const kbPendingDeletePath = ".ops/pending-deletes.json"

type kbPendingDeletes struct {
	Paths []string `json:"paths"`
}

// appendPendingDeletes records cleanup paths that still need removing. The
// read-modify-write is serialized by the caller's per-path locks only for
// materialized text files; this ops log has its own mutex here.
func (s *kbStore) appendPendingDeletes(paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	s.gcMu.Lock()
	defer s.gcMu.Unlock()
	var pending kbPendingDeletes
	if err := s.readJSON(kbPendingDeletePath, &pending); err != nil && !os.IsNotExist(err) {
		return err
	}
	have := map[string]bool{}
	for _, p := range pending.Paths {
		have[p] = true
	}
	for _, p := range paths {
		if !have[p] {
			pending.Paths = append(pending.Paths, p)
		}
	}
	return s.writeJSON(kbPendingDeletePath, pending)
}

// runPendingDeletes retries every logged cleanup path and drops only the
// entries that no longer exist or were removed successfully.
func (s *kbStore) runPendingDeletes() (int, error) {
	s.gcMu.Lock()
	defer s.gcMu.Unlock()
	var pending kbPendingDeletes
	if err := s.readJSON(kbPendingDeletePath, &pending); err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	if len(pending.Paths) == 0 {
		return 0, nil
	}
	remaining := make([]string, 0, len(pending.Paths))
	removed := 0
	var firstErr error
	for _, rel := range pending.Paths {
		if !s.exists(rel) {
			removed++
			continue
		}
		if err := s.remove(rel); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			remaining = append(remaining, rel)
			continue
		}
		removed++
	}
	if len(remaining) == 0 {
		if err := os.Remove(s.path(kbPendingDeletePath)); err != nil && !os.IsNotExist(err) {
			return removed, err
		}
		return removed, nil
	}
	pending.Paths = remaining
	if err := s.writeJSON(kbPendingDeletePath, pending); err != nil && firstErr == nil {
		firstErr = err
	}
	return removed, firstErr
}

// ensureRoot creates the directory skeleton, manifest and README. It is only
// ever called while the experiment is switching on.
func (s *kbStore) ensureRoot(zone string, revision uint64) error {
	for _, dir := range []string{
		".", "chats", "projects", "topics", "people", "docs",
		"attachments", "history", "merges", ".ops", ".trash",
	} {
		if _, err := s.mkdir(dir); err != nil {
			return err
		}
	}
	readme, err := RenderKBReadme()
	if err != nil {
		return err
	}
	if err := s.writeText("README.md", readme); err != nil {
		return err
	}
	if !s.exists("manifest.json") {
		if err := s.writeJSON("manifest.json", kbManifest{SchemaVersion: kbSchemaVersion, Revision: revision, Zone: zone}); err != nil {
			return err
		}
	}
	return nil
}

// handlesKey loads the local HMAC key, generating it once with crypto/rand.
// The key never leaves this file and must never be logged or embedded in a
// prompt, search document or router projection.
func (s *kbStore) handlesKey() ([]byte, error) {
	const rel = ".handles-key"
	if b, err := os.ReadFile(s.path(rel)); err == nil {
		key, err := hex.DecodeString(strings.TrimSpace(string(b)))
		if err != nil || len(key) != 32 {
			return nil, fmt.Errorf("knowledge-base handle key is malformed")
		}
		return key, nil
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := s.writeText(rel, hex.EncodeToString(key)); err != nil {
		return nil, err
	}
	return key, nil
}
