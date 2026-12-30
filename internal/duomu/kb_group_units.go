package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	kbGroupChatPrefix = "ext-" + larkxID + "-"
	kbGroupDay        = "2006-01-02"
)

type kbGroupObject struct {
	kind, title, path string
	aliases           []string
	live              bool
}

// kbGroupLibrary holds what is needed to follow an entry to the conversations
// it came from.
type kbGroupLibrary struct {
	objects map[string]kbGroupObject
	sources map[string][]string // project or document -> the archives it took from
	chats   map[string]string   // conversation -> group, dm, ...
	traced  map[string]kbGroupOrigin
}

type kbGroupOrigin struct {
	ids     []string // the conversations
	names   []string
	trouble string
}

const (
	kbGroupUnknownOrigin = "来源不明"
	kbGroupPrivateChat   = "来自私聊"
	kbGroupNameless      = "来自没有名字的群"
	kbGroupSecretName    = "来自保密群或保密项目"
	kbGroupQuoted        = "群里原话"
	kbGroupUnreadable    = "读不到来源的聊天记录"
	kbGroupPersonOrigin  = "来自人物档案"
)

func loadKBGroupLibrary(ctx context.Context, db *sql.DB) (*kbGroupLibrary, error) {
	l := &kbGroupLibrary{objects: map[string]kbGroupObject{}, sources: map[string][]string{}, traced: map[string]kbGroupOrigin{}}
	var chats []any
	err := kbGroupRows(ctx, db, `SELECT o.object_id,o.kind,o.title,o.path,COALESCE(m.aliases_json,'[]'),`+kbLiveLinkTarget+`
		FROM kb_objects o LEFT JOIN kb_entity_meta m ON m.object_id=o.object_id`, func(scan func(...any) error) error {
		var id, aliases string
		var o kbGroupObject
		if err := scan(&id, &o.kind, &o.title, &o.path, &aliases, &o.live); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(aliases), &o.aliases); err != nil {
			return fmt.Errorf("aliases of %s: %w", id, err)
		}
		if o.kind == kbKindChat {
			chats = append(chats, id)
		}
		l.objects[id] = o
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Every line counts, also one no longer shown: a later text may build on it.
	err = kbGroupRows(ctx, db, `SELECT project_id,source_id FROM kb_project_log
		UNION SELECT object_id,source_chat_id FROM kb_items
		UNION SELECT l.from_id,l.to_id FROM kb_links l JOIN kb_objects o ON o.object_id=l.from_id
			WHERE l.relation='derived_from' AND o.kind IN ('project','doc')`, func(scan func(...any) error) error {
		var id, source string
		if err := scan(&id, &source); err != nil {
			return err
		}
		l.sources[id] = append(l.sources[id], source)
		return nil
	})
	if err != nil {
		return nil, err
	}
	l.chats, err = kbLookupChatKinds(db, chats)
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

// origin follows an archive down to its conversations. A project passes only
// if every line it was ever built from does.
func (l *kbGroupLibrary) origin(id string) kbGroupOrigin {
	if o, ok := l.traced[id]; ok {
		return o
	}
	l.traced[id] = kbGroupOrigin{trouble: kbGroupUnknownOrigin} // what a cycle finds
	object, ok := l.objects[id]
	o := kbGroupOrigin{names: append([]string{object.title}, object.aliases...)}
	switch {
	case !ok || !object.live:
		o.trouble = kbGroupUnknownOrigin
	case object.kind == kbKindChat:
		o.ids = []string{id}
		kind := l.chats[id]
		switch {
		// Without a name the title is the conversation's number, and nobody
		// knows whether the group is confidential.
		case !strings.HasPrefix(id, kbGroupChatPrefix) || kind == "" || object.title == "" || strings.HasSuffix(id, object.title):
			o.trouble = kbGroupUnknownOrigin
		case kind != chatGroup:
			o.trouble = kbGroupPrivateChat
		case kbGroupNamelessRe.MatchString(object.title):
			o.trouble = kbGroupNameless
		}
	case object.kind == kbKindPerson:
		o.trouble = kbGroupPersonOrigin
	case object.kind == kbKindProject || object.kind == kbKindDoc:
		from := l.trace(l.sources[id])
		o.ids, o.names, o.trouble = from.ids, append(o.names, from.names...), from.trouble
	default:
		o.trouble = kbGroupUnknownOrigin
	}
	l.traced[id] = o
	return o
}

func (l *kbGroupLibrary) trace(ids []string) (o kbGroupOrigin) {
	if len(ids) == 0 {
		o.trouble = kbGroupUnknownOrigin
	}
	for _, id := range ids {
		from := l.origin(id)
		o.ids, o.names = append(o.ids, from.ids...), append(o.names, from.names...)
		if o.trouble == "" {
			o.trouble = from.trouble
		}
	}
	slices.Sort(o.names)
	o.names = slices.Compact(o.names)
	return o
}

func (l *kbGroupLibrary) unit(ref, owner string, r kbGroupResult, sources []string, names ...string) kbGroupUnit {
	from := l.trace(sources)
	names = append(names, l.objects[owner].title)
	names = append(append(names, l.objects[owner].aliases...), from.names...)
	u := kbGroupUnit{kbGroupResult: r, ref: ref, ids: from.ids, names: names, trouble: from.trouble}
	for _, id := range sources {
		if o := l.objects[id]; o.kind == kbKindChat {
			u.chats = append(u.chats, o.path)
		}
	}
	return u
}

// kbGroupUnits lists every entry that is shown to the owner. Summaries are left
// out: one can sum up lines that are withheld.
func kbGroupUnits(ctx context.Context, db *sql.DB, now time.Time) ([]kbGroupUnit, error) {
	l, err := loadKBGroupLibrary(ctx, db)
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
	err = kbGroupRows(ctx, db, lines, func(scan func(...any) error) error {
		var id, at int64
		var project, source, sourceName, text string
		if err := scan(&id, &project, &source, &sourceName, &text, &at); err != nil {
			return err
		}
		if p := l.objects[project]; p.live && p.kind == kbKindProject {
			r := kbGroupResult{Title: p.title, Text: text, Day: day(at)}
			units = append(units, l.unit(fmt.Sprintf("log:%d", id), project, r, []string{source}, sourceName))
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
		for _, p := range views[id].Visible {
			text := strings.TrimSpace(p.Text + "\n" + p.Why)
			if len(p.Path) > 0 {
				text = strings.Join(p.Path, " / ") + "\n" + text
			}
			var sources []string
			for _, s := range p.Sources {
				sources = append(sources, s.ID)
			}
			r := kbGroupResult{Title: l.objects[id].title, Text: text, Day: p.When}
			units = append(units, l.unit("point:"+id+"/"+p.ID, id, r, sources))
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
		r := kbGroupResult{Title: l.objects[id].title, Text: note, Day: day(at), URL: url}
		units = append(units, l.unit("doc:"+id, id, r, l.sources[id], where))
		return nil
	})
	return units, err
}

// kbGroupArchives reads conversations, each at most once per question.
type kbGroupArchives struct {
	store *kbStore
	read  map[string]string
}

// quoted tells whether the text is something a person wrote in one of the
// conversations: some lines of a project are stored word for word.
func (a *kbGroupArchives) quoted(u *kbGroupUnit) (bool, error) {
	text := kbNormName(u.Text)
	for _, path := range u.chats {
		body, ok := a.read[path]
		if !ok {
			raw, err := a.store.readText(path)
			if err != nil {
				return false, err
			}
			body = kbNormName(string(raw))
			a.read[path] = body
		}
		if strings.Contains(body, text) {
			return true, nil
		}
	}
	return false, nil
}
