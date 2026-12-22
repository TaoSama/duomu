package duomu

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func recordBatchItemFetchedMedia(cur *Trigger, ref extproto.MediaRef, savedPath string) {
	if cur == nil || ref.MessageID == "" || savedPath == "" {
		return
	}
	targetKey := larkMediaRefKey{chatID: ref.ChatID, msgID: ref.MessageID, key: ref.Key}
	for i := range cur.WatchBatchMsgs {
		m := &cur.WatchBatchMsgs[i]
		if m.MsgID != ref.MessageID {
			continue
		}
		m.MediaRefs = slices.DeleteFunc(m.MediaRefs, func(r extproto.MediaRef) bool {
			return larkMediaRefKey{chatID: r.ChatID, msgID: r.MessageID, key: r.Key} == targetKey
		})
		if ref.Kind == "image" {
			if !slices.Contains(m.Images, savedPath) {
				m.Images = append(m.Images, savedPath)
			}
		} else {
			if !slices.Contains(m.Files, savedPath) {
				m.Files = append(m.Files, savedPath)
			}
		}
	}
}

func recordBatchItemMediaUnavailable(cur *Trigger, ref extproto.MediaRef) {
	if cur == nil || ref.MessageID == "" {
		return
	}
	targetKey := larkMediaRefKey{chatID: ref.ChatID, msgID: ref.MessageID, key: ref.Key}
	for i := range cur.WatchBatchMsgs {
		m := &cur.WatchBatchMsgs[i]
		if m.MsgID != ref.MessageID {
			continue
		}
		m.MediaRefs = slices.DeleteFunc(m.MediaRefs, func(r extproto.MediaRef) bool {
			return larkMediaRefKey{chatID: r.ChatID, msgID: r.MessageID, key: r.Key} == targetKey
		})
		m.MediaUnavailable = true
	}
}

func watchBatchRefToItem(t *Trigger, ref WatchBatchMsgRef, seq int64) watchBatchItem {
	ch := ref.Channel
	if ch == "" && t != nil {
		ch = strings.TrimPrefix(t.WatchOriginSource, extThreadPrefix)
	}
	thread := ref.Thread
	if thread == "" && t != nil {
		thread = t.WatchOriginThread
	}
	_, conv, _ := channelOf(thread)
	chatKind := ref.ChatKind
	if chatKind == "" && t != nil {
		chatKind = watchTriggerChatKind(t)
	}
	ev := IngressEvent{
		Channel:     ch,
		ConvID:      conv,
		Chat:        ref.Chat,
		ChatName:    ref.ChatName,
		ChatKind:    chatKind,
		Topic:       ref.Topic,
		RootID:      ref.RootID,
		Thread:      thread,
		MsgID:       ref.MsgID,
		MsgKey:      ref.MsgKey,
		Sender:      ref.Sender,
		SenderName:  ref.SenderName,
		Text:        ref.Body,
		Quote:       ref.Quote,
		At:          ref.At,
		InboxHref:   ref.InboxHref,
		Files:       slices.Clone(ref.Files),
		Images:      slices.Clone(ref.Images),
		MediaRefs:   slices.Clone(ref.MediaRefs),
		Unsupported: slices.Clone(ref.Unsupported),
	}
	return watchBatchItem{
		Seq:     seq,
		MsgKey:  ref.MsgKey,
		Event:   ev,
		Summary: ref.Summary,
	}
}

func watchBatchHasStructuredMessages(refs []WatchBatchMsgRef) bool {
	for _, m := range refs {
		if m.Channel != "" || m.Body != "" {
			return true
		}
	}
	return false
}

func watchBatchPromptFromTrigger(q singleRowQuerier, t *Trigger) watchPromptSnapshot {
	if t.WatchPrompt != nil {
		return *t.WatchPrompt
	}
	if q != nil && t.WatchBatchID != "" {
		var raw string
		err := q.QueryRow(`SELECT rule_json FROM ext_watch_batches WHERE id = ?`, t.WatchBatchID).Scan(&raw)
		if err == nil {
			var rule ExtWatchRule
			if err = json.Unmarshal([]byte(raw), &rule); err == nil {
				return snapshotWatchPrompt(rule)
			}
		}
		if err != sql.ErrNoRows {
			log.Printf("watch batch %s: read accepted rule snapshot: %v", t.WatchBatchID, err)
		}
	}
	snap := watchPromptSnapshot{Name: t.WatchRuleID}
	header, _, _ := strings.Cut(t.Text, "\n")
	if name, ok := strings.CutPrefix(header, "[消息回复规则命中 · "); ok {
		if suffix := strings.LastIndex(name, " 条合并] (rule="); suffix >= 0 {
			if sep := strings.LastIndex(name[:suffix], " · "); sep >= 0 {
				snap.Name = name[:sep]
			}
		}
	}
	_, tail := splitWatchPromptTemplateTail(t.Text)
	if _, instruction, ok := strings.Cut(tail, watchUserInstrTemplateMarker); ok {
		snap.Instruction = strings.TrimSpace(instruction)
	}
	return snap
}

