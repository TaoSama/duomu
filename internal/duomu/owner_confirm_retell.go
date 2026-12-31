package duomu

import (
	"log"
	"strings"

	"github.com/TaoSama/duomu/internal/extproto"
)

// What the hub tells the owner of the calls it ran is followed until it is out.
// A send that failed for sure, or never got out, is sent once more: only the
// words, nothing is run again. One that fails again stays failed in the inbox,
// as any send does; one whose fate is unclear is not sent again.

// retellOwnerConfirms sends again what ref told the owner of request, if ref
// failed and is still the send that tells them.
func (h *extHost) retellOwnerConfirms(request, ref string) {
	if h == nil || h.sp == nil || request == "" || ref == "" {
		return
	}
	o := h.store.out(ref)
	if o == nil || o.State != extproto.DeliveryFailed && o.State != extproto.DeliveryExpired {
		return
	}
	sp := h.sp
	sp.mu.Lock()
	cur := sp.triggerInMemoryLocked(request)
	if cur == nil || cur.OwnerTold != ref || cur.OwnerRetold {
		sp.mu.Unlock()
		return
	}
	next := *cur
	next.OwnerRetold = true
	if err := sp.persistTriggerOnlyLocked(&next); err != nil {
		sp.mu.Unlock()
		log.Printf("ext: tell the owner about %s again: %v", request, err)
		return
	}
	*cur = next
	sp.changed()
	sp.mu.Unlock()
	text := strings.TrimSuffix(o.Text, "\n\n"+o.Footer)
	again, _, _, err := h.sendOutMessageInternal(next.Thread, text, extproto.KindProgress, next.ownerRun(), request, nil, nil, nil, "", 0, progressMode{kind: progressOutcome})
	if err == nil {
		err = h.saveOwnerConfirms(request, func(t *Trigger) { t.OwnerTold = again.Ref })
	}
	if err != nil {
		log.Printf("ext: tell the owner about %s again: %v", request, err)
	}
}
