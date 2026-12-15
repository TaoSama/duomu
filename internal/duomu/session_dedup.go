package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const nodeSessionLivePath = "/api/node/session-live"

// sessionLaunchLocks serializes concurrent launches/resumes for the same
// (machine, agent kind, session ID) so two processes can never open the same
// conversation concurrently.
type sessionLaunchLocks struct {
	mu     sync.Mutex
	active map[string]bool
}

func sessionLaunchKey(machine, kind, session string) string {
	k := kinds[kind]
	if k == "" {
		k = kind
	}
	return machine + "\x00" + k + "\x00" + strings.TrimSpace(session)
}

func (l *sessionLaunchLocks) tryAcquire(machine, kind, session string) (release func(), ok bool) {
	if strings.TrimSpace(session) == "" {
		return func() {}, true
	}
	key := sessionLaunchKey(machine, kind, session)
	l.mu.Lock()
	if l.active == nil {
		l.active = map[string]bool{}
	}
	if l.active[key] {
		l.mu.Unlock()
		return nil, false
	}
	l.active[key] = true
	l.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			delete(l.active, key)
			l.mu.Unlock()
		})
	}, true
}

// localSessionLive reports whether a live process on this machine already holds
// the conversation lock or registry entry for (kind, session). Returns a non-nil
// error when presence cannot be reliably verified (caller must fail closed / retry).
func (s *Server) localSessionLive(kind, session string) (live bool, reason string, err error) {
	if s == nil || strings.TrimSpace(session) == "" {
		return false, "", nil
	}
	k := kinds[kind]
	if k == "" {
		k = kind
	}
	switch k {
	case "agy":
		locked, perr := s.agyPresenceStatus(session)
		if perr != nil {
			return false, "", fmt.Errorf("probe Antigravity presence for %s: %w", session, perr)
		}
		if locked {
			return true, "Antigravity 会话已在另一个进程中运行", nil
		}
	case "claude":
		live, perr := s.claudeSessionStatus(session)
		if perr != nil {
			return false, "", fmt.Errorf("probe Claude session registry for %s: %w", session, perr)
		}
		if live {
			return true, "Claude 会话已在另一个进程中运行", nil
		}
	}
	return false, "", nil
}

// claudeSessionStatus scans Claude's session registration directories while
// distinguishing absent directories/files (free) from read/parse failures (unknown).
func (s *Server) claudeSessionStatus(session string) (bool, error) {
	var firstErr error
	for _, root := range s.claudeConfigDirs("") {
		dir := filepath.Join(root, "sessions")
		entries, err := os.ReadDir(dir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if len(b) > 1<<20 {
				continue
			}
			var r claudeReg
			if err := json.Unmarshal(b, &r); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if r.PID > 0 && r.SessionID == session && alive(r.PID) {
				return true, nil
			}
		}
	}
	return false, firstErr
}

// nodeSessionLive answers GET /api/node/session-live on a node so the hub can
// enforce single-instance session checks across machines before Spawn --resume.
func (s *Server) nodeSessionLive(w http.ResponseWriter, r *http.Request) {
	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	session := strings.TrimSpace(r.URL.Query().Get("session"))
	if kind == "" || session == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "kind and session are required"})
		return
	}
	live, reason, err := s.localSessionLive(kind, session)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"live": live, "reason": reason})
}

func (s *Server) remoteSessionLive(ctx context.Context, machine, kind, session string) (live bool, reason string, err error) {
	if s == nil || s.herdr == nil || machine == "" {
		return false, "", fmt.Errorf("remote node %q unavailable for session check", machine)
	}
	client, err := s.herdr.Client(machine)
	if err != nil {
		return false, "", fmt.Errorf("connect node %s for session check: %w", machine, err)
	}
	q := url.Values{"kind": {kind}, "session": {session}}
	rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, "http://node"+nodeSessionLivePath+"?"+q.Encode(), nil)
	if err != nil {
		return false, "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, "", fmt.Errorf("probe session on node %s: %w", machine, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, "", fmt.Errorf("node %s session check returned HTTP %d", machine, resp.StatusCode)
	}
	var out struct {
		Live   *bool  `json:"live"`
		Reason string `json:"reason"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return false, "", fmt.Errorf("decode node %s session check: %w", machine, err)
	}
	if out.Live == nil {
		return false, "", fmt.Errorf("node %s session check missing live field", machine)
	}
	return *out.Live, out.Reason, nil
}

// checkSessionLive verifies that no live herdr pane or host process on machine
// already owns (kind, session). Distinguishes live / free / unknown (err != nil):
// if target herdr or node presence cannot be confirmed, returns err so callers
// fail closed with a retryable error rather than allowing a duplicate launch.
func (s *Server) checkSessionLive(ctx context.Context, machine, kind, session string) (live bool, reason string, err error) {
	if s == nil || strings.TrimSpace(session) == "" {
		return false, "", nil
	}
	herdrKind := kinds[kind]
	if herdrKind == "" {
		herdrKind = kind
	}
	if s.herdr != nil {
		lctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		agents, answered, aerr := s.herdr.AgentsListed(lctx, machine)
		cancel()
		if aerr != nil || !answered[machine] {
			if aerr == nil {
				aerr = fmt.Errorf("machine %q did not answer agent list", machine)
			}
			return false, "", fmt.Errorf("verify live panes on %s: %w", machineLimitKey(Machine{ID: machine}), aerr)
		}
		for _, a := range agents {
			if machineOf(a.PaneID) != machine {
				continue
			}
			if deref(a.Agent) == herdrKind && workerAgentSession(a) == session {
				return true, fmt.Sprintf("会话 %s 已在终端窗格 %s 中运行", session, a.PaneID), nil
			}
		}
	}
	if herdrKind != "agy" && herdrKind != "claude" {
		return false, "", nil
	}
	if machine == "" {
		return s.localSessionLive(herdrKind, session)
	}
	return s.remoteSessionLive(ctx, machine, herdrKind, session)
}
