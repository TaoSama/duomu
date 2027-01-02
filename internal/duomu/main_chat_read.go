package duomu

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
)

type mainChatRead struct {
	ID          string `json:"id"`
	Latest      string `json:"latest"`
	FirstUnread string `json:"first_unread"`
	Unread      int    `json:"unread"`
}

const mainChatReadKey = "main_chat_read"
const mainChatMessages = `FROM entries WHERE thread IN ('', ?) AND data->>'role' IN ('user', 'collie') AND COALESCE(data->>'removed', 0) = 0`

func isMainChatMessage(e *Entry) bool {
	return !e.Removed && (e.Thread == mainThread || e.Thread == "") && (e.Role == "user" || e.Role == "collie")
}

func chatEntryID(n int64) string {
	if n == 0 {
		return ""
	}
	return "e" + strconv.FormatInt(n, 10)
}

func readMainChat(db *sql.DB, cursor int64) (mainChatRead, error) {
	var first, latest int64
	view := mainChatRead{ID: chatEntryID(cursor)}
	err := db.QueryRow(`SELECT COUNT(*), COALESCE(MIN(n), 0), COALESCE(MAX(n), 0) `+mainChatMessages+` AND n > ?`,
		mainThread, cursor).Scan(&view.Unread, &first, &latest)
	view.FirstUnread = chatEntryID(first)
	view.Latest = chatEntryID(max(cursor, latest))
	return view, err
}

func persistMainChatCursor(db *sql.DB, cursor int64) error {
	_, err := db.Exec(`INSERT INTO kv(k, v) VALUES(?, ?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`,
		mainChatReadKey, cursor)
	return err
}

func loadMainChatRead(db *sql.DB) (mainChatRead, error) {
	var cursor int64
	err := db.QueryRow(`SELECT v FROM kv WHERE k = ?`, mainChatReadKey).Scan(&cursor)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// Histories created before read tracking start at the latest message.
		err = db.QueryRow(`SELECT COALESCE((SELECT n `+mainChatMessages+` ORDER BY n DESC LIMIT 1), 0)`,
			mainThread).Scan(&cursor)
		if err != nil {
			return mainChatRead{}, err
		}
		return mainChatRead{ID: chatEntryID(cursor), Latest: chatEntryID(cursor)}, persistMainChatCursor(db, cursor)
	case err != nil:
		return mainChatRead{}, err
	default:
		return readMainChat(db, cursor)
	}
}

var errInvalidChatCursor = errors.New("id must be a main chat message")

// advanceMainChatReadLocked requires sp.mu and publishes only a durable advance.
func (sp *Super) advanceMainChatReadLocked(id string) error {
	n := idNum(id)
	if n <= 0 || id != chatEntryID(n) || n > idNum(sp.mainRead.Latest) {
		return errInvalidChatCursor
	}
	if e, _ := sp.entryLocked(id); e != nil {
		if !isMainChatMessage(e) {
			return errInvalidChatCursor
		}
	} else {
		var exists bool
		if err := sp.db.QueryRow(`SELECT EXISTS(SELECT 1 `+mainChatMessages+` AND id = ?)`, mainThread, id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return errInvalidChatCursor
		}
	}
	if n <= idNum(sp.mainRead.ID) {
		return nil
	}
	// Replies may still be buffered. Persist them before advancing so the
	// cursor always points to an entry that survives a restart.
	if err := sp.flushLocked(); err != nil {
		return fmt.Errorf("persist chat: %w", err)
	}
	view, err := readMainChat(sp.db, n)
	if err != nil {
		return err
	}
	if err := persistMainChatCursor(sp.db, n); err != nil {
		return err
	}
	sp.mainRead = view
	sp.notifySubscribersLocked()
	return nil
}

func (s *Server) superRead(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if r.Method == http.MethodPost && !decode(w, r, &body) {
		return
	}
	sp := s.currentSuper()
	sp.mu.Lock()
	var err error
	if r.Method == http.MethodPost {
		err = sp.advanceMainChatReadLocked(body.ID)
	}
	view := sp.mainRead
	sp.mu.Unlock()
	switch {
	case errors.Is(err, errInvalidChatCursor):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case err != nil:
		log.Printf("save main chat read cursor: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save read cursor"})
	default:
		writeJSON(w, http.StatusOK, view)
	}
}
