package duomu

import "database/sql"

// All user/agent reads start at this predicate (kb_objects AS o). Internal
// maintenance uses get to retain hidden originals for undo. A document
// extracted from a conversation inherits its source's access restrictions.
var kbDocumentOriginVisible = `(o.kind<>'doc' OR NOT EXISTS (
 SELECT 1 FROM kb_items i WHERE i.object_id=o.object_id AND i.source_chat_id<>''
 AND NOT (EXISTS (SELECT 1 FROM kb_objects origin WHERE origin.object_id=i.source_chat_id
  AND origin.status IN ('active','fading') AND origin.sensitive=0 AND (origin.expire_at=0 OR origin.expire_at>unixepoch()))
  AND ` + kbNotRemoved("o.object_id", "i.source_chat_id") + kbDocumentCitation.unmixed(kbLevelLive) + `)))`

// kbDocumentCitation is the item i of document o, dated by its link to the chat.
var kbDocumentCitation = kbCitation{"o.object_id", "i.source_chat_id", kbDocumentLinkedAt, kbDocumentLinkedAt}

const kbDocumentLinkedAt = `(SELECT g.updated_at FROM kb_links g WHERE g.from_id=o.object_id AND g.to_id=i.source_chat_id AND g.relation='derived_from')`

var kbVisibleObjectSQL = kbReadableArchive + " AND (" + kbTopicTitleVisible + ")"

const kbVisibleParentSQL = `CASE WHEN o.parent_id<>'' AND EXISTS (
 SELECT 1 FROM kb_objects parent WHERE parent.object_id=o.parent_id AND parent.kind='project'
 AND parent.status IN ('active','fading') AND parent.sensitive=0
 AND (parent.expire_at=0 OR parent.expire_at>unixepoch())
 AND NOT EXISTS (SELECT 1 FROM kb_links x WHERE x.state='excluded'
 AND ((x.from_id=o.object_id AND x.to_id=o.parent_id) OR (x.from_id=o.parent_id AND x.to_id=o.object_id))))
 THEN o.parent_id ELSE '' END`

func (store *kbObjectStore) getVisible(id string) (*kbObject, error) {
	return kbVisibleObject(store.db, id)
}

func kbVisibleObject(q kbDBQuerier, id string) (*kbObject, error) {
	rows, err := kbQuery(q, `SELECT `+kbObjectColumnsO+` FROM kb_objects o WHERE o.object_id=? AND `+kbReadableArchive, id)
	found, err := kbCollectRows(rows, err, func(r *sql.Rows) (*kbObject, error) { return scanKBObject(r) })
	if err != nil {
		return nil, err
	}
	if len(found) == 0 {
		return nil, sql.ErrNoRows
	}
	o := found[0]
	if o.Kind == kbKindTopic {
		ok, err := kbTopicTitleAllowed(q, id)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, sql.ErrNoRows
		}
	}
	return o, nil
}
