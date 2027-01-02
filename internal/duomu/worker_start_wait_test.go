package duomu

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestWaitWorkerStartLateFailureStillWakesRouter(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	sp := s.currentSuper()
	w := &Worker{Name: "late-start", Thread: "chat:main", PaneID: "w1:p1"}
	sp.mu.Lock()
	sp.st.Workers[w.Name] = w
	sp.mu.Unlock()
	started := make(chan error, 1)

	status, err := sp.waitWorkerStart(w, started, 10*time.Millisecond)
	if err != nil || status != "starting" {
		t.Fatalf("timeout result = %q, %v", status, err)
	}
	started <- launchError("configuration", errors.New("late launch boom"))

	deadline := time.Now().Add(2 * time.Second)
	for {
		sp.mu.Lock()
		var got *Trigger
		for _, trigger := range sp.st.Triggers {
			if trigger.Source == "worker" && trigger.From == w.Name {
				got = trigger
			}
		}
		sp.mu.Unlock()
		if got != nil {
			if !strings.Contains(got.Text, "late launch boom") || !strings.Contains(got.Text, "category: configuration") {
				t.Fatalf("late trigger lost failure detail: %+v", got)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("late worker launch failure did not enqueue a Router trigger")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
