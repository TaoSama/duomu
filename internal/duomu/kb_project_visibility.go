package duomu

// l is a timeline row. Merge receipts are the only non-archive sources: verify
// their ownership and active manifest instead of trusting an ID prefix.
var kbVisibleProjectLog = `(
 EXISTS (SELECT 1 FROM kb_objects o WHERE o.object_id=l.source_id AND o.kind IN ('chat','doc')
  AND ` + kbCitation{"l.project_id", "l.source_id", "l.created_at", "l.created_at"}.visible(kbLevelArchive) + `
  AND (o.kind<>'doc' OR NOT EXISTS (SELECT 1 FROM kb_items i WHERE i.object_id=l.source_id
   AND NOT ` + kbNotRemoved("l.project_id", "i.source_chat_id") + `)))
 OR EXISTS (SELECT 1 FROM kb_merges receipt JOIN kb_objects merged ON merged.object_id=receipt.merged_id
   WHERE receipt.merge_id=l.source_id AND receipt.primary_id=l.project_id AND receipt.split=0
    AND receipt.kind='project' AND l.source_name='' AND l.input_hash=receipt.merge_id
    AND merged.sensitive=0 AND (merged.expire_at=0 OR merged.expire_at>unixepoch())))`

// The distill mark counts original timeline positions, not visible rows. Apply
// it before filtering so hiding an old line cannot skip the next public one.
func kbProjectLogRowsAfter(q kbQuerier, projectID string, offset int) ([]kbProjectLogRow, error) {
	rows, err := kbQuery(q, `SELECT l.log_id,l.source_id,l.source_name,l.entry_text,l.distilled,l.created_at,l.position,l.total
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
		if err := rows.Scan(&r.LogID, &r.SourceID, &r.SourceName, &r.EntryText, &r.Distilled, &r.CreatedAt, &r.Position, &r.Total); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func kbProjectInputMeta(q kbDBQuerier, id string) (kbEntityMeta, error) {
	var live bool
	if err := q.QueryRow(`SELECT `+kbLiveLinkTarget+` FROM kb_objects o WHERE o.object_id=? AND o.kind='project'`, id).Scan(&live); err != nil {
		return kbEntityMeta{}, err
	}
	if !live {
		return kbEntityMeta{}, errKBGenerationIneligible
	}
	return kbReadMeta(q, &kbObject{ID: id, Kind: kbKindProject})
}

func kbProjectDistillInput(q kbDBQuerier, obj *kbObject, repair bool) (KBDistillInput, error) {
	return kbProjectDistillInputMode(q, obj, repair, false)
}

func kbProjectDistillInputMode(q kbDBQuerier, obj *kbObject, repair, allowBackfill bool) (KBDistillInput, error) {
	meta, err := kbProjectInputMeta(q, obj.ID)
	if err != nil {
		return KBDistillInput{}, err
	}
	rows, err := kbProjectLogRowsAfter(q, obj.ID, 0)
	if err != nil {
		return KBDistillInput{}, err
	}
	if len(rows) == 0 {
		return KBDistillInput{}, nil
	}
	if repair {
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
		if len(lines) == 0 {
			return KBDistillInput{}, nil
		}
		return KBDistillInput{Language: kbLangChinese, Project: true, Name: obj.Title, Goal: meta.Goal,
			From: rows[0].Position, To: rows[len(lines)-1].Position, Total: rows[0].Total,
			Lines: lines, MaxPoints: kbTopicPointLimit}, nil
	}
	fromPos, toPos, lines, _ := kbProjectDistillSlicePositions(rows, meta.DistillMark, allowBackfill)
	if len(lines) == 0 {
		return KBDistillInput{}, nil
	}
	return KBDistillInput{Language: kbLangChinese, Project: true, Name: obj.Title, Goal: meta.Goal,
		From: fromPos, To: toPos, Total: rows[0].Total,
		Lines: lines, MaxPoints: kbTopicPointLimit}, nil
}
