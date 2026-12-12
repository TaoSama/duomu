package collie

import (
	"context"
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
	topics, err := s.sup.listTopics(r.Context(), limit)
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
	result, err := s.sup.organizeTopics(r.Context(), req)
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
	inv, err := sp.readTopicInventoryTx(tx)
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
	for _, row := range inv.entries {
		get(row.topic).Entries++
		note(row)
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
