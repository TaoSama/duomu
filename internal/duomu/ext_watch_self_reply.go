package duomu

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	watchBatchCancelSelfReplied    = "self_replied"
	watchReplyCancelledSelfReplied = "cancelled_self_replied"
	watchSelfRepliedReason         = "本人已回复"

	// watchReplyClaimPrefix keys the ext_watch_hits row that claims a message
	// for a single v7 reply/draft semantic rule, preventing duplicate triggers
	// when multiple semantic reply rules match the same incoming message.
	watchReplyClaimPrefix = "reply:"
)

var errWatchSelfReplied = errors.New("本人已回复该会话，过时草稿已作废")

func selfReplyScopeKey(convID, scope string) string {
	if scope == "" {
		return convID
	}
	return convID + extTopicSep + scope
}

func (sp *Super) recordSelfReplyLocked(convID, scope string, at time.Time) {
	if sp == nil || convID == "" || at.IsZero() {
		return
	}
	if sp.selfReplyAt == nil {
		sp.selfReplyAt = map[string]time.Time{}
	}
	key := selfReplyScopeKey(convID, scope)
	if at.After(sp.selfReplyAt[key]) {
		sp.selfReplyAt[key] = at
	}
}

func recordSelfReplyTx(tx *sql.Tx, convID string, scopes []string, at time.Time) error {
	if tx == nil || convID == "" || at.IsZero() {
		return nil
	}
	if len(scopes) == 0 {
		scopes = []string{""}
	}
	atMS := at.UnixMilli()
	for _, sc := range scopes {
		if _, err := tx.Exec(`INSERT INTO ext_self_replies(conv_id, scope, at) VALUES(?, ?, ?)
			ON CONFLICT(conv_id, scope) DO UPDATE SET at = MAX(ext_self_replies.at, excluded.at)`,
			convID, sc, atMS); err != nil {
			return err
		}
	}
	return nil
}

func lookupMsgRootID(q singleRowQuerier, convID, msgID string) string {
	if q == nil || convID == "" || msgID == "" {
		return ""
	}
	var root sql.NullString
	if err := q.QueryRow(`SELECT COALESCE(json_extract(data, '$.root_id'), '') FROM ext_msgs WHERE conv = ? AND id = ?`,
		convID, msgID).Scan(&root); err == nil {
		return strings.TrimSpace(root.String)
	}
	return ""
}

// selfReplyScopesForIngress resolves the exact scope keys covered by a live
// manual human reply from an external channel.
func selfReplyScopesForIngress(q singleRowQuerier, c InboxConv, in incomingMsg) []string {
	if c.Kind != chatGroup {
		return []string{""}
	}
	var scopes []string
	add := func(s string) {
		if s != "" && !slices.Contains(scopes, s) {
			scopes = append(scopes, s)
		}
	}
	if in.RootID != "" {
		add(in.RootID)
		if in.Topic != "" && in.Topic != in.RootID && in.Topic != in.ID {
			add(in.Topic)
		}
		return scopes
	}
	if in.LarkMessage.ReplyQuote != nil && in.LarkMessage.ReplyQuote.MessageID != "" {
		qid := in.LarkMessage.ReplyQuote.MessageID
		add(qid)
		if root := lookupMsgRootID(q, c.ID, qid); root != "" {
			add(root)
		}
		return scopes
	}
	if in.Topic != "" && in.Topic != in.ID {
		add(in.Topic)
		return scopes
	}
	// Ordinary rootless message in group main timeline: chat-level scope only.
	return []string{""}
}

// selfReplyScopesForInboxSend resolves the scope keys covered by a confirmed
// manual send from Duomu's own inbox UI.
func selfReplyScopesForInboxSend(q singleRowQuerier, c InboxConv, replyTo, replyMode string) []string {
	if c.Kind != chatGroup {
		return []string{""}
	}
	replyTo = strings.TrimSpace(replyTo)
	if replyTo != "" {
		scopes := []string{replyTo}
		if root := lookupMsgRootID(q, c.ID, replyTo); root != "" && root != replyTo {
			scopes = append(scopes, root)
		}
		return scopes
	}
	return []string{""}
}

