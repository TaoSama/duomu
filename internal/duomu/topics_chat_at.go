package duomu

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"time"
)

const (
	topicChatAtKVKey = "topic_chat_at"
	topicDoneAtKVKey = "topic_done_at"
	keepTopicChatAt  = 500
)

func (sp *Super) loadTopicChatAt() error {
	if sp.db == nil {
		return nil
	}
	sp.loadTopicDoneAtLocked()
	var raw string
	err := sp.db.QueryRow(`SELECT v FROM kv WHERE k = ?`, topicChatAtKVKey).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil {
		var loaded map[string]time.Time
		if err := json.Unmarshal([]byte(raw), &loaded); err != nil {
			log.Printf("load topic chat times: %v", err)
		} else {
			sp.topicChatAt = make(map[string]time.Time, len(loaded))
			for name, at := range loaded {
				if name != "" && !at.IsZero() {
					sp.topicChatAt[name] = at
				}
			}
		}
	}
	return sp.loadPendingTopicChatRecomputesLocked()
}

func (sp *Super) loadTopicDoneAtLocked() {
	if sp.db == nil {
		return
	}
	var raw string
	if err := sp.db.QueryRow(`SELECT v FROM kv WHERE k = ?`, topicDoneAtKVKey).Scan(&raw); err != nil {
		return
	}
	var loaded map[string]time.Time
	if err := json.Unmarshal([]byte(raw), &loaded); err != nil {
		log.Printf("load topic done times: %v", err)
		return
	}
	sp.topicDoneAt = make(map[string]time.Time, len(loaded))
	for name, at := range loaded {
		if name != "" && !at.IsZero() {
			sp.topicDoneAt[name] = at
		}
	}
}

func (sp *Super) saveStateWithTopicMetaLocked() error {
	extraKV, err := sp.topicMetaKVLocked()
	if err != nil {
		return err
	}
	if err := saveStateWithKVAndSearchCache(sp.db, sp.st, sp.deletedTimers, extraKV, sp.searchHashes); err != nil {
		return err
	}
	sp.markTopicMetaSavedLocked(extraKV)
	return nil
}

func (sp *Super) prepareEntryTopicDoneLocked(e *Entry) func() {
	doneTopic, doneAt, closesTopic, reopenTopic := sp.topicDoneTransitionLocked(e, nil)
	return func() {
		if closesTopic {
			sp.recordTopicDoneAtLocked(doneTopic, doneAt)
		} else if reopenTopic != "" {
			sp.clearTopicDoneAtLocked(reopenTopic)
		}
	}
}

func (sp *Super) topicMetaKVLocked() (map[string]string, error) {
	if !sp.topicChatDirty && !sp.topicDoneDirty && !sp.topicManualDirty {
		return nil, nil
	}
	extra := map[string]string{}
	if sp.topicChatDirty {
		sp.pruneTopicChatAtLocked()
		b, err := json.Marshal(sp.topicChatAt)
		if err != nil {
			return nil, err
		}
		extra[topicChatAtKVKey] = string(b)
		pendingJSON, err := sp.topicChatRecomputeJSONLocked()
		if err != nil {
			return nil, err
		}
		extra[topicChatRecomputeKVKey] = pendingJSON
	}
	if sp.topicDoneDirty {
		pruned := pruneTopicTimeMap(sp.topicDoneAt, keepTopicChatAt)
		b, err := json.Marshal(pruned)
		if err != nil {
			return nil, err
		}
		extra[topicDoneAtKVKey] = string(b)
	}
	if manualJSON, hasManual, err := sp.manualCloseKVLocked(); err != nil {
		return nil, err
	} else if hasManual {
		extra[topicManualCloseKVKey] = manualJSON
	}
	return extra, nil
}

