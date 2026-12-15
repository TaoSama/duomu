package duomu

import "slices"

// taskFollowupDeliveryLimit keeps a busy task from flooding the panel payload.
const taskFollowupDeliveryLimit = 3

const (
	taskFollowupDeliveryReview = "review" // the scheduled check sent to the Router
	taskFollowupDeliveryNudge  = "nudge"  // a Router nudge sent on to a worker
)

// taskFollowupDelivery is one delivery projected onto an open task row:
// either the scheduled review handed to the Router, or a Router nudge sent to
// a worker. A trigger that satisfies both bindings is recorded twice, once per
// kind, so each delivery keeps its own object and receipt state.
type taskFollowupDelivery struct {
	Kind      string           `json:"kind"`
	TriggerID string           `json:"trigger_id"`
	Target    string           `json:"target"`
	Receipt   *deliveryReceipt `json:"receipt"`
}

// findFollowupDeliveriesLocked projects triggers bound to open tasks onto
// their task paths, newest first per task and bounded by
// taskFollowupDeliveryLimit. The review and nudge bindings are independent
// checks on purpose: a trigger can be the task's current review event and a
// task-bound Router nudge at the same time, in which case both rows appear.
func (sp *Super) findFollowupDeliveriesLocked(machines map[string]receiptMachine) map[string][]taskFollowupDelivery {
	if sp.st == nil {
		return nil
	}
	out := map[string][]taskFollowupDelivery{}
	for _, t := range sp.st.Triggers {
		if !validTaskPath(t.Ref) {
			continue
		}
		task := sp.st.TaskFollowups[t.Ref]
		if task == nil || !task.ClosedAt.IsZero() {
			continue
		}
		// Binding 1: the scheduled follow-up check currently tracked by the task.
		if task.Review == t.ID {
			out[t.Ref] = append(out[t.Ref], taskFollowupDelivery{
				Kind:      taskFollowupDeliveryReview,
				TriggerID: t.ID,
				Target:    routerName,
				Receipt:   sp.receiptViewLocked(t, machines),
			})
		}
		// Binding 2: a Router nudge explicitly sent for this task (collie send --task).
		if t.Source == "router" && t.Receipt != nil {
			out[t.Ref] = append(out[t.Ref], taskFollowupDelivery{
				Kind:      taskFollowupDeliveryNudge,
				TriggerID: t.ID,
				Target:    t.Receipt.Target,
				Receipt:   sp.receiptViewLocked(t, machines),
			})
		}
	}
	for path, items := range out {
		slices.Reverse(items)
		if len(items) > taskFollowupDeliveryLimit {
			items = items[:taskFollowupDeliveryLimit]
		}
		out[path] = items
	}
	return out
}
