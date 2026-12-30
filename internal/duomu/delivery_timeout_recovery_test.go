package duomu

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type deliveryFaultConn struct {
	net.Conn
	onWrite func(req []byte) (partialBytes int, writeErr error, readErr error, delay <-chan struct{})

	mu        sync.Mutex
	readErr   error
	readDelay <-chan struct{}
}

func (c *deliveryFaultConn) Write(p []byte) (int, error) {
	if c.onWrite != nil {
		partial, writeErr, readErr, delay := c.onWrite(p)
		if writeErr != nil {
			if partial > 0 {
				if partial > len(p) {
					partial = len(p)
				}
				return partial, writeErr
			}
			return 0, writeErr
		}
		if readErr != nil || delay != nil {
			n, err := c.Conn.Write(p)
			if err != nil {
				return n, err
			}
			c.mu.Lock()
			c.readErr = readErr
			c.readDelay = delay
			c.mu.Unlock()
			return n, nil
		}
	}
	return c.Conn.Write(p)
}

func (c *deliveryFaultConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	readErr := c.readErr
	delay := c.readDelay
	c.readErr = nil
	c.readDelay = nil
	c.mu.Unlock()
	if delay != nil {
		<-delay
	}
	if readErr != nil {
		var discard [4096]byte
		_, _ = c.Conn.Read(discard[:])
		return 0, readErr
	}
	return c.Conn.Read(p)
}

func countProbeOccurrences(said []string, probe string) int {
	total := 0
	for _, s := range said {
		total += strings.Count(s, probe)
	}
	return total
}

func installPromptFaultDialer(sp *Super, f *fakeHerdr, onWrite func(req []byte) (int, error, error, <-chan struct{})) {
	sp.s.herdr.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
		c, err := f.dial(ctx)
		if err != nil {
			return nil, err
		}
		return &deliveryFaultConn{Conn: c, onWrite: onWrite}, nil
	}
}

