package duomu

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// kbObject is one archive row. Raw-material kinds are forced private on every
// write; derived kinds may opt into the sanitized public index.
type kbObject struct {
	ID              string `json:"object_id"`
	Kind            string `json:"kind"`
	Path            string `json:"path"`
	Title           string `json:"title"`
	ParentID        string `json:"parent_id,omitempty"`
	Status          string `json:"status"`
	Revision        int    `json:"revision"`
	Hash            string `json:"hash,omitempty"`
	InputHash       string `json:"input_hash,omitempty"`
	OutputHash      string `json:"output_hash,omitempty"`
	Pinned          bool   `json:"pinned,omitempty"`
	Private         bool   `json:"private,omitempty"`
	Sensitive       bool   `json:"sensitive,omitempty"`
	LastSeenAt      int64  `json:"last_seen_at"`
	LastConfirmedAt int64  `json:"last_confirmed_at,omitempty"`
	UpdatedAt       int64  `json:"updated_at"`
	DeletedAt       int64  `json:"deleted_at,omitempty"`
	ExpireAt        int64  `json:"expire_at,omitempty"`
}

func (o kbObject) forcedPrivate() bool {
	return o.Private || kbRawKinds[o.Kind] || o.Sensitive
}

// kbObjectColumns is the single source of truth for the object column order.
const kbObjectColumns = `object_id,kind,path,title,parent_id,status,revision,hash,input_hash,output_hash,pinned,private,sensitive,last_seen_at,last_confirmed_at,updated_at,deleted_at,expire_at`

const kbObjectColumnsO = `o.object_id,o.kind,o.path,o.title,` + kbVisibleParentSQL + `,o.status,o.revision,o.hash,o.input_hash,o.output_hash,o.pinned,o.private,o.sensitive,o.last_seen_at,o.last_confirmed_at,o.updated_at,o.deleted_at,o.expire_at`

// kbEntityMetaView exposes the user-facing metadata fields from kb_entity_meta.
type kbEntityMetaView struct {
	Aliases       []string `json:"aliases,omitempty"`
	OneLine       string   `json:"one_line,omitempty"`
	Goal          string   `json:"goal,omitempty"`
	MyRole        string   `json:"my_role,omitempty"`
	Note          string   `json:"note,omitempty"`
	ProjectKind   string   `json:"project_kind,omitempty"`
	ProjectStatus string   `json:"project_status,omitempty"`
	Importance    string   `json:"importance,omitempty"`
	Relevance     int      `json:"relevance,omitempty"`
	Tags          []string `json:"tags,omitempty"`
	Keywords      []string `json:"keywords,omitempty"`
}

func kbEntityMetaToView(m kbEntityMeta) kbEntityMetaView {
	return kbEntityMetaView{
		Aliases:       m.Aliases,
		OneLine:       m.OneLine,
		Goal:          m.Goal,
		MyRole:        m.MyRole,
		Note:          m.Note,
		ProjectKind:   m.ProjectKind,
		ProjectStatus: m.ProjectStatus,
		Importance:    m.Importance,
		Relevance:     m.Relevance,
		Tags:          m.Tags,
		Keywords:      m.Keywords,
	}
}

// kbItemView exposes structured metadata for a Feishu document or meeting item.
type kbItemView struct {
	ItemKind     string `json:"item_kind"`
	CanonicalURL string `json:"canonical_url,omitempty"`
	Source       string `json:"source,omitempty"`
	ChatID       string `json:"chat_id,omitempty"`
	WhereName    string `json:"where_name,omitempty"`
	ItemAt       int64  `json:"item_at,omitempty"`
}

// kbEntryView extends kbObject with list/header metadata so the library list
// and detail view render status, importance, summaries, tags, and counts
// without extra round-trips.
type kbEntryView struct {
	kbObject
	OneLine       string   `json:"one_line,omitempty"`
	Goal          string   `json:"goal,omitempty"`
	MyRole        string   `json:"my_role,omitempty"`
	Note          string   `json:"note,omitempty"`
	ProjectKind   string   `json:"project_kind,omitempty"`
	ProjectStatus string   `json:"project_status,omitempty"`
	Importance    string   `json:"importance,omitempty"`
	Relevance     int      `json:"relevance,omitempty"`
	Tags          []string `json:"tags,omitempty"`
	Keywords      []string `json:"keywords,omitempty"`
	Source        string   `json:"source,omitempty"`
	ChatKind      string   `json:"chat_kind,omitempty"`
	WhereName     string   `json:"where_name,omitempty"`
	ItemKind      string   `json:"item_kind,omitempty"`
	ItemURL       string   `json:"item_url,omitempty"`
	ProjectCount  int      `json:"project_count,omitempty"`
	ChatCount     int      `json:"chat_count,omitempty"`
	PointCount    int      `json:"point_count,omitempty"`
}

