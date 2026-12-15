package duomu

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

func TestDeliveredRouterProgressBatch(t *testing.T) {
	started := time.Unix(100, 0)
	ledger := make([]string, 2, 8)
	copy(ledger, []string{"t1", "t1"})
	previous := &routerTurn{
		Pane: "old", StartedAt: started, LastAt: started.Add(10 * time.Second), Triggers: ledger,
		Handoff: "handoff", HandoffPane: "new", Failed: true,
	}
	sp := Super{routerTurn: previous, routerFresh: true, privateAskPane: "new"}
	delivered := func(id, source, pane string, seconds int, sessionStart bool) *Trigger {
		return &Trigger{ID: id, Source: source, Deliveries: map[string]deliveryAttempt{
			routerName: {Pane: pane, At: started.Add(time.Duration(seconds) * time.Second), SessionStart: sessionStart},
		}}
	}
	handoff := delivered("handoff", "system", "new", 3, false)
	handoff.Ref = routerHandoffRef
	progress := sp.deliveredRouterProgressLocked([]*Trigger{
		delivered("no-pane", "chat", "", 0, false),
		delivered("private", wbAskSource, "old", 12, true),
		delivered("other-pane", "chat", "new", 12, false),
		delivered("t1", "chat", "old", 2, false),
		delivered("t2", larkSource, "old", 1, false),
		handoff,
		delivered("t3", "chat", "new", 4, false),
		delivered("late-old", "chat", "old", 13, false),
		delivered("t2", "chat", "new", 2, false),
	})
	want := []string{"t1", "t1", "t2", "t3"}
	if progress == nil || !slices.Equal(progress.turn.Triggers, want) || progress.turn.Pane != "new" ||
		progress.turn.StartedAt != started || progress.turn.LastAt != started.Add(4*time.Second) ||
		progress.turn.Handoff != "" || progress.turn.HandoffPane != "" || progress.turn.Failed ||
		!progress.turn.RedactError || progress.fresh || !progress.clearPrivate {
		t.Fatalf("unexpected delivery progress: %+v", progress)
	}
	if sp.routerTurn != previous || !sp.routerFresh || sp.privateAskPane != "new" ||
		!slices.Equal(ledger[:cap(ledger)], []string{"t1", "t1", "", "", "", "", "", ""}) {
		t.Fatal("delivery progress mutated published state before commit")
	}
	if got := sp.deliveredRouterProgressLocked([]*Trigger{delivered("stale", "chat", "other", 14, false)}); got != nil {
		t.Fatalf("unrelated pane changed progress: %+v", got)
	}
}

func BenchmarkDeliveredRouterProgressBatch(b *testing.B) {
	started := time.Unix(100, 0)
	previous := &routerTurn{Pane: "router", StartedAt: started}
	for i := range 100 {
		previous.Triggers = append(previous.Triggers, fmt.Sprintf("t%d", i))
	}
	sp := Super{routerTurn: previous}
	list := make([]*Trigger, 20)
	for i := range list {
		list[i] = &Trigger{ID: fmt.Sprintf("t%d", 100+i), Deliveries: map[string]deliveryAttempt{
			routerName: {Pane: "router", At: started},
		}}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		sp.deliveredRouterProgressLocked(list)
	}
}
