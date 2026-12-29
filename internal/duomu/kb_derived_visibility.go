package duomu

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
)

// A cached profile collapses its inputs into a single text. It can be read
// only while every contributing edge is still usable. A chat or document has no
// inputs besides its own lines: its header goes stale together with its summary.
// The reverse-only edge check is uncorrelated: SQLite can build it once per
// query, not per result.
func kbDerivedVisibleSQL(idExpr string) string {
	return `EXISTS (SELECT 1 FROM kb_objects profile WHERE profile.object_id=` + idExpr + `
 AND (profile.kind='topic' OR (
 profile.output_hash<>'` + kbSummaryInvalidated + `'
 AND (profile.kind NOT IN ('person','project') OR NOT EXISTS (
  SELECT 1 FROM kb_links l LEFT JOIN kb_objects o ON o.object_id=l.to_id
  WHERE l.from_id=profile.object_id
  AND ((l.relation='derived_from' AND (o.object_id IS NULL OR o.kind IN ('chat','doc')))
     OR (profile.kind='person' AND l.relation='member' AND (o.object_id IS NULL OR o.kind='project')))
  AND (l.state<>'active' OR NOT ` + kbLinkedArchiveVisible + `)))
 AND (profile.kind<>'person' OR profile.object_id NOT IN (
  SELECT l.to_id FROM kb_links l LEFT JOIN kb_objects o ON o.object_id=l.from_id
  WHERE ((l.relation='participates' AND (o.object_id IS NULL OR o.kind='chat'))
     OR (l.relation='member' AND (o.object_id IS NULL OR o.kind='project')))
  AND (l.state<>'active' OR NOT ` + kbLinkedArchiveVisible + `)))
 AND (profile.kind<>'project' OR NOT EXISTS (
  SELECT 1 FROM kb_project_log l WHERE l.project_id=profile.object_id AND NOT (` + kbVisibleProjectLog + `)))
 )))`
}

func kbDerivedVisible(q kbQuerier, id string) (bool, error) {
	rows, err := kbQuery(q, "SELECT "+kbDerivedVisibleSQL("?"), id)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return false, rows.Err()
	}
	var visible bool
	if err := rows.Scan(&visible); err != nil {
		return false, err
	}
	return visible, rows.Err()
}

// Keep human-owned fields and scheduling state, never unverified model text.
func kbSanitizeDerivedMeta(m *kbEntityMeta) {
	if !m.isLocked("aliases") {
		m.Aliases = nil
	}
	if !m.isLocked("one_line") {
		m.OneLine = ""
	}
	if !m.isLocked("goal") {
		m.Goal = ""
	}
	if !m.isLocked("my_role") {
		m.MyRole = ""
	}
	if !m.isLocked("note") {
		m.Note = ""
	}
	if !m.isLocked("importance") {
		m.Importance = ""
	}
	if !m.isLocked("relevance") {
		m.Relevance = 0
	}
	if !m.isLocked("tags") {
		m.Tags = nil
	}
	if !m.isLocked("keywords") {
		m.Keywords = nil
	}
}

func kbSanitizeStoredMetaTx(tx *sql.Tx, id string, now int64) (kbEntityMeta, error) {
	meta, err := loadKBEntityMeta(tx, id)
	if err != nil {
		return meta, err
	}
	kbSanitizeDerivedMeta(&meta)
	meta.UpdatedAt = now
	return meta, saveKBEntityMetaTx(tx, meta)
}

// Record the loss of lineage before DELETE triggers remove links. Once the
// last hidden input is gone a read-time join alone would trust the old file.
type kbForgottenProfiles struct {
	mixed            []kbMixedSource
	projects, people []string
	topics           []string // cited a lost source other than through a stored point
}