// watchMsgRoot returns the explicit topic/root ID of a group message, or ""
// for a DM or a rootless group main-timeline message (where Lark sets
// Topic == MsgID and RootID == "").
func watchMsgRoot(chatKind, msgID, rootID, topic string) string {
	if chatKind != chatGroup {
		return ""
	}
	if rootID != "" {
		return rootID
	}
	if topic != "" && topic != msgID {
		return topic
	}
	return ""
}

// watchMsgSelfReplyScopes returns all self-reply scope keys that cover the
// source message:
//   - DM: chat-level [""]
//   - Group message inside a topic root: [root, msgID] (does NOT match "")
//   - Rootless group main-timeline message: [msgID, ""] (matched by a direct
//     reply/topic/quote to msgID OR a true group main-timeline reply, never by
//     a reply targeting a different rootless message)
func watchMsgSelfReplyScopes(chatKind, msgID, rootID, topic string) []string {
	if chatKind != chatGroup {
		return []string{""}
	}
	root := watchMsgRoot(chatKind, msgID, rootID, topic)
	var scopes []string
	if root != "" {
		scopes = append(scopes, root)
		if msgID != "" && msgID != root {
			scopes = append(scopes, msgID)
		}
		return scopes
	}
	if msgID != "" {
		scopes = append(scopes, msgID)
	}
	scopes = append(scopes, "")
	return scopes
}

// selfReplyAtForScopesLocked returns the latest authoritative manual self-reply
// timestamp matching any of scopes in convID from memory, ext_self_replies, and
// ext_convs without scanning unverified ext_msgs rows or taking extStore.mu.
func (sp *Super) selfReplyAtForScopesLocked(q singleRowQuerier, convID string, scopes []string) time.Time {
	if convID == "" || len(scopes) == 0 {
		return time.Time{}
	}
	var best time.Time
	if sp != nil && sp.selfReplyAt != nil {
		for _, sc := range scopes {
			if at := sp.selfReplyAt[selfReplyScopeKey(convID, sc)]; at.After(best) {
				best = at
			}
		}
	}
	if q == nil {
		return best
	}
	args := make([]any, 0, len(scopes)+1)
	args = append(args, convID)
	for _, sc := range scopes {
		args = append(args, sc)
	}
	var atMS sql.NullInt64
	if err := q.QueryRow(`SELECT MAX(at) FROM ext_self_replies WHERE conv_id = ? AND scope IN (?`+strings.Repeat(",?", len(scopes)-1)+`)`, args...).Scan(&atMS); err == nil && atMS.Valid && atMS.Int64 > 0 {
		if at := time.UnixMilli(atMS.Int64); at.After(best) {
			best = at
		}
	}
	var raw string
	if err := q.QueryRow(`SELECT data FROM ext_convs WHERE id = ?`, convID).Scan(&raw); err == nil && raw != "" {
		var c InboxConv
		if json.Unmarshal([]byte(raw), &c) == nil {
			for _, sc := range scopes {
				if at := c.selfReplyAt(sc); at.After(best) {
					best = at
				}
			}
		}
	}
	return best
}

func (sp *Super) selfReplyAtQueryLocked(q singleRowQuerier, convID, scope string) time.Time {
	return sp.selfReplyAtForScopesLocked(q, convID, []string{scope})
}

func (sp *Super) selfRepliedAfterLocked(q singleRowQuerier, convID, scope string, msgAt time.Time) bool {
	if convID == "" || msgAt.IsZero() {
		return false
	}
	replyAt := sp.selfReplyAtQueryLocked(q, convID, scope)
	return !replyAt.IsZero() && !replyAt.Before(msgAt)
}

func (sp *Super) isWatchMsgSelfRepliedLocked(q singleRowQuerier, convID, chatKind, msgID, rootID, topic string, msgAt time.Time) bool {
	if convID == "" || msgAt.IsZero() {
		return false
	}
	scopes := watchMsgSelfReplyScopes(chatKind, msgID, rootID, topic)
	replyAt := sp.selfReplyAtForScopesLocked(q, convID, scopes)
	return !replyAt.IsZero() && !replyAt.Before(msgAt)
}

func (sp *Super) isIngressEventSelfRepliedLocked(q singleRowQuerier, ev IngressEvent) bool {
	return sp.isWatchMsgSelfRepliedLocked(q, ev.ConvID, ev.ChatKind, ev.MsgID, ev.RootID, ev.Topic, ev.At)
}

