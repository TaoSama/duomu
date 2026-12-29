package duomu

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"math"
	"slices"
	"strings"
)

// While archives are merged, everything generated from the primary may quote
// any of them but cites only the primary. Splitting them again therefore leaves
// text whose record of origin is incomplete. Rather than have every write path
// repair its own records, each citation is checked against past merges when it
// is read: unless it provably dates from outside the merge, the archives folded
// in at that time have to be readable too.

// kbPastMergesSchema keeps kb_past_merges: one row per archive (src) that once
// held another (other), with the period in which the two were mixed. An
// enclosing merge passes the mix on to its own primary, and an archive that is
// folded into another one again is represented by its current holder. Triggers
// recompute it from kb_merges, so that reads need only a lookup and no write
// path has to remember it.
//
// What a folded archive was mixed with before says nothing about its new
// primary, only about the links it brought along. mergeObjects therefore
// negates the dates of the links a chat brings, and such a period is stored
// negated as well: the two only ever match each other. Other archives are
// folded so rarely that their links are not told apart. Chats folded by earlier
// versions keep the dates they had; no library had any when this was written.
//
// All of it has to parse in SQLite 3.40, whose parser is limited to 100 levels:
// one definition beyond that makes the whole database unreadable for the tools
// that back it up. TestKBSchemaOpensInOlderSQLite checks this.
func kbPastMergesSchema() (objects []kbSchemaObject) {
	objects = []kbSchemaObject{
		{"table", "kb_past_merges", `CREATE TABLE kb_past_merges(src TEXT NOT NULL, other TEXT NOT NULL, since INTEGER NOT NULL, until INTEGER NOT NULL,
 PRIMARY KEY(src,other,since,until)) WITHOUT ROWID`},
		{"index", "kb_links_excluded_from", `CREATE INDEX kb_links_excluded_from ON kb_links(from_id,to_id) WHERE state='excluded'`},
		{"index", "kb_links_excluded_to", `CREATE INDEX kb_links_excluded_to ON kb_links(to_id,from_id) WHERE state='excluded'`},
		{"view", "kb_past_merges_live", `CREATE VIEW kb_past_merges_live AS WITH RECURSIVE mixed(src,other,since,until) AS (
  SELECT primary_id,merged_id,created_at,CASE WHEN undone_at<created_at THEN 9223372036854775807 ELSE undone_at END
   FROM kb_merges WHERE split=1
  UNION SELECT outer_merge.primary_id,m.other,MAX(m.since,outer_merge.created_at),
    CASE WHEN outer_merge.split=0 OR outer_merge.undone_at<outer_merge.created_at THEN m.until ELSE MIN(m.until,outer_merge.undone_at) END
   FROM mixed m JOIN kb_merges outer_merge ON outer_merge.merged_id=m.src
   WHERE m.since>=0 AND outer_merge.created_at<=m.until AND (outer_merge.split=0 OR outer_merge.undone_at<outer_merge.created_at OR outer_merge.undone_at>=m.since)
  UNION SELECT holder.primary_id,m.other,
    CASE WHEN m.since>=0 AND k.kind='chat' THEN -MIN(m.until,holder.created_at) ELSE m.since END,
    CASE WHEN m.since>=0 AND k.kind='chat' THEN -m.since ELSE MIN(m.until,holder.created_at) END
   FROM mixed m JOIN kb_merges holder ON holder.merged_id=m.src AND holder.split=0 JOIN kb_objects k ON k.object_id=holder.primary_id
   WHERE m.since<=holder.created_at
  UNION SELECT m.src,again.primary_id,m.since,m.until
   FROM mixed m JOIN kb_merges again ON again.merged_id=m.other AND again.split=0
 ) SELECT src,other,since,until FROM mixed WHERE other NOT IN (SELECT merged_id FROM kb_merges WHERE split=0)`},
	}
	for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
		name := "kb_past_merges_" + strings.ToLower(op)
		objects = append(objects, kbSchemaObject{"trigger", name, "CREATE TRIGGER " + name + " AFTER " + op + " ON kb_merges BEGIN" + kbRecomputePastMerges + "END"})
	}
	return objects
}

type kbSchemaObject struct{ kind, name, sql string }