// kbObjectStore wraps the short SQL transactions for archive rows. The single
// connection means callers must not hold these across file/network work.
type kbObjectStore struct {
	db *sql.DB
}

func (store *kbObjectStore) upsert(o *kbObject) error {
	return store.upsertTx(store.db, o)
}

// kbTxExecer is satisfied by both *sql.DB and *sql.Tx.
type kbTxExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// upsertTx is the transactional form of upsert used when visibility and index
// changes must share one commit boundary.
func (store *kbObjectStore) upsertTx(ex kbTxExecer, o *kbObject) error {
	if o.ID == "" || o.Kind == "" || o.Path == "" {
		return errors.New("kb object requires id, kind and path")
	}
	if o.Status == "" {
		o.Status = kbObjectActive
	}
	if o.Revision == 0 {
		o.Revision = 1
	}
	o.Private = o.forcedPrivate()
	now := time.Now().Unix()
	if o.UpdatedAt == 0 {
		o.UpdatedAt = now
	}
	if o.LastSeenAt == 0 {
		o.LastSeenAt = now
	}
	_, err := ex.Exec(`INSERT INTO kb_objects(object_id,kind,path,title,parent_id,status,revision,hash,input_hash,output_hash,pinned,private,sensitive,last_seen_at,last_confirmed_at,updated_at,deleted_at,expire_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(object_id) DO UPDATE SET kind=excluded.kind,path=excluded.path,title=excluded.title,parent_id=excluded.parent_id,
			status=excluded.status,revision=excluded.revision,hash=excluded.hash,input_hash=excluded.input_hash,output_hash=excluded.output_hash,
			pinned=excluded.pinned,private=excluded.private,sensitive=excluded.sensitive,
			last_seen_at=excluded.last_seen_at,last_confirmed_at=excluded.last_confirmed_at,updated_at=excluded.updated_at,deleted_at=excluded.deleted_at,expire_at=excluded.expire_at`,
		o.ID, o.Kind, o.Path, o.Title, o.ParentID, o.Status, o.Revision, o.Hash, o.InputHash, o.OutputHash,
		boolInt(o.Pinned), boolInt(o.Private), boolInt(o.Sensitive), o.LastSeenAt, o.LastConfirmedAt, o.UpdatedAt, o.DeletedAt, o.ExpireAt)
	return err
}

// upsertFromIngestTx applies the deterministic pipeline's conflict policy
// inside a transaction: a new message may only refresh material fields and the
// retention deadline, never revive a trashed object or clear human-directed
// fields. The WHERE clause turns the conflict update into a no-op for trashed
// rows.
func (store *kbObjectStore) upsertFromIngestTx(ex kbTxExecer, o *kbObject) error {
	if o.ID == "" || o.Kind == "" || o.Path == "" {
		return errors.New("kb object requires id, kind and path")
	}
	o.Private = o.forcedPrivate()
	now := time.Now().Unix()
	if o.UpdatedAt == 0 {
		o.UpdatedAt = now
	}
	if o.LastSeenAt == 0 {
		o.LastSeenAt = now
	}
	_, err := ex.Exec(`INSERT INTO kb_objects(object_id,kind,path,title,parent_id,status,revision,hash,input_hash,output_hash,pinned,private,sensitive,last_seen_at,last_confirmed_at,updated_at,deleted_at,expire_at)
		VALUES(?,?,?,?,?,'active',1,'',?,'',0,?,0,?,0,?,0,?)
		ON CONFLICT(object_id) DO UPDATE SET kind=excluded.kind,path=excluded.path,title=excluded.title,
			last_seen_at=excluded.last_seen_at,updated_at=excluded.updated_at,input_hash=excluded.input_hash,expire_at=excluded.expire_at,
			status=CASE WHEN kb_objects.status=? THEN ? ELSE kb_objects.status END
			WHERE kb_objects.status<>?`,
		o.ID, o.Kind, o.Path, o.Title, o.ParentID, o.InputHash, boolInt(o.Private), o.LastSeenAt, o.UpdatedAt, o.ExpireAt,
		kbObjectFading, kbObjectActive, kbObjectTrashed)
	return err
}

