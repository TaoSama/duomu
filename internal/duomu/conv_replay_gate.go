package duomu

import (
	"context"
	"fmt"
	"log"
	"time"
)

// convTurnBinding pins the one turn a decision is about. It is taken before
// any evidence is read; a decision whose turn has moved on is dropped.
type convTurnBinding struct {
	w         *Worker
	createdAt time.Time
	instance  string
	pane      string
	session   string
	machine   string
	kind      string
	trigger   string
	attempt   uint64
}

func (sp *Super) bindConvTurnLocked(w *Worker, t *Trigger) (convTurnBinding, bool) {
	if w == nil || t == nil {
		return convTurnBinding{}, false
	}
	b := convTurnBinding{w: w, createdAt: w.CreatedAt, instance: w.InstanceID, pane: w.PaneID, session: w.Session, machine: w.Machine, kind: w.Kind, trigger: t.ID, attempt: t.ConvAttempt}
	return b, sp.convTurnCurrentLocked(b)
}

// convTurnCurrentLocked reports whether b's worker still holds the same turn.
// A stop clears the pane and the turn anchor of the worker it ended.
func (sp *Super) convTurnCurrentLocked(b convTurnBinding) bool {
	w := b.w
	if _, ok := sp.workerMatchesGenerationLocked(w.Name, w, b.createdAt); !ok ||
		w.InstanceID != b.instance || w.Session != b.session || w.ConvAttempt != b.attempt {
		return false
	}
	if w.PaneID != b.pane && !(w.Stopped && w.PaneID == "") {
		return false
	}
	if w.ConvTrigger != b.trigger && (w.ConvTrigger != "" || !w.Stopped && w.LastFailedTrigger != b.trigger) {
		return false
	}
	t, err := sp.deliveryTriggerLocked(b.trigger)
	if err != nil {
		log.Printf("conv replay %s: read request: %v", b.trigger, err)
		return false
	}
	return t != nil && t.ConvAttempt == b.attempt && t.Status == "delivered" && len(t.Deliveries) == 0
}

// convAnsweringLocked keeps trigger from being replayed while its answer is
// queued. The returned func, called without the lock, ends that.
func (sp *Super) convAnsweringLocked(trigger string) func() {
	ensureMap(&sp.convAnswering)
	sp.convAnswering[trigger] = true
	return func() {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		delete(sp.convAnswering, trigger)
	}
}

// convReplayBlockLocked says why a request must not run again: its answer is
// going out, or it already acted outside. "" lets it.
func (sp *Super) convReplayBlockLocked(trigger string) (string, error) {
	if sp.convAnswering[trigger] {
		return convRetryAnsweredMsg, nil
	}
	acted, err := hasTriggerAction(sp.db, trigger)
	if err != nil {
		return "", fmt.Errorf("read action notes: %w", err)
	}
	if acted {
		return convRetryActedMsg, nil
	}
	return "", nil
}

// convAutoReplayBlockedLocked also holds back a request whose answer is ready:
// a person sends that one. So it does one whose draft is its answer.
func (sp *Super) convAutoReplayBlockedLocked(t *Trigger) bool {
	reason, err := sp.convReplayBlockLocked(t.ID)
	if err != nil {
		log.Printf("conv replay %s: %v", t.ID, err)
	}
	return err != nil || reason != "" || t.ConvUnsentAnswer != "" || sp.draftedLocked(t)
}

// convReplacingLocked reports whether w is about to be stopped for a replay of
// its request. A request handed to it now would be lost with it.
func (sp *Super) convReplacingLocked(w *Worker) bool {
	if w.Conv == "" {
		return false
	}
	for id := range sp.convRetryInFlight {
		t, err := sp.deliveryTriggerLocked(id)
		if err != nil {
			log.Printf("conv replay %s: read request: %v", id, err)
			return true
		}
		if t != nil && t.Thread == w.Thread {
			return true
		}
	}
	return false
}

