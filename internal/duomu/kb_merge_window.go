package duomu

import (
	"database/sql"
	"encoding/json"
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

// ensureKBPastMerges keeps kb_past_merges: one row per archive (src) that once
// held another (other), with the period in which the two were mixed. An
// enclosing merge passes the mix on to its own primary, and an archive that is
// folded into another one again is represented by its current holder. Triggers
// recompute it from kb_merges, so that reads need only a lookup and no write
// path has to remember it.
func ensureKBPastMerges(db *sql.DB, store *kbStore) error {
	if err := nameFoldedArchives(db, store); err != nil {
		return err
	}
	const recompute = `
 DELETE FROM kb_past_merges;
 INSERT INTO kb_past_merges(src,other,since,until) SELECT src,other,since,until FROM kb_past_merges_live;
`
	ddl := `
CREATE TABLE IF NOT EXISTS kb_past_merges(src TEXT NOT NULL, other TEXT NOT NULL, since INTEGER NOT NULL, until INTEGER NOT NULL,
 PRIMARY KEY(src,other,since,until)) WITHOUT ROWID;
DROP VIEW IF EXISTS kb_past_merges_live;
CREATE VIEW kb_past_merges_live AS WITH RECURSIVE mixed(src,other,since,until) AS (
  SELECT primary_id,merged_id,created_at,CASE WHEN undone_at<created_at THEN 9223372036854775807 ELSE undone_at END
   FROM kb_merges WHERE split=1
  UNION SELECT outer_merge.primary_id,m.other,MAX(m.since,outer_merge.created_at),
    CASE WHEN outer_merge.split=0 OR outer_merge.undone_at<outer_merge.created_at THEN m.until ELSE MIN(m.until,outer_merge.undone_at) END
   FROM mixed m JOIN kb_merges outer_merge ON outer_merge.merged_id=m.src
   WHERE outer_merge.created_at<=m.until AND (outer_merge.split=0 OR outer_merge.undone_at<outer_merge.created_at OR outer_merge.undone_at>=m.since)
  UNION SELECT m.src,again.primary_id,m.since,m.until
   FROM mixed m JOIN kb_merges again ON again.merged_id=m.other AND again.split=0
 ) SELECT src,other,since,until FROM mixed WHERE other NOT IN (SELECT merged_id FROM kb_merges WHERE split=0);
`
	for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
		name := "kb_past_merges_" + strings.ToLower(op)
		ddl += "DROP TRIGGER IF EXISTS " + name + ";\nCREATE TRIGGER " + name + " AFTER " + op + " ON kb_merges BEGIN" + recompute + "END;\n"
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(ddl + recompute); err != nil {
		return err
	}
	return tx.Commit()
}

// nameFoldedArchives fills in merged_id of merges undone before that column
// existed. Without it nothing tells which archive the primary's text of that
// period also quotes, and all of it would stay hidden.
func nameFoldedArchives(db *sql.DB, store *kbStore) error {
	paths, err := kbStringColumn(db.Query(`SELECT manifest_path FROM kb_merges WHERE split=1 AND merged_id=''`))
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

// visible is the SQL condition that Owner may show what it took from Src: every
// archive the text may quote satisfies readable, a condition on kb_objects o,
// and none of them was removed from Owner.
func (c kbCitation) visible(readable string) string {
	return c.quotes("SELECT "+c.Src+" id,"+c.Owner+" owner UNION ALL ", readable)
}

// quotes checks the archives selected by cited, if any, and those folded into
// Src at that time. Src may be a list of archives.
func (c kbCitation) quotes(cited, readable string) string {
	return `NOT EXISTS (SELECT 1 FROM (` + cited + `SELECT past.other id,` + c.Owner + ` owner FROM kb_past_merges past
  WHERE past.src IN (` + c.Src + `) AND COALESCE(` + c.Since + `<=past.until AND ` + c.Until + `>=past.since,1)) quoted
 LEFT JOIN kb_objects o ON o.object_id=quoted.id WHERE o.object_id IS NULL OR NOT (` + readable + `)
 OR EXISTS (SELECT 1 FROM kb_links x WHERE x.state='excluded'
  AND ((x.from_id=quoted.owner AND x.to_id=quoted.id) OR (x.from_id=quoted.id AND x.to_id=quoted.owner))))`
}

// kbLinkCitation is a kb_links row l. One that dates from a merge may stem from
// either half, whichever end was merged, unless a person made it.
var kbLinkCitation = kbCitation{"CASE past.src WHEN l.from_id THEN l.to_id ELSE l.from_id END", "l.from_id,l.to_id",
	"l.updated_at", "CASE l.holder WHEN 'user' THEN -1 ELSE l.updated_at END"}

// kbLinkedArchiveVisible checks the end of l that names the source of owner.
func kbLinkedArchiveVisible(end, owner string) string {
	return kbLinkCitation.quotes("SELECT "+end+" id,"+owner+" owner UNION ALL ", kbReadableArchive)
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
		ids, err := kbStringColumn(q.Query(`SELECT object_id FROM kb_objects o WHERE object_id IN (`+placeholders(len(chunk))+`)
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
const kbMixedRowsSQL = `WITH mixed AS MATERIALIZED (SELECT value->>'$.id' id,value->>'$.since' since,value->>'$.until' until FROM json_each(?)),
 logs AS (SELECT l.log_id,l.project_id FROM kb_project_log l JOIN mixed ON l.source_id=mixed.id AND l.created_at BETWEEN mixed.since AND mixed.until),
 pending AS (SELECT p.id,p.topic_id FROM kb_topic_pending p JOIN mixed ON p.source_id=mixed.id AND p.created_at BETWEEN mixed.since AND mixed.until),
 links AS (SELECT l.rowid link,mixed.id source,CASE WHEN l.from_id=mixed.id THEN l.to_id ELSE l.from_id END owner FROM kb_links l
  JOIN mixed ON mixed.id IN (l.from_id,l.to_id) AND l.updated_at BETWEEN mixed.since AND mixed.until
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
