package duomu

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// Keep the configuration and historical search attribution in the same
// transaction. The generation invalidates any indexer holding an older snapshot.
func (sp *Super) commitProjectScopeConfigsLocked(topic string) error {
	if sp.db == nil {
		return nil
	}
	if topic == "" {
		return sp.writeProjectScopeConfigsLocked(sp.db)
	}
	tx, err := sp.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := sp.writeProjectScopeConfigsLocked(tx); err != nil {
		return err
	}
	resolver, err := completeSearchProjectResolverTopics(tx, sp.projectScopes, sp.snapshotSearchProjectResolverLocked(), []string{topic}, sp.searchStopped)
	if err != nil {
		return err
	}
	if err := reconcileTopicSearchDocsProjectTx(tx, topic, resolver); err != nil {
		return fmt.Errorf("reconcile search project for %q: %w", topic, err)
	}
	nextGen, err := bumpSearchDeleteGenTx(tx)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	sp.searchDeleteGen = nextGen
	sp.searchHashesInit = false
	sp.searchHashes = nil
	return nil
}

func reconcileTopicSearchDocsProjectTx(tx *sql.Tx, t string, resolver searchProjectResolver) error {
	topicProj := resolver.forTopic(t)
	if _, err := tx.Exec(`UPDATE search_docs SET project=?, hash='' WHERE doc_id=? AND project != ?`, topicProj, "topic:"+strings.ToLower(t), topicProj); err != nil {
		return err
	}

	affectedFiles := map[string]bool{}
	entryIDs := make([]string, 0)
	type upd struct {
		docID   string
		project string
	}
	var updates []upd

	rows, err := tx.Query(`SELECT id, data FROM entries WHERE CASE WHEN json_valid(data) THEN LOWER(COALESCE(json_extract(data,'$.topic'),'')) = LOWER(?) AND COALESCE(json_extract(data,'$.removed'), 0) = 0 ELSE 0 END`, t)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return err
		}
		var e Entry
		if err := json.Unmarshal([]byte(raw), &e); err != nil {
			rows.Close()
			return err
		}
		if e.ID == "" {
			e.ID = id
		}
		entryIDs = append(entryIDs, e.ID)
		updates = append(updates, upd{docID: "entry:" + e.ID, project: resolver.forEntry(&e)})
		for _, p := range entryFilePaths(&e) {
			if p != "" {
				affectedFiles[p] = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	// Also catch any indexed file doc whose route_json points at one of these entries.
	if len(entryIDs) > 0 {
		const chunk = 200
		for start := 0; start < len(entryIDs); start += chunk {
			part := entryIDs[start:min(start+chunk, len(entryIDs))]
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(part)), ",")
			args := make([]any, 0, len(part))
			for _, id := range part {
				args = append(args, id)
			}
			fRows, err := tx.Query(`SELECT doc_id, COALESCE(json_extract(route_json,'$.path'),'') FROM search_docs WHERE kind='file' AND json_extract(route_json,'$.entry') IN (`+placeholders+`)`, args...)
			if err != nil {
				return err
			}
			for fRows.Next() {
				var docID, p string
				if err := fRows.Scan(&docID, &p); err != nil {
					fRows.Close()
					return err
				}
				if p == "" {
					p = strings.TrimPrefix(docID, "file:")
				}
				if p != "" {
					affectedFiles[p] = true
				}
			}
			if err := fRows.Err(); err != nil {
				fRows.Close()
				return err
			}
			fRows.Close()
		}
	}

	wRows, err := tx.Query(`SELECT name, data FROM workers WHERE CASE WHEN json_valid(data) THEN LOWER(COALESCE(json_extract(data,'$.topic'),'')) = LOWER(?) ELSE 0 END`, t)
	if err != nil {
		return err
	}
	for wRows.Next() {
		var name, raw string
		if err := wRows.Scan(&name, &raw); err != nil {
			wRows.Close()
			return err
		}
		var w Worker
		if err := json.Unmarshal([]byte(raw), &w); err != nil {
			wRows.Close()
			return err
		}
		if w.Name == "" {
			w.Name = name
		}
		updates = append(updates, upd{docID: "worker:" + w.Name, project: resolver.forWorker(&w)})
	}
	if err := wRows.Err(); err != nil {
		wRows.Close()
		return err
	}
	wRows.Close()

	for _, u := range updates {
		if _, err := tx.Exec(`UPDATE search_docs SET project=?, hash='' WHERE doc_id=? AND project != ?`, u.project, u.docID, u.project); err != nil {
			return err
		}
	}

	if len(affectedFiles) > 0 {
		if _, err := reconcileDeletedSearchDocsTx(tx, nil, affectedFiles, nil, &resolver); err != nil {
			return err
		}
	}

	return nil
}