// readConvTurn asks for what b's log shows about b's turn.
func (sp *Super) readConvTurn(ctx context.Context, b convTurnBinding) turnProof {
	read := sp.turnProofFn
	if read == nil {
		read = sp.s.readTurnProof
	}
	ctx, cancel := context.WithTimeout(ctx, turnProofWait)
	defer cancel()
	return read(ctx, turnProofRequest{machine: b.machine, pane: b.pane, kind: kinds[b.kind], session: b.session, trigger: b.trigger})
}

// proveConvTurn is readConvTurn, dropping a log that answers for another turn.
func (sp *Super) proveConvTurn(ctx context.Context, b convTurnBinding) turnProof {
	proof := sp.readConvTurn(ctx, b)
	if !proof.matches(b.session, b.trigger) {
		return turnProof{}
	}
	return proof
}

// readStoppedConvTurn reads b's turn again once its session has stopped: a tool
// call or the answer can land until then. seen is the session as it was before
// the stop; answer is what it finished but never sent.
func (sp *Super) readStoppedConvTurn(ctx context.Context, b convTurnBinding, seen Worker) (proof turnProof, answer string) {
	b.pane = "" // closed: its log is found by session
	proof = sp.proveConvTurn(ctx, b)
	if proof.Outcome != turnOutcomeComplete || seen.BackgroundLog == backgroundLogUnknown {
		return proof, ""
	}
	seen.Ended, seen.PaneID = true, join(noPane, b.machine)
	ctx, cancel := context.WithTimeout(ctx, turnProofWait)
	defer cancel()
	answer, _ = sp.lastReplyDetails(ctx, &seen, 0, false, b.trigger, time.Time{}).finalAnswer()
	return proof, answer
}

// convTurnLeftovers is what the turn a person wants to retry left behind: an
// answer it finished but never sent, and whether it had used tools.
func (sp *Super) convTurnLeftovers(ctx context.Context, w *Worker, t *Trigger) (answer string, worked bool) {
	sp.mu.Lock()
	answer = t.ConvUnsentAnswer
	b, current := sp.bindConvTurnLocked(w, t)
	var snapshot Worker
	if current {
		snapshot = *w
	}
	sp.mu.Unlock()
	if answer != "" || !current {
		return answer, false
	}
	proof := sp.readConvTurn(ctx, b)
	worked = proof.matches(b.session, b.trigger) && proof.Tools
	// A node that sends no proof cannot tell an answer from narration.
	if proof.Version == turnProofVersion && b.pane != "" {
		answer, _ = sp.lastReplyDetails(ctx, &snapshot, 0, false, t.replyAnchor(), time.Time{}).finalAnswer()
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if !sp.convTurnCurrentLocked(b) {
		return "", false
	}
	return answer, worked
}

// keepUnsentConvAnswer saves an answer that could not be queued ("" once it
// has been).
func (sp *Super) keepUnsentConvAnswer(trigger, text string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	t, err := sp.deliveryTriggerLocked(trigger)
	if err != nil {
		log.Printf("request %s: keep unsent answer: %v", trigger, err)
		return
	}
	if t != nil && t.ConvUnsentAnswer != text {
		sp.updateDeliveryLocked([]*Trigger{t}, nil, func(tr *Trigger) { tr.ConvUnsentAnswer = text })
	}
}

// noteConvAutoSwitched leaves one quiet line once the channel an automatic
// switch chose has answered. The mark and the line are saved together.
func (sp *Super) noteConvAutoSwitched(conv, trigger string) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	t, err := sp.deliveryTriggerLocked(trigger)
	if err != nil {
		log.Printf("conv %s: read switched request %s: %v", conv, trigger, err)
		return
	}
	if t == nil || t.ConvAutoSwitched == "" {
		return
	}
	notice := &Entry{ID: sp.st.nextID("e"), Role: "event", Thread: mainThread, At: sp.now(), Tone: "info",
		Text: "已自动换到 " + t.ConvAutoSwitched + " 答完 · 「" + sp.extHost().convLabel(conv) + "」"}
	if !sp.updateDeliveryLocked([]*Trigger{t}, notice, func(tr *Trigger) { tr.ConvAutoSwitched = "" }) {
		return
	}
	sp.appendEntrySilentLocked(notice)
	sp.changed()
}