func TestDeliveryDisconnectBoundaries(t *testing.T) {
	t.Run("before_write_retries_and_delivers", func(t *testing.T) {
		f, sp, p := simAgent(t)
		const target, pane = "worker-1", "wA:p1"
		sp.st.Workers[target] = &Worker{Name: target, Kind: "claude", Thread: mainThread, Status: "idle", PaneID: pane}
		tr := sp.Ingest("timer", mainThread, "timer", "disconnect before write", "", target, "")

		var failPrompt atomic.Bool
		failPrompt.Store(true)
		installPromptFaultDialer(sp, f, func(req []byte) (int, error, error, <-chan struct{}) {
			if bytes.Contains(req, []byte(`"agent.prompt"`)) && failPrompt.Swap(false) {
				return 0, io.EOF, nil, nil
			}
			return 0, nil, nil, nil
		})

		sp.deliverWithoutCompact(context.Background(), target, []*Trigger{tr})
		if len(p.said) != 0 {
			t.Fatalf("unexpected delivery before write: %d", len(p.said))
		}
		sp.tick(context.Background())

		if tr.Status != "delivered" {
			t.Fatalf("status = %q, want delivered after retry", tr.Status)
		}
		if got := countProbeOccurrences(p.said, receiptProbe(tr.ID)); got != 1 {
			t.Fatalf("probe count = %d, want 1", got)
		}
	})

	t.Run("mid_write_marks_unconfirmed_without_resend", func(t *testing.T) {
		f, sp, p := simAgent(t)
		advance := newTestFakeClock(sp)
		const target, pane = "worker-1", "wA:p1"
		sp.st.Workers[target] = &Worker{Name: target, Kind: "claude", Thread: mainThread, Status: "idle", PaneID: pane}
		tr := sp.Ingest("timer", mainThread, "timer", "disconnect mid write", "", target, "")

		var broken atomic.Bool
		broken.Store(true)
		installPromptFaultDialer(sp, f, func(req []byte) (int, error, error, <-chan struct{}) {
			if bytes.Contains(req, []byte(`"agent.prompt"`)) && broken.Load() {
				return 12, io.ErrShortWrite, nil, nil
			}
			return 0, nil, nil, nil
		})

		sp.deliverWithoutCompact(context.Background(), target, []*Trigger{tr})
		if _, ok := tr.Deliveries[target]; !ok || tr.Status != "queued" {
			t.Fatalf("mid-write lost journal: deliveries=%+v status=%q", tr.Deliveries, tr.Status)
		}

		broken.Store(false)
		// Before receiptReadBackWait elapses, keep waiting without resending or settling.
		advance(receiptReadBackWait - time.Second)
		sp.tick(context.Background())
		if tr.Status != "queued" || f.count("agent.prompt") != 0 {
			t.Fatalf("settled prematurely inside window: status=%q prompts=%d", tr.Status, f.count("agent.prompt"))
		}

		advance(time.Second)
		sp.tick(context.Background())

		if tr.Status != "failed" {
			t.Fatalf("mid-write status = %q, want failed (unconfirmed)", tr.Status)
		}
		if df, ok := tr.DeliveryFailures[target]; !ok || df.Reason == "" {
			t.Fatalf("expected existing DeliveryFailures record, got %+v", tr.DeliveryFailures)
		}
		if ev := chatEvents(sp); !strings.Contains(ev, "#"+tr.ID) {
			t.Fatalf("expected visible unconfirmed notice for #%s:\n%s", tr.ID, ev)
		}
		if f.count("agent.prompt") != 0 || len(p.said) != 0 {
			t.Fatalf("mid-write must not auto-resend: agent.prompt=%d said=%d", f.count("agent.prompt"), len(p.said))
		}
	})

	t.Run("after_write_waiting_reply_confirms_without_duplicate", func(t *testing.T) {
		f, sp, p := simAgent(t)
		const target, pane = "worker-1", "wA:p1"
		sp.st.Workers[target] = &Worker{Name: target, Kind: "claude", Thread: mainThread, Status: "idle", PaneID: pane}
		tr := sp.Ingest("timer", mainThread, "timer", "disconnect waiting reply", "", target, "")

		var failReads atomic.Bool
		var failPrompt atomic.Bool
		failPrompt.Store(true)
		installPromptFaultDialer(sp, f, func(req []byte) (int, error, error, <-chan struct{}) {
			if bytes.Contains(req, []byte(`"agent.prompt"`)) && failPrompt.Swap(false) {
				failReads.Store(true)
				return 0, nil, io.EOF, nil
			}
			if failReads.Load() && (bytes.Contains(req, []byte(`"pane.read"`)) || bytes.Contains(req, []byte(`"agent.get"`))) {
				return 0, io.EOF, nil, nil
			}
			return 0, nil, nil, nil
		})

		sp.deliverWithoutCompact(context.Background(), target, []*Trigger{tr})
		if _, ok := tr.Deliveries[target]; !ok || tr.Status != "queued" {
			t.Fatalf("after-write disconnect lost journal: deliveries=%+v status=%q", tr.Deliveries, tr.Status)
		}
		if len(p.said) != 1 {
			t.Fatalf("expected initial delivery once, got %d", len(p.said))
		}

		failReads.Store(false)
		sp.tick(context.Background())

		if tr.Status != "delivered" {
			t.Fatalf("status = %q, want delivered", tr.Status)
		}
		if got := countProbeOccurrences(p.said, receiptProbe(tr.ID)); got != 1 || f.count("agent.prompt") != 1 {
			t.Fatalf("duplicate delivery: probe=%d agent.prompt=%d", got, f.count("agent.prompt"))
		}
	})
}

