package duomu

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
)

// Saved prompt templates are the human's reusable composer snippets, shared by
// every browser and device through the hub. Like prompt history they own one
// kv row instead of a Settings field, so saves never fight settings writes
// and the blob stays bounded.
const (
	savedPromptsKVKey        = "saved_prompts"
	maxSavedPrompts          = 32
	maxSavedPromptTitleRunes = 60
	maxSavedPromptTextRunes  = 4000

	savedPromptActionSave   = "save"
	savedPromptActionDelete = "delete"
)

// savedPrompt is one stored template. ID is a random token minted on create
// and kept stable across updates.
type savedPrompt struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Text  string `json:"text"`
}

// loadSavedPrompts returns the stored array, newest first. A missing row is an
// empty list. A present row that is not a JSON array (null or an object) is an
// error: callers must not treat it as empty or overwrite it.
func (sp *Super) loadSavedPrompts() ([]savedPrompt, error) {
	if sp.db == nil {
		return []savedPrompt{}, nil
	}
	var raw string
	if err := sp.db.QueryRow(`SELECT v FROM kv WHERE k=?`, savedPromptsKVKey).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return []savedPrompt{}, nil
		}
		return nil, err
	}
	trimmed := bytes.TrimSpace([]byte(raw))
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, errors.New("saved prompts row is not a JSON array")
	}
	var items []savedPrompt
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil, err
	}
	if items == nil {
		items = []savedPrompt{}
	}
	return items, nil
}

// writeSavedPromptsLocked persists the whole array with the same kv upsert
// style as prompt history. The caller holds sp.mu.
func (sp *Super) writeSavedPromptsLocked(items []savedPrompt) error {
	if sp.db == nil {
		return nil
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return err
	}
	_, err = sp.db.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`,
		savedPromptsKVKey, string(raw))
	return err
}

// normalizeSavedPrompt trims the fields and enforces the rune bounds. Titles
// are optional; the text is required after trimming outer whitespace.
func normalizeSavedPrompt(title, text string) (savedPrompt, error) {
	trimmedTitle := strings.TrimSpace(title)
	if len([]rune(trimmedTitle)) > maxSavedPromptTitleRunes {
		return savedPrompt{}, fmt.Errorf("title must be at most %d characters", maxSavedPromptTitleRunes)
	}
	trimmedText := strings.TrimSpace(text)
	if trimmedText == "" {
		return savedPrompt{}, errors.New("text is required")
	}
	if len([]rune(trimmedText)) > maxSavedPromptTextRunes {
		return savedPrompt{}, fmt.Errorf("text must be at most %d characters", maxSavedPromptTextRunes)
	}
	return savedPrompt{Title: trimmedTitle, Text: trimmedText}, nil
}

func (s *Server) superSavedPromptsGet(w http.ResponseWriter, r *http.Request) {
	items, err := s.currentSuper().loadSavedPrompts()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// superSavedPrompts handles both mutations through one endpoint. Every POST
// must carry the full snapshot the client last saw as "expected" (an explicit
// [] is a valid empty snapshot). load/compare/mutate/write all happen under
// sp.mu, so two requests built from the same snapshot can never both win.
func (s *Server) superSavedPrompts(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Action   string          `json:"action"`
		Expected json.RawMessage `json:"expected"`
		ID       string          `json:"id"`
		Title    string          `json:"title"`
		Text     string          `json:"text"`
	}
	if !decode(w, r, &body) {
		return
	}
	expectedRaw := bytes.TrimSpace(body.Expected)
	if len(expectedRaw) == 0 || string(expectedRaw) == "null" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "expected snapshot is required"})
		return
	}
	var expected []savedPrompt
	if err := json.Unmarshal(expectedRaw, &expected); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid expected snapshot"})
		return
	}

	sp := s.currentSuper()
	sp.mu.Lock()
	status, payload := func() (int, map[string]any) {
		defer sp.mu.Unlock()

		current, err := sp.loadSavedPrompts()
		if err != nil {
			return http.StatusInternalServerError, map[string]any{"error": err.Error()}
		}
		if !reflect.DeepEqual(expected, current) {
			return http.StatusConflict, map[string]any{"items": current}
		}

		switch body.Action {
		case savedPromptActionSave:
			saved, err := normalizeSavedPrompt(body.Title, body.Text)
			if err != nil {
				return http.StatusBadRequest, map[string]any{"error": err.Error()}
			}
			id := strings.TrimSpace(body.ID)
			var items []savedPrompt
			if id == "" {
				if len(current) >= maxSavedPrompts {
					return http.StatusBadRequest, map[string]any{
						"error": fmt.Sprintf("at most %d saved prompts", maxSavedPrompts),
					}
				}
				saved.ID = randomToken()
				items = append([]savedPrompt{saved}, current...)
			} else {
				idx := slices.IndexFunc(current, func(p savedPrompt) bool { return p.ID == id })
				if idx < 0 {
					return http.StatusNotFound, map[string]any{"error": "no saved prompt " + id}
				}
				saved.ID = id
				current[idx] = saved
				items = current
			}
			if err := sp.writeSavedPromptsLocked(items); err != nil {
				return http.StatusInternalServerError, map[string]any{"error": err.Error()}
			}
			return http.StatusOK, map[string]any{"items": items}

		case savedPromptActionDelete:
			id := strings.TrimSpace(body.ID)
			if id == "" {
				return http.StatusBadRequest, map[string]any{"error": "id is required"}
			}
			idx := slices.IndexFunc(current, func(p savedPrompt) bool { return p.ID == id })
			if idx < 0 {
				return http.StatusNotFound, map[string]any{"error": "no saved prompt " + id}
			}
			items := append(current[:idx], current[idx+1:]...)
			if len(items) == 0 {
				items = []savedPrompt{}
			}
			if err := sp.writeSavedPromptsLocked(items); err != nil {
				return http.StatusInternalServerError, map[string]any{"error": err.Error()}
			}
			return http.StatusOK, map[string]any{"items": items}

		default:
			return http.StatusBadRequest, map[string]any{"error": "unknown action " + body.Action}
		}
	}()
	writeJSON(w, status, payload)
}
