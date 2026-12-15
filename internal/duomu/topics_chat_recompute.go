package duomu

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"slices"
	"strings"
	"time"
)

const topicChatRecomputeKVKey = "topic_chat_recompute"

func (sp *Super) loadPendingTopicChatRecomputesLocked() error {
	var pendingRaw string
	err := sp.db.QueryRow(`SELECT v FROM kv WHERE k = ?`, topicChatRecomputeKVKey).Scan(&pendingRaw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil {
		var pending []string
		if err := json.Unmarshal([]byte(pendingRaw), &pending); err != nil {
			log.Printf("load pending topic chat recomputes: %v", err)
		} else {
			for _, topic := range pending {
				if topic = strings.TrimSpace(topic); topic != "" {
					sp.invalidateTopicChatAtLocked(topic)
				}
			}
		}
	}
	if len(sp.topicChatRecompute) > 0 {
		if err := sp.flushTopicChatAtLocked(); err != nil {
			log.Printf("recover pending topic chat times: %v", err)
		}
	}
	return nil
}

// invalidatePersistedTopicChatTx removes invalidated topics from kv['topic_chat_at']
// and records them in kv['topic_chat_recompute'] inside the same SQLite transaction
// that commits Removed=true, so a restart before recompute never serves stale cache.
func invalidatePersistedTopicChatTx(tx *sql.Tx, topics []string) error {
	unique := make([]string, 0, len(topics))
	seen := make(map[string]bool, len(topics))
	for _, topic := range topics {
		topic = strings.TrimSpace(topic)
		if topic != "" && !seen[topic] {
			seen[topic] = true
			unique = append(unique, topic)
		}
	}
	if len(unique) == 0 {
		return nil
	}

	var cacheRaw string
	err := tx.QueryRow(`SELECT v FROM kv WHERE k = ?`, topicChatAtKVKey).Scan(&cacheRaw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil {
		var cached map[string]time.Time
		if json.Unmarshal([]byte(cacheRaw), &cached) == nil {
			changed := false
			for _, topic := range unique {
				if _, ok := cached[topic]; ok {
					delete(cached, topic)
					changed = true
				}
			}
			if changed {
				b, err := json.Marshal(cached)
				if err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`,
					topicChatAtKVKey, string(b)); err != nil {
					return err
				}
			}
		}
	}

	pendingSet := make(map[string]bool, len(unique))
	var pendingRaw string
	err = tx.QueryRow(`SELECT v FROM kv WHERE k = ?`, topicChatRecomputeKVKey).Scan(&pendingRaw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil {
		var existing []string
		if json.Unmarshal([]byte(pendingRaw), &existing) == nil {
			for _, topic := range existing {
				if topic = strings.TrimSpace(topic); topic != "" {
					pendingSet[topic] = true
				}
			}
		}
	}
	for _, topic := range unique {
		pendingSet[topic] = true
	}
	pending := make([]string, 0, len(pendingSet))
	for topic := range pendingSet {
		pending = append(pending, topic)
	}
	slices.Sort(pending)
	pb, err := json.Marshal(pending)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`,
		topicChatRecomputeKVKey, string(pb))
	return err
}

func (sp *Super) topicChatRecomputeJSONLocked() (string, error) {
	return marshalTopicChatRecompute(sp.topicChatRecompute)
}

func marshalTopicChatRecompute(recompute map[string]bool) (string, error) {
	if len(recompute) == 0 {
		return "", nil
	}
	pending := make([]string, 0, len(recompute))
	for topic := range recompute {
		pending = append(pending, topic)
	}
	slices.Sort(pending)
	pb, err := json.Marshal(pending)
	if err != nil {
		return "", err
	}
	return string(pb), nil
}

func (sp *Super) saveTopicChatAtLocked() error {
	if sp.db == nil || (!sp.topicChatDirty && !sp.topicManualDirty) {
		return nil
	}
	tx, err := sp.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Remember what this transaction writes, but only clear the in-memory dirty
	// flags after Commit succeeds: a failed Exec/Commit rolls SQLite back, so
	// clearing beforehand would silently strand the pending KV forever.
	savedChat := false
	if sp.topicChatDirty {
		sp.pruneTopicChatAtLocked()
		b, err := json.Marshal(sp.topicChatAt)
		if err != nil {
			return err
		}
		pendingJSON, err := sp.topicChatRecomputeJSONLocked()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, topicChatAtKVKey, string(b)); err != nil {
			return err
		}
		if pendingJSON == "" {
			if _, err := tx.Exec(`DELETE FROM kv WHERE k = ?`, topicChatRecomputeKVKey); err != nil {
				return err
			}
		} else {
			if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, topicChatRecomputeKVKey, pendingJSON); err != nil {
				return err
			}
		}
		savedChat = true
	}
	savedManual := false
	var prunedManual map[string]manualCloseRecord
	if sp.topicManualDirty {
		manualJSON, hasManual, err := sp.manualCloseKVLocked()
		if err != nil {
			return err
		}
		if hasManual {
			if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, topicManualCloseKVKey, manualJSON); err != nil {
				return err
			}
		}
		savedManual = true
		prunedManual = pruneManualCloseMap(sp.topicManualClosed, keepTopicChatAt)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if savedChat {
		sp.topicChatDirty = false
	}
	if savedManual {
		sp.topicManualClosed = prunedManual
		sp.topicManualDirty = false
	}
	return nil
}

func (sp *Super) invalidateTopicChatAtLocked(topic string) {
	if sp.topicChatAt != nil {
		delete(sp.topicChatAt, topic)
	}
	if sp.topicChatChecked != nil {
		delete(sp.topicChatChecked, topic)
	}
	if sp.topicChatRecompute == nil {
		sp.topicChatRecompute = map[string]bool{}
	}
	sp.topicChatRecompute[topic] = true
	sp.topicChatDirty = true
}

func (sp *Super) applyTopicChatAtLocked(topic string, best time.Time) {
	if sp.topicChatAt == nil {
		sp.topicChatAt = map[string]time.Time{}
	}
	prev, had := sp.topicChatAt[topic]
	if best.IsZero() {
		if had {
			delete(sp.topicChatAt, topic)
			sp.topicChatDirty = true
		}
		if sp.topicChatChecked == nil {
			sp.topicChatChecked = map[string]bool{}
		}
		sp.topicChatChecked[topic] = true
		return
	}
	if !had || !prev.Equal(best) {
		sp.topicChatAt[topic] = best
		sp.topicChatDirty = true
	}
	if sp.topicChatChecked != nil {
		delete(sp.topicChatChecked, topic)
	}
}

func (sp *Super) recomputeTopicChatAtLocked(topic string) error {
	return sp.recomputeTopicChatAtBatchLocked([]string{topic})
}

func (sp *Super) recomputeTopicChatAtBatchLocked(topics []string) error {
	batch := make([]string, 0, len(topics))
	seen := make(map[string]bool, len(topics))
	for _, topic := range topics {
		topic = strings.TrimSpace(topic)
		if topic == "" || seen[topic] {
			continue
		}
		seen[topic] = true
		batch = append(batch, topic)
		sp.invalidateTopicChatAtLocked(topic)
	}
	if len(batch) == 0 {
		return nil
	}
	var readErr error
	for _, topic := range batch {
		best, err := sp.lookupTopicChatInDBLocked(topic)
		if err != nil {
			log.Printf("recompute topic chat time %q: %v", topic, err)
			if readErr == nil {
				readErr = err
			}
			continue
		}
		delete(sp.topicChatRecompute, topic)
		sp.topicChatDirty = true
		sp.applyTopicChatAtLocked(topic, best)
	}
	var saveErr error
	if sp.topicChatDirty {
		saveErr = sp.saveTopicChatAtLocked()
	}
	return errors.Join(readErr, saveErr)
}

func (sp *Super) topicChatNeedsFlushLocked() bool {
	return sp.topicChatDirty || len(sp.topicChatRecompute) > 0 || sp.topicManualDirty
}

func (sp *Super) flushTopicChatIfNeededLocked() error {
	if !sp.topicChatNeedsFlushLocked() {
		return nil
	}
	return sp.flushTopicChatAtLocked()
}

func (sp *Super) flushTopicChatAtLocked() error {
	// Derived topic-chat read failures are logged and kept pending for future
	// retries; they must not block unrelated state flushes or withdrawals.
	_ = sp.recomputePendingTopicChatAtLocked()
	return sp.saveTopicChatAtLocked()
}

func (sp *Super) recomputePendingTopicChatAtLocked() error {
	if len(sp.topicChatRecompute) == 0 {
		return nil
	}
	topics := make([]string, 0, len(sp.topicChatRecompute))
	for topic := range sp.topicChatRecompute {
		topics = append(topics, topic)
	}
	slices.Sort(topics)
	var firstErr error
	for _, topic := range topics {
		best, err := sp.lookupTopicChatInDBLocked(topic)
		if err != nil {
			log.Printf("recompute topic chat time %q: %v", topic, err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		delete(sp.topicChatRecompute, topic)
		sp.topicChatDirty = true
		sp.applyTopicChatAtLocked(topic, best)
	}
	return firstErr
}

type stagedTopicChat struct {
	chatAt    map[string]time.Time
	checked   map[string]bool
	recompute map[string]bool
	dirty     bool
}

// stageTopicChatForCommitLocked computes candidate topic-chat and topic-done KV
// updates without mutating Super fields until the SQLite transaction commits.
func (sp *Super) stageTopicChatForCommitLocked() (stagedTopicChat, map[string]string, error) {
	st := stagedTopicChat{
		chatAt:    maps.Clone(sp.topicChatAt),
		checked:   maps.Clone(sp.topicChatChecked),
		recompute: maps.Clone(sp.topicChatRecompute),
		dirty:     sp.topicChatDirty,
	}
	if st.chatAt == nil {
		st.chatAt = map[string]time.Time{}
	}
	for _, e := range sp.st.Entries {
		if e == nil || e.Topic == "" || e.Removed || !isMainThread(e.Thread) || !isTopicChatEntry(e) || e.At.IsZero() || st.recompute[e.Topic] {
			continue
		}
		if e.At.After(st.chatAt[e.Topic]) {
			st.chatAt[e.Topic] = e.At
			st.dirty = true
		}
		delete(st.checked, e.Topic)
	}
	if len(st.recompute) > 0 {
		topics := make([]string, 0, len(st.recompute))
		for topic := range st.recompute {
			topics = append(topics, topic)
		}
		slices.Sort(topics)
		for _, topic := range topics {
			best, err := sp.lookupTopicChatInDBLocked(topic)
			if err != nil {
				log.Printf("recompute topic chat time %q: %v", topic, err)
				continue
			}
			delete(st.recompute, topic)
			st.dirty = true
			if best.IsZero() {
				delete(st.chatAt, topic)
				if st.checked == nil {
					st.checked = map[string]bool{}
				}
				st.checked[topic] = true
			} else {
				st.chatAt[topic] = best
				delete(st.checked, topic)
			}
		}
	}
	var extra map[string]string
	if st.dirty {
		pruned := pruneTopicTimeMap(st.chatAt, keepTopicChatAt)
		if st.checked != nil {
			for name := range st.chatAt {
				if _, ok := pruned[name]; !ok {
					delete(st.checked, name)
				}
			}
		}
		st.chatAt = pruned
		b, err := json.Marshal(st.chatAt)
		if err != nil {
			return stagedTopicChat{}, nil, err
		}
		pendingJSON, err := marshalTopicChatRecompute(st.recompute)
		if err != nil {
			return stagedTopicChat{}, nil, err
		}
		extra = map[string]string{
			topicChatAtKVKey:        string(b),
			topicChatRecomputeKVKey: pendingJSON,
		}
	}
	if sp.topicDoneDirty {
		pruned := pruneTopicTimeMap(sp.topicDoneAt, keepTopicChatAt)
		b, err := json.Marshal(pruned)
		if err != nil {
			return stagedTopicChat{}, nil, err
		}
		if extra == nil {
			extra = map[string]string{}
		}
		extra[topicDoneAtKVKey] = string(b)
	}
	// A reopen only sets topicManualDirty; carry it through dismiss/clear-pending
	// commits so an unrelated state save never strands the marker in SQLite.
	if manualJSON, hasManual, err := sp.manualCloseKVLocked(); err != nil {
		return stagedTopicChat{}, nil, err
	} else if hasManual {
		if extra == nil {
			extra = map[string]string{}
		}
		extra[topicManualCloseKVKey] = manualJSON
	}
	return st, extra, nil
}

func (sp *Super) applyCommittedTopicChatLocked(st stagedTopicChat) {
	if !st.dirty {
		return
	}
	sp.topicChatAt = st.chatAt
	sp.topicChatChecked = st.checked
	sp.topicChatRecompute = st.recompute
	sp.topicChatDirty = false
}
