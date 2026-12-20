package duomu

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const larkDecisionTTL = 5 * time.Minute

type larkBotDecision struct {
	Card     extproto.DecisionCard `json:"card"`
	State    string                `json:"state,omitempty"`
	Thread   string                `json:"thread"`
	Sig      string                `json:"sig"`
	Recovery *larkRouterRecovery   `json:"recovery,omitempty"`
}

func (h *extHost) queueLarkDecision(thread, trigger, decision string) error {
	r := h.run(larkBotID)
	if r == nil || !slices.Contains(r.man.hostCapabilities(), extproto.CapDecisionRespond) {
		return nil
	}
	sp := h.sp
	sp.mu.Lock()
	d := sp.decisionLocked(decision)
	t, err := sp.deliveryTriggerLocked(trigger)
	_, conv, _ := channelOf(thread)
	c, ok := h.store.conv(conv)
	if err != nil || !ok || c.Kind != "dm" || !sp.currentLarkDecisionLocked(d, t, thread) || len(d.Options) < 2 {
		sp.mu.Unlock()
		return err
	}
	card := extproto.DecisionCard{
		ID: decision, Options: slices.Clone(d.Options), ExpiresAt: time.Now().Add(larkDecisionTTL),
		URL: decisionLink(sp.linkBaseLocked(), decision),
	}
	sig, anchor := d.Sig, t.Ref
	// Persist the dialog before making its card visible outside the hub.
	err = sp.flushLocked()
	sp.mu.Unlock()
	if err != nil {
		return err
	}
	for i, option := range card.Options {
		if option == "" || clip(option, noticeChoiceMax) != option ||
			slices.ContainsFunc(card.Options[:i], func(other string) bool { return strings.EqualFold(other, option) }) {
			return nil // leave long or ambiguous choices on the signed-in page
		}
	}
	card.Ticket, err = newLarkDecisionTicket()
	if err != nil {
		return err
	}
	o := &OutboxItem{Ref: card.Ticket, Conv: c.ID, Kind: extproto.KindPush, Text: "专属助手需要你确认",
		Trigger: trigger, ReplyTo: anchor, State: outPending, At: time.Now(),
		Decision: &larkBotDecision{Card: card, Thread: thread, Sig: sig}}
	if err := h.checkLarkSend(c, o, true, card.Options...); err != nil {
		return err
	}
	if err := h.saveThreadReply(o, thread, true); err != nil {
		return err
	}
	go h.trySend(r, o)
	return nil
}

func newLarkDecisionTicket() (string, error) {
	var token [24]byte
	if _, err := rand.Read(token[:]); err != nil {
		return "", err
	}
	return "d" + hex.EncodeToString(token[:]), nil
}

func (sp *Super) currentLarkDecisionLocked(d *Decision, t *Trigger, thread string) bool {
	if d == nil || d.Kind != kindDialog || d.Status != decisionOpen || d.Sig == "" || t == nil ||
		t.effectiveExtSource() != larkBotSource || t.effectiveExtThread() != thread || t.Status != "delivered" || !t.WaitForConvWorker {
		return false
	}
	current := sp.lastAskLocked(d.Pane)
	w := sp.st.Workers[d.Task]
	if current == nil || current.ID != d.ID || w == nil || w.PaneID != d.Pane ||
		w.Ended || w.Thread != thread || w.Conv != strings.TrimPrefix(thread, extThreadPrefix) || w.ConvTrigger != t.ID {
		return false
	}
	_, allowed := sp.larkDeliveryLocked(t)
	return allowed
}

