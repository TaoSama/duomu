package duomu

import (
	"context"
	"errors"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

type larkRouterRecovery struct {
	Owner        string   `json:"owner"`
	BindingEpoch uint64   `json:"binding_epoch"`
	OptionIDs    []string `json:"option_ids"`
}

func (sp *Super) notifyRouterRecoveryLocked(e *Entry) {
	if sp.hasPushTargets() || sp.st.Settings.NotifyWebhook != "" || sp.st.Settings.NotifyLark {
		sp.notifyBuf = append(sp.notifyBuf, notice{tone: "error", text: e.Text, routerEntry: e.ID, routerUrgent: true})
		go sp.sendNotificationsNow()
	}
	if sp.s != nil && sp.extHost() != nil {
		go func(h *extHost, entryID string) {
			ctx, cancel := context.WithTimeout(context.Background(), extCallWait)
			defer cancel()
			if err := h.queueRouterRecoveryCard(ctx, entryID); err != nil {
				log.Printf("notify lark router recovery: %v", err)
			}
		}(sp.extHost(), e.ID)
	}
}

// notifyRouterTransitionLocked records a non-urgent channel notice for the
// same configured notification targets used by the rest of the main chat.
func (sp *Super) notifyRouterTransitionLocked(e *Entry, sendInQuiet bool) {
	if (!sendInQuiet && sp.st.Settings.NotifyLevel == "quiet") ||
		(!sp.hasPushTargets() && sp.st.Settings.NotifyWebhook == "" && !sp.st.Settings.NotifyLark) {
		return
	}
	sp.notifyBuf = append(sp.notifyBuf, notice{tone: e.Tone, text: e.Text, routerEntry: e.ID})
}

func (sp *Super) routerRecoveryCardCurrentLocked(entryID string) bool {
	return entryID != "" && sp.st.Settings.RouterFailover.Enabled && sp.routerFallback.Phase == fallbackExhausted &&
		sp.routerFallback.RecoveryEntryID == entryID
}

func (h *extHost) queueRouterRecoveryCard(ctx context.Context, entryID string) error {
	r := h.run(larkBotID)
	if r == nil || !slices.Contains(r.man.hostCapabilities(), extproto.CapDecisionRespond) {
		return nil
	}
	binding, err := r.larkBotBinding(ctx, "")
	if extproto.IsCode(err, extproto.ErrNotReady) || extproto.IsCode(err, extproto.ErrCannotSend) {
		return nil
	}
	if err != nil {
		return err
	}
	route := &larkRouterRecovery{Owner: binding.Owner, BindingEpoch: r.set.BindingEpoch}
	for _, c := range h.store.list(larkBotID) {
		if !h.routerRecoveryRoute(r, c, binding, route) {
			continue
		}
		// A saved owner chat can outlive a change to the owner of the same
		// app. Verify a message from the current owner before sending.
		msgs, err := h.store.readMsgs(c.ID, time.Time{})
		if err != nil {
			return err
		}
		if slices.ContainsFunc(msgs, func(m InboxMsg) bool { return m.Sender == route.Owner }) {
			return h.saveRouterRecoveryCard(r, c, binding, route, entryID)
		}
	}
	return nil
}

func (h *extHost) routerRecoveryRoute(r *extRun, c InboxConv, binding extproto.ChannelBinding, route *larkRouterRecovery) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	set := h.settingLocked(larkBotID)
	return c.isBotOwnerDM() && c.On && set.Enabled && !set.NoWrites && h.runs[larkBotID] == r &&
		set.BindingEpoch == route.BindingEpoch && binding.ID != "" && binding.Owner == route.Owner && strings.HasPrefix(c.Chat, binding.ID+"/")
}