// kbProfilesCiting lists people and projects generated from any of the archives
// in idsJSON.
func kbProfilesCiting(q kbQuerier, idsJSON string) ([]string, error) {
	return kbStringColumn(q.Query(`WITH input AS (SELECT value FROM json_each(?))
 SELECT object_id FROM kb_objects WHERE kind IN ('person','project') AND object_id IN (
 SELECT from_id FROM kb_links JOIN kb_objects src ON src.object_id=to_id WHERE to_id IN input AND relation='derived_from' AND src.kind IN ('chat','doc')
 UNION SELECT from_id FROM kb_links JOIN kb_objects o ON o.object_id=from_id WHERE to_id IN input AND relation='member' AND o.kind='person'
 UNION SELECT to_id FROM kb_links JOIN kb_objects o ON o.object_id=to_id WHERE from_id IN input AND relation IN ('participates','member') AND o.kind='person'
 UNION SELECT project_id FROM kb_project_log WHERE source_id IN input
 UNION SELECT node_id FROM kb_generated WHERE source_id IN input)`, idsJSON))
}

func (e *kbEngine) kbForgetProfilesTx(tx *sql.Tx, ids []string, now int64) (profiles kbForgottenProfiles, err error) {
	if len(ids) == 0 {
		return profiles, nil
	}
	data, err := json.Marshal(ids)
	if err != nil {
		return profiles, err
	}
	affected, err := kbProfilesCiting(tx, string(data))
	if err != nil {
		return profiles, err
	}
	folded, err := e.foldedProfiles(tx, ids)
	if err != nil {
		return profiles, err
	}
	direct, err := kbMixedSources(tx, string(data))
	if err != nil {
		return profiles, err
	}
	mixed, err := json.Marshal(direct)
	if err != nil {
		return profiles, err
	}
	owners, err := kbStringColumn(tx.Query(kbMixedRowsSQL+`SELECT object_id FROM kb_objects WHERE kind IN ('person','project') AND object_id IN (
 SELECT owner FROM links UNION SELECT project_id FROM logs)`, string(mixed)))
	if err != nil {
		return profiles, err
	}
	affected = append(append(affected, owners...), folded...)
	slices.Sort(affected)
	affected = slices.Compact(affected)
	// Topics also quote projects, and a project quotes the ones folded into it.
	reached, err := json.Marshal(append(slices.Clone(ids), affected...))
	if err != nil {
		return profiles, err
	}
	if profiles.mixed, err = kbMixedSources(tx, string(reached)); err != nil {
		return profiles, err
	}
	if mixed, err = json.Marshal(profiles.mixed); err != nil {
		return profiles, err
	}
	profiles.topics, err = kbStringColumn(tx.Query(`WITH gone AS (SELECT value FROM json_each(?))
 SELECT from_id FROM kb_links WHERE to_id IN gone AND relation='derived_from'
 UNION SELECT node_id FROM kb_generated WHERE source_id IN gone
 UNION SELECT topic_id FROM kb_topic_pending WHERE source_id IN gone`, string(data)))
	if err != nil {
		return profiles, err
	}
	topics, err := kbStringColumn(tx.Query(kbMixedRowsSQL+`SELECT owner FROM links UNION SELECT topic_id FROM pending`, string(mixed)))
	if err != nil {
		return profiles, err
	}
	profiles.topics = append(profiles.topics, topics...)
	doomed, err := kbStringColumn(tx.Query(kbMixedRowsSQL+`SELECT log_id FROM logs
 UNION SELECT log_id FROM kb_project_log WHERE source_id IN (SELECT value FROM json_each(?))`, string(mixed), string(data)))
	if err != nil {
		return profiles, err
	}
	doomedJSON, err := json.Marshal(doomed)
	if err != nil {
		return profiles, err
	}
	for _, id := range affected {
		kind, meta, err := profiles.invalidateTx(tx, id, nil, now)
		if err != nil {
			return profiles, err
		}
		if kind == kbKindProject {
			// Deleting a line before the cursor moves it left. Starting over
			// would turn a retention purge into an unbudgeted historical replay.
			prefix := ""
			if strings.HasPrefix(meta.DistillMark, "migrated:") {
				prefix = "migrated:"
			}
			if meta.DistillMark != "" {
				pos, err := strconv.Atoi(strings.TrimPrefix(meta.DistillMark, prefix))
				if err != nil || pos < 0 {
					// Unknown legacy cursor: do not block forget or replay history.
					pos = -1 // SQLite LIMIT -1 includes the entire timeline.
				}
				var remaining int
				if err := tx.QueryRow(`SELECT count(*) FROM (
       SELECT log_id FROM kb_project_log WHERE project_id=? ORDER BY created_at,log_id LIMIT ?
     ) WHERE log_id NOT IN (SELECT CAST(value AS INTEGER) FROM json_each(?))`, id, pos, string(doomedJSON)).Scan(&remaining); err != nil {
					return profiles, err
				}
				meta.DistillMark = prefix + strconv.Itoa(remaining)
				if err := saveKBEntityMetaTx(tx, meta); err != nil {
					return profiles, err
				}
			}
		}
	}
	return profiles, kbForgetMixedRowsTx(tx, string(mixed))
}