const kbRecomputePastMerges = `
 DELETE FROM kb_past_merges;
 INSERT INTO kb_past_merges(src,other,since,until) SELECT src,other,since,until FROM kb_past_merges_live;
`

// ensureKBPastMerges creates what is missing or differs. Nearly every open
// finds it all in place and only reads.
func ensureKBPastMerges(db *sql.DB, store *kbStore) error {
	if err := nameFoldedArchives(db, store); err != nil {
		return err
	}
	objects := kbPastMergesSchema()
	ctx := context.Background()
	if outdated, err := kbOutdatedObjects(ctx, db, objects); err != nil || len(outdated) == 0 {
		return err
	}
	// Taking the write lock first makes several processes opening the database at
	// once wait for each other. A transaction that starts by reading would fail.
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	err = func() error {
		outdated, err := kbOutdatedObjects(ctx, conn, objects)
		if err != nil || len(outdated) == 0 {
			return err
		}
		ddl := ""
		for _, o := range outdated {
			ddl += "DROP " + strings.ToUpper(o.kind) + " IF EXISTS " + o.name + ";\n"
		}
		for _, o := range outdated {
			if o.sql != "" {
				ddl += o.sql + ";\n"
			}
		}
		_, err = conn.ExecContext(ctx, ddl+kbRecomputePastMerges)
		return err
	}()
	if err == nil {
		_, err = conn.ExecContext(ctx, "COMMIT")
	}
	if err != nil {
		_, rollbackErr := conn.ExecContext(ctx, "ROLLBACK")
		return errors.Join(err, rollbackErr)
	}
	return nil
}

// kbOutdatedObjects compares definitions with the stored ones. Those without
// SQL are views of an unreleased version that older SQLite cannot parse.
func kbOutdatedObjects(ctx context.Context, q rowContextQuerier, want []kbSchemaObject) ([]kbSchemaObject, error) {
	rows, err := q.QueryContext(ctx, "SELECT type,name,COALESCE(sql,'') FROM sqlite_master WHERE name LIKE 'kb!_%' ESCAPE '!'")
	stored, err := kbCollectRows(rows, err, func(r *sql.Rows) (o kbSchemaObject, err error) { return o, r.Scan(&o.kind, &o.name, &o.sql) })
	if err != nil {
		return nil, err
	}
	outdated := slices.DeleteFunc(slices.Clone(want), func(o kbSchemaObject) bool { return slices.Contains(stored, o) })
	for _, o := range stored {
		if o.kind == "view" && strings.HasPrefix(o.name, "kb_open_") {
			outdated = append(outdated, kbSchemaObject{kind: o.kind, name: o.name})
		}
	}
	return outdated, nil
}

// nameFoldedArchives fills in merged_id of merges older than that column.
// Without it nothing tells which archive the primary's text of that period also
// quotes, and all of it would stay hidden.
func nameFoldedArchives(db *sql.DB, store *kbStore) error {
	paths, err := kbStringColumn(db.Query(`SELECT manifest_path FROM kb_merges WHERE merged_id=''`))
	if err != nil {
		return err
	}
	for _, path := range paths {
		var m kbMergeManifest
		if err := store.readJSON(path, &m); err != nil {
			log.Printf("knowledge-base: read merge manifest %s: %v", path, err)
			continue
		}
		if _, err := db.Exec(`UPDATE kb_merges SET merged_id=? WHERE manifest_path=? AND merged_id=''`, m.Merged, path); err != nil {
			return err
		}
	}
	return nil
}

// kbCitation describes, as SQL expressions, a derived row owned by Owner that
// cites Src and was written between Since and Until. An unknown period counts
// as overlapping every merge.
type kbCitation struct{ Owner, Src, Since, Until string }

// kbAfterMerges dates text that was provably written after every past split. It
// is one less than the end of a split whose time is unknown, which covers all.
const kbAfterMerges = "9223372036854775806"

// kbLevel is a condition on kb_objects o that a cited archive has to satisfy.
type kbLevel string

var (
	kbLevelLive     = kbLevel(kbLiveLinkTarget)
	kbLevelArchive  = kbLevel(kbReadableArchive)
	kbLevelEvidence = kbLevel(kbReadableEvidence)

	kbLevels = []kbLevel{kbLevelLive, kbLevelArchive, kbLevelEvidence} // each includes the ones before it
)

