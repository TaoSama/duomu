package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

const kbGroupDay = "2006-01-02"

type kbGroupObject struct {
	kind, title, path, url string
	aliases                []string
	live                   bool
	chats                  []kbGroupChat // those in an archived conversation
	projects               []string      // those a document belongs to
	merged                 []string      // the archives merged into this one
	sources                []string      // the archives a project, topic or document took from
}

type kbGroupChat struct{ source, ref, kind string }

// kbGroupLibrary holds what is needed to follow an entry to the conversations
// it came from.
type kbGroupLibrary struct {
	objects map[string]*kbGroupObject
	group   func(ref string) string // the name of a group, "" if it has none
	owned   map[string]kbGroupOrigin
	traced  map[string]kbGroupOrigin
}

// kbGroupOrigin is all an entry came from.
type kbGroupOrigin struct {
	ids     []string // chats and documents, as kbGroupBlock.target
	names   []string // as the knowledge base has them
	current []string // as the groups are called now
	paths   []string // the archived conversations
	trouble string
}

// add and compact leave alone what o was copied from.
func (o *kbGroupOrigin) add(from kbGroupOrigin) {
	o.ids, o.names = slices.Concat(o.ids, from.ids), slices.Concat(o.names, from.names)
	o.current, o.paths = slices.Concat(o.current, from.current), slices.Concat(o.paths, from.paths)
	if o.trouble == "" {
		o.trouble = from.trouble
	}
}

func (o *kbGroupOrigin) compact() {
	for _, list := range []*[]string{&o.ids, &o.names, &o.current, &o.paths} {
		*list = slices.Compact(slices.Sorted(slices.Values(*list)))
	}
}

// Why an entry is withheld, all that the log tells about it.
const (
	kbGroupUnknownOrigin  = "来源不明"
	kbGroupPrivateChat    = "来自私聊"
	kbGroupNameless       = "来自没有名字的群"
	kbGroupSecretName     = "来自保密群或保密项目"
	kbGroupQuoted         = "群里原话"
	kbGroupUnreadable     = "读不到来源的聊天记录"
	kbGroupPersonOrigin   = "来自人物档案"
	kbGroupListed         = "在不给的名单里"
	kbGroupSecret         = "可能有密钥或登录地址"
	kbGroupUnmarked       = "模型还没检查过"
	kbGroupModelRefused   = "模型不给"
	kbGroupHiddenDocument = "知识库里不给的文档"
	kbGroupNoAnswer       = "模型一直没回答这条"
)