func TestDeliveryTimeoutActuallyDeliveredDoesNotDuplicate(t *testing.T) {
	t.Run("socket_io_timeout_without_baseline_does_not_duplicate", func(t *testing.T) {
		f, sp, p := simAgent(t)
		const target, pane = "worker-1", "wA:p1"
		sp.st.Workers[target] = &Worker{Name: target, Kind: "claude", Thread: mainThread, Status: "idle", PaneID: pane}
		tr := sp.Ingest("timer", mainThread, "timer", "run once without baseline", "", target, "")

		var failReads atomic.Bool
		var failPrompt atomic.Bool
		failReads.Store(true)
		failPrompt.Store(true)
		installPromptFaultDialer(sp, f, func(req []byte) (int, error, error, <-chan struct{}) {
			if failReads.Load() && bytes.Contains(req, []byte(`"pane.read"`)) {
				return 0, os.ErrDeadlineExceeded, nil, nil
			}
			if bytes.Contains(req, []byte(`"agent.prompt"`)) && failPrompt.Swap(false) {
				return 0, nil, os.ErrDeadlineExceeded, nil
			}
			return 0, nil, nil, nil
		})

		sp.deliverWithoutCompact(context.Background(), target, []*Trigger{tr})
		failReads.Store(false)
		sp.tick(context.Background())

		if tr.Status != "delivered" {
			t.Fatalf("status = %q, want delivered", tr.Status)
		}
		if got := countProbeOccurrences(p.said, receiptProbe(tr.ID)); got != 1 || f.count("agent.prompt") != 1 {
			t.Fatalf("duplicate delivery: probe=%d agent.prompt=%d", got, f.count("agent.prompt"))
		}
	})

	t.Run("socket_io_timeout_before_ctx_deadline", func(t *testing.T) {
		f, sp, p := simAgent(t)
		const target, pane = "worker-1", "wA:p1"
		sp.st.Workers[target] = &Worker{Name: target, Kind: "claude", Thread: mainThread, Status: "idle", PaneID: pane}
		tr := sp.Ingest("timer", mainThread, "timer", "run once only", "", target, "")

		var failReads atomic.Bool
		var failPrompt atomic.Bool
		failPrompt.Store(true)
		installPromptFaultDialer(sp, f, func(req []byte) (int, error, error, <-chan struct{}) {
			if bytes.Contains(req, []byte(`"agent.prompt"`)) && failPrompt.Swap(false) {
				failReads.Store(true)
				return 0, nil, os.ErrDeadlineExceeded, nil
			}
			if failReads.Load() && (bytes.Contains(req, []byte(`"pane.read"`)) || bytes.Contains(req, []byte(`"agent.get"`))) {
				return 0, os.ErrDeadlineExceeded, nil, nil
			}
			return 0, nil, nil, nil
		})

		sp.deliverWithoutCompact(context.Background(), target, []*Trigger{tr})
		if attempt, ok := tr.Deliveries[target]; !ok || attempt.Pane != pane || tr.Status != "queued" {
			t.Fatalf("journal dropped after socket i/o timeout: deliveries=%+v status=%q", tr.Deliveries, tr.Status)
		}

		failReads.Store(false)
		sp.tick(context.Background())

		if tr.Status != "delivered" {
			t.Fatalf("status = %q, want delivered", tr.Status)
		}
		if got := countProbeOccurrences(p.said, receiptProbe(tr.ID)); got != 1 || f.count("agent.prompt") != 1 {
			t.Fatalf("duplicate delivery: probe=%d agent.prompt=%d", got, f.count("agent.prompt"))
		}
	})

	t.Run("ctx_deadline_after_submit_delivered", func(t *testing.T) {
		f, sp, p := simAgent(t)
		const target, pane = "worker-1", "wA:p1"
		sp.st.Workers[target] = &Worker{Name: target, Kind: "claude", Thread: mainThread, Status: "idle", PaneID: pane}
		tr := sp.Ingest("timer", mainThread, "timer", "slow reply delivered", "", target, "")
		sp.deliveryPromptTimeout = 25 * time.Millisecond

		release := make(chan struct{})
		var delayed atomic.Bool
		installPromptFaultDialer(sp, f, func(req []byte) (int, error, error, <-chan struct{}) {
			if bytes.Contains(req, []byte(`"agent.prompt"`)) && !delayed.Swap(true) {
				return 0, nil, os.ErrDeadlineExceeded, release
			}
			return 0, nil, nil, nil
		})

		go func() {
			time.Sleep(40 * time.Millisecond)
			close(release)
		}()
		sp.deliverWithoutCompact(context.Background(), target, []*Trigger{tr})

		if attempt, ok := tr.Deliveries[target]; !ok || attempt.Pane != pane || tr.Status != "queued" {
			t.Fatalf("journal not kept after prompt deadline: deliveries=%+v status=%q", tr.Deliveries, tr.Status)
		}
		sp.deliveryPromptTimeout = time.Second
		sp.tick(context.Background())

		if tr.Status != "delivered" {
			t.Fatalf("status = %q, want delivered", tr.Status)
		}
		if got := countProbeOccurrences(p.said, receiptProbe(tr.ID)); got != 1 || f.count("agent.prompt") != 1 {
			t.Fatalf("duplicate delivery: probe=%d agent.prompt=%d", got, f.count("agent.prompt"))
		}
	})
}

