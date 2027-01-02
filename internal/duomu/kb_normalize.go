package duomu

import (
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
)

// Pipeline alignment constants (Batch A: debounce, topic/project normalization,
// known context limits, and alias bounds).
const (
	kbCompressQuietWindow     = 10 * time.Minute
	kbCompressBatchThreshold  = 50
	kbCompressLegacyMaxTokens = 4000
	kbCompressMaxTokens       = 6000

	kbTopicKnownLimit       = 80
	kbTopicMaxNewPerDistill = 4
	kbTopicMaxTotal         = 150

	kbMaxProjectAliases = 12
	kbTopTagsLimit      = 40
)

var (
	kbMarkdownLinkRe       = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	kbTrailingGroupRe      = regexp.MustCompile(`\s*[（(][^（()）]*[)）]\s*$`)
	kbRepoPRRefRe          = regexp.MustCompile(`(?i)^([a-z0-9_.-]+/[a-z0-9_.-]+)#\d+\b`)
	kbSinglePRIssueRe      = regexp.MustCompile(`(?i)^(?:(?:pr|pull\s+request|issue|mr|bug)\s*#?\d+|#\d+)\b`)
	kbConventionalCommitRe = regexp.MustCompile(`(?i)^(?:feat|fix|chore|refactor|test|docs|ci|build|perf|style|revert)(?:\([^)]+\))?!?:\s+`)
)

// kbCompatFold folds fullwidth ASCII, compatibility spaces, common ligatures
// and superscript/subscript digits (NFKC-compatible subset for entity titles)
// without pulling an external unicode normalization dependency.
func kbCompatFold(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= 0xFF01 && r <= 0xFF5E:
			b.WriteRune(r - 0xFEE0)
		case r == 0x3000:
			b.WriteByte(' ')
		case r == 0xFB00:
			b.WriteString("ff")
		case r == 0xFB01:
			b.WriteString("fi")
		case r == 0xFB02:
			b.WriteString("fl")
		case r == 0xFB03:
			b.WriteString("ffi")
		case r == 0xFB04:
			b.WriteString("ffl")
		case r == 0x00B2:
			b.WriteByte('2')
		case r == 0x00B3:
			b.WriteByte('3')
		case r == 0x00B9:
			b.WriteByte('1')
		case r >= 0x2070 && r <= 0x2079:
			b.WriteRune('0' + (r - 0x2070))
		case r >= 0x2080 && r <= 0x2089:
			b.WriteRune('0' + (r - 0x2080))
		case r >= 0x2160 && r <= 0x216B:
			b.WriteString(kbRomanNumerals[r-0x2160])
		case r >= 0x2170 && r <= 0x217B:
			b.WriteString(kbRomanNumerals[r-0x2170])
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

var kbRomanNumerals = [12]string{"i", "ii", "iii", "iv", "v", "vi", "vii", "viii", "ix", "x", "xi", "xii"}

// kbNormName is the unified identity key shared by projects and topics:
// NFKC-compatible folding, Markdown link unwrapping, punctuation/space
// stripping and lowercasing.
func kbNormName(name string) string {
	s := kbCompatFold(name)
	s = kbMarkdownLinkRe.ReplaceAllString(s, "$1")
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}

// kbDisplayBases extracts shorter base names from a model-echoed display string
// such as "Name (alias1、alias2): one-line summary", longest first.
func kbDisplayBases(name string) []string {
	var out []string
	s := strings.TrimSpace(name)
	if i := strings.Index(s, "："); i > 0 {
		s = strings.TrimSpace(s[:i])
		out = append(out, s)
	}
	for {
		t := strings.TrimSpace(kbTrailingGroupRe.ReplaceAllString(s, ""))
		if t == s || t == "" {
			return out
		}
		s = t
		out = append(out, s)
	}
}

// kbShownProjectName cleans a model-proposed new project name by dropping any
// echoed one-line suffix and trailing alias lists while keeping legitimate
// single-parenthetical qualifiers like "Service (Internal)".
func kbShownProjectName(name string) string {
	s := strings.TrimSpace(name)
	if i := strings.Index(s, "："); i > 0 {
		s = strings.TrimSpace(s[:i])
	}
	for {
		loc := kbTrailingGroupRe.FindStringIndex(s)
		if loc == nil {
			return s
		}
		group, rest := s[loc[0]:], strings.TrimSpace(s[:loc[0]])
		if rest == "" || kbTooGenericAlias(kbNormName(rest)) || (!strings.Contains(group, "、") && !kbTrailingGroupRe.MatchString(rest)) {
			return s
		}
		s = rest
	}
}

// kbIsShownFormOf reports whether name is base rendered with trailing aliases
// or a one-line suffix.
func kbIsShownFormOf(name, base string) bool {
	want := kbNormName(base)
	if want == "" {
		return false
	}
	for _, b := range kbDisplayBases(name) {
		if kbNormName(b) == want {
			return true
		}
	}
	return false
}

// kbGenericWords are common terms too generic to stand alone as a project
// alias or dedupe word match.
var kbGenericWords = map[string]bool{
	"project": true, "work": true, "task": true, "system": true, "service": true,
	"tool": true, "tools": true, "app": true, "plan": true, "team": true,
	"group": true, "chat": true, "meeting": true, "doc": true, "docs": true,
	"test": true, "dev": true, "prod": true, "api": true, "web": true,
	"data": true, "sync": true, "fix": true, "update": true, "new": true,
	"v1": true, "v2": true, "v3": true, "ai": true, "ui": true, "ux": true,
	"项目": true, "工作": true, "任务": true, "系统": true, "服务": true,
	"工具": true, "需求": true, "方案": true, "计划": true, "团队": true,
	"功能": true, "优化": true, "改造": true, "开发": true, "测试": true,
	"问题": true, "讨论": true, "沟通": true, "会议": true, "文档": true,
	"群": true, "群聊": true, "平台": true, "模块": true, "版本": true,
	"上线": true, "发布": true, "评审": true, "调研": true, "接入": true,
	"配置": true, "同步": true, "管理": true, "处理": true, "支持": true,
	"无": true, "其他": true, "日常": true,
}

func kbTooGenericAlias(norm string) bool {
	r := []rune(norm)
	if len(r) < 2 || kbGenericWords[norm] {
		return true
	}
	return len(r) <= 2 && len(norm) == len(r)
}

func kbAddProjectAliases(existing, incoming []string, ownName string, taken map[string]bool) []string {
	out := slices.Clone(existing)
	own := kbNormName(ownName)
	seen := make(map[string]bool, len(out))
	for _, a := range out {
		if n := kbNormName(a); n != "" {
			seen[n] = true
		}
	}
	for _, a := range incoming {
		a = strings.TrimSpace(a)
		n := kbNormName(a)
		if n == "" || n == own || kbTooGenericAlias(n) || taken[n] || seen[n] {
			continue
		}
		if len(out) >= kbMaxProjectAliases {
			break
		}
		seen[n] = true
		out = append(out, a)
	}
	return out
}

func kbIsCasualTag(tag string) bool {
	switch strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(tag), "#"))) {
	case "闲聊", "小聊", "杂谈", "水群", "吹水", "八卦",
		"casual", "small talk", "smalltalk", "banter", "off-topic", "offtopic", "chit-chat", "chitchat",
		"雑談":
		return true
	}
	return false
}