func loadKBGroupLibrary(ctx context.Context, db *sql.DB, group func(ref string) string) (*kbGroupLibrary, error) {
	l := &kbGroupLibrary{objects: map[string]*kbGroupObject{}, group: group,
		owned: map[string]kbGroupOrigin{}, traced: map[string]kbGroupOrigin{}}
	err := kbGroupRows(ctx, db, `SELECT o.object_id,o.kind,o.title,o.path,COALESCE(m.aliases_json,'[]'),COALESCE(i.canonical_url,''),`+kbLiveLinkTarget+`
		FROM kb_objects o LEFT JOIN kb_entity_meta m ON m.object_id=o.object_id LEFT JOIN kb_items i ON i.object_id=o.object_id`, func(scan func(...any) error) error {
		var id, aliases string
		var o kbGroupObject
		if err := scan(&id, &o.kind, &o.title, &o.path, &aliases, &o.url, &o.live); err != nil {
			return err
		}
		if json.Unmarshal([]byte(aliases), &o.aliases) != nil {
			return errors.New("aliases are damaged")
		}
		l.objects[id] = &o
		return nil
	})
	if err != nil {
		return nil, err
	}
	pairs := func(query string, add func(o *kbGroupObject, other string)) {
		if err != nil {
			return
		}
		err = kbGroupRows(ctx, db, query, func(scan func(...any) error) error {
			var id, other string
			if err := scan(&id, &other); err != nil {
				return err
			}
			if o := l.objects[id]; o != nil {
				add(o, other)
			}
			return nil
		})
	}
	// Every line counts, also one no longer shown: a later text may build on it.
	// The line that notes a merge took from nowhere, and it isn't given either.
	pairs(`SELECT project_id,source_id FROM kb_project_log WHERE source_id NOT IN (SELECT merge_id FROM kb_merges)
		UNION SELECT object_id,source_chat_id FROM kb_items
		UNION SELECT node_id,source_id FROM kb_generated
		UNION SELECT l.from_id,l.to_id FROM kb_links l JOIN kb_objects o ON o.object_id=l.from_id
			WHERE l.relation='derived_from' AND o.kind IN ('project','doc')`,
		func(o *kbGroupObject, other string) { o.sources = append(o.sources, other) })
	pairs(`SELECT l.from_id,l.to_id FROM kb_links l JOIN kb_objects o ON o.object_id=l.from_id AND o.kind='doc'
			WHERE l.relation='item' AND l.state<>'excluded'
		UNION SELECT l.to_id,l.from_id FROM kb_links l JOIN kb_objects o ON o.object_id=l.to_id AND o.kind='doc'
			WHERE l.relation='item' AND l.state<>'excluded'`,
		func(o *kbGroupObject, other string) { o.projects = append(o.projects, other) })
	pairs(`SELECT primary_id,merged_id FROM kb_merges WHERE split=0`,
		func(o *kbGroupObject, other string) { o.merged = append(o.merged, other) })
	for id, o := range l.objects {
		if err == nil && o.kind == kbKindTopic && o.live {
			o.sources, err = kbTopicLineage(db, id)
		}
	}
	if err != nil {
		return nil, err
	}
	err = kbGroupRows(ctx, db, `SELECT p.object_id,p.source,p.ref,
			COALESCE((SELECT json_extract(ob.payload_json,'$.ChatKind') FROM kb_outbox ob
				WHERE ob.source=p.source AND ob.ref=p.ref AND ob.status IN ('stored','done') LIMIT 1),'')
		FROM (SELECT DISTINCT p.object_id,p.source,p.ref FROM kb_provenance p JOIN kb_objects o ON o.object_id=p.object_id
			WHERE o.kind='chat') p`, func(scan func(...any) error) error {
		var id string
		var c kbGroupChat
		if err := scan(&id, &c.source, &c.ref, &c.kind); err != nil {
			return err
		}
		l.objects[id].chats = append(l.objects[id].chats, c)
		return nil
	})
	return l, err
}

func kbGroupRows(ctx context.Context, db *sql.DB, query string, read func(scan func(...any) error) error) error {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := read(rows.Scan); err != nil {
			return err
		}
	}
	return rows.Err()
}

// own is what an archive stands for by itself, together with those merged into
// it and, for a document, the projects it belongs to.
func (l *kbGroupLibrary) own(id string) kbGroupOrigin {
	if o, ok := l.owned[id]; ok {
		return o
	}
	l.owned[id] = kbGroupOrigin{trouble: kbGroupUnknownOrigin} // what a cycle finds
	object := l.objects[id]
	if object == nil {
		return l.owned[id]
	}
	o := kbGroupOrigin{names: append([]string{object.title}, object.aliases...)}
	switch object.kind {
	case kbKindChat:
		o.add(l.conversations(object))
	case kbKindDoc:
		if key := kbGroupDocKey(object.url); key != "" {
			o.ids = append(o.ids, key)
		} else {
			o.trouble = kbGroupUnknownOrigin
		}
	}
	for _, other := range slices.Concat(object.projects, object.merged) {
		o.add(l.own(other))
	}
	l.owned[id] = o
	return o
}