func TestDeliveryTimeoutNotDeliveredRetriesAndDelivers(t *testing.T) {
	t.Run("pre_submit_read_timeout", func(t *testing.T) {
		f, sp, p := simAgent(t)
		const target, pane = "worker-1", "wA:p1"
		sp.st.Workers[target] = &Worker{Name: target, Kind: "claude", Thread: mainThread, Status: "idle", PaneID: pane}
		tr := sp.Ingest("timer", mainThread, "timer", "must not drop", "", target, "")
		sp.deliveryPromptTimeout = 20 * time.Millisecond
		gate := make(chan struct{})
		f.readGate = gate

		sp.deliverWithoutCompact(context.Background(), target, []*Trigger{tr})
		close(gate)

		if attempt, ok := tr.Deliveries[target]; !ok || attempt.Pane != pane || tr.Status != "queued" {
			t.Fatalf("journal after pre-submit timeout = %+v status=%q", tr.Deliveries, tr.Status)
		}
		if len(p.said) != 0 {
			t.Fatalf("unexpected pre-submit delivery: %d", len(p.said))
		}

		sp.deliveryPromptTimeout = time.Second
		sp.tick(context.Background())

		if tr.Status != "delivered" {
			t.Fatalf("status = %q, want delivered", tr.Status)
		}
		if got := countProbeOccurrences(p.said, receiptProbe(tr.ID)); got != 1 {
			t.Fatalf("delivered probe count = %d, want 1", got)
		}
	})

	t.Run("post_write_timeout_dropped_with_log", func(t *testing.T) {
		f, sp, p := simAgent(t)
		withLog(t, sp, p)
		advance := newTestFakeClock(sp)
		const target, pane = "worker-1", "wA:p1"
		sp.st.Workers[target] = &Worker{Name: target, Kind: "claude", Thread: mainThread, Status: "idle", PaneID: pane}
		tr := sp.Ingest("timer", mainThread, "timer", "dropped after write", "", target, "")
		p.dropPrompts = 1

		var failReads atomic.Bool
		var failPrompt atomic.Bool
		failPrompt.Store(true)
		installPromptFaultDialer(sp, f, func(req []byte) (int, error, error, <-chan struct{}) {
			if bytes.Contains(req, []byte(`"agent.prompt"`)) && failPrompt.Swap(false) {
				failReads.Store(true)
				return 0, nil, os.ErrDeadlineExceeded, nil
			}
			if failReads.Load() && (bytes.Contains(req, []byte(`"pane.read"`)) || bytes.Contains(req, []byte(`"agent.get"`))) {
				return 0, os.ErrDeadlineExceeded, nil, nil
			}
			return 0, nil, nil, nil
		})

		sp.deliverWithoutCompact(context.Background(), target, []*Trigger{tr})
		if attempt, ok := tr.Deliveries[target]; !ok || attempt.Pane != pane || tr.Status != "queued" {
			t.Fatalf("journal after dropped write timeout = %+v status=%q", tr.Deliveries, tr.Status)
		}

		failReads.Store(false)
		advance(receiptReadBackWait - time.Second)
		sp.tick(context.Background())
		if tr.Status != "queued" || len(p.said) != 0 {
			t.Fatalf("retried prematurely inside window: status=%q said=%d", tr.Status, len(p.said))
		}

		advance(time.Second)
		sp.tick(context.Background())

		if tr.Status != "delivered" {
			t.Fatalf("status = %q, want delivered", tr.Status)
		}
		if got := countProbeOccurrences(p.said, receiptProbe(tr.ID)); got != 1 {
			t.Fatalf("delivered probe count = %d, want 1", got)
		}
	})
}

