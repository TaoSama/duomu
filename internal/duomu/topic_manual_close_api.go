package duomu

import (
	"errors"
	"net/http"
	"strings"
)

// Manual topic close endpoints. The close itself and its undo are committed
// synchronously, so the browser's five-second undo is a real persisted
// rollback rather than a front-end-only state flip.

// errManualCloseValidation marks a bad request (unknown/empty topic); any other
// error from the transaction layer is a storage failure and must surface as 503.
var errManualCloseValidation = errors.New("manual close validation failed")

func (s *Server) superTopicClose(w http.ResponseWriter, r *http.Request) {
	name, ok := topicNameFromBody(w, r)
	if !ok {
		return
	}
	sp := s.currentSuper()
	// Deferred unlock keeps sp.mu released even if the locked section panics:
	// the net/http recovery would otherwise leave the hub mutex held forever.
	sp.mu.Lock()
	defer sp.mu.Unlock()
	changed, err := sp.closeTopicLocked(name)
	if err == nil && changed {
		sp.notifySubscribersLocked()
	}
	if err != nil {
		writeManualCloseError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "changed": changed})
}

func (s *Server) superTopicReopen(w http.ResponseWriter, r *http.Request) {
	name, ok := topicNameFromBody(w, r)
	if !ok {
		return
	}
	sp := s.currentSuper()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	changed, err := sp.reopenTopicLocked(name)
	if err == nil && changed {
		sp.notifySubscribersLocked()
	}
	if err != nil {
		writeManualCloseError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "changed": changed})
}

func (s *Server) superTopicUndoClose(w http.ResponseWriter, r *http.Request) {
	name, ok := topicNameFromBody(w, r)
	if !ok {
		return
	}
	sp := s.currentSuper()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	changed, err := sp.undoCloseTopicLocked(name)
	if err == nil && changed {
		sp.notifySubscribersLocked()
	}
	if err != nil {
		writeManualCloseError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "changed": changed})
}

func writeManualCloseError(w http.ResponseWriter, err error) {
	if errors.Is(err, errManualCloseValidation) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	queuedWriteError(w, err)
}

func topicNameFromBody(w http.ResponseWriter, r *http.Request) (string, bool) {
	var body struct {
		Name string `json:"name"`
	}
	if !decode(w, r, &body) {
		return "", false
	}
	name := cleanTopic(strings.TrimSpace(body.Name))
	if name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "name is required"})
		return "", false
	}
	return name, true
}