func (l *kbGroupLibrary) conversations(object *kbGroupObject) kbGroupOrigin {
	o := kbGroupOrigin{paths: []string{object.path}}
	if len(object.chats) == 0 {
		o.trouble = kbGroupUnknownOrigin
	}
	for _, c := range object.chats {
		name := strings.TrimSpace(l.group(c.ref))
		one := kbGroupOrigin{current: []string{name}}
		if _, number, ok := strings.Cut(c.ref, ":"); ok {
			one.ids = []string{kbGroupChatKey(number)}
		}
		switch {
		case c.source != larkSource || c.kind == "" || one.ids == nil:
			one.trouble = kbGroupUnknownOrigin
		case c.kind != chatGroup:
			one.trouble = kbGroupPrivateChat
		// Nobody knows whether a group without a name is confidential.
		case kbNormName(name) == "" || kbGroupNamelessRe.MatchString(name):
			one.trouble = kbGroupNameless
		}
		o.add(one)
	}
	return o
}

// origin follows an archive down to its conversations. A project passes only
// if every line it was ever built from does.
func (l *kbGroupLibrary) origin(id string) kbGroupOrigin {
	if o, ok := l.traced[id]; ok {
		return o
	}
	l.traced[id] = kbGroupOrigin{trouble: kbGroupUnknownOrigin} // what a cycle finds
	o := l.own(id)
	object := l.objects[id]
	switch {
	case object == nil || !object.live:
		o.trouble = kbGroupUnknownOrigin
	case object.kind == kbKindChat:
	case object.kind == kbKindPerson:
		o.trouble = kbGroupPersonOrigin
	case object.kind == kbKindProject || object.kind == kbKindTopic || object.kind == kbKindDoc:
		o.add(l.trace(object.sources))
	default:
		o.trouble = kbGroupUnknownOrigin
	}
	o.compact()
	l.traced[id] = o
	return o
}

func (l *kbGroupLibrary) trace(ids []string) (o kbGroupOrigin) {
	if len(ids) == 0 {
		o.trouble = kbGroupUnknownOrigin
	}
	for _, id := range ids {
		o.add(l.origin(id))
	}
	return o
}

func (l *kbGroupLibrary) unit(ref, owner string, r kbGroupResult, sources []string, names ...string) kbGroupUnit {
	from := l.own(owner)
	from.add(l.trace(sources))
	from.names = slices.Concat(from.names, names)
	from.compact()
	return kbGroupUnit{kbGroupResult: r, ref: ref, kbGroupOrigin: from}
}

// titled tells whether the name of a project or topic may be given: it can be
// from anything that was ever put into it, so all of that has to be.
func (l *kbGroupLibrary) titled(id string, policy *kbGroupPolicy) bool {
	return policy.withhold(&kbGroupUnit{kbGroupResult: kbGroupResult{Title: l.objects[id].title}, kbGroupOrigin: l.origin(id)}) == ""
}