func TestDeliveryTimeoutFollowedByNodeRestart(t *testing.T) {
	for _, tc := range []struct {
		name      string
		delivered bool
		errKind   error
	}{
		{"delivered_timeout_then_restart", true, os.ErrDeadlineExceeded},
		{"delivered_eof_on_restart", true, io.EOF},
		{"not_delivered_timeout_then_restart", false, os.ErrDeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, sp, _ := simAgent(t)
			advance := newTestFakeClock(sp)
			remoteF := newFakeHerdr(t)
			remoteF.add("wR", "remote", "worker-remote", "claude", "/")
			remotePane := remoteF.panes["wR:p1"]
			remotePane.sim = true
			remoteLog := filepath.Join(t.TempDir(), "remote.jsonl")
			if err := os.WriteFile(remoteLog, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			remotePane.log = remoteLog
			if tc.delivered {
				remotePane.onPrompt = func(s string) {
					remotePane.box += s
					remotePane.enter()
					appendUntrackedTestLog(t, remoteLog, map[string]any{
						"type":    "user",
						"message": map[string]any{"role": "user", "content": s},
					})
				}
			} else {
				remotePane.dropPrompts = 1
			}

			var remoteOnline atomic.Bool
			remoteOnline.Store(true)
			nodeHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !remoteOnline.Load() {
					http.Error(w, "offline", http.StatusServiceUnavailable)
					return
				}
				q := r.URL.Query()
				since, _ := strconv.ParseInt(q.Get("since"), 10, 64)
				size, found, ok := logHas(remoteLog, q.Get("probe"), since)
				if !ok {
					http.Error(w, "no log", http.StatusNotFound)
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{
					"size": size, "found": found, "event_probe": eventLogProbe(q.Get("probe")),
				})
			}))
			t.Cleanup(nodeHTTP.Close)
			remoteClient := &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					u := *req.URL
					u.Scheme = "http"
					u.Host = strings.TrimPrefix(nodeHTTP.URL, "http://")
					clone := req.Clone(req.Context())
					clone.URL = &u
					return nodeHTTP.Client().Transport.RoundTrip(clone)
				}),
			}

			var failReads atomic.Bool
			var failOnce atomic.Bool
			failOnce.Store(true)
			firstMachine := &Machine{
				ID:     "node-remote",
				Name:   "node-remote",
				Online: true,
				client: remoteClient,
				conn: &herdrConn{dial: func(ctx context.Context) (net.Conn, error) {
					c, err := remoteF.dial(ctx)
					if err != nil {
						return nil, err
					}
					return &deliveryFaultConn{
						Conn: c,
						onWrite: func(req []byte) (int, error, error, <-chan struct{}) {
							if bytes.Contains(req, []byte(`"agent.prompt"`)) && failOnce.Swap(false) {
								failReads.Store(true)
								remoteOnline.Store(false)
								return 0, nil, tc.errKind, nil
							}
							if failReads.Load() && (bytes.Contains(req, []byte(`"pane.read"`)) || bytes.Contains(req, []byte(`"agent.get"`))) {
								return 0, tc.errKind, nil, nil
							}
							return 0, nil, nil, nil
						},
					}, nil
				}},
			}
			sp.s.herdr.attach(firstMachine)

			const target, pane = "worker-remote", "wR:p1@node-remote"
			sp.st.Workers[target] = &Worker{
				Name:    target,
				Kind:    "claude",
				Machine: "node-remote",
				Thread:  mainThread,
				Status:  "idle",
				PaneID:  pane,
			}
			tr := sp.Ingest("timer", mainThread, "timer", "remote node job", "", target, "")

			sp.deliverWithoutCompact(context.Background(), target, []*Trigger{tr})
			if attempt, ok := tr.Deliveries[target]; !ok || attempt.Pane != pane || tr.Status != "queued" {
				t.Fatalf("journal lost before node restart: deliveries=%+v status=%q", tr.Deliveries, tr.Status)
			}

			remoteOnline.Store(false)
			sp.s.herdr.detach("node-remote", firstMachine)
			sp.tick(context.Background())
			if attempt, ok := tr.Deliveries[target]; !ok || attempt.Pane != pane || tr.Status != "queued" {
				t.Fatalf("journal mutated while node offline: deliveries=%+v status=%q", tr.Deliveries, tr.Status)
			}

			remoteOnline.Store(true)
			sp.s.herdr.attach(&Machine{
				ID:     "node-remote",
				Name:   "node-remote",
				Online: true,
				client: remoteClient,
				conn:   &herdrConn{dial: remoteF.dial},
			})
			if !tc.delivered {
				advance(receiptReadBackWait - time.Second)
				sp.tick(context.Background())
				if tr.Status != "queued" || remoteF.count("agent.prompt") != 1 {
					t.Fatalf("retried prematurely after node reconnect: status=%q prompts=%d", tr.Status, remoteF.count("agent.prompt"))
				}
				advance(time.Second)
			}
			sp.tick(context.Background())

			if tr.Status != "delivered" {
				t.Fatalf("status after reconnect = %q, want delivered", tr.Status)
			}
			if got := countProbeOccurrences(remotePane.said, receiptProbe(tr.ID)); got != 1 {
				t.Fatalf("remote delivery count = %d, want 1", got)
			}
			wantPrompts := 1
			if !tc.delivered {
				wantPrompts = 2
			}
			if remoteF.count("agent.prompt") != wantPrompts {
				t.Fatalf("remote agent.prompt count = %d, want %d", remoteF.count("agent.prompt"), wantPrompts)
			}
		})
	}
}

