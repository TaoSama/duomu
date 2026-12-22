package duomu

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestWorkerCompletionFailsTimerOnFirstTurnModelError(t *testing.T) {
	const diagnostic = `{"error":{"message":"unsupported option","type":"invalid_request_error"}}`
	for _, mode := range []string{"local fallback", "remote fallback", "remote transcript"} {
		t.Run(mode, func(t *testing.T) {
			f := newFakeHerdr(t)
			pane := f.add("w1", "one", "job", "codex", t.TempDir())
			f.panes[pane].screen = "■ " + diagnostic + "\n›"
			f.panes[pane].detection = f.panes[pane].screen
			sp := newRouterTestSuper(t, f)
			if mode != "local fallback" {
				hub, machine := remoteNode(t, f, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					if mode == "remote fallback" {
						setDualHeader(w.Header(), nodeTerminalFallbackHeader, "1")
					}
					writeJSON(w, http.StatusOK, map[string]string{"text": diagnostic})
				}), true)
				sp.s.herdr = hub
				pane = join(pane, machine.ID)
			}
			now := sp.now()
			w := &Worker{Name: "job", Kind: "codex", Thread: mainThread, PaneID: pane, Status: "done", CreatedAt: now}
			timer := &Timer{ID: "m1", Spec: "every 1h", Thread: mainThread, Target: w.Name, Text: "check", Enabled: true, NextRun: now}
			sp.mu.Lock()
			sp.st.Workers[w.Name] = w
			sp.st.Threads[mainThread] = &Thread{ID: mainThread}
			sp.st.Timers = []*Timer{timer}
			sp.fireTimerLocked(timer, now)
			sp.st.Triggers[0].Status, sp.st.Triggers[0].Targets = "delivered", nil
			sp.mu.Unlock()

			sp.workerSettled(t.Context(), w, false)

			history, err := sp.listTimerHistory(t.Context(), timer.ID, "", now)
			if err != nil {
				t.Fatal(err)
			}
			if len(history.Runs) != 1 {
				t.Fatalf("timer run count = %d, want 1", len(history.Runs))
			}
			run := history.Runs[0]
			if mode == "remote transcript" {
				if w.RuntimeError || run.Status != timerRunStatusOK {
					t.Fatalf("transcript quotation changed settlement: runtime error=%v, run=%+v", w.RuntimeError, run)
				}
			} else if !w.RuntimeError || run.Status != timerRunStatusFailed || run.ErrorLine != diagnostic {
				t.Fatalf("terminal failure not settled: runtime error=%v, run=%+v", w.RuntimeError, run)
			}
		})
	}
}

func TestWorkerCompletionReadsWithoutSuperLock(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Super, *Worker)
	}{
		{name: "same turn"},
		{name: "new turn", change: func(_ *Super, w *Worker) { w.CompletionSeq++ }},
		{name: "different pane", change: func(_ *Super, w *Worker) { w.PaneID = "w2:p1" }},
		{name: "replacement worker", change: func(sp *Super, w *Worker) {
			next := *w
			sp.st.Workers[w.Name] = &next
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			pane := f.add("w1", "one", "worker", "claude", t.TempDir())
			f.panes[pane].detection = "work output"
			f.panes[pane].screen = "API Error: 401"
			sp := newRouterTestSuper(t, f)
			w := &Worker{Name: "worker", Thread: mainThread, PaneID: pane, Status: "done", CompletionSeq: 1}
			sp.st.Workers[w.Name] = w

			entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			sp.s.herdr.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
				conn, err := f.dial(ctx)
				return &completionReadConn{Conn: conn, entered: entered, release: release}, err
			}
			go func() {
				defer close(done)
				sp.workerSettled(t.Context(), w, false)
			}()
			released := false
			defer func() {
				if !released {
					close(release)
				}
				<-done
			}()

			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("worker did not read the terminal")
			}
			if !sp.mu.TryLock() {
				t.Fatal("worker holds the Super lock during pane.read")
			}
			if tc.change != nil {
				tc.change(sp, w)
			}
			sp.mu.Unlock()

			close(release)
			released = true
			<-done
			triggers := sp.st.Triggers
			if tc.change != nil {
				if len(triggers) != 0 || w.RuntimeError {
					t.Fatal("published a diagnosis from an obsolete turn")
				}
			} else if len(triggers) != 1 || !w.RuntimeError || !strings.Contains(triggers[0].Text, "API Error: 401") {
				t.Fatalf("current turn diagnosis was lost: %+v", triggers)
			}
		})
	}
}

type completionReadConn struct {
	net.Conn
	entered chan<- struct{}
	release <-chan struct{}
}

func (c *completionReadConn) Write(data []byte) (int, error) {
	if bytes.Contains(data, []byte(`"source":"recent_unwrapped"`)) {
		close(c.entered)
		<-c.release
	}
	return c.Conn.Write(data)
}
