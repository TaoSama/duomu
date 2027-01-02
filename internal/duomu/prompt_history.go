package duomu

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

// Prompt history is the human's recently sent composer prompts, shared by
// every browser and device through the hub. It owns one kv row instead of a
// Settings field so its writes never fight settings saves and its size stays
// out of the settings blob.
const (
	promptHistoryKVKey      = "prompt_history"
	maxPromptHistoryEntries = 100
	// maxPromptHistoryRunes bounds a single entry: the row is read back on
	// every hub start, so pasted megabytes must not accumulate indefinitely.
	maxPromptHistoryRunes = 4000
)

// loadPromptHistory returns the stored prompts, newest first. A missing row
// is an empty history; database and decoding failures are returned unchanged.
func (sp *Super) loadPromptHistory() ([]string, error) {
	if sp.db == nil {
		return nil, nil
	}
	var raw string
	if err := sp.db.QueryRow(`SELECT v FROM kv WHERE k=?`, promptHistoryKVKey).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	var items []string
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return nil, err
	}
	return items, nil
}

// appendPromptHistory prepends text to the history, dropping consecutive
// duplicates and the oldest entries beyond the limit. The caller decides what
// counts as an empty prompt.
func (sp *Super) appendPromptHistory(text string) ([]string, error) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	items, err := sp.loadPromptHistory()
	if err != nil {
		return nil, err
	}
	if len(items) == 0 || items[0] != text {
		items = append([]string{text}, items...)
		if len(items) > maxPromptHistoryEntries {
			items = items[:maxPromptHistoryEntries]
		}
	}
	if sp.db == nil {
		return items, nil
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return nil, err
	}
	if _, err := sp.db.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`,
		promptHistoryKVKey, string(raw)); err != nil {
		return nil, err
	}
	return items, nil
}

func (s *Server) superPromptHistoryGet(w http.ResponseWriter, r *http.Request) {
	items, err := s.currentSuper().loadPromptHistory()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if items == nil {
		items = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) superPromptHistorySave(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text string `json:"text"`
	}
	if !decode(w, r, &body) {
		return
	}
	text := strings.TrimSpace(body.Text)
	if text == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "empty prompt"})
		return
	}
	if runes := []rune(text); len(runes) > maxPromptHistoryRunes {
		text = string(runes[:maxPromptHistoryRunes])
	}
	items, err := s.currentSuper().appendPromptHistory(text)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}