func TestDeliveryTimeoutConsecutiveMessagesSameSession(t *testing.T) {
	t.Run("two_messages_first_delivered_second_waits_then_delivers", func(t *testing.T) {
		f, sp, p := simAgent(t)
		const target, pane = "worker-1", "wA:p1"
		sp.st.Workers[target] = &Worker{Name: target, Kind: "claude", Thread: mainThread, Status: "idle", PaneID: pane}
		t1 := sp.Ingest("timer", mainThread, "timer", "first message", "", target, "")

		var failReads atomic.Bool
		var failPrompt atomic.Bool
		failPrompt.Store(true)
		installPromptFaultDialer(sp, f, func(req []byte) (int, error, error, <-chan struct{}) {
			if bytes.Contains(req, []byte(`"agent.prompt"`)) && failPrompt.Swap(false) {
				failReads.Store(true)
				return 0, nil, os.ErrDeadlineExceeded, nil
			}
			if failReads.Load() && (bytes.Contains(req, []byte(`"pane.read"`)) || bytes.Contains(req, []byte(`"agent.get"`))) {
				return 0, os.ErrDeadlineExceeded, nil, nil
			}
			return 0, nil, nil, nil
		})

		sp.deliverWithoutCompact(context.Background(), target, []*Trigger{t1})
		failReads.Store(false)
		t2 := sp.Ingest("timer", mainThread, "timer", "second message", "", target, "")

		// While t1 recovery cannot read the pane within receiptReadBackWait, t2 must wait.
		f.mu.Lock()
		f.recentUnwrappedError = &HerdrError{Code: "pane_busy", Message: "read failed"}
		f.mu.Unlock()
		sp.tick(context.Background())
		if t1.Status != "queued" || t2.Status != "queued" || len(p.said) != 1 {
			t.Fatalf("t2 overtook unresolved t1: t1=%q t2=%q said=%d", t1.Status, t2.Status, len(p.said))
		}

		f.mu.Lock()
		f.recentUnwrappedError = nil
		f.mu.Unlock()
		sp.tick(context.Background())
		if t1.Status != "delivered" || t2.Status != "delivered" {
			t.Fatalf("final statuses: t1=%q t2=%q", t1.Status, t2.Status)
		}
		joined := strings.Join(p.said, "\n---\n")
		if countProbeOccurrences(p.said, receiptProbe(t1.ID)) != 1 || countProbeOccurrences(p.said, receiptProbe(t2.ID)) != 1 {
			t.Fatalf("unexpected counts in said=%q", p.said)
		}
		if strings.Index(joined, receiptProbe(t1.ID)) >= strings.Index(joined, receiptProbe(t2.ID)) {
			t.Fatalf("expected t1 before t2:\n%s", joined)
		}
	})

	t.Run("three_messages_first_uncertain_bounded_window_then_two_deliver_in_order", func(t *testing.T) {
		f, sp, p := simAgent(t)
		var clockMu sync.Mutex
		now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
		sp.nowFn = func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		advance := func(d time.Duration) {
			clockMu.Lock()
			now = now.Add(d)
			clockMu.Unlock()
		}
		const target, pane = "worker-1", "wA:p1"
		sp.st.Workers[target] = &Worker{Name: target, Kind: "claude", Thread: mainThread, Status: "idle", PaneID: pane}

		t1 := sp.Ingest("timer", mainThread, "timer", "first uncertain", "", target, "")
		var broken atomic.Bool
		broken.Store(true)
		installPromptFaultDialer(sp, f, func(req []byte) (int, error, error, <-chan struct{}) {
			if bytes.Contains(req, []byte(`"agent.prompt"`)) && broken.Load() {
				return 10, io.ErrShortWrite, nil, nil
			}
			return 0, nil, nil, nil
		})
		sp.deliverWithoutCompact(context.Background(), target, []*Trigger{t1})
		broken.Store(false)

		t2 := sp.Ingest("timer", mainThread, "timer", "second ordered", "", target, "")
		t2.At = t1.At.Add(time.Second)
		t3 := sp.Ingest("timer", mainThread, "timer", "third ordered", "", target, "")
		t3.At = t1.At.Add(2 * time.Second)

		// Pane read fails inside the short window: t1 holds, t2 and t3 wait.
		f.mu.Lock()
		f.recentUnwrappedError = &HerdrError{Code: "pane_busy", Message: "transient read error"}
		f.mu.Unlock()
		advance(receiptReadBackWait - time.Second)
		sp.tick(context.Background())
		if t1.Status != "queued" || t2.Status != "queued" || t3.Status != "queued" || len(p.said) != 0 {
			t.Fatalf("within window: t1=%q t2=%q t3=%q said=%d", t1.Status, t2.Status, t3.Status, len(p.said))
		}

		// Once receiptReadBackWait elapses, t1 settles as unconfirmed (failed)
		// without auto-resending, and t2 + t3 deliver in exact order.
		advance(2 * time.Second)
		sp.tick(context.Background())
		if t1.Status != "failed" || t2.Status != "delivered" || t3.Status != "delivered" {
			t.Fatalf("after window: t1=%q t2=%q t3=%q", t1.Status, t2.Status, t3.Status)
		}
		if countProbeOccurrences(p.said, receiptProbe(t1.ID)) != 0 {
			t.Fatalf("uncertain t1 was auto-resent: %q", p.said)
		}
		if countProbeOccurrences(p.said, receiptProbe(t2.ID)) != 1 || countProbeOccurrences(p.said, receiptProbe(t3.ID)) != 1 {
			t.Fatalf("t2/t3 counts wrong: %q", p.said)
		}
		joined := strings.Join(p.said, "\n---\n")
		if strings.Index(joined, receiptProbe(t2.ID)) >= strings.Index(joined, receiptProbe(t3.ID)) {
			t.Fatalf("expected t2 before t3:\n%s", joined)
		}
	})
}