func kbIsCasualChat(importance string, tags []string) bool {
	if strings.EqualFold(strings.TrimSpace(importance), "P3") {
		return true
	}
	for _, tag := range tags {
		if kbIsCasualTag(tag) {
			return true
		}
	}
	return false
}

func kbIsSinglePRorIssueFragment(name string) bool {
	s := strings.TrimSpace(name)
	if s == "" {
		return false
	}
	return kbRepoPRRefRe.MatchString(s) || kbSinglePRIssueRe.MatchString(s) || kbConventionalCommitRe.MatchString(s)
}

func kbOneLine(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

func kbAddUnique(slice []string, items ...string) []string {
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" || slices.Contains(slice, item) {
			continue
		}
		slice = append(slice, item)
	}
	return slice
}

// kbEntityMeta holds structured per-object pipeline state stored alongside
// kb_objects in SQLite so all pipeline stages commit atomically.
type kbEntityMeta struct {
	ObjectID       string
	Aliases        []string
	OneLine        string
	Goal           string
	MyRole         string
	Note           string
	ProjectKind    string // short | long
	ProjectStatus  string // active | paused | done | ignored | merged
	Importance     string // P0 | P1 | P2 | P3
	Relevance      int
	Tags           []string
	Keywords       []string
	LockedFields   []string
	Dirty          bool
	CoveredTS      int64
	CoveredEventID string
	CoveredOffset  int
	CompressedAt   int64
	CompressMode   string
	NextPointSeq   int
	DistillMark    string
	DistillAt      int64
	UpdatedAt      int64
}

func (m kbEntityMeta) isLocked(field string) bool {
	return slices.Contains(m.LockedFields, field)
}

type kbRowQuerier interface {
	QueryRow(query string, args ...any) *sql.Row
}