func watchBatchItemCoveredByReply(item IngressEvent, replyScopes []string, replyAt time.Time) bool {
	if item.At.After(replyAt) {
		return false
	}
	itemScopes := watchMsgSelfReplyScopes(item.ChatKind, item.MsgID, item.RootID, item.Topic)
	for _, rs := range replyScopes {
		if slices.Contains(itemScopes, rs) {
			return true
		}
	}
	return false
}

func watchTriggerChatKind(t *Trigger) string {
	if t.WatchOriginChatKind != "" {
		return t.WatchOriginChatKind
	}
	if topicOf(t.WatchOriginThread) != "" || t.WatchOriginRootID != "" || t.WatchOriginTopic != "" {
		return chatGroup
	}
	return ""
}

func watchTriggerHitKeys(t *Trigger) []string {
	var keys []string
	for _, item := range t.WatchBatchMsgs {
		if item.MsgKey != "" && !slices.Contains(keys, item.MsgKey) {
			keys = append(keys, item.MsgKey)
		}
	}
	if t.WatchMsgKey != "" && !slices.Contains(keys, t.WatchMsgKey) {
		keys = append(keys, t.WatchMsgKey)
	}
	return keys
}

func markWatchHitsSelfRepliedTx(tx *sql.Tx, ruleID string, msgKeys ...string) error {
	if ruleID == "" || len(msgKeys) == 0 {
		return nil
	}
	args := make([]any, 0, len(msgKeys)+3)
	args = append(args, watchReplyCancelledSelfReplied, watchSelfRepliedReason, ruleID)
	for _, k := range msgKeys {
		args = append(args, k)
	}
	_, err := tx.Exec(`UPDATE ext_watch_hits SET reply_kind = ?, summary = ?
		WHERE rule_id = ? AND verdict = 'hit' AND reply_kind = '' AND msg_key IN (?`+strings.Repeat(",?", len(msgKeys)-1)+`)`, args...)
	return err
}

func deleteWatchBatchItemsTx(tx *sql.Tx, batchID string, msgKeys ...string) error {
	if batchID == "" || len(msgKeys) == 0 {
		return nil
	}
	args := make([]any, 0, len(msgKeys)+1)
	args = append(args, batchID)
	for _, k := range msgKeys {
		args = append(args, k)
	}
	_, err := tx.Exec(`DELETE FROM ext_watch_batch_items WHERE batch_id = ? AND msg_key IN (?`+strings.Repeat(",?", len(msgKeys)-1)+`)`, args...)
	return err
}

type selfReplyCancelResult struct {
	convID           string
	scopes           []string
	at               time.Time
	updatedTrigs     []*Trigger
	updatedCopies    []Trigger
	cancelledBatches int
}

// pruneWatchBatchPromptText drops entries belonging to removedKeys from a
// formatted batch wake prompt and updates the item count in its header.
func pruneWatchBatchPromptText(text string, removedKeys []string, remaining int) string {
	if len(removedKeys) == 0 || text == "" {
		return text
	}
	removed := map[string]bool{}
	for _, k := range removedKeys {
		removed[k] = true
	}
	lines := strings.Split(text, "\n")
	var out []string
	skipping := false
	newIdx := 0
	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "【回复方式约束】") || strings.HasPrefix(trim, "【用户配置的处理指令】") {
			skipping = false
		}
		if strings.HasPrefix(trim, "[") {
			if pos := strings.Index(trim, "] msg_key="); pos > 0 {
				key := strings.TrimSpace(trim[pos+len("] msg_key="):])
				if removed[key] {
					skipping = true
					continue
				}
				skipping = false
				newIdx++
				out = append(out, fmt.Sprintf("[%d] msg_key=%s", newIdx, key))
				continue
			}
		}
		if skipping {
			continue
		}
		out = append(out, line)
	}
	res := strings.Join(out, "\n")
	if remaining > 0 {
		if idx := strings.Index(res, " 条合并]"); idx > 0 {
			if sep := strings.LastIndex(res[:idx], " · "); sep > 0 {
				res = res[:sep+len(" · ")] + fmt.Sprintf("%d", remaining) + res[idx:]
			}
		}
	}
	return res
}