func TestDeliveryTimeoutHubRestartRecovery(t *testing.T) {
	for _, tc := range []struct {
		name       string
		preSubmit  bool
		delivered  bool
		wantStatus string
		wantCount  int
	}{
		{"unreached_retries_after_hub_restart", true, false, "delivered", 1},
		{"delivered_confirms_after_hub_restart", false, true, "delivered", 1},
		{"uncertain_settles_failed_after_hub_restart", false, false, "failed", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, sp, p := simAgent(t)
			advance := newTestFakeClock(sp)
			const target, pane = "worker-1", "wA:p1"
			sp.st.Workers[target] = &Worker{Name: target, Kind: "claude", Thread: mainThread, Status: "idle", PaneID: pane}
			tr := sp.Ingest("timer", mainThread, "timer", "survive hub restart", "", target, "")

			if tc.preSubmit {
				sp.deliveryPromptTimeout = 20 * time.Millisecond
				gate := make(chan struct{})
				f.readGate = gate
				sp.deliverWithoutCompact(context.Background(), target, []*Trigger{tr})
				close(gate)
				sp.deliveryPromptTimeout = time.Second
			} else {
				var failReads atomic.Bool
				var failPrompt atomic.Bool
				failPrompt.Store(true)
				installPromptFaultDialer(sp, f, func(req []byte) (int, error, error, <-chan struct{}) {
					if bytes.Contains(req, []byte(`"agent.prompt"`)) && failPrompt.Swap(false) {
						failReads.Store(true)
						if tc.delivered {
							return 0, nil, os.ErrDeadlineExceeded, nil
						}
						return 10, io.ErrShortWrite, nil, nil
					}
					if failReads.Load() && (bytes.Contains(req, []byte(`"pane.read"`)) || bytes.Contains(req, []byte(`"agent.get"`))) {
						return 0, os.ErrDeadlineExceeded, nil, nil
					}
					return 0, nil, nil, nil
				})
				sp.deliverWithoutCompact(context.Background(), target, []*Trigger{tr})
				failReads.Store(false)
				sp.s.herdr.local.conn.dial = f.dial
			}

			// Simulate Hub restart: reload persisted state from the same SQLite DB.
			reloaded, err := loadState(sp.db)
			if err != nil {
				t.Fatal(err)
			}
			sp.mu.Lock()
			sp.st = reloaded
			sp.st.Workers[target] = &Worker{Name: target, Kind: "claude", Thread: mainThread, Status: "idle", PaneID: pane}
			sp.mu.Unlock()

			if !tc.preSubmit && !tc.delivered {
				advance(receiptReadBackWait - time.Second)
				sp.tick(context.Background())
				if got := sp.st.trigger(tr.ID); got == nil || got.Status != "queued" {
					t.Fatalf("uncertain settled prematurely after hub restart: %+v", got)
				}
				advance(time.Second)
			}
			sp.tick(context.Background())

			got := sp.st.trigger(tr.ID)
			if got == nil || got.Status != tc.wantStatus {
				t.Fatalf("after hub restart status = %+v, want %q", got, tc.wantStatus)
			}
			if n := countProbeOccurrences(p.said, receiptProbe(tr.ID)); n != tc.wantCount {
				t.Fatalf("delivered count = %d, want %d", n, tc.wantCount)
			}
		})
	}
}