func loadKBEntityMeta(q kbRowQuerier, objectID string) (kbEntityMeta, error) {
	m := kbEntityMeta{ObjectID: objectID, NextPointSeq: 1}
	var aliasesJSON, tagsJSON, keywordsJSON, lockedJSON string
	var dirty int
	err := q.QueryRow(`SELECT aliases_json,one_line,goal,my_role,note,project_kind,project_status,
		importance,relevance,tags_json,keywords_json,locked_fields_json,dirty,
		covered_ts,covered_event_id,covered_offset,compressed_at,compress_mode,next_point_seq,distill_mark,distill_at,updated_at
		FROM kb_entity_meta WHERE object_id=?`, objectID).Scan(
		&aliasesJSON, &m.OneLine, &m.Goal, &m.MyRole, &m.Note, &m.ProjectKind, &m.ProjectStatus,
		&m.Importance, &m.Relevance, &tagsJSON, &keywordsJSON, &lockedJSON, &dirty,
		&m.CoveredTS, &m.CoveredEventID, &m.CoveredOffset, &m.CompressedAt, &m.CompressMode, &m.NextPointSeq, &m.DistillMark, &m.DistillAt, &m.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return m, nil
	}
	if err != nil {
		return m, err
	}
	m.Dirty = dirty != 0
	if m.NextPointSeq < 1 {
		m.NextPointSeq = 1
	}
	_ = json.Unmarshal([]byte(aliasesJSON), &m.Aliases)
	_ = json.Unmarshal([]byte(tagsJSON), &m.Tags)
	_ = json.Unmarshal([]byte(keywordsJSON), &m.Keywords)
	_ = json.Unmarshal([]byte(lockedJSON), &m.LockedFields)
	return m, nil
}

func saveKBEntityMetaTx(ex kbTxExecer, m kbEntityMeta) error {
	if m.ObjectID == "" {
		return errors.New("kb entity meta requires object_id")
	}
	if m.NextPointSeq < 1 {
		m.NextPointSeq = 1
	}
	if m.UpdatedAt == 0 {
		m.UpdatedAt = time.Now().Unix()
	}
	marshal := func(v []string) string {
		if len(v) == 0 {
			return "[]"
		}
		b, err := json.Marshal(v)
		if err != nil {
			return "[]"
		}
		return string(b)
	}
	_, err := ex.Exec(`INSERT INTO kb_entity_meta(
		object_id,aliases_json,one_line,goal,my_role,note,project_kind,project_status,
		importance,relevance,tags_json,keywords_json,locked_fields_json,dirty,
		covered_ts,covered_event_id,covered_offset,compressed_at,compress_mode,next_point_seq,distill_mark,distill_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(object_id) DO UPDATE SET
			aliases_json=excluded.aliases_json,
			one_line=excluded.one_line,
			goal=excluded.goal,
			my_role=excluded.my_role,
			note=excluded.note,
			project_kind=excluded.project_kind,
			project_status=excluded.project_status,
			importance=excluded.importance,
			relevance=excluded.relevance,
			tags_json=excluded.tags_json,
			keywords_json=excluded.keywords_json,
			locked_fields_json=excluded.locked_fields_json,
			dirty=excluded.dirty,
			covered_ts=excluded.covered_ts,
			covered_event_id=excluded.covered_event_id,
			covered_offset=excluded.covered_offset,
			compressed_at=excluded.compressed_at,
			compress_mode=excluded.compress_mode,
			next_point_seq=excluded.next_point_seq,
			distill_mark=excluded.distill_mark,
			distill_at=excluded.distill_at,
			updated_at=excluded.updated_at`,
		m.ObjectID, marshal(m.Aliases), m.OneLine, m.Goal, m.MyRole, m.Note, m.ProjectKind, m.ProjectStatus,
		m.Importance, m.Relevance, marshal(m.Tags), marshal(m.Keywords), marshal(m.LockedFields), boolInt(m.Dirty),
		m.CoveredTS, m.CoveredEventID, m.CoveredOffset, m.CompressedAt, m.CompressMode, m.NextPointSeq, m.DistillMark, m.DistillAt, m.UpdatedAt)
	return err
}