// visible is the SQL condition that Owner may show what it took from Src: every
// archive the text may quote is readable, and none was removed from Owner.
// kb_objects o has to be Src, or NULL if that no longer exists.
func (c kbCitation) visible(level kbLevel) string {
	return `(o.object_id IS NOT NULL AND ` + string(level) + ` AND ` + kbNotRemoved(c.Owner, c.Src) + c.unmixed(level) + `)`
}

func kbNotRemoved(a, b string) string {
	return `NOT EXISTS (SELECT 1 FROM kb_links x WHERE x.state='excluded'
 AND ((x.from_id=` + a + ` AND x.to_id=` + b + `) OR (x.from_id=` + b + ` AND x.to_id=` + a + `)))`
}

const (
	kbMixBegin   = "/*mix*/"
	kbMixEnd     = "/*end*/"
	kbMixRemoved = "/*removed*/"
)

// unmixed adds the same condition for the archives folded into Src at that
// time. Src may be a list of archives. kbQuery drops or shortens this part when
// the stored merges allow it; without that it is only slower.
func (c kbCitation) unmixed(level kbLevel) string {
	return kbMixBegin + ` AND NOT EXISTS (SELECT 1 FROM kb_past_merges past WHERE past.src IN (` + c.Src + `)
 AND COALESCE(` + c.Since + `<=past.until AND ` + c.Until + `>=past.since,1)
 AND (` + level.mixClosed() + kbMixRemoved + ` OR NOT ` + kbNotRemoved(c.Owner, "past.other") + kbMixRemoved + `))` + kbMixEnd
}

// mixClosed is the condition that past.other does not satisfy the level. It may
// contain the same for a lower level, but no marks: those cannot be nested.
func (l kbLevel) mixClosed() string {
	return `NOT EXISTS (SELECT 1 FROM kb_objects o WHERE o.object_id=past.other AND ` +
		strings.NewReplacer(kbMixBegin, "", kbMixEnd, "", kbMixRemoved, "").Replace(string(l)) + `)`
}

// kbLinkCitation is a kb_links row l. One that dates from a merge may stem from
// either half, whichever end was merged, unless a person made it. A negated date
// tells that its chat has been folded since, see kbPastMergesSchema. For the
// other end it is a date like any other.
var kbLinkCitation = kbCitation{"CASE past.src WHEN l.from_id THEN l.to_id ELSE l.from_id END", "l.from_id,l.to_id",
	kbLinkDate, "CASE l.holder WHEN 'user' THEN -9223372036854775807 ELSE " + kbLinkDate + " END"}

const kbLinkDate = `CASE past.src WHEN CASE l.relation WHEN 'participates' THEN l.from_id ELSE l.to_id END THEN l.updated_at ELSE abs(l.updated_at) END`

// kbLinkedArchiveVisible checks kb_objects o at one end of l as the source of
// whatever is at the other.
var kbLinkedArchiveVisible = `(o.object_id IS NOT NULL AND ` + kbReadableArchive + ` AND ` + kbUnblockedLink + `)`

// kbQuery runs a statement built from the conditions above. SQLite compiles all
// of their text on every call, although hardly any library has merged archives
// and even then most of them can be read. It looks that up first and leaves out
// what cannot change the result.
func kbQuery(q kbQuerier, query string, args ...any) (*sql.Rows, error) {
	query, err := kbFitQuery(q, query)
	if err != nil {
		return nil, err
	}
	return q.Query(query, args...)
}