// pruneTriggerItems filters source items on t using covered; if all items are
// covered the trigger transitions to ignored, otherwise only stale items are
// removed and the anchor/prompt are updated to the remaining items.
func pruneTriggerItems(t *Trigger, covered func(chatKind, msgID, rootID, topic string, msgAt time.Time) bool) (Trigger, []string, bool) {
	cp := *t
	chatKind := watchTriggerChatKind(t)
	if len(t.WatchBatchMsgs) > 0 {
		var kept []WatchBatchMsgRef
		var staleKeys []string
		for _, m := range t.WatchBatchMsgs {
			at := m.At
			if at.IsZero() {
				at = t.watchLatestMsgAt()
			}
			if covered(chatKind, m.MsgID, m.RootID, firstNonEmpty(m.Topic, topicOf(m.Thread)), at) {
				if m.MsgKey != "" {
					staleKeys = append(staleKeys, m.MsgKey)
				}
				continue
			}
			kept = append(kept, m)
		}
		if len(staleKeys) == 0 {
			return cp, nil, false
		}
		if len(kept) == 0 {
			cp.Status = "ignored"
			cp.Action = "ignore"
			cp.Targets = nil
			cp.PromptNote = watchSelfRepliedReason
			return cp, watchTriggerHitKeys(t), true
		}
		cp.WatchBatchMsgs = kept
		latest := kept[len(kept)-1]
		cp.WatchMsgKey = latest.MsgKey
		cp.WatchOriginMsgID = latest.MsgID
		cp.WatchOriginRootID = latest.RootID
		cp.WatchOriginTopic = firstNonEmpty(latest.Topic, topicOf(latest.Thread))
		if latest.Thread != "" {
			cp.WatchOriginThread = latest.Thread
		}
		if !latest.At.IsZero() {
			cp.WatchOriginAt = latest.At
		}
		cp.Text = pruneWatchBatchPromptText(t.Text, staleKeys, len(kept))
		return cp, staleKeys, true
	}
	if !covered(chatKind, t.WatchOriginMsgID, t.WatchOriginRootID,
		firstNonEmpty(t.WatchOriginTopic, topicOf(t.WatchOriginThread)), t.watchLatestMsgAt()) {
		return cp, nil, false
	}
	cp.Status = "ignored"
	cp.Action = "ignore"
	cp.Targets = nil
	cp.PromptNote = watchSelfRepliedReason
	return cp, watchTriggerHitKeys(t), true
}

func applyTriggerCopy(orig *Trigger, cp Trigger) {
	orig.Status = cp.Status
	orig.Action = cp.Action
	orig.Targets = cp.Targets
	orig.PromptNote = cp.PromptNote
	orig.Deliveries = cp.Deliveries
	orig.WatchBatchMsgs = cp.WatchBatchMsgs
	orig.WatchMsgKey = cp.WatchMsgKey
	orig.WatchOriginMsgID = cp.WatchOriginMsgID
	orig.WatchOriginRootID = cp.WatchOriginRootID
	orig.WatchOriginTopic = cp.WatchOriginTopic
	orig.WatchOriginThread = cp.WatchOriginThread
	orig.WatchOriginAt = cp.WatchOriginAt
	orig.Text = cp.Text
}

