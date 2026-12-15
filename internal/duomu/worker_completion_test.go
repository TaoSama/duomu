package duomu

import (
	"bytes"
	"context"
	"net"
	"strings"
	"testing"
	"time"
)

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
