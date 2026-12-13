package collie

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

// The knowledge map reads every topic's points in one request. Points are not
// stored as rows: each archive's contribution to a topic is the deterministic
// topic_summary.md rendering of its points, so the map parses those
// contributions back. Parsing per contribution (instead of the merged summary)
// keeps which archive each point came from.

// kbMapContributionsPerTopic bounds kbContributionWindow, so the map and the
// topic page's summary show the same points.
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
	// Day is the day this archive confirmed the point, if it gave one.
	Day string `json:"day,omitempty"`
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
// points, for contributions stored before their points were. A text that
// itself ends in a full-width parenthesis and has no reason is read as text
// plus reason; the rendering does not escape it.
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

// kbMapTopicsWhere picks the topics the map shows, newest first.
const kbMapTopicsWhere = `kind=? AND status IN (?,?) ORDER BY updated_at DESC, object_id LIMIT ?`

var kbMapTopicsArgs = []any{kbKindTopic, kbObjectActive, kbObjectFading, kbFolderMaxEntries}

// kbContributionWindow is the window of contributions a topic shows, shared by
// the topic page's summary and the map: each node's newest distinct bodies
// (ties broken by the body), with every live archive behind them, through
// active links. nodes is an SQL expression for the node ids, with its args.
// The query defines `windowed`, one row per (node, archive), rn ranking bodies.
func kbContributionWindow(nodes string, nodeArgs ...any) (string, []any) {
	query := `WITH valid AS (
		SELECT g.node_id, g.body, g.points, o.object_id AS source_id, o.kind, o.title, o.updated_at,
			MAX(o.updated_at) OVER (PARTITION BY g.node_id, g.body) AS body_at
		FROM kb_generated g
		JOIN kb_objects o ON o.object_id=g.source_id
		JOIN kb_links l ON l.from_id=g.node_id AND l.to_id=g.source_id AND l.relation=? AND l.state=?
		WHERE o.status IN (?,?) AND (o.expire_at=0 OR o.expire_at>unixepoch()) AND g.node_id IN (` + nodes + `)
	), windowed AS (
		SELECT * FROM (SELECT *, DENSE_RANK() OVER (PARTITION BY node_id ORDER BY body_at DESC, body) AS rn FROM valid)
		WHERE rn<=?
	) `
	args := append([]any{kbDerivedLinkRelation, kbLinkActive, kbObjectActive, kbObjectFading}, nodeArgs...)
	return query, append(args, kbMapContributionsPerTopic)
}

// kbContributionPoints reads one contribution's points with the keys each
// is looked up by and registered under: the stored points when the
// contribution has them, else its rendering parsed back. A parsed line keys
// on itself as written ("l:"), since a text ending in a parenthesis cannot be
// told from a reason. A stored point keys on its text ("s:") and also answers
// to its written form ("w:"), so an older rendering of the same point joins
// it (a stored text matching the line exactly first), while two stored points
// that only render alike stay apart.
func kbContributionPoints(body, stored string) (kbContribution, error) {
	var points []KBPoint
	if stored != "" {
		if err := json.Unmarshal([]byte(stored), &points); err != nil {
			return kbContribution{}, err
		}
	} else {
		points = parseKBTopicContribution(body)
	}
	c := kbContribution{points: points, lookup: make([][]string, len(points)), register: make([][]string, len(points))}
	for i, p := range points {
		written := p.Text
		if p.Why != "" {
			written += "（" + p.Why + "）"
		}
		if stored == "" {
			c.lookup[i], c.register[i] = []string{"l:" + written, "s:" + written, "w:" + written}, []string{"l:" + written}
		} else {
			c.lookup[i], c.register[i] = []string{"s:" + p.Text, "l:" + written}, []string{"s:" + p.Text, "w:" + written}
		}
	}
	return c, nil
}

type kbContribution struct {
	points           []KBPoint
	lookup, register [][]string
}

// kbMapTopics returns every visible topic with its points. The same point
// from several archives is one point citing each of them, each with its own
// day; the newest archive's reason and the latest day win.
func (s *Server) kbMapTopics() ([]kbMapTopic, error) {
	topicRows, err := s.sup.db.Query(`SELECT object_id,title,updated_at FROM kb_objects WHERE `+kbMapTopicsWhere, kbMapTopicsArgs...)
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
	window, args := kbContributionWindow(`SELECT object_id FROM kb_objects WHERE `+kbMapTopicsWhere, kbMapTopicsArgs...)
	rows, err := s.sup.db.Query(window+`SELECT node_id, source_id, kind, title, body, points FROM windowed
		ORDER BY node_id, rn, updated_at DESC, source_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	pointAt := map[string]int{}
	linked := map[string]bool{}
	parsed := map[string]kbContribution{}
	for rows.Next() {
		var nodeID, sourceID, sourceKind, sourceTitle, body, stored string
		if err := rows.Scan(&nodeID, &sourceID, &sourceKind, &sourceTitle, &body, &stored); err != nil {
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
		// Archives repeating a body share its reading.
		key := nodeID + "\x00" + body + "\x00" + stored
		read, ok := parsed[key]
		if !ok {
			var err error
			if read, err = kbContributionPoints(body, stored); err != nil {
				return nil, fmt.Errorf("topic %s contribution from %s: %w", nodeID, sourceID, err)
			}
			parsed[key] = read
		}
		for k, p := range read.points {
			scope := nodeID + "\x00" + strings.Join(p.Path, "/") + "\x00"
			at, seen := -1, false
			for _, alias := range read.lookup[k] {
				if at, seen = pointAt[scope+alias]; seen {
					break
				}
			}
			if !seen {
				at = len(topic.Points)
				path := p.Path
				if path == nil {
					path = []string{}
				}
				topic.Points = append(topic.Points, kbMapPoint{
					ID: kbHash(scope + read.register[k][0]), Path: path,
					Kind: p.Kind, Text: p.Text, Why: p.Why, When: p.When, Sources: []kbMapSourceRef{},
				})
			}
			for _, alias := range read.register[k] {
				pointAt[scope+alias] = at
			}
			point := &topic.Points[at]
			// Days are YYYY-MM-DD, so the latest compares greatest.
			if p.When > point.When {
				point.When = p.When
			}
			if named && !slices.ContainsFunc(point.Sources, func(r kbMapSourceRef) bool { return r.ID == sourceID }) {
				point.Sources = append(point.Sources, kbMapSourceRef{Kind: sourceKind, ID: sourceID, Day: p.When})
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