// kbQueryValue is kbQuery for a single row.
func kbQueryValue(q kbQuerier, query string, args []any, dest ...any) error {
	rows, err := kbQuery(q, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	if !rows.Next() {
		return cmp.Or(rows.Err(), sql.ErrNoRows)
	}
	return cmp.Or(rows.Scan(dest...), rows.Close())
}

// kbCutParts removes every part of query from begin through end.
func kbCutParts(query, begin, end string) string {
	var b strings.Builder
	for {
		before, rest, found := strings.Cut(query, begin)
		b.WriteString(before)
		if !found {
			return b.String()
		}
		_, query, _ = strings.Cut(rest, end)
	}
}

func kbFitQuery(q kbQuerier, query string) (string, error) {
	if !strings.Contains(query, kbMixBegin) {
		return query, nil
	}
	some, err := kbStringColumn(q.Query("SELECT other FROM kb_past_merges LIMIT 1"))
	if err != nil {
		return "", err
	}
	if some == nil {
		return kbCutParts(query, kbMixBegin, kbMixEnd), nil
	}
	rows, err := q.Query(`SELECT other,COALESCE(MAX(kind) IN ('chat','topic'),1),
		other IN (SELECT from_id FROM kb_links WHERE state='excluded' UNION SELECT to_id FROM kb_links WHERE state='excluded')
		FROM kb_past_merges LEFT JOIN kb_objects ON object_id=other GROUP BY other`)
	type mixed struct {
		id              string
		simple, removed bool
	}
	others, err := kbCollectRows(rows, err, func(r *sql.Rows) (m mixed, err error) { return m, r.Scan(&m.id, &m.simple, &m.removed) })
	if err != nil {
		return "", err
	}
	ids := make([]string, len(others))
	simple := true // a chat or topic passes every level if it is live
	removed := false
	for i, m := range others {
		ids[i] = m.id
		simple, removed = simple && m.simple, removed || m.removed
	}
	idsJSON, err := json.Marshal(ids)
	if err != nil {
		return "", err
	}
	replace := []string{}
	var closed []string
	for _, l := range kbLevels {
		if l == kbLevelEvidence && !strings.Contains(query, l.mixClosed()) {
			break
		}
		if l == kbLevelLive || !simple {
			// Each level only refers to the ones before it, which are known by now.
			find := strings.NewReplacer(replace...).Replace(`SELECT value FROM json_each(?)
				WHERE NOT EXISTS (SELECT 1 FROM kb_objects o WHERE o.object_id=value AND ` + string(l) + `)`)
			if closed, err = kbStringColumn(q.Query(find, string(idsJSON))); err != nil {
				return "", err
			}
		}
		replace = append(replace, l.mixClosed(), kbIDList("past.other", closed))
	}
	if !removed {
		query = kbCutParts(query, kbMixRemoved, kbMixRemoved)
	}
	if !removed && len(closed) == 0 {
		return kbCutParts(query, kbMixBegin, kbMixEnd), nil // every level includes the ones before it
	}
	return strings.NewReplacer(replace...).Replace(query), nil
}

// kbIDList is `expr IN (ids)` with the ids written out.
func kbIDList(expr string, ids []string) string {
	if len(ids) == 0 {
		return "0"
	}
	var b strings.Builder
	for i, id := range ids {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString("'" + strings.ReplaceAll(id, "'", "''") + "'")
	}
	return expr + " IN (" + b.String() + ")"
}

type kbPastMerge struct {
	other        string
	since, until int64
}

// kbSourceAccess answers for a batch of nodes which of their sources may be
// used. It is the counterpart of kbCitation for rows already loaded.
type kbSourceAccess struct {
	live    map[string]bool
	blocked map[string]map[string]bool // both directions of every excluded pair
	past    map[string][]kbPastMerge
}

func kbLoadSourceAccess(q kbQuerier, owners []string, refs map[string]bool, now int64) (*kbSourceAccess, error) {
	a := &kbSourceAccess{live: map[string]bool{}, past: map[string][]kbPastMerge{}}
	need := maps.Clone(refs)
	cited, err := json.Marshal(slices.Collect(maps.Keys(refs)))
	if err != nil {
		return nil, err
	}
	rows, err := q.Query("SELECT src,other,since,until FROM kb_past_merges WHERE src IN (SELECT value FROM json_each(?))", string(cited))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var src string
		var m kbPastMerge
		if err := rows.Scan(&src, &m.other, &m.since, &m.until); err != nil {
			return nil, err
		}
		a.past[src] = append(a.past[src], m)
		need[m.other] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(need))
	for id := range need {
		keys = append(keys, id)
	}
	for chunk := range slices.Chunk(keys, 500) {
		ids, err := kbStringColumn(kbQuery(q, `SELECT object_id FROM kb_objects o WHERE object_id IN (`+placeholders(len(chunk))+`)
 AND status IN ('active','fading') AND sensitive=0 AND (expire_at=0 OR expire_at>?) AND `+kbVisibleEvidence, idsToAny(chunk, now)...))
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			a.live[id] = true
		}
	}
	a.blocked, err = kbExcludedPairs(q, owners, keys)
	return a, err
}