// cancelStaleWatchesForSelfReplyTx prunes or cancels collecting watch batches
// and queued watch triggers in the same conversation whose source items are
// covered by the human's manual reply. Caller applies res after tx.Commit().
func (sp *Super) cancelStaleWatchesForSelfReplyTx(tx *sql.Tx, ev IngressEvent, scopes []string, now time.Time) (*selfReplyCancelResult, error) {
	if sp == nil || ev.ConvID == "" || ev.At.IsZero() {
		return nil, nil
	}
	if len(scopes) == 0 {
		scopes = []string{""}
	}
	if err := recordSelfReplyTx(tx, ev.ConvID, scopes, ev.At); err != nil {
		return nil, err
	}
	res := &selfReplyCancelResult{convID: ev.ConvID, scopes: slices.Clone(scopes), at: ev.At}

	rows, err := tx.Query(`SELECT `+watchBatchColumns+` FROM ext_watch_batches
		WHERE status = ? AND conv_id = ?`, watchBatchStatusCollecting, ev.ConvID)
	if err != nil {
		return nil, err
	}
	var batches []*watchBatchRecord
	for rows.Next() {
		b, err := scanWatchBatch(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		batches = append(batches, b)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for _, b := range batches {
		if b.Rule.IncludeSelf {
			continue
		}
		items, err := loadWatchBatchItemsTx(tx, b.ID)
		if err != nil {
			return nil, err
		}
		if len(items) == 0 {
			continue
		}
		var staleKeys []string
		for _, item := range items {
			if watchBatchItemCoveredByReply(item.Event, scopes, ev.At) {
				staleKeys = append(staleKeys, item.MsgKey)
			}
		}
		if len(staleKeys) == 0 {
			continue
		}
		if err := markWatchHitsSelfRepliedTx(tx, b.RuleID, staleKeys...); err != nil {
			return nil, err
		}
		if len(staleKeys) == len(items) {
			if err := finishWatchBatchTx(tx, b.ID, watchBatchStatusCancelled, "", watchBatchCancelSelfReplied, now); err != nil {
				return nil, err
			}
			if err := clearWatchBatchItemContentTx(tx, b.ID); err != nil {
				return nil, err
			}
		} else {
			if err := deleteWatchBatchItemsTx(tx, b.ID, staleKeys...); err != nil {
				return nil, err
			}
		}
		res.cancelledBatches++
	}

	covered := func(chatKind, msgID, rootID, topic string, msgAt time.Time) bool {
		return watchBatchItemCoveredByReply(IngressEvent{
			ChatKind: chatKind, MsgID: msgID, RootID: rootID, Topic: topic, At: msgAt,
		}, scopes, ev.At)
	}
	for _, t := range sp.st.Triggers {
		if t == nil || t.Source != watchSource || t.Status != "queued" || len(t.Deliveries) > 0 || t.WatchOriginThread == "" {
			continue
		}
		_, conv, ok := channelOf(t.WatchOriginThread)
		if !ok || conv != ev.ConvID {
			continue
		}
		if t.WatchRuleID != "" {
			if _, rule := sp.watchByIDLocked(t.WatchRuleID); rule != nil && rule.IncludeSelf {
				continue
			}
		}
		cp, staleKeys, changed := pruneTriggerItems(t, covered)
		if !changed {
			continue
		}
		if err := writeTrigger(tx, &cp); err != nil {
			return nil, err
		}
		if err := markWatchHitsSelfRepliedTx(tx, cp.WatchRuleID, staleKeys...); err != nil {
			return nil, err
		}
		res.updatedTrigs = append(res.updatedTrigs, t)
		res.updatedCopies = append(res.updatedCopies, cp)
	}
	return res, nil
}

func (sp *Super) applySelfReplyCancelLocked(res *selfReplyCancelResult) {
	if sp == nil || res == nil {
		return
	}
	for _, sc := range res.scopes {
		sp.recordSelfReplyLocked(res.convID, sc, res.at)
	}
	if len(res.updatedTrigs) == 0 && res.cancelledBatches == 0 {
		return
	}
	for i, orig := range res.updatedTrigs {
		applyTriggerCopy(orig, res.updatedCopies[i])
	}
	sp.changed()
}

// cancelStaleWatchesForInboxSend records a confirmed manual send from Duomu's
// own inbox UI and prunes/cancels stale collecting/queued watches using the
// send's resolved target scope and submission timestamp.
func (sp *Super) cancelStaleWatchesForInboxSend(c InboxConv, replyTo, replyMode string, at time.Time) {
	if sp == nil || sp.db == nil || c.ID == "" || c.Kind == chatSelf || at.IsZero() {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	now := sp.now()
	tx, err := sp.db.Begin()
	if err != nil {
		return
	}
	defer tx.Rollback()
	scopes := selfReplyScopesForInboxSend(tx, c, replyTo, replyMode)
	var raw string
	if err := tx.QueryRow(`SELECT data FROM ext_convs WHERE id = ?`, c.ID).Scan(&raw); err == nil && raw != "" {
		var persisted InboxConv
		if json.Unmarshal([]byte(raw), &persisted) == nil {
			for _, sc := range scopes {
				persisted.recordSelfReply(sc, at)
			}
			if err := putInboxConv(tx, &persisted); err != nil {
				return
			}
		}
	}
	ev := IngressEvent{Channel: c.Ext, ConvID: c.ID, Chat: c.Chat, ChatKind: c.Kind, Thread: c.thread(), At: at, Live: true, FromYou: true}
	res, err := sp.cancelStaleWatchesForSelfReplyTx(tx, ev, scopes, now)
	if err != nil {
		return
	}
	if err := tx.Commit(); err != nil {
		return
	}
	sp.applySelfReplyCancelLocked(res)
}