// kbGroupUnits lists every entry that is shown to the owner. Summaries are left
// out: one can sum up lines that are withheld.
func kbGroupUnits(ctx context.Context, db *sql.DB, now time.Time, policy *kbGroupPolicy, group func(ref string) string) ([]kbGroupUnit, error) {
	l, err := loadKBGroupLibrary(ctx, db, group)
	if err != nil {
		return nil, err
	}
	var units []kbGroupUnit
	day := func(at int64) string {
		if at <= 0 {
			return ""
		}
		return time.Unix(at, 0).Format(kbGroupDay)
	}
	lines, err := kbFitQuery(db, `SELECT l.log_id,l.project_id,l.source_id,l.source_name,l.entry_text,l.created_at
		FROM kb_project_log l WHERE `+kbVisibleProjectLog)
	if err != nil {
		return nil, err
	}
	titled := map[string]bool{}
	err = kbGroupRows(ctx, db, lines, func(scan func(...any) error) error {
		var id, at int64
		var project, source, sourceName, text string
		if err := scan(&id, &project, &source, &sourceName, &text, &at); err != nil {
			return err
		}
		if p := l.objects[project]; p != nil && p.live && p.kind == kbKindProject {
			if _, known := titled[project]; !known {
				titled[project] = l.titled(project, policy)
			}
			r := kbGroupResult{Title: p.title, Text: text, Day: day(at)}
			u := l.unit(fmt.Sprintf("log:%d", id), project, r, []string{source}, sourceName)
			u.titled = titled[project]
			units = append(units, u)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	var topics []string
	for id, o := range l.objects {
		if o.kind == kbKindTopic && o.live {
			topics = append(topics, id)
		}
	}
	views, err := kbLoadTopicViews(db, topics, now.Unix())
	if err != nil {
		return nil, err
	}
	for _, id := range topics {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		titled := l.titled(id, policy)
		for _, p := range views[id].Visible {
			var sources []string
			for _, s := range p.Sources {
				sources = append(sources, s.ID)
			}
			r := kbGroupResult{Title: l.objects[id].title, Text: strings.TrimSpace(p.Text + "\n" + p.Why), Day: p.When}
			u := l.unit("point:"+id+"/"+p.ID, id, r, sources)
			u.titled, u.heading = titled, strings.Join(p.Path, " / ")
			u.written = []string{p.Text, p.Why}
			units = append(units, u)
		}
	}

	docs, err := kbFitQuery(db, `SELECT o.object_id,COALESCE(m.note,''),i.canonical_url,i.where_name,i.item_at
		FROM kb_objects o JOIN kb_items i ON i.object_id=o.object_id LEFT JOIN kb_entity_meta m ON m.object_id=o.object_id AND `+kbUsableMetaSQL(kbKindDoc)+`
		WHERE `+kbVisibleItemSQL)
	if err != nil {
		return nil, err
	}
	err = kbGroupRows(ctx, db, docs, func(scan func(...any) error) error {
		var id, note, url, where string
		var at int64
		if err := scan(&id, &note, &url, &where, &at); err != nil {
			return err
		}
		doc := l.objects[id]
		if doc == nil {
			return nil
		}
		r := kbGroupResult{Title: doc.title, Text: note, Day: day(at), URL: url}
		u := l.unit("doc:"+id, id, r, doc.sources, where)
		u.titled = true // its own, not made up from what was written about it
		units = append(units, u)
		return nil
	})
	return units, err
}

var kbGroupQuotationRe = regexp.MustCompile(`[“「『"]([^“”「」『』"\n]+)[”」』"]`)

// kbGroupArchives reads conversations, each at most once per question.
type kbGroupArchives struct {
	store *kbStore
	read  map[string]kbGroupArchive // by path
}

type kbGroupArchive struct {
	body string
	err  error
}

func newKBGroupArchives(store *kbStore) *kbGroupArchives {
	return &kbGroupArchives{store: store, read: map[string]kbGroupArchive{}}
}

// quotedReason tells whether the text, or what it puts in quotation marks, is
// something a person wrote in one of the conversations it came from: some lines
// are stored word for word.
func (a *kbGroupArchives) quotedReason(u *kbGroupUnit) string {
	said := append(slices.Clone(u.written), u.Text)
	for _, m := range kbGroupQuotationRe.FindAllStringSubmatch(u.Text, -1) {
		said = append(said, m[1])
	}
	var written []string
	for _, s := range said {
		if s = kbNormName(s); s != "" { // a document can be without a summary
			written = append(written, s)
		}
	}
	if len(written) == 0 {
		return ""
	}
	for _, path := range u.paths {
		archive, ok := a.read[path]
		if !ok {
			raw, err := a.store.readText(path)
			archive = kbGroupArchive{kbNormName(string(raw)), err}
			a.read[path] = archive
		}
		if archive.err != nil {
			return kbGroupUnreadable
		}
		if slices.ContainsFunc(written, func(s string) bool { return strings.Contains(archive.body, s) }) {
			return kbGroupQuoted
		}
	}
	return ""
}