// invalidateTx is the only way to retire a cached person or project profile:
// it drops the stored summary's authority, the unlocked model text and the
// search row together. keepAliases are known to predate the lost input.
// Call purgeForgottenProfiles after commit to remove the summary files.
func (p *kbForgottenProfiles) invalidateTx(tx *sql.Tx, id string, keepAliases []string, now int64) (string, kbEntityMeta, error) {
	var kind string
	if err := tx.QueryRow(`UPDATE kb_objects SET output_hash=?,revision=revision+1 WHERE object_id=? RETURNING kind`, kbSummaryInvalidated, id).Scan(&kind); err != nil {
		return "", kbEntityMeta{}, err
	}
	meta, err := loadKBEntityMeta(tx, id)
	if err != nil {
		return "", kbEntityMeta{}, err
	}
	aliases := slices.DeleteFunc(slices.Clone(meta.Aliases), func(a string) bool { return !slices.Contains(keepAliases, a) })
	kbSanitizeDerivedMeta(&meta)
	if !meta.isLocked("aliases") {
		meta.Aliases = aliases
	}
	if kind == kbKindProject {
		p.projects = append(p.projects, id)
		meta.Dirty = true
	} else {
		p.people = append(p.people, id)
	}
	meta.UpdatedAt = now
	if err := saveKBEntityMetaTx(tx, meta); err != nil {
		return "", kbEntityMeta{}, err
	}
	_, err = deleteSearchDoc(tx, "kb:"+kind+":"+id)
	return kind, meta, err
}

// The stale bit is authoritative even if a process exits before file cleanup.
// Serialize cleanup with writers so a fresh profile cannot be removed.
func (e *kbEngine) purgeForgottenProfiles(p kbForgottenProfiles) []string {
	var failures []string
	for _, id := range append(p.people, p.projects...) {
		if err := e.purgeForgottenProfile(id); err != nil {
			failures = append(failures, id+": "+err.Error())
		}
	}
	return failures
}

func (e *kbEngine) purgeForgottenProfile(id string) error {
	tx, err := e.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var kind string
	err = tx.QueryRow("UPDATE kb_objects SET output_hash=output_hash WHERE object_id=? AND output_hash=? RETURNING kind", id, kbSummaryInvalidated).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	meta, err := loadKBEntityMeta(tx, id)
	if err != nil {
		return err
	}
	if !meta.isLocked("summary") {
		if err := e.store.remove(summaryPathFor(&kbObject{ID: id, Kind: kind})); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if kind == kbKindPerson {
		return e.ingest.writePersonSummary(id)
	}
	return nil
}

// Tags and aliases have no per-source evidence. A visible point can keep
// the topic in the list while some of its original wording remains private.
// owner is a qualified column from the calling SQL, never user input.
func kbTopicMetadataVisibleSQL(owner string) string {
	return `NOT EXISTS (SELECT 1 FROM (
   SELECT p.topic_id tid,` + kbPointCitation.Src + ` src,1 active,` + kbPointCitation.Since + ` since,` + kbPointCitation.Until + ` until,NULL hash
    FROM kb_topic_points p, json_each(p.sources_json) r WHERE p.topic_id=` + owner + `
   UNION ALL ` + kbTopicRefsSQL(owner, "") + `
 ) refs LEFT JOIN kb_objects o ON o.object_id=refs.src WHERE NOT ` + kbTopicCitation.visible(kbLevelEvidence) + `)`
}
