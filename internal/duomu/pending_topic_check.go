package duomu

import (
	"database/sql"
	"encoding/json"
	"maps"
	"slices"
)

type topicCheckAcks struct {
	ids         map[string]bool
	dismissed   map[string]bool
	held        []string
	closesTopic bool
}

// prepareTopicCheckAcksLocked stages acknowledgements for a human message
// using its resolved topic. A direct quote keeps its own reply outcome.
func (sp *Super) prepareTopicCheckAcksLocked(reply *Entry) (*topicCheckAcks, error) {
	ids := map[string]bool{}
	hasPending := false
	quotedID := chatQuote(reply)
	inTopic := func(e *Entry) bool {
		return e != nil && !e.Removed && e.Topic == reply.Topic && askEntry(e)
	}
	consider := func(e *Entry) {
		if e.ID == quotedID {
			hasPending = hasPending || decisionReply(e, []*Entry{reply}) == nil
			return
		}
		if !sp.st.isDeferred(e.ID) && e.Check && len(e.Options) == 0 && e.Ask == nil && !e.requiresChoice() {
			ids[e.ID] = true
		} else {
			hasPending = true
		}
	}

	seen := make(map[string]bool)
	for i, e := range sp.st.Entries {
		if len(sp.st.Held) > 0 {
			seen[e.ID] = true
		}
		if inTopic(e) && sp.waitsLocked(i, reply.At) {
			consider(e)
		}
	}
	if len(sp.st.Held) > 0 {
		quotes := sp.quotesLocked()
		for _, id := range sp.st.Held {
			if seen[id] || sp.st.Dismissed[id] {
				continue
			}
			e, cached := sp.heldCache[id]
			if !cached {
				var err error
				e, _, err = sp.lookupEntryLocked(id)
				if err != nil {
					return nil, err
				}
			}
			if inTopic(e) && sp.heldWaitsLocked(e, reply.At, quotes) {
				consider(e)
			}
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	dismissed := maps.Clone(sp.st.Dismissed)
	maps.Copy(dismissed, ids)
	held := slices.DeleteFunc(slices.Clone(sp.st.Held), func(id string) bool { return ids[id] })
	return &topicCheckAcks{
		ids: ids, dismissed: dismissed, held: held,
		closesTopic: !hasPending && !sp.topicHasRunningWorkerLocked(reply.Topic),
	}, nil
}

func (acks *topicCheckAcks) writeTx(tx *sql.Tx) error {
	if acks == nil {
		return nil
	}
	dismissed := slices.Sorted(maps.Keys(acks.dismissed))
	for key, ids := range map[string][]string{"dismissed": dismissed, "held": acks.held} {
		data, err := json.Marshal(ids)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, key, string(data)); err != nil {
			return err
		}
	}
	return nil
}

func (sp *Super) applyTopicCheckAcksLocked(acks *topicCheckAcks) {
	if acks == nil {
		return
	}
	sp.st.Dismissed, sp.st.Held = acks.dismissed, acks.held
	for id := range acks.ids {
		delete(sp.heldCache, id)
	}
}
