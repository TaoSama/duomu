package duomu

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	larkBotID     = "lark-bot"
	larkBotSource = extThreadPrefix + larkBotID
	capMultiBot   = "multi_bot"
)

func isLarkExtension(id string) bool  { return id == larkxID || id == larkBotID }
func isLarkSource(source string) bool { return source == larkSource || source == larkBotSource }

func (in incomingMsg) addressedRequest(ext, word string) (string, bool) {
	text := in.Text
	if ext == larkxID {
		text = trimLeadingLarkMedia(text)
	}
	request, triggered := afterTrigger(text, word)
	if ext == larkBotID {
		if !triggered {
			request = strings.TrimSpace(in.Text)
		}
		return request, (triggered || request != "") && (in.ChatKind == "dm" || in.Addressed)
	}
	if !triggered && in.Mention && in.fromYou() {
		return strings.TrimSpace(in.Text), true
	}
	return request, triggered
}

// botStatusForChat selects the application from the existing binding-prefixed
// chat address. The single-bot protocol remains valid during rolling upgrades.
func botStatusForChat(st extproto.Status, chat string) *extproto.BotStatus {
	id, route, ok := strings.Cut(chat, "/")
	if !ok || id == "" || route == "" {
		return nil
	}
	for _, b := range st.Bots {
		if b.Binding != nil && b.Binding.ID == id {
			return &b
		}
	}
	if st.Bots == nil && st.Binding != nil && st.Binding.ID == id {
		return &extproto.BotStatus{State: st.State, Binding: st.Binding}
	}
	return nil
}

func verifiedBotBinding(b *extproto.BotStatus) *extproto.ChannelBinding {
	if b == nil || b.State != extproto.StateOK || b.Binding == nil || b.Binding.ID == "" || b.Binding.Owner == "" {
		return nil
	}
	return b.Binding
}

func (r *extRun) larkBotBinding(ctx context.Context, chat string) (extproto.ChannelBinding, error) {
	if r.h.run(larkBotID) != r {
		return extproto.ChannelBinding{}, extproto.Errorf(extproto.ErrNotRunning, "bot instance is no longer active")
	}
	now := time.Now()
	var st extproto.Status
	if err := r.call(ctx, extproto.MStatus, r.contribution(), &st); err != nil {
		return extproto.ChannelBinding{}, err
	}
	st = r.rememberStatus(st, now)
	if chat == "" {
		if st.Bots == nil {
			if binding := verifiedBotBinding(&extproto.BotStatus{State: st.State, Binding: st.Binding}); binding != nil {
				return *binding, nil
			}
		}
		// Keep the default while it recovers. Only a removed or signed-out
		// default lets a push go to the first verified bot instead.
		var first *extproto.ChannelBinding
		for _, bot := range st.Bots {
			binding := verifiedBotBinding(&bot)
			signedOut := bot.State == extproto.StateNotSignedIn && bot.Binding == nil && botBindingsKnown(st)
			if bot.ID == "default" && !signedOut {
				first = binding
				break
			}
			if first == nil {
				first = binding
			}
		}
		if first != nil {
			return *first, nil
		}
	} else if b := botStatusForChat(st, chat); b != nil {
		if binding := verifiedBotBinding(b); binding != nil {
			return *binding, nil
		}
	} else if botBindingsKnown(st) {
		return extproto.ChannelBinding{}, extproto.Errorf(extproto.ErrCannotSend, "飞书机器人会话授权已变更")
	}
	return extproto.ChannelBinding{}, extproto.Errorf(extproto.ErrNotReady, "飞书机器人尚未连接")
}

// botBindingsKnown distinguishes an authoritative list from transient startup
// and from an older connector that only reports a binding while signed in.
func botBindingsKnown(st extproto.Status) bool {
	if st.Bots == nil {
		return verifiedBotBinding(&extproto.BotStatus{State: st.State, Binding: st.Binding}) != nil
	}
	return st.State == extproto.StateOK || st.State == extproto.StateNotSignedIn || st.State == extproto.StateError
}