func (r *extRun) respondDecision(ctx context.Context, raw json.RawMessage) (any, error) {
	if !slices.Contains(r.man.hostCapabilities(), extproto.CapDecisionRespond) {
		return nil, extproto.Errorf(extproto.ErrUnknownMethod, extproto.MDecisionRespond)
	}
	var req extproto.DecisionResponse
	if err := json.Unmarshal(raw, &req); err != nil || req.Contribution != r.man.Contributes.Connector.ID ||
		req.Chat == "" || req.MessageID == "" || req.Ticket == "" || req.Option < 1 {
		return nil, extproto.Errorf(extproto.ErrInvalidParams, "invalid decision response")
	}
	binding, err := r.larkBotBinding(ctx, req.Chat)
	if extproto.IsCode(err, extproto.ErrCannotSend) {
		return extproto.DecisionReceipt{State: "expired"}, nil
	}
	if err != nil {
		return nil, err
	}
	h, sp := r.h, r.h.sp
	sp.mu.Lock()
	defer sp.mu.Unlock()
	o, err := h.store.readOut(req.Ticket)
	if err != nil {
		return nil, extproto.Errorf(extproto.ErrInternal, "could not read decision")
	}
	expired := extproto.DecisionReceipt{State: "expired"}
	if o == nil || o.Decision == nil || o.Conv != convID(larkBotID, req.Chat) || req.Operator != binding.Owner ||
		!strings.HasPrefix(req.Chat, binding.ID+"/") || h.run(larkBotID) != r {
		return expired, nil
	}
	if !time.Now().Before(o.Decision.Card.ExpiresAt) && (o.State == outPending || o.State == extproto.DeliveryDeferred) {
		return expired, nil
	}
	if o.State == outPending || o.State == extproto.DeliveryDeferred {
		return extproto.DecisionReceipt{State: "applying"}, nil // wait for the platform message ID
	}
	card := o.Decision
	if o.State != extproto.DeliverySent || o.MessageID != req.MessageID || req.Option > len(card.Card.Options) {
		return expired, nil
	}
	if card.Recovery != nil {
		return r.respondRouterRecoveryLocked(ctx, o, binding, req.Option)
	}
	t, err := sp.deliveryTriggerLocked(o.Trigger)
	if err != nil {
		return nil, extproto.Errorf(extproto.ErrInternal, "could not read decision request")
	}
	if t == nil || t.LarkRequest == nil || t.LarkRequest.Sender != binding.Owner ||
		t.LarkRequest.BindingEpoch != r.set.BindingEpoch {
		return expired, nil
	}
	d := sp.decisionLocked(card.Card.ID)
	if receipt, ok := card.resolved(d); ok {
		return receipt, nil
	}
	if !time.Now().Before(card.Card.ExpiresAt) {
		return expired, nil
	}
	if card.State == "applying" {
		if _, running := h.deciding.Load(o.Ref); running {
			return extproto.DecisionReceipt{State: "applying"}, nil
		}
		return extproto.DecisionReceipt{State: "uncertain"}, nil
	}
	if card.State == "uncertain" {
		return extproto.DecisionReceipt{State: card.State}, nil
	}
	if !sp.currentLarkDecisionLocked(d, t, card.Thread) || d.Sig != card.Sig {
		return expired, nil
	}
	card.State = "applying"
	if err := h.store.putOutIf(o, extproto.DeliverySent); err != nil {
		return nil, extproto.Errorf(extproto.ErrInternal, "could not reserve decision")
	}
	h.deciding.Store(o.Ref, struct{}{})
	sp.mu.Unlock()
	picked, submitErr := sp.answerPane(ctx, d.Pane, byYou, dialogSelection{Sig: card.Sig, Choice: card.Card.Options[req.Option-1], decisionID: card.Card.ID})
	sp.mu.Lock()
	h.deciding.Delete(o.Ref)
	var noChoice noChoiceError
	switch {
	case submitErr == nil:
		if err := sp.flushLocked(); err != nil {
			return nil, extproto.Errorf(extproto.ErrInternal, "could not save decision")
		}
		return extproto.DecisionReceipt{State: "resolved", Option: slices.Index(card.Card.Options, picked) + 1}, nil
	case errors.Is(submitErr, errNotAsking), errors.As(submitErr, &noChoice):
		card.State = ""
		if err := h.store.putOutIf(o, extproto.DeliverySent); err != nil {
			return nil, extproto.Errorf(extproto.ErrInternal, "could not clear decision reservation")
		}
		if errors.Is(submitErr, errNotAsking) {
			if receipt, ok := card.resolved(sp.decisionLocked(card.Card.ID)); ok {
				return receipt, nil
			}
			if errors.Is(submitErr, errDialogApplying) || sp.answering[d.Pane] {
				return extproto.DecisionReceipt{State: "applying"}, nil
			}
		}
		return expired, nil
	default:
		card.State = "uncertain"
		if err := h.store.putOutIf(o, extproto.DeliverySent); err != nil {
			return nil, extproto.Errorf(extproto.ErrInternal, "could not save decision outcome")
		}
		return extproto.DecisionReceipt{State: card.State}, nil
	}
}

func (card *larkBotDecision) resolved(d *Decision) (extproto.DecisionReceipt, bool) {
	if d == nil || d.Status != decisionDone || d.Answer == nil {
		return extproto.DecisionReceipt{}, false
	}
	return extproto.DecisionReceipt{State: "resolved", Option: slices.Index(card.Card.Options, d.Answer.Choice) + 1}, true
}

func (h *extHost) prepareLarkCard(r *extRun, o *OutboxItem) error {
	if !slices.Contains(r.man.hostCapabilities(), extproto.CapDecisionRespond) || !time.Now().Before(o.Decision.Card.ExpiresAt) {
		return fmt.Errorf("飞书确认卡已过期")
	}
	h.sp.mu.Lock()
	if o.Decision.Recovery != nil {
		defer h.sp.mu.Unlock()
		conv, _ := h.store.conv(o.Conv)
		binding := h.larkBindingForChat(conv.Chat)
		if binding == nil || !h.routerRecoveryRoute(r, conv, *binding, o.Decision.Recovery) ||
			!h.sp.routerRecoveryCardCurrentLocked(o.Decision.Card.ID) {
			return fmt.Errorf("飞书恢复卡已失效")
		}
		return nil
	}
	t, err := h.sp.deliveryTriggerLocked(o.Trigger)
	d := h.sp.decisionLocked(o.Decision.Card.ID)
	current := h.sp.currentLarkDecisionLocked(d, t, o.Decision.Thread)
	h.sp.mu.Unlock()
	if err != nil {
		return err
	}
	if !current {
		return fmt.Errorf("飞书确认卡已失效")
	}
	return nil
}
