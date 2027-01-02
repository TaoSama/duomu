package duomu

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

type larkThreadSummary struct {
	Name    string    `json:"name"`
	IsTopic bool      `json:"is_topic,omitempty"`
	From    string    `json:"from,omitempty"`
	At      time.Time `json:"at,omitzero"`
}

type larkThreadMessage struct {
	From string    `json:"from"`
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

// Requests stored before LarkText include a chat header, and may carry the
// dedicated worker brief and a block of context. Only show the request itself.
var larkRequestHeader = regexp.MustCompile(`^\[飞书 · [^\n]*? [0-9]{2}:[0-9]{2}\] `)

func larkThreadText(t *Trigger) string {
	if t.LarkText != "" {
		return t.LarkText
	}
	text := t.Text
	if strings.HasPrefix(text, convBriefStart) {
		_, text, _ = strings.Cut(text, convRequestSep)
	}
	header := larkRequestHeader.FindStringIndex(text)
	if header == nil {
		return ""
	}
	text, _, _ = strings.Cut(text[header[1]:], "\n"+extContextHeader)
	return strings.TrimSpace(text)
}

func larkThreadSender(t *Trigger) string {
	switch t.From {
	case "you":
		return "你"
	case "":
		return "飞书"
	default:
		return t.From
	}
}

type larkThreadKey struct{ id, conv, root, source string }

func (s *Server) larkThreadSummaries(threads []Thread) map[string]larkThreadSummary {
	curSup := s.currentSuper()
	extHost := s.currentExt()
	out := map[string]larkThreadSummary{}
	var keys []larkThreadKey
	for _, th := range threads {
		ext, convID, ok := channelOf(th.ID)
		if !ok || !isLarkExtension(ext) {
			continue
		}
		keys = append(keys, larkThreadKey{th.ID, convID, topicOf(th.ID), extThreadPrefix + ext})
	}
	meta, err := larkThreadMetadata(curSup.db, keys)
	if err != nil {
		log.Printf("lark thread metadata: %v", err)
	}
	for _, key := range keys {
		conv, _ := extHost.store.conv(key.conv)
		conv = extHost.displayConversation(conv)
		view := larkThreadSummary{Name: cmp.Or(conv.Name, "飞书会话"), IsTopic: key.root != ""}
		first, root := meta[key.id].first, meta[key.id].root
		if first != nil && (conv.Kind == chatGroup || view.IsTopic) {
			view.From = larkThreadSender(first)
		}
		if root != nil && (first == nil || key.root != first.Ref) {
			view.From = cmp.Or(root.SenderName, view.From)
			if root.Mine {
				view.From = "你"
			}
		}
		out[key.id] = view
	}
	latest, err := larkThreadTimes(curSup.db, keys)
	if err != nil {
		log.Printf("lark thread latest message: %v", err)
	}
	for id, at := range latest {
		view := out[id]
		view.At = at
		out[id] = view
	}
	return out
}

type larkThreadMeta struct {
	first *Trigger
	root  *InboxMsg
}

// larkThreadSelection builds a VALUES clause for a nonempty set of keys.
func larkThreadSelection(keys []larkThreadKey) (string, []any) {
	args := make([]any, 0, 4*len(keys)+3)
	for _, key := range keys {
		args = append(args, key.id, key.conv, key.root, key.source)
	}
	return `WITH selected(thread, conv, root, source) AS (VALUES (?, ?, ?, ?)` + strings.Repeat(", (?, ?, ?, ?)", len(keys)-1) + ")", args
}

func larkThreadMetadata(db *sql.DB, keys []larkThreadKey) (map[string]larkThreadMeta, error) {
	out := make(map[string]larkThreadMeta, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	selected, args := larkThreadSelection(keys)
	query := selected + `
		SELECT s.thread, t.data, m.data
		FROM selected s
		LEFT JOIN triggers t ON t.id = (
			SELECT id FROM triggers WHERE thread = s.thread AND source = s.source ORDER BY n LIMIT 1
		)
		LEFT JOIN ext_msgs m ON m.conv = s.conv AND m.id = NULLIF(s.root, '')`
	rows, err := db.Query(query, args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var request, message sql.NullString
		if err := rows.Scan(&id, &request, &message); err != nil {
			return out, err
		}
		var meta larkThreadMeta
		if request.Valid {
			var first Trigger
			if err := json.Unmarshal([]byte(request.String), &first); err != nil {
				log.Printf("lark thread first request: %v", err)
			} else {
				meta.first = &first
			}
		}
		if message.Valid {
			var root InboxMsg
			if err := json.Unmarshal([]byte(message.String), &root); err != nil {
				log.Printf("lark thread root message: %v", err)
			} else {
				meta.root = &root
			}
		}
		out[id] = meta
	}
	return out, rows.Err()
}

// larkThreadTimes projects timestamps for the same window of requests and sent
// replies shown by the detail route. The polling path only needs their maximum,
// and compares the RFC3339 values as time.Time to preserve offsets and precision.
func larkThreadTimes(db *sql.DB, keys []larkThreadKey) (map[string]time.Time, error) {
	latest := make(map[string]time.Time, len(keys))
	if len(keys) == 0 {
		return latest, nil
	}
	selected, args := larkThreadSelection(keys)
	args = append(args, showThreadPage, extproto.DeliverySent, showThreadPage)
	// Search sends by conversation and time, even when the state index is cheaper on paper.
	query := selected + `,
		recent AS MATERIALIZED (
			SELECT s.thread, t.id, t.at, json_extract(t.data, '$.at') AS stamp,
				NULLIF(json_extract(t.data, '$.ref'), '') AS message
			FROM selected s JOIN triggers t ON t.id IN (
				SELECT id FROM triggers WHERE thread = s.thread AND source = s.source ORDER BY n DESC LIMIT ?
			)
		)
		SELECT thread, stamp FROM recent
		UNION ALL
		SELECT s.thread, COALESCE(NULLIF(json_extract(o.data, '$.done_at'), '0001-01-01T00:00:00Z'), json_extract(o.data, '$.at'))
		FROM selected s JOIN ext_outbox o ON o.ref IN (
			SELECT ref FROM ext_outbox INDEXED BY ext_outbox_conv
			WHERE conv = s.conv AND state = ?
				AND at >= (SELECT MIN(at) FROM recent WHERE thread = s.thread)
				AND (NULLIF(json_extract(data, '$.reply_to'), '') = NULLIF(s.root, '')
					OR NULLIF(json_extract(data, '$.reply_to'), '') IN (SELECT message FROM recent WHERE thread = s.thread)
					OR json_extract(data, '$.trigger') IN (SELECT id FROM recent WHERE thread = s.thread))
			ORDER BY at DESC LIMIT ?
		)`
	rows, err := db.Query(query, args...)
	if err != nil {
		return latest, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var stamp sql.NullString
		if err := rows.Scan(&id, &stamp); err != nil {
			return latest, err
		}
		if !stamp.Valid {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, stamp.String)
		if err != nil {
			return latest, fmt.Errorf("parse thread time: %w", err)
		}
		if at.After(latest[id]) {
			latest[id] = at
		}
	}
	return latest, rows.Err()
}

func (s *Server) larkThreadMessages(key larkThreadKey) ([]larkThreadMessage, error) {
	var requests []*Trigger
	if err := loadRows(s.currentSuper().db, `SELECT data FROM triggers WHERE thread = ? AND source = ? ORDER BY n DESC LIMIT ?`,
		func(t *Trigger) { requests = append(requests, t) }, key.id, key.source, showThreadPage); err != nil {
		return nil, err
	}
	out := make([]larkThreadMessage, 0, len(requests))
	if len(requests) == 0 {
		return out, nil
	}
	refs := []string{key.root}
	ids := make([]string, 0, len(requests))
	since := requests[0].At
	for _, t := range requests {
		if t.Ref != "" {
			refs = append(refs, t.Ref)
		}
		ids = append(ids, t.ID)
		if t.At.Before(since) {
			since = t.At
		}
		if text := larkThreadText(t); text != "" {
			out = append(out, larkThreadMessage{From: larkThreadSender(t), At: t.At, Text: text})
		}
	}
	// An outbox item belongs to this thread only if it replies to its root
	// or one of its requests. A group can have several threads at once.
	args := []any{key.conv, extproto.DeliverySent, since.Unix()}
	args = append(args, toAny(refs)...)
	args = append(args, toAny(ids)...)
	args = append(args, showThreadPage)
	q := `SELECT data FROM ext_outbox WHERE conv = ? AND state = ? AND at >= ?
		AND (NULLIF(json_extract(data, '$.reply_to'), '') IN (?` + strings.Repeat(",?", len(refs)-1) +
		`) OR json_extract(data, '$.trigger') IN (?` + strings.Repeat(",?", len(ids)-1) + `))
		ORDER BY at DESC LIMIT ?`
	err := loadRows(s.currentExt().store.db, q, func(o *OutboxItem) {
		text := strings.TrimSpace(strings.TrimSuffix(o.Text, "\n\n"+o.Footer))
		if text == "" {
			return
		}
		at := o.DoneAt
		if at.IsZero() {
			at = o.At
		}
		out = append(out, larkThreadMessage{From: aiSender, At: at, Text: text})
	}, args...)
	slices.SortStableFunc(out, func(a, b larkThreadMessage) int { return a.At.Compare(b.At) })
	return out, err
}

func (s *Server) inboxLarkThread(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	ext, conv, ok := channelOf(id)
	sup := s.currentSuper()
	sup.mu.Lock()
	th := sup.st.Threads[id]
	sup.mu.Unlock()
	if !ok || !isLarkExtension(ext) || th == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "没有这条飞书线程"})
		return
	}
	messages, err := s.larkThreadMessages(larkThreadKey{id, conv, topicOf(id), extThreadPrefix + ext})
	if err != nil {
		log.Printf("lark thread messages: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "加载线程消息失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": messages})
}