func (sp *Super) markTopicMetaSavedLocked(written map[string]string) {
	if _, ok := written[topicChatAtKVKey]; ok {
		sp.topicChatDirty = false
	}
	if _, ok := written[topicDoneAtKVKey]; ok {
		sp.topicDoneAt = pruneTopicTimeMap(sp.topicDoneAt, keepTopicChatAt)
		sp.topicDoneDirty = false
	}
	sp.markManualCloseSavedLocked(written)
}

func pruneTopicTimeMap(src map[string]time.Time, limit int) map[string]time.Time {
	if len(src) == 0 {
		return map[string]time.Time{}
	}
	type pair struct {
		name string
		at   time.Time
	}
	items := make([]pair, 0, len(src))
	for name, at := range src {
		if name != "" && !at.IsZero() {
			items = append(items, pair{name: name, at: at})
		}
	}
	if len(items) > limit {
		slices.SortFunc(items, func(a, b pair) int {
			if c := b.at.Compare(a.at); c != 0 {
				return c
			}
			return cmp.Compare(a.name, b.name)
		})
		items = items[:limit]
	}
	kept := make(map[string]time.Time, len(items))
	for _, item := range items {
		kept[item.name] = item.at
	}
	return kept
}

func (sp *Super) recordTopicDoneAtLocked(topic string, at time.Time) {
	if topic == "" || at.IsZero() {
		return
	}
	if sp.topicDoneAt == nil {
		sp.topicDoneAt = map[string]time.Time{}
	}
	if at.After(sp.topicDoneAt[topic]) {
		sp.topicDoneAt[topic] = at
		sp.topicDoneDirty = true
	}
}

func (sp *Super) clearTopicDoneAtLocked(topic string) {
	if topic == "" || len(sp.topicDoneAt) == 0 {
		return
	}
	if _, ok := sp.topicDoneAt[topic]; ok {
		delete(sp.topicDoneAt, topic)
		sp.topicDoneDirty = true
	}
}

func (sp *Super) pendingClosesTopicLocked(targetID, topic string, now time.Time) bool {
	if targetID == "" || topic == "" {
		return false
	}
	for _, w := range sp.st.Workers {
		if w.Topic == topic && workerRunning(w) {
			return false
		}
	}
	foundTarget := false
	for _, id := range sp.st.Deferred {
		e := sp.heldEntryLocked(id)
		if e == nil || !isMainThread(e.Thread) || e.Topic != topic {
			continue
		}
		if id != targetID {
			return false
		}
		foundTarget = true
	}
	seen := map[string]bool{}
	for i, e := range sp.st.Entries {
		if !sp.waitsLocked(i, now) {
			continue
		}
		seen[e.ID] = true
		if e.ID == targetID {
			foundTarget = true
			continue
		}
		if !e.Removed && isMainThread(e.Thread) && e.Topic == topic {
			return false
		}
	}
	if len(sp.st.Held) > 0 {
		quoted := sp.quotesLocked()
		for _, id := range sp.st.Held {
			if seen[id] {
				continue
			}
			e := sp.peekHeldEntryLocked(id)
			if e == nil || !sp.heldWaitsLocked(e, now, quoted) {
				continue
			}
			if e.ID == targetID {
				foundTarget = true
				continue
			}
			if !e.Removed && isMainThread(e.Thread) && e.Topic == topic {
				return false
			}
		}
	}
	return foundTarget
}