// pruneWatchBatchPromptText works from the message order and keys persisted
// by older hubs. Numbered lines with other keys remain part of the message.
func pruneWatchBatchPromptText(t *Trigger, kept []WatchBatchMsgRef, newThread string) (string, bool) {
	body, tail := splitWatchPromptTemplateTail(t.Text)
	lines := strings.Split(body, "\n")
	out := make([]string, 0, len(lines))
	var item, nextKept int
	skip := false
	for _, line := range lines {
		if item < len(t.WatchBatchMsgs) {
			key := t.WatchBatchMsgs[item].MsgKey
			if line == legacyWatchBatchHeader(item+1, key) {
				item++
				skip = nextKept >= len(kept) || kept[nextKept].MsgKey != key
				if !skip {
					nextKept++
					out = append(out, legacyWatchBatchHeader(nextKept, key))
				}
				continue
			}
		}
		if !skip {
			out = append(out, line)
		}
	}
	if item != len(t.WatchBatchMsgs) || nextKept != len(kept) || len(out) == 0 {
		return "", false
	}
	if t.WatchOriginThread != "" && newThread != "" && t.WatchOriginThread != newThread {
		constraint, instruction, hasInstruction := strings.Cut(tail, watchUserInstrTemplateMarker)
		tail = strings.Replace(constraint, "--thread "+t.WatchOriginThread+" ", "--thread "+newThread+" ", 1)
		if hasInstruction {
			tail += watchUserInstrTemplateMarker + instruction
		}
	}
	oldCount := fmt.Sprintf(" · %d 条合并] (rule=", len(t.WatchBatchMsgs))
	newCount := fmt.Sprintf(" · %d 条合并] (rule=", len(kept))
	out[0] = strings.Replace(out[0], oldCount, newCount, 1)
	return strings.Join(out, "\n") + tail, true
}

func legacyWatchBatchHeader(index int, key string) string {
	return fmt.Sprintf("[%d] msg_key=%s", index, key)
}

// pruneTriggerItems filters source items on t using covered; if all items are
// covered the trigger transitions to ignored, otherwise only stale items are
// removed and the prompt, sender/thread anchor, and attachment sets are rebuilt
// strictly from the remaining items.
func pruneTriggerItems(q singleRowQuerier, t *Trigger, covered func(chatKind, msgID, rootID, topic string, msgAt time.Time) bool) (Trigger, []string, bool) {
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
		if len(kept) == len(t.WatchBatchMsgs) {
			return cp, nil, false
		}
		if len(kept) == 0 {
			cp.Status = "ignored"
			cp.Action = "ignore"
			cp.Targets = nil
			cp.PromptNote = watchSelfRepliedReason
			cp.LarkImages = nil
			cp.LarkFiles = nil
			cp.LarkMediaRefs = nil
			cp.LarkMediaUnavailable = false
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
		cp.WatchOriginSender = firstNonEmpty(strings.TrimSpace(latest.SenderName), latest.Sender)
		keptItems := make([]watchBatchItem, len(kept))
		cp.LarkMediaUnavailable = false
		for i, m := range kept {
			keptItems[i] = watchBatchRefToItem(t, m, int64(i+1))
			cp.LarkMediaUnavailable = cp.LarkMediaUnavailable || m.MediaUnavailable
		}
		cp.LarkImages, cp.LarkFiles = collectWatchBatchAttachments(keptItems)
		if watchBatchHasStructuredMessages(t.WatchBatchMsgs) {
			cp.LarkMediaRefs = collectWatchBatchMediaRefs(keptItems, len(cp.LarkImages)+len(cp.LarkFiles))
			cp.Text = watchBatchPromptFromTrigger(q, t).formatBatch(t.WatchRuleID, cp.WatchReplyMode, keptItems)
		} else {
			// Old triggers only attributed media downloads that finished on a
			// newer hub, plus unresolved refs that include the source message ID.
			cp.LarkMediaRefs = nil
			for _, ref := range t.LarkMediaRefs {
				if ref.MessageID != "" && slices.ContainsFunc(kept, func(m WatchBatchMsgRef) bool {
					return m.MsgID == ref.MessageID
				}) {
					cp.LarkMediaRefs = append(cp.LarkMediaRefs, ref)
				}
			}
			knownPaths := make(map[string]bool)
			for _, m := range t.WatchBatchMsgs {
				for _, path := range m.Images {
					knownPaths[path] = true
				}
				for _, path := range m.Files {
					knownPaths[path] = true
				}
			}
			unattributed := func(path string) bool { return !knownPaths[path] }
			cp.LarkMediaUnavailable = cp.LarkMediaUnavailable || t.LarkMediaUnavailable ||
				slices.ContainsFunc(t.LarkImages, unattributed) || slices.ContainsFunc(t.LarkFiles, unattributed)
			if cp.LarkMediaUnavailable {
				const mediaNote = "部分旧批次附件无法确认归属，请在保留的原消息中单独查看附件。"
				if !strings.Contains(cp.PromptNote, mediaNote) {
					cp.PromptNote = strings.TrimSpace(cp.PromptNote + "\n" + mediaNote)
				}
			}
			if prompt, ok := pruneWatchBatchPromptText(t, kept, cp.WatchOriginThread); ok {
				cp.Text = prompt
			} else {
				cp.Text = watchBatchPromptFromTrigger(q, t).formatBatch(t.WatchRuleID, cp.WatchReplyMode, keptItems)
			}
		}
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
	cp.LarkImages = nil
	cp.LarkFiles = nil
	cp.LarkMediaRefs = nil
	cp.LarkMediaUnavailable = false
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
	orig.WatchOriginSender = cp.WatchOriginSender
	orig.LarkImages = cp.LarkImages
	orig.LarkFiles = cp.LarkFiles
	orig.LarkMediaRefs = cp.LarkMediaRefs
	orig.LarkMediaUnavailable = cp.LarkMediaUnavailable
	orig.Text = cp.Text
}
