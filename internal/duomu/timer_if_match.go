package duomu

import "net/http"

// timerIfMatch carries, for each field a client is changing, the value it
// saw when it opened the timer. A save is refused only when one of those
// fields has changed since, so two people editing different fields still
// both keep their edit, and firing (next_run, last_run) never conflicts.
type timerIfMatch struct {
	Spec     *string `json:"spec"`
	Timezone *string `json:"timezone"` // the zone the spec runs in
	Title    *string `json:"title"`
	Text     *string `json:"text"`
	Target   *string `json:"target"`
	Thread   *string `json:"thread"`
}

const timerChangedCode = "timer_changed"

// changed lists the fields t no longer has the expected value in.
func (m *timerIfMatch) changed(t *Timer) []string {
	if m == nil {
		return nil
	}
	var fields []string
	if m.Spec != nil && *m.Spec != t.Spec {
		fields = append(fields, "spec")
	}
	if m.Timezone != nil && *m.Timezone != t.Timezone {
		fields = append(fields, "timezone")
	}
	// Clients only ever see the displayed title, derived for untitled timers.
	if m.Title != nil && *m.Title != t.displayTitle() {
		fields = append(fields, "title")
	}
	if m.Text != nil && *m.Text != t.Text {
		fields = append(fields, "text")
	}
	if m.Target != nil && *m.Target != t.Target {
		fields = append(fields, "target")
	}
	if m.Thread != nil && normalizeConversationThread(*m.Thread) != normalizeConversationThread(t.Thread) {
		fields = append(fields, "thread")
	}
	return fields
}

func writeTimerChanged(w http.ResponseWriter, fields []string, current Timer) {
	current.Title = current.displayTitle()
	current.Owner = displayRouterActor(current.Owner)
	writeJSON(w, http.StatusConflict, map[string]any{
		"error": "这条定时任务已在别处修改", "code": timerChangedCode, "fields": fields, "timer": current,
	})
}
