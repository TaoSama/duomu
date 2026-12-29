package duomu

import "fmt"

// While two conversations were merged, lines written for the primary may quote
// either of them. After the split such a line needs both to be readable.
const kbUncombinedLog = `NOT EXISTS (SELECT 1 FROM kb_merges past WHERE past.split=1 AND past.primary_id=l.source_id
 AND l.created_at BETWEEN past.created_at AND past.undone_at
 AND NOT EXISTS (SELECT 1 FROM kb_objects other WHERE other.object_id=past.merged_id AND other.status IN ('active','fading')
  AND other.sensitive=0 AND (other.expire_at=0 OR other.expire_at>unixepoch())))`

// l is a timeline row. Merge receipts are the only non-archive sources: verify
// their ownership and active manifest instead of trusting an ID prefix.
const kbVisibleProjectLog = `(
 EXISTS (SELECT 1 FROM kb_objects o WHERE o.object_id=l.source_id AND o.kind IN ('chat','doc') AND ` + kbUncombinedLog + ` AND ` + kbLiveLinkTarget + ` AND ` + kbDocumentOriginVisible + `
   AND NOT EXISTS (SELECT 1 FROM kb_links x WHERE x.state='excluded'
    AND ((x.from_id=l.project_id AND x.to_id=l.source_id)
      OR (x.from_id=l.source_id AND x.to_id=l.project_id))))
 OR EXISTS (SELECT 1 FROM kb_merges receipt JOIN kb_objects merged ON merged.object_id=receipt.merged_id
   WHERE receipt.merge_id=l.source_id AND receipt.primary_id=l.project_id AND receipt.split=0
    AND receipt.kind='project' AND l.source_name='' AND l.input_hash=receipt.merge_id
    AND merged.sensitive=0 AND (merged.expire_at=0 OR merged.expire_at>unixepoch())))`

// The distill mark counts original timeline positions, not visible rows. Apply
// it before filtering so hiding an old line cannot skip the next public one.
func kbProjectLogRowsAfter(q kbQuerier, projectID string, offset int) ([]kbProjectLogRow, error) {
	rows, err := q.Query(`SELECT l.log_id,l.source_id,l.source_name,l.entry_text,l.created_at,l.position,l.total
 FROM (SELECT *,row_number() OVER (ORDER BY created_at,log_id) AS position,count(*) OVER () AS total
       FROM kb_project_log WHERE project_id=?) l
 WHERE l.position>? AND EXISTS (SELECT 1 FROM kb_objects o WHERE o.object_id=l.project_id AND `+kbLiveLinkTarget+`)
 AND `+kbVisibleProjectLog+` ORDER BY l.created_at,l.log_id`, projectID, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []kbProjectLogRow
	for rows.Next() {
		var r kbProjectLogRow
		if err := rows.Scan(&r.LogID, &r.SourceID, &r.SourceName, &r.EntryText, &r.CreatedAt, &r.Position, &r.Total); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func kbProjectInputMeta(q kbDBQuerier, id string) (kbEntityMeta, bool, error) {
	var live bool
	if err := q.QueryRow(`SELECT `+kbLiveLinkTarget+` FROM kb_objects o WHERE o.object_id=? AND o.kind='project'`, id).Scan(&live); err != nil {
		return kbEntityMeta{}, false, err
	}
	if !live {
		return kbEntityMeta{}, false, errKBGenerationIneligible
	}
	meta, err := loadKBEntityMeta(q, id)
	if err != nil {
		return kbEntityMeta{}, false, err
	}
	trusted, err := kbDerivedVisible(q, id)
	if err != nil {
		return kbEntityMeta{}, false, err
	}
	if !trusted {
		kbSanitizeDerivedMeta(&meta)
	}
	return meta, trusted, nil
}

func kbProjectDistillInput(q kbDBQuerier, obj *kbObject, repair bool) (KBDistillInput, error) {
	meta, _, err := kbProjectInputMeta(q, obj.ID)
	if err != nil {
		return KBDistillInput{}, err
	}
	start := 0
	if !repair {
		if _, err := fmt.Sscanf(meta.DistillMark, "%d", &start); err != nil || start < 0 {
			start = 0
		}
	}
	rows, err := kbProjectLogRowsAfter(q, obj.ID, start)
	if err != nil {
		return KBDistillInput{}, err
	}
	if len(rows) == 0 {
		return KBDistillInput{}, nil
	}
	var lines []string
	usedBytes := 0
	for _, r := range rows {
		line := clip(formatKBProjectLogLine(r), kbTopicDistillLineMaxRunes)
		if usedBytes > 0 && usedBytes+len(line)+1 > kbTopicDistillInputMaxBytes {
			break
		}
		lines = append(lines, line)
		usedBytes += len(line) + 1
	}
	return KBDistillInput{Language: kbLangChinese, Project: true, Name: obj.Title, Goal: meta.Goal,
		From: rows[0].Position, To: rows[len(lines)-1].Position, Total: rows[0].Total,
		Lines: lines, MaxPoints: kbTopicPointLimit}, nil
}
