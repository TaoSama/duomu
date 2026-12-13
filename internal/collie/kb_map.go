package collie

import (
	"net/http"
	"regexp"
	"strings"
)

// The knowledge map reads every topic's points in one request. Points are not
// stored as rows: each archive's contribution to a topic is the deterministic
// topic_summary.md rendering of its points, so the map parses those
// contributions back. Parsing per contribution (instead of the merged summary)
// keeps which archive each point came from.

// kbMapContributionsPerTopic mirrors the merged summary's window
// (kbGeneratedSummary), so the map and the topic page show the same points.
const kbMapContributionsPerTopic = 12

// kbPointKindByLabel inverts the labels topic_summary.md writes.
var kbPointKindByLabel = map[string]string{
	"概念": "concept", "决定": "decision", "做法": "practice",
	"避坑": "pitfall", "事实": "fact", "待决": "question",
}

var (
	kbPointLineRe = regexp.MustCompile(`^- 【([^】]+)】(.*)$`)
	kbPointWhenRe = regexp.MustCompile(` · (\d{4}-\d{2}-\d{2})$`)
	kbPointWhyRe  = regexp.MustCompile(`（([^（）]*)）$`)
)

// kbPathSeparator is how topic_summary.md joins a point's path in a heading.
const kbPathSeparator = " › "

type kbMapSourceRef struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type kbMapPoint struct {
	ID      string           `json:"id"`
	Path    []string         `json:"path"`
	Kind    string           `json:"kind"`
	Text    string           `json:"text"`
	Why     string           `json:"why,omitempty"`
	When    string           `json:"when,omitempty"`
	Sources []kbMapSourceRef `json:"sources"`
}

type kbMapLink struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Name string `json:"name"`
}

type kbMapTopic struct {
	ID        string       `json:"id"`
	Name      string       `json:"name"`
	UpdatedAt int64        `json:"updated_at"`
	Points    []kbMapPoint `json:"points"`
	// Links names the archives the points cite, so the panel shows sources by title.
	Links []kbMapLink `json:"links"`
}

// parseKBTopicContribution reads one topic_summary.md rendering back into
// points. A text that itself ends in a full-width parenthesis and has no
// reason is read as text plus reason; the rendering does not escape it.
func parseKBTopicContribution(body string) []KBPoint {
	var out []KBPoint
	var path []string
	for _, raw := range strings.Split(body, "\n") {
		line := strings.TrimSpace(raw)
		if heading, ok := strings.CutPrefix(line, "## "); ok {
			path = nil
			for _, part := range strings.Split(heading, kbPathSeparator) {
				if part = strings.TrimSpace(part); part != "" {
					path = append(path, part)
				}
			}
			continue
		}
		m := kbPointLineRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		kind, ok := kbPointKindByLabel[m[1]]
		if !ok {
			continue
		}
		point := KBPoint{Kind: kind, Path: append([]string(nil), path...)}
		rest := m[2]
		if w := kbPointWhenRe.FindStringSubmatchIndex(rest); w != nil {
			point.When, rest = rest[w[2]:w[3]], rest[:w[0]]
		}
		if w := kbPointWhyRe.FindStringSubmatchIndex(rest); w != nil && w[0] > 0 {
			point.Why, rest = strings.TrimSpace(rest[w[2]:w[3]]), rest[:w[0]]
		}
		if point.Text = strings.TrimSpace(rest); point.Text != "" {
			out = append(out, point)
		}
	}
	return out
}

// kbMapTopics returns every visible topic with its points. The same point
// from several archives is one point citing each of them; the newest
// archive's reason and day win.
func (s *Server) kbMapTopics() ([]kbMapTopic, error) {
	topicRows, err := s.sup.db.Query(`SELECT object_id,title,updated_at FROM kb_objects
		WHERE kind=? AND status IN (?,?) ORDER BY updated_at DESC LIMIT ?`,
		kbKindTopic, kbObjectActive, kbObjectFading, kbFolderMaxEntries)
	if err != nil {
		return nil, err
	}
	topics := []kbMapTopic{}
	index := map[string]int{}
	for topicRows.Next() {
		var t kbMapTopic
		if err := topicRows.Scan(&t.ID, &t.Name, &t.UpdatedAt); err != nil {
			topicRows.Close()
			return nil, err
		}
		t.Points, t.Links = []kbMapPoint{}, []kbMapLink{}
		index[t.ID] = len(topics)
		topics = append(topics, t)
	}
	if err := topicRows.Close(); err != nil {
		return nil, err
	}
	if err := topicRows.Err(); err != nil {
		return nil, err
	}
	// Each topic's newest contributions only; the bodies past the window never leave SQLite.
	rows, err := s.sup.db.Query(`SELECT node_id, source_id, kind, title, body FROM (
		SELECT g.node_id, o.object_id AS source_id, o.kind, o.title, g.body,
			ROW_NUMBER() OVER (PARTITION BY g.node_id ORDER BY o.updated_at DESC, o.object_id) AS rn
		FROM kb_generated g
		JOIN kb_objects n ON n.object_id=g.node_id
		JOIN kb_objects o ON o.object_id=g.source_id
		JOIN kb_links l ON l.from_id=g.node_id AND l.to_id=g.source_id
			AND l.relation=? AND l.state=?
		WHERE n.kind=? AND n.status IN (?,?) AND o.status IN (?,?)
			AND (o.expire_at=0 OR o.expire_at>unixepoch()))
		WHERE rn<=? ORDER BY node_id, rn`,
		kbDerivedLinkRelation, kbLinkActive, kbKindTopic, kbObjectActive, kbObjectFading,
		kbObjectActive, kbObjectFading, kbMapContributionsPerTopic)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	pointAt := map[string]int{}
	linked := map[string]bool{}
	for rows.Next() {
		var nodeID, sourceID, sourceKind, sourceTitle, body string
		if err := rows.Scan(&nodeID, &sourceID, &sourceKind, &sourceTitle, &body); err != nil {
			return nil, err
		}
		i, ok := index[nodeID]
		if !ok {
			continue
		}
		topic := &topics[i]
		// Only archives the sources list names are cited, as there.
		named := kbRawKinds[sourceKind]
		if named && !linked[nodeID+"\x00"+sourceID] {
			linked[nodeID+"\x00"+sourceID] = true
			topic.Links = append(topic.Links, kbMapLink{Kind: sourceKind, ID: sourceID, Name: sourceTitle})
		}
		for _, p := range parseKBTopicContribution(body) {
			id := kbHash(nodeID, strings.Join(p.Path, "/"), p.Text)
			at, seen := pointAt[id]
			if !seen {
				at = len(topic.Points)
				pointAt[id] = at
				path := p.Path
				if path == nil {
					path = []string{}
				}
				topic.Points = append(topic.Points, kbMapPoint{
					ID: id, Path: path, Kind: p.Kind, Text: p.Text, Why: p.Why, When: p.When,
					Sources: []kbMapSourceRef{},
				})
			}
			if named {
				topic.Points[at].Sources = append(topic.Points[at].Sources, kbMapSourceRef{Kind: sourceKind, ID: sourceID})
			}
		}
	}
	return topics, rows.Err()
}

func (s *Server) kbMap(w http.ResponseWriter, _ *http.Request) {
	topics, err := s.kbMapTopics()
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"topics": topics})
}
