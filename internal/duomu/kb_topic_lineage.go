package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
)

// The title of a topic that lost its sources still quotes them, so it is replaced
// when the topic has to stay.
const kbForgottenTopicTitle = "来源已删除的主题"

// kbTopicLineage lists every archive that contributed to a topic.
func kbTopicLineage(q kbQuerier, topicID string) ([]string, error) {
	return kbStringColumn(q.Query(`SELECT json_extract(r.value,'$.id') FROM kb_topic_points p, json_each(p.sources_json) r
			WHERE p.topic_id=? AND json_extract(r.value,'$.id')<>''
		UNION SELECT source_id FROM kb_topic_pending WHERE topic_id=? AND source_id<>''
		UNION SELECT source_id FROM kb_generated WHERE node_id=?
		UNION SELECT to_id FROM kb_links WHERE from_id=? AND relation='derived_from'`, topicID, topicID, topicID, topicID))
}

// kbTopicOrphaned reports a topic without any evidence whose title was not
// taken over by a person.
func kbTopicOrphaned(q kbRowQuerier, topicID string) (bool, error) {
	var orphan bool
	err := q.QueryRow(`SELECT NOT `+kbHasPoints+` AND `+kbTopicFallback+` IS NULL AND NOT `+kbHumanTopic+`
		FROM kb_objects o WHERE o.object_id=?`, topicID).Scan(&orphan)
	return orphan, err
}

func kbForgetTopicTitleTx(tx *sql.Tx, topic *kbObject, now int64) (string, error) {
	meta, err := kbSanitizeStoredMetaTx(tx, topic.ID, now)
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(`UPDATE kb_objects SET title=?,updated_at=? WHERE object_id=?`, kbForgottenTopicTitle, now, topic.ID); err != nil {
		return "", err
	}
	topic.Title = kbForgottenTopicTitle
	return saveKBTopicPointsTx(context.Background(), tx, topic, nil, meta.Note, now)
}

// kbRestoreTopicLineageTx runs when a folded topic is split off again. Its
// evidence may have been consumed or forgotten under the primary meanwhile.
func kbRestoreTopicLineageTx(tx *sql.Tx, topic *kbObject, manifest kbMergeManifest, now int64) error {
	orphan, err := kbTopicOrphaned(tx, topic.ID)
	if err != nil || !orphan {
		return err
	}
	sources := slices.Clone(manifest.TopicSources)
	for _, l := range manifest.Links { // Manifests written before TopicSources.
		if l.FromID == topic.ID && l.Relation == kbDerivedLinkRelation {
			sources = append(sources, l.ToID)
		}
	}
	if len(sources) == 0 {
		return nil
	}
	data, err := json.Marshal(sources)
	if err != nil {
		return err
	}
	res, err := tx.Exec(`INSERT OR IGNORE INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at)
		SELECT ?,object_id,?,?,?,'',? FROM kb_objects WHERE object_id IN (SELECT value FROM json_each(?))`,
		topic.ID, kbDerivedLinkRelation, kbLinkActive, kbWriterPipeline, now, string(data))
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	_, err = kbForgetTopicTitleTx(tx, topic, now)
	return err
}

// kbDeleteNodeTx removes a derived node with its search rows. Triggers drop
// the rest of its records.
func kbDeleteNodeTx(tx *sql.Tx, id string) error {
	for _, q := range []string{
		`DELETE FROM search_fts WHERE rowid IN (SELECT id FROM search_docs WHERE doc_id LIKE ? ESCAPE '\')`,
		`DELETE FROM search_docs WHERE doc_id LIKE ? ESCAPE '\'`,
	} {
		if _, err := tx.Exec(q, kbSuffixPattern(id)); err != nil {
			return err
		}
	}
	_, err := tx.Exec(`DELETE FROM kb_objects WHERE object_id=?`, id)
	return err
}