func (store *kbObjectStore) get(id string) (*kbObject, error) {
	row := store.db.QueryRow(`SELECT `+kbObjectColumns+`
		FROM kb_objects WHERE object_id=?`, id)
	return scanKBObject(row)
}

// list returns active objects of the given kinds (empty kind means all),
// newest updated first, bounded by limit.
func (store *kbObjectStore) list(kinds []string, limit int) ([]kbObject, error) {
	return store.listWithStatus(kinds, limit, []string{kbObjectActive})
}

func (store *kbObjectStore) listWithStatus(kinds []string, limit int, statuses []string) ([]kbObject, error) {

	if limit <= 0 || limit > kbFolderMaxEntries {
		limit = kbSearchDefaultLimit
	}
	q := `SELECT ` + kbObjectColumnsO + ` FROM kb_objects o WHERE ` + kbVisibleObjectSQL + ` AND status IN (` + placeholders(len(statuses)) + `)`
	args := idsToAny(statuses)
	if len(kinds) > 0 {
		q += ` AND kind IN (` + placeholders(len(kinds)) + `)`
		args = append(args, idsToAny(kinds)...)
	}
	q += ` ORDER BY updated_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := store.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []kbObject
	for rows.Next() {
		o, err := scanKBObject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *o)
	}
	return out, rows.Err()
}

// statusCounts returns the number of objects in every lifecycle state in one
// SQL pass, so overview statistics do not depend on the bounded list window.
func (store *kbObjectStore) statusCounts() (map[string]int, error) {
	rows, err := store.db.Query(`SELECT status, count(*) FROM kb_objects o WHERE ` + kbVisibleObjectSQL + ` GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var status string
		var n int
		if err := rows.Scan(&status, &n); err != nil {
			return nil, err
		}
		out[status] = n
	}
	return out, rows.Err()
}

// kindCounts counts objects of one kind restricted to the given statuses.
func (store *kbObjectStore) kindCounts(kind string, statuses []string) (int, error) {
	q := `SELECT count(*) FROM kb_objects WHERE kind=? AND status IN (` + placeholders(len(statuses)) + `)`
	args := append([]any{kind}, idsToAny(statuses)...)
	var n int
	return n, store.db.QueryRow(q, args...).Scan(&n)
}

