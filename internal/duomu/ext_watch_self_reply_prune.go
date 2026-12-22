package duomu

import (
	"fmt"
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

func watchBatchHasStructuredItemData(refs []WatchBatchMsgRef) bool {
	for _, m := range refs {
		if m.Channel != "" || m.Body != "" || len(m.Images) > 0 || len(m.Files) > 0 || len(m.MediaRefs) > 0 {
			return true
		}
	}
	return false
}

func fallbackWatchRuleFromTrigger(t *Trigger) ExtWatchRule {
	rule := ExtWatchRule{ID: t.WatchRuleID}
	if idx := strings.Index(t.Text, "[消息回复规则命中 · "); idx >= 0 {
		rest := t.Text[idx+len("[消息回复规则命中 · "):]
		if end := strings.Index(rest, " · "); end > 0 {
			rule.Name = strings.TrimSpace(rest[:end])
		} else if end := strings.Index(rest, "]"); end > 0 {
			rule.Name = strings.TrimSpace(rest[:end])
		}
	}
	const instrMarker = "\n【用户配置的处理指令】\n"
	if idx := strings.LastIndex(t.Text, instrMarker); idx >= 0 {
		prompt := strings.TrimSpace(t.Text[idx+len(instrMarker):])
		if prompt != "" {
			rule.Semantic = map[string]any{"llm_prompt": prompt}
		}
	}
	return rule
}

// pruneWatchBatchPromptText drops entries belonging to removedKeys from a
// legacy formatted batch wake prompt, updates the count header, and rewrites
// the auto-reply --thread command when the latest item's thread changes.
func pruneWatchBatchPromptText(text string, removedKeys []string, remaining int, oldThread, newThread string) string {
	if len(removedKeys) == 0 || text == "" {
		return text
	}
	removed := map[string]bool{}
	for _, k := range removedKeys {
		removed[k] = true
	}
	// Separate trailing template metadata via the last real constraint header
	// so body text containing the same phrase cannot corrupt pruning.
	const constraintMarker = "\n【回复方式约束】\n- 当前规则"
	bodyPart, tailPart := text, ""
	if idx := strings.LastIndex(text, constraintMarker); idx >= 0 {
		bodyPart, tailPart = text[:idx], text[idx:]
	}
	lines := strings.Split(bodyPart, "\n")
	var out []string
	skipping := false
	newIdx := 0
	for _, line := range lines {
		trim := strings.TrimSpace(line)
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
	if tailPart != "" && oldThread != "" && newThread != "" && oldThread != newThread {
		tailPart = strings.ReplaceAll(tailPart, "--thread "+oldThread+" ", "--thread "+newThread+" ")
	}
	res := strings.Join(out, "\n") + tailPart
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
// removed and the prompt, sender/thread anchor, and attachment sets are rebuilt
// strictly from the remaining items.
func pruneTriggerItems(t *Trigger, rule *ExtWatchRule, covered func(chatKind, msgID, rootID, topic string, msgAt time.Time) bool) (Trigger, []string, bool) {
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
		if sender := firstNonEmpty(strings.TrimSpace(latest.SenderName), latest.Sender); sender != "" {
			cp.WatchOriginSender = sender
		}
		if watchBatchHasStructuredItemData(t.WatchBatchMsgs) {
			keptItems := make([]watchBatchItem, len(kept))
			unavail := false
			for i, m := range kept {
				keptItems[i] = watchBatchRefToItem(t, m, int64(i+1))
				if m.MediaUnavailable {
					unavail = true
				}
			}
			cp.LarkImages, cp.LarkFiles = collectWatchBatchAttachments(keptItems)
			cp.LarkMediaRefs = collectWatchBatchMediaRefs(keptItems, len(cp.LarkImages)+len(cp.LarkFiles))
			cp.LarkMediaUnavailable = unavail
			effRule := fallbackWatchRuleFromTrigger(t)
			if rule != nil {
				effRule = *rule
			}
			cp.Text = formatWatchBatchWakePrompt(effRule, cp.WatchReplyMode, keptItems)
		} else {
			keptMsgIDs := make(map[string]bool, len(kept))
			for _, m := range kept {
				if m.MsgID != "" {
					keptMsgIDs[m.MsgID] = true
				}
			}
			if len(cp.LarkMediaRefs) > 0 {
				var filtered []extproto.MediaRef
				for _, r := range cp.LarkMediaRefs {
					if keptMsgIDs[r.MessageID] {
						filtered = append(filtered, r)
					}
				}
				cp.LarkMediaRefs = filtered
			}
			cp.Text = pruneWatchBatchPromptText(t.Text, staleKeys, len(kept), t.WatchOriginThread, cp.WatchOriginThread)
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