func (sp *Super) topicDoneTransitionLocked(e *Entry, w *Worker) (doneTopic string, doneAt time.Time, closesTopic bool, reopenTopic string) {
	if w != nil && w.Topic != "" && workerRunning(w) {
		return "", time.Time{}, false, w.Topic
	}
	if e == nil || e.Removed || !isMainThread(e.Thread) {
		return "", time.Time{}, false, ""
	}
	if e.Role == "collie" && e.Topic != "" && (len(cleanOptions(e.Options)) > 0 || e.Check) {
		return "", time.Time{}, false, e.Topic
	}
	if e.Role != "user" || e.Re == nil || e.Re.Entry == "" || e.At.IsZero() {
		return "", time.Time{}, false, ""
	}
	prompt := sp.memEntryLocked(e.Re.Entry)
	if prompt == nil {
		prompt = sp.peekHeldEntryLocked(e.Re.Entry)
	}
	if prompt == nil || prompt.Removed || prompt.Topic == "" || !isMainThread(prompt.Thread) {
		return "", time.Time{}, false, ""
	}
	if len(cleanOptions(prompt.Options)) == 0 && !prompt.Check {
		return "", time.Time{}, false, ""
	}
	if decisionReply(prompt, []*Entry{e}) == nil {
		return "", time.Time{}, false, ""
	}
	if !sp.pendingClosesTopicLocked(prompt.ID, prompt.Topic, e.At) {
		return "", time.Time{}, false, ""
	}
	return prompt.Topic, e.At, true, ""
}

func (sp *Super) prepareTopicDoneKVLocked(doneTopic string, doneAt time.Time, closesTopic bool, reopenTopic string) (string, bool, error) {
	var next map[string]time.Time
	switch {
	case closesTopic && doneTopic != "" && !doneAt.IsZero():
		if !doneAt.After(sp.topicDoneAt[doneTopic]) {
			return "", false, nil
		}
		next = pruneTopicTimeMap(sp.topicDoneAt, keepTopicChatAt)
		next[doneTopic] = doneAt
		next = pruneTopicTimeMap(next, keepTopicChatAt)
	case reopenTopic != "":
		if _, ok := sp.topicDoneAt[reopenTopic]; !ok {
			return "", false, nil
		}
		next = pruneTopicTimeMap(sp.topicDoneAt, keepTopicChatAt)
		delete(next, reopenTopic)
	default:
		return "", false, nil
	}
	b, err := json.Marshal(next)
	if err != nil {
		return "", false, err
	}
	return string(b), true, nil
}

func (sp *Super) applyCommittedTopicDoneLocked(doneTopic string, doneAt time.Time, closesTopic bool, reopenTopic string) {
	if closesTopic && doneTopic != "" && !doneAt.IsZero() {
		if sp.topicDoneAt == nil {
			sp.topicDoneAt = map[string]time.Time{}
		}
		if doneAt.After(sp.topicDoneAt[doneTopic]) {
			sp.topicDoneAt[doneTopic] = doneAt
		}
		sp.topicDoneAt = pruneTopicTimeMap(sp.topicDoneAt, keepTopicChatAt)
		sp.topicDoneDirty = false
	} else if reopenTopic != "" && len(sp.topicDoneAt) > 0 {
		delete(sp.topicDoneAt, reopenTopic)
		sp.topicDoneDirty = false
	}
}

func (sp *Super) dismissClosesTopicLocked(id string, now time.Time) (string, bool) {
	if id == "" || now.IsZero() {
		return "", false
	}
	prompt := sp.memEntryLocked(id)
	if prompt == nil {
		prompt = sp.peekHeldEntryLocked(id)
	}
	if prompt == nil || prompt.Removed || prompt.Topic == "" || !isMainThread(prompt.Thread) {
		return "", false
	}
	if len(cleanOptions(prompt.Options)) == 0 && !prompt.Check {
		return "", false
	}
	if !sp.pendingClosesTopicLocked(prompt.ID, prompt.Topic, now) {
		return "", false
	}
	return prompt.Topic, true
}

func (sp *Super) pruneTopicChatAtLocked() {
	if len(sp.topicChatAt) <= keepTopicChatAt {
		return
	}
	type pair struct {
		name string
		at   time.Time
	}
	items := make([]pair, 0, len(sp.topicChatAt))
	for name, at := range sp.topicChatAt {
		if name != "" && !at.IsZero() {
			items = append(items, pair{name: name, at: at})
		}
	}
	slices.SortFunc(items, func(a, b pair) int {
		if c := b.at.Compare(a.at); c != 0 {
			return c
		}
		return cmp.Compare(a.name, b.name)
	})
	kept := make(map[string]time.Time, keepTopicChatAt)
	for _, item := range items[:min(len(items), keepTopicChatAt)] {
		kept[item.name] = item.at
	}
	if sp.topicChatChecked != nil {
		for name := range sp.topicChatAt {
			if _, ok := kept[name]; !ok {
				delete(sp.topicChatChecked, name)
			}
		}
	}
	sp.topicChatAt = kept
}