func (h *extHost) larkBotStatus() extproto.Status {
	if r := h.run(larkBotID); r != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.peer != nil {
			return r.status
		}
	}
	return extproto.Status{}
}

func (h *extHost) larkBindingForChat(chat string) *extproto.ChannelBinding {
	return verifiedBotBinding(botStatusForChat(h.larkBotStatus(), chat))
}

func (h *extHost) larkBindingForThread(thread string) *extproto.ChannelBinding {
	_, id, _ := channelOf(thread)
	if c, ok := h.store.conv(id); ok && c.Ext == larkBotID {
		return h.larkBindingForChat(c.Chat)
	}
	return nil
}

func (h *extHost) larkBotRequestAllowed(c InboxConv, in incomingMsg, set ExtSetting, route larkBotRoute) bool {
	if in.Sender == "" || !c.On || in.ChatKind != c.Kind {
		return false
	}
	if !in.Owner {
		// Only a group explicitly opened to anyone accepts other members, and
		// only when the message really mentions this bot. Direct chats stay
		// owner-only.
		if c.Kind != chatGroup || !c.Anyone || !in.Addressed {
			return false
		}
	}
	return set.Enabled && in.BindingEpoch == set.BindingEpoch &&
		!in.At.Before(set.EnabledAt) && !in.At.Before(c.BotOpenedAt) &&
		(c.Kind == "dm" || h.larkBotGroupWorkerAllowed(c, route))
}

func (h *extHost) larkBotGroupWorkerAllowed(c InboxConv, route larkBotRoute) bool {
	return c.Kind == chatGroup && route.agent && (!route.profile.Enabled || h.s.validBotAgentMachine(route.machine))
}

func (sp *Super) larkBotDeliveryLocked(t *Trigger) (larkDelivery, bool) {
	return sp.larkBotDeliveryForThreadLocked(t, t.Thread)
}

func (sp *Super) larkBotDeliveryForThreadLocked(t *Trigger, thread string) (larkDelivery, bool) {
	d := larkDelivery{actor: larkOwner, mode: larkRestricted}
	ext, id, ok := channelOf(thread)
	req := t.LarkRequest
	if !ok || ext != larkBotID || req == nil ||
		(req.Actor != larkOwner && req.Actor != larkMember) ||
		req.Sender == "" || sp.s == nil || sp.extHost() == nil {
		return d, false
	}
	h := sp.extHost()
	c, ok := h.store.conv(id)
	set := h.setting(larkBotID)
	if !ok || !c.On || req.PublicEpoch != c.LarkPublicEpoch || !set.Enabled ||
		set.BindingEpoch != req.BindingEpoch || t.At.Before(set.EnabledAt) {
		return d, false
	}
	st := h.larkBotStatus()
	bot := botStatusForChat(st, c.Chat)
	if c.Kind == "dm" {
		// A direct chat belongs to the bound owner alone.
		if req.Actor != larkOwner {
			return d, false
		}
		if (bot != nil && bot.Binding.Owner != "" && bot.Binding.Owner != req.Sender) ||
			(bot == nil && botBindingsKnown(st)) {
			return d, false
		}
		d.mode = larkOwner
		return d, true
	}
	if req.Actor == larkOwner {
		if (bot != nil && bot.Binding.Owner != "" && bot.Binding.Owner != req.Sender) ||
			(bot == nil && botBindingsKnown(st)) {
			return d, false
		}
		d.mode = larkOwner
	} else if !c.Anyone {
		// A member request is valid only while the group stays open to anyone.
		// The epoch compare above already drops requests queued before a toggle.
		return d, false
	} else {
		d.actor = larkMember
	}
	if verifiedBotBinding(bot) == nil && !botBindingsKnown(st) {
		return d, t.WaitForConvWorker // a group request waits for the connector to restore its binding
	}
	return d, h.larkBotGroupWorkerAllowed(c, h.larkBotRoute(c, set)) && t.WaitForConvWorker
}

