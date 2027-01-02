package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	topicListPath        = "/api/super/topics"
	topicOrganizePath    = topicListPath + "/organize"
	defaultTopicLimit    = 50
	topicOrganizeTimeout = 10 * time.Second
)

type topicSummary struct {
	Topic   string     `json:"topic"`
	Entries int        `json:"entries"`
	Workers int        `json:"workers"`
	Timers  int        `json:"timers"`
	LastAt  *time.Time `json:"last_at,omitempty"`
}

type topicListResult struct {
	Topics []topicSummary `json:"topics"`
}

type topicOrganizeRequest struct {
	From    string   `json:"from,omitempty"`
	To      string   `json:"to"`
	Entries []string `json:"entries,omitempty"`
	Workers []string `json:"workers,omitempty"`
	Timers  []string `json:"timers,omitempty"`
	DryRun  bool     `json:"dry_run,omitempty"`
}

type topicOrganizeResult struct {
	From    string `json:"from,omitempty"`
	To      string `json:"to"`
	Entries int    `json:"entries"`
	Workers int    `json:"workers"`
	Timers  int    `json:"timers"`
	Tasks   int    `json:"tasks,omitempty"`
	DryRun  bool   `json:"dry_run"`
}

func (req *topicOrganizeRequest) validate() error {
	req.From = strings.TrimSpace(req.From)
	hasIDs := len(req.Entries)+len(req.Workers)+len(req.Timers) > 0
	if (req.From != "") == hasIDs {
		return errors.New("specify either from or one or more entry, worker, or timer IDs")
	}
	to := oneLine(req.To)
	if to == "" {
		return errors.New("to must be a non-empty topic")
	}
	if n := utf8.RuneCountInString(to); n > topicMaxRunes {
		return fmt.Errorf("topic is too long (%d chars, max %d)", n, topicMaxRunes)
	}
	req.To = to
	for _, ids := range [][]string{req.Entries, req.Workers, req.Timers} {
		for i, id := range ids {
			ids[i] = strings.TrimSpace(id)
			if ids[i] == "" {
				return errors.New("entry, worker, and timer IDs must be non-empty")
			}
		}
	}
	return nil
}

var errTopicTargetNotFound = errors.New("topic target not found")

func (s *Server) superTopicList(w http.ResponseWriter, r *http.Request) {
	limit := defaultTopicLimit
	if q := r.URL.Query(); q.Has("limit") {
		var err error
		limit, err = strconv.Atoi(q.Get("limit"))
		if err != nil || limit < 1 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "limit must be a positive integer"})
			return
		}
	}
	topics, err := s.currentSuper().listTopics(r.Context(), limit)
	if err != nil {
		log.Printf("list topics: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not list topics"})
		return
	}
	writeJSON(w, http.StatusOK, topicListResult{Topics: topics})
}

func (s *Server) superTopicOrganize(w http.ResponseWriter, r *http.Request) {
	var req topicOrganizeRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.Decode(new(json.RawMessage)) != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if err := req.validate(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	result, err := s.currentSuper().organizeTopics(r.Context(), req)
	switch {
	case errors.Is(err, errTopicTargetNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, context.DeadlineExceeded):
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "topic organization timed out"})
	case err != nil:
		log.Printf("organize topics: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not organize topics"})
	default:
		writeJSON(w, http.StatusOK, result)
	}
}