func (sp *Super) recordTopicChatEntryLocked(e *Entry) {
	if e == nil || e.Topic == "" || e.Removed || !isMainThread(e.Thread) || !isTopicChatEntry(e) || e.At.IsZero() {
		return
	}
	if sp.topicChatRecompute[e.Topic] {
		return
	}
	if sp.topicChatAt == nil {
		sp.topicChatAt = map[string]time.Time{}
	}
	if e.At.After(sp.topicChatAt[e.Topic]) {
		sp.topicChatAt[e.Topic] = e.At
		sp.topicChatDirty = true
	}
	if sp.topicChatChecked != nil {
		delete(sp.topicChatChecked, e.Topic)
	}
}

func (sp *Super) preserveTopicChatBeforeTrimLocked() {
	for _, e := range sp.st.Entries {
		sp.recordTopicChatEntryLocked(e)
	}
}

func (sp *Super) lookupTopicChatInDBLocked(topic string) (time.Time, error) {
	var best time.Time
	mem := make(map[string]*Entry, len(sp.st.Entries))
	for _, e := range sp.st.Entries {
		if !isMainThread(e.Thread) {
			continue
		}
		mem[e.ID] = e
		if e.Topic == topic && !e.Removed && isTopicChatEntry(e) && e.At.After(best) {
			best = e.At
		}
	}
	if sp.db == nil {
		return best, nil
	}
	err := loadRows(sp.db, `SELECT data FROM entries
		WHERE data->>'topic' = ? AND (thread = ? OR thread = '')
			AND COALESCE(data->>'removed', 0) = 0
			AND data->>'role' IN ('user', 'collie')`,
		func(e *Entry) {
			if m := mem[e.ID]; m != nil {
				return
			}
			if e.Topic == topic && !e.Removed && isTopicChatEntry(e) && e.At.After(best) {
				best = e.At
			}
		}, topic, mainThread)
	return best, err
}

func (sp *Super) topicChatAtLocked(topic string, memLatest time.Time) time.Time {
	if sp.topicChatRecompute[topic] {
		best := memLatest
		found, err := sp.lookupTopicChatInDBLocked(topic)
		if err != nil {
			log.Printf("recompute topic chat time %q: %v", topic, err)
			return best
		}
		if found.After(best) {
			best = found
		}
		delete(sp.topicChatRecompute, topic)
		sp.topicChatDirty = true
		sp.applyTopicChatAtLocked(topic, best)
		return best
	}
	best := memLatest
	if cached, ok := sp.topicChatAt[topic]; ok {
		if cached.After(best) {
			best = cached
		} else if best.After(cached) {
			sp.topicChatAt[topic] = best
			sp.topicChatDirty = true
		}
		return best
	}
	if best.IsZero() && sp.db != nil && !sp.topicChatChecked[topic] {
		found, err := sp.lookupTopicChatInDBLocked(topic)
		if err != nil {
			log.Printf("lookup topic chat time %q: %v", topic, err)
		} else if found.IsZero() {
			if sp.topicChatChecked == nil {
				sp.topicChatChecked = map[string]bool{}
			}
			sp.topicChatChecked[topic] = true
		} else {
			best = found
		}
	}
	if !best.IsZero() {
		if sp.topicChatAt == nil {
			sp.topicChatAt = map[string]time.Time{}
		}
		sp.topicChatAt[topic] = best
		sp.topicChatDirty = true
		if sp.topicChatChecked != nil {
			delete(sp.topicChatChecked, topic)
		}
	}
	return best
}