func (sp *Super) larkBotTargetLocked(t *Trigger, target string) bool {
	_, ok := sp.larkBotTargetProfileLocked(t, target)
	return ok
}

func (sp *Super) larkBotTargetProfileLocked(t *Trigger, target string) (larkBotAgentSettings, bool) {
	return sp.larkBotTargetProfileForThreadLocked(t, t.Thread, target)
}

func (sp *Super) larkBotTargetProfileForThreadLocked(t *Trigger, thread, target string) (larkBotAgentSettings, bool) {
	h := sp.extHost()
	_, id, _ := channelOf(thread)
	c, ok := h.store.conv(id)
	if !ok {
		return larkBotAgentSettings{}, false
	}
	route := h.larkBotRoute(c, h.setting(larkBotID))
	if route.agent != t.WaitForConvWorker {
		return larkBotAgentSettings{}, false
	}
	if !route.agent {
		return larkBotAgentSettings{}, target == routerName
	}
	w := sp.st.Workers[target]
	return route.profile, w != nil && !w.Ended && !w.BotAgentRetiring &&
		(!route.profile.Enabled || sp.s.validBotAgentMachine(route.machine)) &&
		w.Conv == c.convKey(topicOf(thread)) &&
		w.Thread == thread && route.matches(w)
}

func (m *ExtManifest) hostCapabilities() []string {
	var caps []string
	if m.has(extproto.CapUsageProvider) {
		caps = append(caps, extproto.CapUsageProvider)
	}
	if m.has(extproto.CapUsageProviderRead) {
		caps = append(caps, extproto.CapUsageProviderRead)
	}
	if m.hasManagedWebhook() {
		return append(caps, extproto.CapManagedWebhook)
	}
	if m.ID != larkBotID || !m.has(capReceive) || !m.has(capSend) {
		return caps
	}
	if m.has(extproto.CapDecisionRespond) {
		caps = append(caps, extproto.CapDecisionRespond)
	}
	if m.has(capMultiBot) {
		caps = append(caps, capMultiBot)
	}
	return caps
}

// A queued automatic reply keeps the authorization of its original request.
func (h *extHost) currentLarkReply(o *OutboxItem, binding extproto.ChannelBinding) bool {
	if o.Trigger == "" {
		if o.isWatchAutoReply() {
			if o.WatchLarkRequest == nil || o.WatchLarkRequest.Sender == "" {
				return false
			}
			sp := h.sp
			sp.mu.Lock()
			defer sp.mu.Unlock()
			probe := &Trigger{
				At:                o.At,
				WaitForConvWorker: o.WatchBotDedicated,
				WatchOriginSource: larkBotSource,
				WatchOriginThread: extThreadPrefix + o.Conv,
				WatchReplyMode:    watchReplyModeAuto,
				LarkRequest:       o.WatchLarkRequest,
			}
			_, allowed := sp.larkDeliveryLocked(probe)
			return allowed
		}
		return true // an explicit inbox send
	}
	sp := h.sp
	sp.mu.Lock()
	defer sp.mu.Unlock()
	t, err := sp.deliveryTriggerLocked(o.Trigger)
	if err != nil {
		log.Printf("lark-bot: read reply request: %v", err)
		return false
	}
	if t == nil {
		return false
	}
	_, id, _ := channelOf(t.effectiveExtThread())
	if id != o.Conv {
		return false
	}
	if t.Source == "timer" && t.WatchOriginSource == "" {
		return o.Kind == extproto.KindResult || o.Kind == extproto.KindProgress
	}
	if t.effectiveExtSource() != larkBotSource || t.LarkRequest == nil || t.LarkRequest.Sender == "" {
		return false
	}
	// Delivery rechecks the current binding, epoch and Anyone switch, so a
	// reply queued by a group member is aborted the moment access is revoked.
	_, allowed := sp.larkDeliveryLocked(t)
	return allowed
}
