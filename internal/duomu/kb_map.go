package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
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
	Day      string   `json:"day,omitempty"`
	Evidence *KBPoint `json:"evidence,omitempty"` // storage only, stripped from map responses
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
	Kind     string     `json:"kind"`
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	Portrait kbPortrait `json:"portrait,omitzero"`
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
const kbMapTopicsWhere = `kind=? AND status IN (?,?) AND sensitive=0 AND (expire_at=0 OR expire_at>unixepoch()) ORDER BY updated_at DESC, object_id LIMIT ?`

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
		WHERE o.status IN (?,?) AND o.sensitive=0 AND (o.expire_at=0 OR o.expire_at>unixepoch())
			AND NOT EXISTS (SELECT 1 FROM kb_links xl WHERE xl.state='excluded'
				AND ((xl.from_id=g.node_id AND xl.to_id=g.source_id)
					OR (xl.from_id=g.source_id AND xl.to_id=g.node_id)))
			AND ` + kbVisibleEvidence + ` AND g.node_id IN (` + nodes + `)
	), windowed AS (
		SELECT * FROM (SELECT *, DENSE_RANK() OVER (PARTITION BY node_id ORDER BY body_at DESC, body) AS rn FROM valid)
		WHERE rn<=?
	) `
	args := append([]any{kbDerivedLinkRelation, kbLinkActive, kbObjectActive, kbObjectFading}, nodeArgs...)
	return query, append(args, kbMapContributionsPerTopic)
}

// kbContributionPoints reads one contribution's points: the stored points
// when the contribution has them, else its rendering parsed back.
func kbContributionPoints(body, stored string) (kbContribution, error) {
	if stored == "" {
		return kbContribution{points: parseKBTopicContribution(body)}, nil
	}
	var points []KBPoint
	if err := json.Unmarshal([]byte(stored), &points); err != nil {
		return kbContribution{}, err
	}
	return kbContribution{points: points, structured: true}, nil
}

type kbContribution struct {
	points     []KBPoint
	structured bool
}

// kbWritten is a point as topic_summary.md writes it before the day: the
// text, then the reason in parentheses. Keep it in step with the template.
func kbWritten(p KBPoint) string {
	if p.Why == "" {
		return p.Text
	}
	return p.Text + "（" + p.Why + "）"
}

func kbMapCiteableSource(kind string) bool {
	return kbRawKinds[kind] || kind == kbKindProject
}

// kbMapTopics returns every visible topic with its points. The same point
// from several archives is one point citing each of them, each with its own
// day; the newest archive's reason and the latest day win.
func (s *Server) kbMapTopics() ([]kbMapTopic, error) {
	return s.kbMapTopicsQuery(kbMapTopicsWhere, kbMapTopicsArgs...)
}

func (s *Server) kbMapTopicsQuery(where string, whereArgs ...any) ([]kbMapTopic, error) {
	db := s.kbResourceEngine().db
	topicRows, err := db.Query(`SELECT object_id,title,updated_at FROM kb_objects o WHERE `+kbTopicTitleVisible+` AND `+where, whereArgs...)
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
	if len(topics) == 0 {
		return topics, nil
	}

	// Prefer merged point-level storage (kb_topic_points) for topics that have
	// been migrated or merged via B2; fall back to legacy kb_generated below
	// only for topics with zero rows in kb_topic_points.
	hasMergedPoints := map[string]bool{}
	ids := make([]string, len(topics))
	for i := range topics {
		ids[i] = topics[i].ID
	}
	now := s.kbResourceEngine().clock().Unix()
	views, err := kbLoadTopicViews(db, ids, now)
	if err != nil {
		return nil, err
	}
	var srcIDs []string
	seen := map[string]bool{}
	for id, v := range views {
		if len(v.All) == 0 {
			continue
		}
		hasMergedPoints[id] = true
		for _, p := range v.Visible {
			for _, ref := range p.Sources {
				if !seen[ref.ID] {
					seen[ref.ID] = true
					srcIDs = append(srcIDs, ref.ID)
				}
			}
		}
	}
	names := map[string]kbMapLink{}
	for chunk := range slices.Chunk(srcIDs, 500) {
		rows, err := db.Query(`SELECT object_id,kind,title FROM kb_objects WHERE object_id IN (`+placeholders(len(chunk))+`)
   AND status IN ('active','fading') AND sensitive=0 AND (expire_at=0 OR expire_at>?)`, idsToAny(chunk, now)...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var l kbMapLink
			if err := rows.Scan(&l.ID, &l.Kind, &l.Name); err != nil {
				rows.Close()
				return nil, err
			}
			names[l.ID] = l
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	for i := range topics {
		t := &topics[i]
		linked := map[string]bool{}
		for _, p := range views[t.ID].Visible {
			refs := make([]kbMapSourceRef, 0, len(p.Sources))
			for _, ref := range p.Sources {
				src, ok := names[ref.ID]
				if !ok {
					break
				}
				// Only send citation metadata. Candidate wording is private to storage.
				refs = append(refs, kbMapSourceRef{Kind: src.Kind, ID: ref.ID, Day: ref.Day})
			}
			if len(refs) != len(p.Sources) {
				continue
			}
			for _, ref := range refs {
				if kbMapCiteableSource(ref.Kind) && !linked[ref.ID] {
					linked[ref.ID] = true
					t.Links = append(t.Links, names[ref.ID])
				}
			}
			if p.Path == nil {
				p.Path = []string{}
			}
			t.Points = append(t.Points, kbMapPoint{
				ID: p.ID, Path: p.Path, Kind: p.Kind, Text: p.Text, Why: p.Why, When: p.When, Sources: refs,
			})
		}
	}
	if len(hasMergedPoints) == len(topics) {
		return topics, nil
	}

	window, args := kbContributionWindow(placeholders(len(ids)), idsToAny(ids)...)
	rows, err := db.Query(window+`SELECT node_id, source_id, kind, title, body, points FROM windowed
		ORDER BY node_id, rn, updated_at DESC, source_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type contribution struct {
		topic          int
		sourceID, kind string
		points         []KBPoint
	}
	var stored, legacy []contribution
	linked := map[string]bool{}
	parsed := map[string]kbContribution{}
	for rows.Next() {
		var nodeID, sourceID, sourceKind, sourceTitle, body, points string
		if err := rows.Scan(&nodeID, &sourceID, &sourceKind, &sourceTitle, &body, &points); err != nil {
			return nil, err
		}
		i, ok := index[nodeID]
		if !ok || hasMergedPoints[nodeID] {
			continue
		}
		// Only archives the sources list names are cited, as there.
		if kbMapCiteableSource(sourceKind) && !linked[nodeID+"\x00"+sourceID] {
			linked[nodeID+"\x00"+sourceID] = true
			topics[i].Links = append(topics[i].Links, kbMapLink{Kind: sourceKind, ID: sourceID, Name: sourceTitle})
		}
		// Archives repeating a body share its reading.
		key := nodeID + "\x00" + body + "\x00" + points
		c, ok := parsed[key]
		if !ok {
			var err error
			if c, err = kbContributionPoints(body, points); err != nil {
				return nil, fmt.Errorf("topic %s contribution from %s: %w", nodeID, sourceID, err)
			}
			parsed[key] = c
		}
		if c.structured {
			stored = append(stored, contribution{i, sourceID, sourceKind, c.points})
		} else {
			legacy = append(legacy, contribution{i, sourceID, sourceKind, c.points})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	cite := func(c contribution, at int, p KBPoint) {
		point := &topics[c.topic].Points[at]
		// Days are YYYY-MM-DD, so the latest compares greatest.
		if p.When > point.When {
			point.When = p.When
		}
		if kbMapCiteableSource(c.kind) && !slices.ContainsFunc(point.Sources, func(r kbMapSourceRef) bool { return r.ID == c.sourceID }) {
			point.Sources = append(point.Sources, kbMapSourceRef{Kind: c.kind, ID: c.sourceID, Day: p.When})
		}
	}
	add := func(c contribution, id string, p KBPoint) int {
		path := p.Path
		if path == nil {
			path = []string{}
		}
		topic := &topics[c.topic]
		topic.Points = append(topic.Points, kbMapPoint{
			ID: id, Path: path, Kind: p.Kind, Text: p.Text, Why: p.Why, When: p.When, Sources: []kbMapSourceRef{},
		})
		return len(topic.Points) - 1
	}
	scopeOf := func(c contribution, p KBPoint) string {
		return strconv.Itoa(c.topic) + "\x00" + strings.Join(p.Path, "/") + "\x00"
	}
	// Stored points settle which points there are, merging on their text.
	byText := map[string]int{}
	byWritten := map[string][]int{}
	for _, c := range stored {
		for _, p := range c.points {
			scope := scopeOf(c, p)
			at, seen := byText[scope+p.Text]
			if !seen {
				at = add(c, kbHash(topics[c.topic].ID, scope, "s:"+p.Text), p)
				byText[scope+p.Text] = at
			}
			if w := scope + kbWritten(p); !slices.Contains(byWritten[w], at) {
				byWritten[w] = append(byWritten[w], at)
			}
			cite(c, at, p)
		}
	}
	// A line of an older rendering cannot tell a text ending in a parenthesis
	// or a day from a reason or a day, so it joins the stored point whose text
	// is exactly the line, else the one stored point written as the line, else
	// the same line from other older renderings; it never joins two stored
	// points together.
	byLine := map[string]int{}
	for _, c := range legacy {
		for _, p := range c.points {
			scope, written := scopeOf(c, p), kbWritten(p)
			lines := []string{written}
			if p.When != "" {
				lines = append(lines, written+" · "+p.When)
			}
			at, seen := -1, false
			for i, line := range lines {
				if at, seen = byText[scope+line]; !seen {
					if same := byWritten[scope+line]; len(same) == 1 {
						at, seen = same[0], true
					}
				}
				if seen {
					if i > 0 {
						p.When = "" // the "day" was the end of the text
					}
					break
				}
			}
			if !seen {
				if at, seen = byLine[scope+written]; !seen {
					at = add(c, kbHash(topics[c.topic].ID, scope, "l:"+written), p)
					byLine[scope+written] = at
				}
			}
			cite(c, at, p)
		}
	}
	return topics, nil
}

func (s *Server) kbMapTopic(topicID string) (*kbMapTopic, error) {
	topics, err := s.kbMapTopicsQuery(`object_id=? AND kind=? AND status IN (?,?) AND sensitive=0 AND (expire_at=0 OR expire_at>unixepoch())`, topicID, kbKindTopic, kbObjectActive, kbObjectFading)
	if err != nil || len(topics) == 0 {
		return nil, err
	}
	t := topics[0]
	return &t, nil
}

func (s *Server) kbMap(w http.ResponseWriter, r *http.Request) {
	topics, err := s.kbMapTopics()
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	resp := map[string]any{"topics": topics}
	if err := s.decorateKBMapSources(r.Context(), topics); err != nil {
		resp["partial"] = true
		logKBPresentationError("portraits", err)
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) decorateKBMapSources(ctx context.Context, topics []kbMapTopic) error {
	return s.decorateKBMapSourcesWith(ctx, topics, nil, nil)
}

func (s *Server) decorateKBMapSourcesWith(ctx context.Context, topics []kbMapTopic, cached map[string]kbPortrait, checked map[string]bool) error {
	var targets []kbPortraitTarget
	for _, topic := range topics {
		for _, link := range topic.Links {
			if _, ok := cached[link.ID]; ok || checked[link.ID] {
				continue
			}
			targets = append(targets, kbPortraitTarget{link.ID, link.Kind})
		}
	}
	var portraits map[string]kbPortrait
	var err error
	if len(targets) > 0 {
		portraits, err = s.loadKBPortraits(ctx, targets)
	}
	for _, topic := range topics {
		for i := range topic.Links {
			if p, ok := cached[topic.Links[i].ID]; ok {
				topic.Links[i].Portrait = p
			} else if p, ok := portraits[topic.Links[i].ID]; ok {
				topic.Links[i].Portrait = p
			}
		}
	}
	return err
}
