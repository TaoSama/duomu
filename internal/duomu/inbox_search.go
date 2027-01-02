package duomu

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strings"
)

func (s *Server) inboxSearch(w http.ResponseWriter, r *http.Request) {
	extHost := s.currentExt()
	query := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	account := extHost.larkAccountID()
	matches, err := extHost.store.searchMessages(r.Context(), query, account)
	if err != nil {
		log.Printf("inbox: search messages: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "未能搜索收件箱消息"})
		return
	}
	writeJSON(w, http.StatusOK, map[string][]string{"matches": matches})
}

const inboxSearchScope = `
		FROM ext_msgs m JOIN ext_convs c ON c.id = m.conv
		WHERE ` + inboxSearchVisible

const inboxSearchVisible = `CASE WHEN json_extract(c.data, '$.kind') = 'doc' THEN
			json_extract(c.data, '$.doc_alias') IS NULL
			AND (json_extract(c.data, '$.doc_source') IS NULL OR json_extract(c.data, '$.doc_source.account') = ?)
		ELSE json_extract(c.data, '$.on') = 1 OR json_extract(m.data, '$.ref') <> '' END`

func (st *extStore) searchMessages(ctx context.Context, query, docAccount string) ([]string, error) {
	if query == "" {
		return []string{}, nil
	}
	return st.searchCache.search(ctx, st.db, inboxSearchKey{query: query, docAccount: docAccount})
}

// searchMessageRows is the action path, which returns complete matching rows
// within one extension. The HTTP search's visibility rules still apply.
func (st *extStore) searchMessageRows(ctx context.Context, ext, query, docAccount string, limit int) ([]InboxMsg, error) {
	matches := []InboxMsg{}
	if query == "" {
		return matches, nil
	}
	const match = `
		AND instr(lower(COALESCE(json_extract(m.data, '$.text'), '') || ' ' ||
			COALESCE(json_extract(m.data, '$.sender_name'), '')), ?) > 0
		LIMIT ?`
	rows, err := st.db.QueryContext(ctx, `SELECT m.data`+inboxSearchScope+` AND c.ext = ?`+match, docAccount, ext, query, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var m InboxMsg
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, err
		}
		matches = append(matches, m)
	}
	return matches, rows.Err()
}