// kindVisibleCounts returns per-kind and total counts for the given statuses in
// one SQL pass, so filter chips always display true database totals.
func (store *kbObjectStore) kindVisibleCounts(statuses []string) (map[string]int, error) {
	q := `SELECT kind, count(*) FROM kb_objects o WHERE ` + kbVisibleObjectSQL + ` AND status IN (` + placeholders(len(statuses)) + `) GROUP BY kind`
	rows, err := store.db.Query(q, idsToAny(statuses)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{
		"all":         0,
		kbKindProject: 0,
		kbKindTopic:   0,
		kbKindChat:    0,
		kbKindDoc:     0,
		kbKindPerson:  0,
	}
	for rows.Next() {
		var kind string
		var n int
		if err := rows.Scan(&kind, &n); err != nil {
			return nil, err
		}
		out[kind] = n
		out["all"] += n
	}
	return out, rows.Err()
}

// kbEntriesMaxLimit caps a single browser list page while allowing larger
// pages than the default 40.
const kbEntriesMaxLimit = 200

// listVisiblePage returns one paginated slice of active/fading entries with
// metadata, deterministic counts and channel hints, plus the unfiltered total
// matching kinds and query.
func (store *kbObjectStore) listVisiblePage(kinds []string, query string, offset, limit int) ([]kbEntryView, int, bool, error) {
	if limit <= 0 {
		limit = kbSearchDefaultLimit
	}
	if limit > kbEntriesMaxLimit {
		limit = kbEntriesMaxLimit
	}
	if offset < 0 {
		offset = 0
	}
	where := "WHERE " + kbVisibleObjectSQL
	// Specialize only when the kind predicate below proves the unused
	// branches false. SQLite otherwise compiles every nested evidence query.
	metaJoin := " LEFT JOIN kb_entity_meta m ON m.object_id=o.object_id "
	if len(kinds) == 1 && (kinds[0] == kbKindChat || kinds[0] == kbKindTopic || kinds[0] == kbKindDoc) {
		where = "WHERE " + kbLiveLinkTarget
		switch kinds[0] {
		case kbKindTopic:
			where += " AND " + kbTopicTitleVisible
		case kbKindDoc:
			where += " AND " + kbDocumentOriginVisible
		}
	} else {
		metaJoin += " AND (o.kind NOT IN ('person','project') OR (" + kbDerivedVisibleSQL("o.object_id") + ")) "
	}
	if len(kinds) != 1 || kinds[0] == kbKindTopic {
		// A topic note has a separate lock/hash check in enrichEntryViews.
		metaJoin += " AND (o.kind<>'topic' OR (m.one_line='' AND m.tags_json='[]' AND m.goal='' AND m.keywords_json='[]' AND m.my_role='') OR " + kbTopicMetadataVisibleSQL("m.object_id") + ") "
	}
	var args []any
	if len(kinds) > 0 {
		where += ` AND o.kind IN (` + placeholders(len(kinds)) + `)`
		args = append(args, idsToAny(kinds)...)
	}
	if q := strings.TrimSpace(query); q != "" {
		like := "%" + kbEscapeLike(strings.ToLower(q)) + "%"
		where += ` AND (LOWER(o.title) LIKE ? ESCAPE '\' OR LOWER(COALESCE(m.one_line,'')) LIKE ? ESCAPE '\' OR LOWER(COALESCE(m.tags_json,'')) LIKE ? ESCAPE '\')`
		args = append(args, like, like, like)
	}

	// Count and slice the same visible IDs. Join large metadata only for
	// this page, except when metadata participates in the search itself.
	from := " FROM kb_objects o "
	if strings.TrimSpace(query) != "" {
		from += metaJoin
	}
	from += where
	var total int
	pageSQL := `WITH page AS MATERIALIZED (SELECT o.object_id,COUNT(*) OVER() AS total` + from + `
 ORDER BY o.updated_at DESC,o.object_id LIMIT ? OFFSET ?)
 SELECT page.total,` + kbObjectColumnsO + `,
   COALESCE(m.one_line,''), COALESCE(m.goal,''), COALESCE(m.my_role,''), COALESCE(m.note,''),
		COALESCE(m.project_kind,''), COALESCE(m.project_status,''), COALESCE(m.importance,''), COALESCE(m.relevance,0),
		COALESCE(m.tags_json,'[]'), COALESCE(m.keywords_json,'[]'),
		COALESCE(it.source,''), COALESCE(it.where_name,''), COALESCE(it.item_kind,''), COALESCE(it.canonical_url,'')
		FROM page JOIN kb_objects o ON o.object_id=page.object_id
 ` + metaJoin + ` LEFT JOIN kb_items it ON it.object_id=o.object_id
 ORDER BY o.updated_at DESC,o.object_id`
	pageArgs := append(append([]any(nil), args...), limit, offset)
	rows, err := store.db.Query(pageSQL, pageArgs...)
	if err != nil {
		return nil, 0, false, err
	}
	defer rows.Close()
	out := make([]kbEntryView, 0, limit)
	for rows.Next() {
		v, err := scanKBEntryView(rows, &total)
		if err != nil {
			return nil, 0, false, err
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, false, err
	}
	if len(out) == 0 && offset > 0 {
		if err := store.db.QueryRow("SELECT COUNT(*)"+from, args...).Scan(&total); err != nil {
			return nil, 0, false, err
		}
	}
	if err := store.enrichEntryViews(out); err != nil {
		return nil, 0, false, err
	}
	hasMore := offset+len(out) < total
	return out, total, hasMore, nil
}

func scanKBEntryView(row kbRowScanner, total *int) (kbEntryView, error) {
	var v kbEntryView
	var pinned, private, sensitive int
	var tagsJSON, keywordsJSON string
	if err := row.Scan(total,
		&v.ID, &v.Kind, &v.Path, &v.Title, &v.ParentID, &v.Status, &v.Revision, &v.Hash,
		&v.InputHash, &v.OutputHash, &pinned, &private, &sensitive, &v.LastSeenAt, &v.LastConfirmedAt,
		&v.UpdatedAt, &v.DeletedAt, &v.ExpireAt,
		&v.OneLine, &v.Goal, &v.MyRole, &v.Note,
		&v.ProjectKind, &v.ProjectStatus, &v.Importance, &v.Relevance,
		&tagsJSON, &keywordsJSON,
		&v.Source, &v.WhereName, &v.ItemKind, &v.ItemURL,
	); err != nil {
		return v, err
	}
	v.Pinned, v.Private, v.Sensitive = pinned != 0, private != 0, sensitive != 0
	_ = json.Unmarshal([]byte(tagsJSON), &v.Tags)
	_ = json.Unmarshal([]byte(keywordsJSON), &v.Keywords)
	if v.Source == "" {
		v.Source = kbInferSourceFromPath(v.Path)
	}
	return v, nil
}

func kbInferSourceFromPath(p string) string {
	switch {
	case strings.HasPrefix(p, "chats/ext-larkx/") || strings.HasPrefix(p, "docs/ext-larkx/"):
		return "ext:larkx"
	case strings.HasPrefix(p, "chats/ext-lark/") || strings.HasPrefix(p, "docs/ext-lark/"):
		return "ext:lark"
	case strings.HasPrefix(p, "chats/ext-wechat/") || strings.HasPrefix(p, "docs/ext-wechat/"):
		return "ext:wechat"
	case strings.HasPrefix(p, "chats/ext-github/") || strings.HasPrefix(p, "docs/ext-github/"):
		return "ext:github"
	case strings.HasPrefix(p, "docs/wb-"):
		return "wb"
	}
	return ""
}

// The page query drops a whole metadata row when any of its generated fields
// may quote a hidden source. A human-locked note is not one of them.
func (store *kbObjectStore) restoreLockedNotes(byID map[string]*kbEntryView) error {
	var ids []string
	for id, e := range byID {
		if e.Note == "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := store.db.Query(`SELECT m.object_id,m.note FROM kb_entity_meta m WHERE m.object_id IN (`+placeholders(len(ids))+`)
		AND m.note<>'' AND EXISTS (SELECT 1 FROM json_each(m.locked_fields_json) WHERE value='note')`, idsToAny(ids)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, note string
		if err := rows.Scan(&id, &note); err != nil {
			return err
		}
		byID[id].Note = note
	}
	return rows.Err()
}

// enrichEntryViews fills per-kind summary stats (person project/chat counts,
// topic point counts, chat kind hints) in bounded grouped queries.
func (store *kbObjectStore) enrichEntryViews(entries []kbEntryView) error {
	if len(entries) == 0 {
		return nil
	}
	var personIDs, chatIDs []any
	var topicIDs []string
	byID := make(map[string]*kbEntryView, len(entries))
	for i := range entries {
		e := &entries[i]
		byID[e.ID] = e
		switch e.Kind {
		case kbKindPerson:
			personIDs = append(personIDs, e.ID)
		case kbKindTopic:
			topicIDs = append(topicIDs, e.ID)
		case kbKindChat:
			chatIDs = append(chatIDs, e.ID)
		}
	}
	if len(personIDs) > 0 {
		q := `SELECT l.from_id, o.kind, count(DISTINCT o.object_id)
			FROM kb_links l
			JOIN kb_objects o ON o.object_id=l.to_id
			WHERE l.from_id IN (` + placeholders(len(personIDs)) + `) AND l.state='active'
				AND ` + kbLiveLinkTarget + ` AND ` + kbUnblockedLink + ` AND o.kind IN ('project','chat')
			GROUP BY l.from_id, o.kind`
		rows, err := store.db.Query(q, personIDs...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var pid, kind string
			var n int
			if err := rows.Scan(&pid, &kind, &n); err != nil {
				rows.Close()
				return err
			}
			if e := byID[pid]; e != nil {
				if kind == kbKindProject {
					e.ProjectCount = n
				} else if kind == kbKindChat {
					e.ChatCount = n
				}
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	if err := store.restoreLockedNotes(byID); err != nil {
		return err
	}
	if len(topicIDs) > 0 {
		views, viewErr := kbLoadTopicViews(store.db, topicIDs, time.Now().Unix())
		for _, id := range topicIDs {
			e, v := byID[id], views[id]
			e.PointCount = len(v.Visible)
			if e.Note == "" {
				continue
			}
			stale := viewErr != nil
			if !stale {
				var err error
				stale, err = kbTopicDerivedStaleWith(store.db, &e.kbObject, kbEntityMeta{Note: e.Note}, v.All, v.Visible)
				stale = stale || err != nil
			}
			// A broken point table still allows a partial detail response. Only an
			// explicit human lock permits returning an unverifiable note.
			if stale {
				if m, err := loadKBEntityMeta(store.db, id); err != nil || !m.isLocked("note") {
					e.Note = ""
				}
			}
		}
	}
	if len(chatIDs) > 0 {
		kinds, err := kbLookupChatKinds(store.db, chatIDs)
		if err != nil {
			return err
		}
		for cid, ck := range kinds {
			if e := byID[cid]; e != nil && ck != "" {
				e.ChatKind = ck
			}
		}
	}
	return nil
}

// kbLookupChatKinds resolves chat_kind (dm/group/bot) for a batch of chat
// object IDs using kb_provenance (PK prefix on object_id) + indexed lookup on
// kb_outbox(source, ref, status), avoiding full scans of kb_outbox.
func kbLookupChatKinds(db *sql.DB, chatIDs []any) (map[string]string, error) {
	out := map[string]string{}
	if len(chatIDs) == 0 {
		return out, nil
	}
	q := `SELECT p.object_id,
		COALESCE((SELECT json_extract(ob.payload_json,'$.ChatKind') FROM kb_outbox ob
			WHERE ob.source=p.source AND ob.ref=p.ref AND ob.status IN ('stored','done') LIMIT 1), '')
		FROM (SELECT object_id, MIN(source) AS source, MIN(ref) AS ref
			FROM kb_provenance WHERE object_id IN (` + placeholders(len(chatIDs)) + `)
			GROUP BY object_id) p`
	rows, err := db.Query(q, chatIDs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid, ck string
		if err := rows.Scan(&cid, &ck); err != nil {
			return nil, err
		}
		if ck != "" {
			out[cid] = ck
		}
	}
	return out, rows.Err()
}

func (store *kbObjectStore) getEntryView(id string) (*kbEntryView, kbEntityMeta, *kbItemView, error) {
	obj, err := store.getVisible(id)
	if err != nil {
		return nil, kbEntityMeta{}, nil, err
	}
	meta, err := kbReadMeta(store.db, obj)
	if err != nil {
		return nil, kbEntityMeta{}, nil, err
	}
	var item *kbItemView
	if obj.Kind == kbKindDoc {
		var it kbItemView
		err := store.db.QueryRow(`SELECT item_kind, canonical_url, source, source_chat_id, where_name, item_at
			FROM kb_items WHERE object_id=?`, id).Scan(
			&it.ItemKind, &it.CanonicalURL, &it.Source, &it.ChatID, &it.WhereName, &it.ItemAt)
		if err == nil {
			item = &it
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, kbEntityMeta{}, nil, err
		}
	}
	view := kbEntryView{
		kbObject:      *obj,
		OneLine:       meta.OneLine,
		Goal:          meta.Goal,
		MyRole:        meta.MyRole,
		Note:          meta.Note,
		ProjectKind:   meta.ProjectKind,
		ProjectStatus: meta.ProjectStatus,
		Importance:    meta.Importance,
		Relevance:     meta.Relevance,
		Tags:          meta.Tags,
		Keywords:      meta.Keywords,
		Source:        kbInferSourceFromPath(obj.Path),
	}
	if item != nil {
		if item.Source != "" {
			view.Source = item.Source
		}
		view.WhereName = item.WhereName
		view.ItemKind = item.ItemKind
		view.ItemURL = item.CanonicalURL
	}
	slice := []kbEntryView{view}
	if err := store.enrichEntryViews(slice); err != nil {
		return nil, kbEntityMeta{}, nil, err
	}
	meta.Note = slice[0].Note
	return &slice[0], meta, item, nil
}

// readable reports whether the archive's material may still be shown: not
// in the trash and not past its retention deadline.
func (o *kbObject) readable() bool {
	return o != nil && !o.Sensitive && (o.Status == kbObjectActive || o.Status == kbObjectFading) && (o.ExpireAt == 0 || o.ExpireAt > time.Now().Unix())
}

func (store *kbObjectStore) softDelete(id string, at int64) error {
	res, err := store.db.Exec(`UPDATE kb_objects SET status=?, deleted_at=?, updated_at=? WHERE object_id=? AND status<>?`,
		kbObjectTrashed, at, at, id, kbObjectTrashed)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

type kbRowScanner interface {
	Scan(dest ...any) error
}

func scanKBObject(row kbRowScanner) (*kbObject, error) {
	var o kbObject
	var pinned, private, sensitive int
	if err := row.Scan(&o.ID, &o.Kind, &o.Path, &o.Title, &o.ParentID, &o.Status, &o.Revision, &o.Hash,
		&o.InputHash, &o.OutputHash, &pinned, &private, &sensitive, &o.LastSeenAt, &o.LastConfirmedAt,
		&o.UpdatedAt, &o.DeletedAt, &o.ExpireAt); err != nil {
		return nil, err
	}
	o.Pinned, o.Private, o.Sensitive = pinned != 0, private != 0, sensitive != 0
	return &o, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// kbEscapeLike escapes the LIKE wildcards in an object id so an id containing
// '_' or '%' cannot match a neighboring object's index rows. All callers use
// the matching `LIKE ... ESCAPE '\'` syntax.
func kbEscapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// kbSuffixPattern matches aggregate/sanitized docs whose id ends in ":"+id.
func kbSuffixPattern(objectID string) string {
	return "%:" + kbEscapeLike(objectID)
}

// kbMessagePattern matches per-message docs "<prefix>:<id>:m:<hash>".
func kbMessagePattern(objectID string) string {
	return "%:" + kbEscapeLike(objectID) + ":m:%"
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func (store *kbObjectStore) hasReceipt(source, ref, lineHash string) (bool, error) {
	var x int
	err := store.db.QueryRow(`SELECT 1 FROM kb_receipts WHERE source=? AND ref=? AND line_hash=?`, source, ref, lineHash).Scan(&x)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

// addReceiptTx records inside a transaction that one source line was archived,
// making replay idempotent via the (source, ref, line_hash) primary key so
// object, receipt, provenance and FTS share one atomic commit boundary.
func (store *kbObjectStore) addReceiptTx(tx *sql.Tx, r kbReceipt) (bool, error) {
	res, err := tx.Exec(`INSERT OR IGNORE INTO kb_receipts(source,ref,object_id,path,line_hash,body_hash,rule_set,ts)
		VALUES(?,?,?,?,?,?,?,?)`, r.Source, r.Ref, r.ObjectID, r.Path, r.LineHash, r.BodyHash, r.RuleSet, r.TS)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// kbReceipt is the idempotency record for one archived line.
type kbReceipt struct {
	Source   string
	Ref      string
	ObjectID string
	Path     string
	LineHash string
	BodyHash string
	RuleSet  string
	TS       int64
}

// addProvenance upserts the back-link proving where an object came from.
func (store *kbObjectStore) addProvenance(objectID, source, ref, locator string, at int64) error {
	_, err := store.db.Exec(`INSERT INTO kb_provenance(object_id,source,ref,locator,first_seen_at,last_seen_at)
		VALUES(?,?,?,?,?,?) ON CONFLICT(object_id,source,ref,locator) DO UPDATE SET last_seen_at=excluded.last_seen_at`,
		objectID, source, ref, locator, at, at)
	return err
}

// addProvenanceTx is the transactional form used inside the ingest commit.
func (store *kbObjectStore) addProvenanceTx(tx *sql.Tx, objectID, source, ref, locator string, at int64) error {
	_, err := tx.Exec(`INSERT INTO kb_provenance(object_id,source,ref,locator,first_seen_at,last_seen_at)
		VALUES(?,?,?,?,?,?) ON CONFLICT(object_id,source,ref,locator) DO UPDATE SET last_seen_at=excluded.last_seen_at`,
		objectID, source, ref, locator, at, at)
	return err
}

func (store *kbObjectStore) provenance(objectID string) ([]map[string]string, error) {
	rows, err := store.db.Query(`SELECT p.source,p.ref,p.locator `+kbVisibleProvenance+` ORDER BY p.first_seen_at`, objectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []map[string]string
	for rows.Next() {
		var source, ref, locator string
		if err := rows.Scan(&source, &ref, &locator); err != nil {
			return nil, err
		}
		out = append(out, map[string]string{"source": source, "ref": ref, "locator": locator})
	}
	return out, rows.Err()
}