// kbTopTags returns the most frequent tags across live entities, bounded by limit.
func kbTopTags(q kbQuerier, limit int) ([]string, error) {
	if limit <= 0 {
		limit = kbTopTagsLimit
	}
	rows, err := kbQuery(q, `SELECT m.tags_json FROM kb_entity_meta m
		JOIN kb_objects o ON o.object_id=m.object_id
		WHERE m.tags_json<>'[]' AND m.tags_json<>''
   AND `+kbReadableArchive+` AND `+kbUsableMetaSQL(""))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var tags []string
		if json.Unmarshal([]byte(raw), &tags) != nil {
			continue
		}
		for _, tag := range tags {
			tag = strings.TrimSpace(tag)
			if tag != "" {
				counts[tag]++
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	type pair struct {
		tag   string
		count int
	}
	list := make([]pair, 0, len(counts))
	for tag, count := range counts {
		list = append(list, pair{tag, count})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].count != list[j].count {
			return list[i].count > list[j].count
		}
		return list[i].tag < list[j].tag
	})
	out := make([]string, 0, min(len(list), limit))
	for _, p := range list[:min(len(list), limit)] {
		out = append(out, p.tag)
	}
	return out, nil
}

// kbKnownProjects returns live, non-ignored, non-done projects with aliases
// and one-line summaries for source-side deduplication in prompts.
func kbKnownProjects(q kbQuerier, store *kbStore) ([]KBKnownProject, error) {
	rows, err := kbQuery(q, `SELECT o.object_id, o.title, COALESCE(m.aliases_json,'[]'), COALESCE(m.one_line,'')
		FROM kb_objects o
		LEFT JOIN kb_entity_meta m ON m.object_id=o.object_id
		WHERE o.kind='project' AND `+kbLiveLinkTarget+` AND `+kbDerivedVisibleSQL("o.object_id")+`
			AND COALESCE(m.project_status,'') NOT IN ('done','ignored','merged')
		ORDER BY COALESCE(m.relevance,0) DESC, o.updated_at DESC, o.object_id
		LIMIT 200`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KBKnownProject
	for rows.Next() {
		var id, title, aliasesJSON, oneLine string
		if err := rows.Scan(&id, &title, &aliasesJSON, &oneLine); err != nil {
			return nil, err
		}
		var aliases []string
		if err := json.Unmarshal([]byte(aliasesJSON), &aliases); err != nil {
			return nil, err
		}
		kp := KBKnownProject{Name: title, Aliases: aliases, OneLine: oneLine}
		if store != nil {
			note, err := store.readNote(id)
			if err != nil {
				return nil, err
			}
			if strings.TrimSpace(note) != "" {
				kp.Pinned = kbOneLine(note)
			}
		}
		out = append(out, kp)
	}
	return out, rows.Err()
}

// kbKnownTopics returns the top visible topics across the entire KB ordered by
// contribution count (or point count once B2 is active), recency and id.
func kbKnownTopics(db kbDBQuerier, limit int) ([]KBTopicRef, error) {
	if limit <= 0 {
		limit = kbTopicKnownLimit
	}
	rows, err := kbQuery(db, `WITH ranked AS MATERIALIZED (
		SELECT o.object_id,o.title,o.updated_at,o.output_hash,`+kbTopicSupport+` AS weight
		FROM kb_objects o WHERE o.kind='topic' AND `+kbLiveLinkTarget+`)
		SELECT r.object_id,r.title,r.output_hash,
   CASE WHEN m.aliases_json<>'[]' AND `+kbTopicMetadataVisibleSQL("r.object_id")+` THEN m.aliases_json ELSE '[]' END,COALESCE(m.note,''),
			EXISTS (SELECT 1 FROM json_each(m.locked_fields_json) WHERE value='note') AS locked
		FROM ranked r LEFT JOIN kb_entity_meta m ON m.object_id=r.object_id
		WHERE r.weight>0 OR (m.note<>'' AND locked)
		ORDER BY r.weight DESC,r.updated_at DESC,r.object_id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KBTopicRef
	var ids []string
	pending := map[int]kbObject{}
	for rows.Next() {
		var aliases string
		var locked bool
		var topic KBTopicRef
		obj := kbObject{Kind: kbKindTopic}
		if err := rows.Scan(&obj.ID, &obj.Title, &obj.OutputHash, &aliases, &topic.Note, &locked); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(aliases), &topic.Aliases); err != nil {
			return nil, err
		}
		topic.Name = obj.Title
		if topic.Note != "" && !locked {
			ids = append(ids, obj.ID)
			pending[len(out)] = obj
		}
		out = append(out, topic)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	views, err := kbLoadTopicViews(db, ids, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	for i, obj := range pending {
		view := views[obj.ID]
		stale, err := kbTopicDerivedStaleWith(db, &obj, kbEntityMeta{Note: out[i].Note}, view.All, view.Visible)
		if err != nil {
			return nil, err
		}
		if stale {
			out[i].Note = ""
		}
	}
	return out, nil
}
