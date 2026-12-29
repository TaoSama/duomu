package duomu

import "database/sql"

// All user/agent reads start at this predicate (kb_objects AS o). Internal
// maintenance uses get to retain hidden originals for undo. A document
// extracted from a conversation inherits its source's access restrictions.
const kbDocumentOriginVisible = `(o.kind<>'doc' OR NOT EXISTS (
 SELECT 1 FROM kb_items i WHERE i.object_id=o.object_id AND i.source_chat_id<>''
 AND NOT EXISTS (SELECT 1 FROM kb_objects origin WHERE origin.object_id=i.source_chat_id
 AND origin.status IN ('active','fading') AND origin.sensitive=0
 AND (origin.expire_at=0 OR origin.expire_at>unixepoch())
 AND NOT EXISTS (SELECT 1 FROM kb_links x WHERE x.state='excluded' AND
 ((x.from_id=o.object_id AND x.to_id=i.source_chat_id) OR (x.from_id=i.source_chat_id AND x.to_id=o.object_id))))))`

var kbVisibleObjectSQL = kbLiveLinkTarget + " AND " + kbDocumentOriginVisible + " AND (" + kbTopicTitleVisible + ")"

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
	o, err := scanKBObject(q.QueryRow(`SELECT `+kbObjectColumnsO+` FROM kb_objects o WHERE o.object_id=? AND `+kbLiveLinkTarget+` AND `+kbDocumentOriginVisible, id))
	if err != nil {
		return nil, err
	}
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

func kbReadMeta(q kbDBQuerier, obj *kbObject) (kbEntityMeta, error) {
	m, err := loadKBEntityMeta(q, obj.ID)
	if err != nil {
		return m, err
	}
	if obj.Kind == kbKindTopic && (m.OneLine != "" || m.Goal != "" || m.MyRole != "" || len(m.Aliases)+len(m.Tags)+len(m.Keywords) > 0) {
		var trusted bool
		if err := q.QueryRow("SELECT "+kbTopicMetadataVisibleSQL("m.object_id")+" FROM kb_entity_meta m WHERE m.object_id=?", obj.ID).Scan(&trusted); err != nil {
			return kbEntityMeta{}, err
		}
		if !trusted {
			kbSanitizeDerivedMeta(&m)
		}
	}
	if obj.Kind == kbKindProject || obj.Kind == kbKindPerson {
		ok, err := kbDerivedVisible(q, obj.ID)
		if err != nil {
			return kbEntityMeta{}, err
		}
		if !ok {
			kbSanitizeDerivedMeta(&m)
		}
	}
	return m, nil
}
