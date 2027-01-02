package duomu

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"slices"
)

// commandFamilyKeyRe is the strict shape of a lark-cli command-family grant
// key: the "lark-cli:" prefix followed by a 1-32 character lowercase slug.
var commandFamilyKeyRe = regexp.MustCompile(`^lark-cli:[a-z0-9][a-z0-9_-]{0,31}$`)

// ErrInvalidCommandFamilyKey marks a grant key that does not match the strict
// shape. Handlers map it to HTTP 400; callers may use errors.Is.
var ErrInvalidCommandFamilyKey = errors.New("invalid command family key (want lark-cli:<family>)")

func validCommandFamilyKey(key string) bool {
	return commandFamilyKeyRe.MatchString(key)
}

// normalizeCommandFamilies returns a sorted, de-duplicated copy of keys. It
// never returns the caller's backing array and yields nil for empty input.
func normalizeCommandFamilies(keys []string) []string {
	if len(keys) == 0 {
		return nil
	}
	out := slices.Clone(keys)
	slices.Sort(out)
	return slices.Compact(out)
}

// ---------------------------------------------------------------- super API

// Lock contract: the four public methods below acquire sp.mu themselves and
// must NOT be called while the caller already holds sp.mu (sync.Mutex is not
// reentrant). Integration code that already holds sp.mu uses the ...Locked
// twins. Every mutating method persists synchronously through flushLocked and
// rolls the in-memory list back when persistence fails, so a returned error
// means the grant/revocation is neither saved nor visible as granted.

// addCommandFamily grants one lark-cli command family. It is idempotent:
// created is false when the key was already granted. The key is validated
// against commandFamilyKeyRe before any state change.
func (sp *Super) addCommandFamily(key string) (created bool, err error) {
	if !validCommandFamilyKey(key) {
		return false, fmt.Errorf("%w: %q", ErrInvalidCommandFamilyKey, key)
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.addCommandFamilyLocked(key)
}

// addCommandFamilyLocked is addCommandFamily for callers already holding sp.mu.
func (sp *Super) addCommandFamilyLocked(key string) (created bool, err error) {
	if !validCommandFamilyKey(key) {
		return false, fmt.Errorf("%w: %q", ErrInvalidCommandFamilyKey, key)
	}
	current := sp.st.Settings.CommandFamilies
	if slices.Contains(current, key) {
		return false, nil
	}
	previous := slices.Clone(current)
	next := normalizeCommandFamilies(append(slices.Clone(current), key))
	sp.st.Settings.CommandFamilies = next
	sp.changed()
	if err := sp.flushLocked(); err != nil {
		sp.st.Settings.CommandFamilies = previous
		return false, fmt.Errorf("persist command family grant %q: %w", key, err)
	}
	return true, nil
}

// commandFamilyAllowed reports whether the exact key is granted. Malformed
// keys are denied. It takes sp.mu internally.
func (sp *Super) commandFamilyAllowed(key string) bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.commandFamilyAllowedLocked(key)
}

// commandFamilyAllowedLocked is commandFamilyAllowed for callers holding sp.mu.
func (sp *Super) commandFamilyAllowedLocked(key string) bool {
	if !validCommandFamilyKey(key) {
		return false
	}
	return slices.Contains(sp.st.Settings.CommandFamilies, key)
}

// revokeCommandFamily removes one grant. Revoking a well-formed key that is
// absent is a successful no-op (idempotent). It takes sp.mu internally.
func (sp *Super) revokeCommandFamily(key string) error {
	if !validCommandFamilyKey(key) {
		return fmt.Errorf("%w: %q", ErrInvalidCommandFamilyKey, key)
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.revokeCommandFamilyLocked(key)
}

// revokeCommandFamilyLocked is revokeCommandFamily for callers holding sp.mu.
func (sp *Super) revokeCommandFamilyLocked(key string) error {
	current := sp.st.Settings.CommandFamilies
	i := slices.Index(current, key)
	if i < 0 {
		return nil
	}
	previous := slices.Clone(current)
	next := slices.Delete(slices.Clone(current), i, i+1)
	if len(next) == 0 {
		next = nil
	}
	sp.st.Settings.CommandFamilies = next
	sp.changed()
	if err := sp.flushLocked(); err != nil {
		sp.st.Settings.CommandFamilies = previous
		return fmt.Errorf("persist command family revocation %q: %w", key, err)
	}
	return nil
}

// commandFamilies returns a defensive copy of the sorted granted keys. It
// takes sp.mu internally; callers may freely mutate the returned slice.
func (sp *Super) commandFamilies() []string {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.commandFamiliesLocked()
}

// commandFamiliesLocked is commandFamilies for callers holding sp.mu.
func (sp *Super) commandFamiliesLocked() []string {
	return slices.Clone(sp.st.Settings.CommandFamilies)
}

// ---------------------------------------------------------------- HTTP API

// superCommandFamilies lists the granted families.
func (s *Server) superCommandFamilies(w http.ResponseWriter, r *http.Request) {
	families := s.currentSuper().commandFamilies()
	if families == nil {
		families = []string{} // render [] rather than null
	}
	writeJSON(w, http.StatusOK, map[string]any{"families": families})
}

// superCommandFamilyDelete revokes one family. It is deliberately the only
// mutating command-family HTTP route: grants are created by the human approval
// flow, while this route and the CLI only list and revoke them.
func (s *Server) superCommandFamilyDelete(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Key string `json:"key"`
	}
	if !decode(w, r, &body) {
		return
	}
	if err := s.currentSuper().revokeCommandFamily(body.Key); err != nil {
		if errors.Is(err, ErrInvalidCommandFamilyKey) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		log.Printf("command families: revoke %q: %v", body.Key, err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "吊销命令族授权失败，请稍后重试"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
