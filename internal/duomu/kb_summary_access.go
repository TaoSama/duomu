package duomu

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
)

// Text a model wrote about an archive is stored in two places: a summary file
// and the generated fields of kb_entity_meta. Neither is rewritten the moment
// one of its inputs is hidden, split off or forgotten; the archive is only
// marked. Whoever shows such text or gives it to a model again therefore reads
// it here: usableSummary for the file, kbReadMeta for one archive's fields and
// kbUsableMetaSQL for a query. TestKBGeneratedTextHasOneWayIn rejects any other
// reader.

// kbSummaryUsable reports whether everything generated about an archive may
// still be read. Topics are checked by the callers, per field.
func kbSummaryUsable(q kbDBQuerier, id, kind string) (bool, error) {
	if !kbRawKinds[kind] {
		return kbDerivedVisible(q, id)
	}
	var ok bool
	err := q.QueryRow(`SELECT output_hash<>? FROM kb_objects WHERE object_id=?`, kbSummaryInvalidated, id).Scan(&ok)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return ok, err
}

// usableSummary returns the stored summary of a chat, document, person or
// project as written, or "" when there is none that may still be read.
func (e *kbEngine) usableSummary(q kbDBQuerier, obj *kbObject) (string, error) {
	switch obj.Kind {
	case kbKindTopic:
		return "", fmt.Errorf("topic %s: summaries are rendered from its points", obj.ID)
	case kbKindDoc:
		// A shared link has no model summary. Its file is a rendering of rows
		// that are checked one by one.
		text, _, err := e.ingest.renderItemSummary(q, obj)
		if !errors.Is(err, sql.ErrNoRows) {
			return text, err
		}
	}
	// Read first: an archive retired in between is then refused below.
	text, err := e.store.readText(summaryPathFor(obj))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	ok, err := kbSummaryUsable(q, obj.ID, obj.Kind)
	if err != nil || !ok || strings.TrimSpace(string(text)) == "" {
		return "", err
	}
	return string(text), nil
}

// topicSummaryFileCurrent compares without handing out the text.
func (e *kbEngine) topicSummaryFileCurrent(topic *kbObject) (bool, error) {
	text, err := e.store.readText(kbTopicSummaryPath(topic.ID))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil && (topic.OutputHash == "" || kbHash(string(text)) == topic.OutputHash), err
}

// kbUsableMetaSQL is the condition for joining kb_entity_meta m to kb_objects o
// for its generated fields. A query that is already limited to one kind names
// it, because SQLite otherwise compiles every nested evidence check. Aliases
// are not covered: a topic nearly always has some, so checking them is left to
// kbKnownTopics, the only query that needs them.
func kbUsableMetaSQL(kind string) string {
	const topic = `(m.one_line='' AND m.importance='' AND m.tags_json='[]' AND m.goal='' AND m.keywords_json='[]' AND m.my_role='')`
	switch kind {
	case kbKindChat, kbKindDoc:
		return `o.output_hash<>'` + kbSummaryInvalidated + `'`
	case kbKindTopic:
		return `(` + topic + ` OR ` + kbTopicMetadataVisibleSQL("m.object_id") + `)`
	case kbKindPerson, kbKindProject:
		return kbDerivedVisibleSQL("o.object_id")
	}
	return kbDerivedVisibleSQL("o.object_id") + ` AND (o.kind<>'topic' OR ` + topic + ` OR ` + kbTopicMetadataVisibleSQL("m.object_id") + `)`
}

// kbReadMeta returns an archive's fields, without the generated ones when they
// may quote something hidden. What a person locked always stays.
func kbReadMeta(q kbDBQuerier, obj *kbObject) (kbEntityMeta, error) {
	m, err := loadKBEntityMeta(q, obj.ID)
	if err != nil {
		return m, err
	}
	trusted := true
	if obj.Kind != kbKindTopic {
		trusted, err = kbSummaryUsable(q, obj.ID, obj.Kind)
	} else if m.OneLine != "" || m.Goal != "" || m.MyRole != "" || m.Importance != "" || len(m.Aliases)+len(m.Tags)+len(m.Keywords) > 0 {
		err = kbQueryValue(q, "SELECT "+kbTopicMetadataVisibleSQL("m.object_id")+" FROM kb_entity_meta m WHERE m.object_id=?", []any{obj.ID}, &trusted)
	}
	if err != nil {
		return kbEntityMeta{}, err
	}
	if !trusted {
		kbSanitizeDerivedMeta(&m)
	}
	return m, nil
}