// allows reports whether owner may show what it took from src in that period.
func (a *kbSourceAccess) allows(owner, src string, since, until int64) bool {
	usable := func(id string) bool { return a.live[id] && !a.blocked[owner][id] }
	return usable(src) && !slices.ContainsFunc(a.past[src], func(m kbPastMerge) bool {
		return since <= m.until && until >= m.since && !usable(m.other)
	})
}

// refs is the check for the sources of one topic's points.
func (a *kbSourceAccess) refs(topicID string) func(kbMapSourceRef) bool {
	return func(r kbMapSourceRef) bool {
		until := r.Until
		if until == 0 {
			until = math.MaxInt64
		}
		return a.allows(topicID, r.ID, r.Since, until)
	}
}

// kbMixedSource is an archive whose text of that period also quotes one that is
// being forgotten. Such text goes with it instead of staying hidden forever.
type kbMixedSource struct {
	ID    string `json:"id"`
	Since int64  `json:"since"`
	Until int64  `json:"until"`
}

func kbMixedSources(q kbQuerier, idsJSON string) ([]kbMixedSource, error) {
	rows, err := q.Query(`SELECT src,since,until FROM kb_past_merges WHERE other IN (SELECT value FROM json_each(?))`, idsJSON)
	return kbCollectRows(rows, err, func(r *sql.Rows) (m kbMixedSource, err error) {
		return m, r.Scan(&m.ID, &m.Since, &m.Until)
	})
}

// kbMixedRowsSQL starts a statement with the generated rows of those periods.
// A person seen in the surviving conversation itself is not one of them.
var kbMixedRowsSQL = `WITH mixed AS MATERIALIZED (SELECT value->>'$.id' id,value->>'$.since' since,value->>'$.until' until FROM json_each(?)),
 logs AS (SELECT l.log_id,l.project_id FROM kb_project_log l JOIN mixed ON l.source_id=mixed.id AND l.created_at BETWEEN mixed.since AND mixed.until),
 pending AS (SELECT p.id,p.topic_id FROM kb_topic_pending p JOIN mixed ON p.source_id=mixed.id AND p.created_at BETWEEN mixed.since AND mixed.until),
 links AS (SELECT l.rowid link,mixed.id source,CASE WHEN l.from_id=mixed.id THEN l.to_id ELSE l.from_id END owner FROM kb_links l
  JOIN mixed ON mixed.id IN (l.from_id,l.to_id) AND ` + strings.ReplaceAll(kbLinkDate, "past.src", "mixed.id") + ` BETWEEN mixed.since AND mixed.until
  JOIN kb_objects src ON src.object_id=mixed.id
  JOIN kb_objects own ON own.object_id=CASE WHEN l.from_id=mixed.id THEN l.to_id ELSE l.from_id END
  WHERE l.holder='pipeline' AND l.state='active' AND CASE WHEN src.kind IN ('chat','doc') THEN own.kind<>'doc' ELSE own.kind='topic' END
  AND (own.kind<>'person' OR NOT EXISTS (SELECT 1 FROM kb_provenance seen JOIN kb_provenance line ON line.source=seen.source AND line.ref=seen.ref
   WHERE seen.object_id=own.object_id AND line.object_id=src.object_id)))
 `

func kbForgetMixedRowsTx(tx *sql.Tx, mixedJSON string) error {
	for _, q := range []string{
		`DELETE FROM kb_project_log WHERE log_id IN (SELECT log_id FROM logs)`,
		`DELETE FROM kb_topic_pending WHERE id IN (SELECT id FROM pending)`,
		`DELETE FROM kb_generated WHERE (node_id,source_id) IN (SELECT owner,source FROM links)`,
		`DELETE FROM kb_links WHERE rowid IN (SELECT link FROM links)`,
	} {
		if _, err := tx.Exec(kbMixedRowsSQL+q, mixedJSON); err != nil {
			return err
		}
	}
	return nil
}