func (h *extHost) saveRouterRecoveryCard(r *extRun, c InboxConv, binding extproto.ChannelBinding, route *larkRouterRecovery, entryID string) error {
	sp := h.sp
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if !sp.routerRecoveryCardCurrentLocked(entryID) || !h.routerRecoveryRoute(r, c, binding, route) {
		return nil
	}
	e, _, err := sp.lookupEntryLocked(entryID)
	if err != nil || e == nil || e.Removed || e.Tone != toneQuotaSwitch || e.SwitchChoice != "" {
		return err
	}
	card := extproto.DecisionCard{ID: e.ID, ExpiresAt: time.Now().Add(larkDecisionTTL)}
	if base := sp.linkBaseLocked(); base != "" {
		card.URL = larkJumpURL(strings.TrimRight(base, "/") + "/" + routerEntryHash(e.ID))
	}
	var originalLabels []string
	for _, option := range e.SwitchOptions {
		label := clip(option.Label, noticeChoiceMax)
		if option.ID == "" || label == "" || slices.ContainsFunc(card.Options, func(other string) bool { return strings.EqualFold(other, label) }) {
			continue
		}
		card.Options = append(card.Options, label)
		route.OptionIDs = append(route.OptionIDs, option.ID)
		originalLabels = append(originalLabels, option.Label)
	}
	card.Ticket, err = newLarkDecisionTicket()
	if err != nil {
		return err
	}
	o := &OutboxItem{Ref: card.Ticket, Conv: c.ID, Kind: extproto.KindPush, Text: "主会话所有可用通道已耗尽",
		State: outPending, At: time.Now(), Decision: &larkBotDecision{Card: card, Recovery: route}}
	if len(card.Options) == 0 && card.URL != "" {
		o.Text += "\n" + card.URL
	}
	if err := h.checkLarkSend(c, o, false, originalLabels...); err != nil {
		return err
	}
	if err := h.store.putOut(o); err != nil {
		return err
	}
	go h.trySend(r, o)
	return nil
}

func (r *extRun) respondRouterRecoveryLocked(ctx context.Context, o *OutboxItem, binding extproto.ChannelBinding, option int) (any, error) {
	sp, d := r.h.sp, o.Decision
	expired := extproto.DecisionReceipt{State: "expired"}
	if option > len(d.Recovery.OptionIDs) {
		return expired, nil
	}
	receipt, err := r.routerRecoveryReceiptLocked(o, binding)
	if err != nil || receipt.State != "" {
		return receipt, err
	}
	// Use the same current pane/session check as the Web recovery action.
	// The card may resolve or its owner's binding may change while it runs.
	sp.mu.Unlock()
	refreshErr := sp.refreshRouterProbeSource(ctx)
	sp.mu.Lock()
	receipt, err = r.routerRecoveryReceiptLocked(o, binding)
	if err != nil || receipt.State != "" {
		return receipt, err
	}
	if refreshErr != nil {
		return expired, nil
	}
	if err := sp.recoverRouterFromCardLocked(ctx, d.Card.ID, d.Recovery.OptionIDs[option-1]); err != nil {
		if errors.Is(err, errRouterRecoveryUnavailable) {
			return expired, nil
		}
		return nil, extproto.Errorf(extproto.ErrInternal, "could not recover the main conversation")
	}
	return extproto.DecisionReceipt{State: "resolved", Option: option}, nil
}

func (r *extRun) routerRecoveryReceiptLocked(o *OutboxItem, binding extproto.ChannelBinding) (extproto.DecisionReceipt, error) {
	h, sp, d := r.h, r.h.sp, o.Decision
	expired := extproto.DecisionReceipt{State: "expired"}
	c, _ := h.store.conv(o.Conv)
	live := h.larkBindingForChat(c.Chat)
	if live == nil || *live != binding || !h.routerRecoveryRoute(r, c, binding, d.Recovery) {
		return expired, nil
	}
	e, _, err := sp.lookupEntryLocked(d.Card.ID)
	if err != nil {
		return extproto.DecisionReceipt{}, extproto.Errorf(extproto.ErrInternal, "could not read router recovery card")
	}
	if e == nil || e.Removed || e.Tone != toneQuotaSwitch {
		return expired, nil
	}
	if e.SwitchChoice != "" {
		return extproto.DecisionReceipt{State: "resolved", Option: slices.Index(d.Recovery.OptionIDs, e.SwitchChoice) + 1}, nil
	}
	if !time.Now().Before(d.Card.ExpiresAt) || !sp.routerRecoveryCardCurrentLocked(e.ID) {
		return expired, nil
	}
	return extproto.DecisionReceipt{}, nil
}