func (sp *Super) listTopics(ctx context.Context, limit int) ([]topicSummary, error) {
	if sp == nil || sp.db == nil {
		return nil, errors.New("topic store is unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, topicOrganizeTimeout)
	defer cancel()
	sp.mu.Lock()
	defer sp.mu.Unlock()
	tx, err := sp.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	inv := topicInventory{workers: map[string]topicRow{}, timers: map[string]topicRow{}}
	if err := sp.readTopicOwnersTx(tx, &inv); err != nil {
		return nil, err
	}
	stored, err := sp.countTopicEntriesTx(tx)
	if err != nil {
		return nil, err
	}
	byTopic := map[string]*topicSummary{}
	get := func(name string) *topicSummary {
		row := byTopic[name]
		if row == nil {
			row = &topicSummary{Topic: name}
			byTopic[name] = row
		}
		return row
	}
	note := func(row topicRow) {
		if row.at.IsZero() {
			return
		}
		at := row.at.UTC()
		cur := get(row.topic)
		if cur.LastAt == nil || at.After(*cur.LastAt) {
			cur.LastAt = &at
		}
	}
	for _, group := range stored {
		get(group.topic).Entries += group.count
		note(topicRow{topic: group.topic, at: group.latest})
	}
	counted := make(map[string]bool, len(sp.st.Entries))
	for i := len(sp.st.Entries) - 1; i >= 0; i-- {
		e := sp.st.Entries[i]
		if e == nil || e.ID == "" || counted[e.ID] {
			continue
		}
		counted[e.ID] = true
		get(e.Topic).Entries++
		note(topicRow{topic: e.Topic, at: e.At})
	}
	for _, row := range inv.workers {
		get(row.topic).Workers++
		note(row)
	}
	for _, row := range inv.timers {
		get(row.topic).Timers++
		note(row)
	}
	out := make([]topicSummary, 0, len(byTopic))
	for _, row := range byTopic {
		out = append(out, *row)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.LastAt == nil) != (b.LastAt == nil) {
			return a.LastAt != nil
		}
		if a.LastAt != nil && b.LastAt != nil && !a.LastAt.Equal(*b.LastAt) {
			return a.LastAt.After(*b.LastAt)
		}
		return a.Topic < b.Topic
	})
	return out[:min(len(out), limit)], nil
}

type topicEntryCount struct {
	topic  string
	count  int
	latest time.Time
}

const (
	topicTaggedCountQuery = `SELECT data->>'topic', count(*), max(at) FROM entries
		WHERE data->>'topic' IS NOT NULL AND id NOT IN (SELECT value FROM json_each(?))
		GROUP BY data->>'topic'`
	topicUntaggedLatestQuery = `SELECT at FROM entries
		WHERE COALESCE(data->>'topic', '') = '' AND id NOT IN (SELECT value FROM json_each(?))
		ORDER BY at DESC LIMIT 1`
)

// countTopicEntriesTx counts the stored entries of each topic, leaving out
// those in memory, whose copies win. Listing runs under sp.mu, so tagged rows
// come from the topic index and the rest from a count, without parsing them all.
func (sp *Super) countTopicEntriesTx(tx *sql.Tx) ([]topicEntryCount, error) {
	ids := make([]string, 0, len(sp.st.Entries))
	for _, e := range sp.st.Entries {
		if e != nil && e.ID != "" {
			ids = append(ids, e.ID)
		}
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	inMemory := string(raw)
	var untagged topicEntryCount
	if err := tx.QueryRow(`SELECT (SELECT count(*) FROM entries) -
		(SELECT count(*) FROM entries WHERE id IN (SELECT value FROM json_each(?)))`, inMemory).Scan(&untagged.count); err != nil {
		return nil, err
	}
	var out []topicEntryCount
	rows, err := tx.Query(topicTaggedCountQuery, inMemory)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var group topicEntryCount
		var latest int64
		if err := rows.Scan(&group.topic, &group.count, &latest); err != nil {
			return nil, err
		}
		if group.topic == "" {
			continue
		}
		group.latest = topicTime(latest)
		untagged.count -= group.count
		out = append(out, group)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if untagged.count == 0 {
		return out, nil
	}
	var latest int64
	if err := tx.QueryRow(topicUntaggedLatestQuery, inMemory).Scan(&latest); err != nil {
		return nil, err
	}
	untagged.latest = topicTime(latest)
	return append(out, untagged), nil
}
