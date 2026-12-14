package collie

import (
	"context"
	"errors"
	"log"

	"github.com/TaoSama/collie/internal/extproto"
)

// larkRuleReactionKey is the hub-only larkx switch (collie-extension.json,
// x-collie-only) that lets message rules react to a matched message with an
// emoji. It defaults to off, so no rule adds a reaction until it is enabled.
const larkRuleReactionKey = "rule_reaction"

// watchReactionClaimPrefix keys the ext_watch_hits row that claims one emoji
// on one message across all rules.
const watchReactionClaimPrefix = "reaction:"

// watchReaction is a committed rule hit whose emoji reaction is sent after
// every lock is released.
type watchReaction struct {
	ruleID string
	key    string
	ev     IngressEvent
}

// sendWatchReaction adds the rule's emoji to the matched Feishu message
// through the same connector action as the inbox reaction button, then
// records the outcome in the hit ledger.
func (sp *Super) sendWatchReaction(r watchReaction) {
	err := sp.s.reactLarkMessage(r.ev.ConvID, r.ev.MsgID, r.key)
	if err != nil {
		log.Printf("watch %s: reaction for %s: %v", r.ruleID, r.ev.MsgKey, err)
		sp.recordWatchReplyFailed(r.ruleID, r.ev.MsgKey, watchReactionFailurePrefix, err.Error())
		return
	}
	if _, err := sp.recordWatchReplySent(r.ruleID, r.ev.MsgKey, watchReplyKindAuto); err != nil {
		log.Printf("watch %s: record reaction for %s: %v", r.ruleID, r.ev.MsgKey, err)
	}
}

func (s *Server) reactLarkMessage(convID, messageID, key string) error {
	c, ok := s.ext.store.conv(convID)
	if !ok {
		return errors.New("找不到这个会话")
	}
	run := s.larkInboxRun(c)
	if run == nil {
		return errors.New("飞书扩展暂不可用")
	}
	active := true
	ctx, cancel := context.WithTimeout(context.Background(), inboxActionWait)
	defer cancel()
	var res extproto.InboxLarkActionResult
	return run.call(ctx, extproto.MInboxLarkAction, extproto.InboxLarkActionRequest{
		ChatID: c.Chat, Action: "reaction", MessageID: messageID, Key: key, Active: &active,
	}, &res)
}
