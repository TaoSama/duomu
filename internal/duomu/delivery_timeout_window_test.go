package duomu

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
)

// stallWriteConn blocks every Write while gate is non-nil (simulating TCP
// backpressure without injecting artificial errors).
type stallWriteConn struct {
	net.Conn
	mu   sync.Mutex
	gate chan struct{}
}

func (c *stallWriteConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	g := c.gate
	c.mu.Unlock()
	if g != nil {
		<-g
	}
	return c.Conn.Write(p)
}

type writeHookConn struct {
	net.Conn
	onWrite func([]byte, net.Conn) (int, error, bool)
	rerr    error
}

func (c *writeHookConn) Write(p []byte) (int, error) {
	if n, err, handled := c.onWrite(p, c.Conn); handled {
		if err != nil {
			return n, err
		}
		c.rerr = os.ErrDeadlineExceeded
		return len(p), nil
	}
	return c.Conn.Write(p)
}

func (c *writeHookConn) Read(p []byte) (int, error) {
	if c.rerr != nil {
		return 0, c.rerr
	}
	return c.Conn.Read(p)
}

func newTestFakeClock(sp *Super) func(time.Duration) {
	var mu sync.Mutex
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	sp.nowFn = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	return func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}
}

func countFakePaneProbe(f *fakeHerdr, p *fakePane, id string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return countProbeOccurrences(p.said, receiptProbe(id))
}

// TestDeliveryYamuxWriteTimeoutFrameStaysQueued uses a real yamux tunnel where
// the underlying transport stalls past ConnectionWriteTimeout while writing
// agent.prompt and then recovers. yamux returns (0, ErrConnectionWriteTimeout)
// while keeping the frame queued, so Duomu must treat it as ambiguous rather
// than unreached and must not deliver a duplicate copy.
func TestDeliveryYamuxWriteTimeoutFrameStaysQueued(t *testing.T) {
	for _, src := range []string{"timer", "router"} {
		for _, afterPromptTimeout := range []bool{false, true} {
			name := src + "/recovers_during_readback"
			if afterPromptTimeout {
				name = src + "/recovers_after_prompt_timeout"
			}
			t.Run(name, func(t *testing.T) {
				_, sp, _ := simAgent(t)
				if afterPromptTimeout {
					sp.deliveryPromptTimeout = 450 * time.Millisecond
				}
				rf := newFakeHerdr(t)
				rf.add("wR", "remote", "worker-remote", "claude", "/")
				rp := rf.panes["wR:p1"]
				rp.sim = true

				a, b := net.Pipe()
				link := &stallWriteConn{Conn: a}
				ccfg, scfg := nodeTunnelConfig(), nodeTunnelConfig()
				ccfg.ConnectionWriteTimeout = 300 * time.Millisecond
				cs, err := yamux.Client(link, ccfg)
				if err != nil {
					t.Fatal(err)
				}
				ss, err := yamux.Server(b, scfg)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					_ = cs.Close()
					_ = ss.Close()
					_ = a.Close()
					_ = b.Close()
				})

				go func() {
					for {
						st, err := ss.Accept()
						if err != nil {
							return
						}
						go func() {
							h, err := rf.dial(context.Background())
							if err != nil {
								_ = st.Close()
								return
							}
							go func() { _, _ = io.Copy(h, st) }()
							_, _ = io.Copy(st, h)
							_ = h.Close()
							_ = st.Close()
						}()
					}
				}()

				var once atomic.Bool
				gate := make(chan struct{})
				dial := func(context.Context) (net.Conn, error) {
					st, err := cs.Open()
					if err != nil {
						return nil, err
					}
					return &writeHookConn{Conn: st, onWrite: func(q []byte, _ net.Conn) (int, error, bool) {
						if bytes.Contains(q, []byte(`"agent.prompt"`)) && !once.Swap(true) {
							link.mu.Lock()
							link.gate = gate
							link.mu.Unlock()
							time.AfterFunc(650*time.Millisecond, func() {
								link.mu.Lock()
								link.gate = nil
								link.mu.Unlock()
								close(gate)
							})
						}
						return 0, nil, false
					}}, nil
				}
				sp.s.herdr.attach(&Machine{ID: "node-r", Name: "node-r", Online: true, conn: &herdrConn{dial: dial}})
				sp.st.Workers["worker-remote"] = &Worker{
					Name: "worker-remote", Kind: "claude", Machine: "node-r",
					Thread: mainThread, Status: "idle", PaneID: "wR:p1@node-r",
				}

				tr := sp.Ingest(src, mainThread, src, "do it once", "", "worker-remote", "")
				sp.deliverWithoutCompact(t.Context(), "worker-remote", []*Trigger{tr})
				if afterPromptTimeout {
					attempt, ok := tr.Deliveries["worker-remote"]
					if !ok || attempt.Outcome != deliveryOutcomeAmbiguous || tr.Status != "queued" {
						t.Fatalf("after yamux write timeout past prompt budget: deliveries=%+v status=%q, want ambiguous queued", tr.Deliveries, tr.Status)
					}
					sp.deliveryPromptTimeout = 2 * time.Second
				}

				time.Sleep(750 * time.Millisecond) // link recovers; queued frame reaches node
				for range 3 {
					sp.tick(t.Context())
				}
				if n := countFakePaneProbe(rf, rp, tr.ID); n != 1 {
					t.Fatalf("agent got message %d times, want 1 (status=%q)", n, tr.Status)
				}
				if tr.Status != "delivered" {
					t.Fatalf("status = %q, want delivered", tr.Status)
				}
			})
		}
	}
}

func TestDeliveryYamuxWriteErrorClassification(t *testing.T) {
	a, b := net.Pipe()
	ccfg, scfg := nodeTunnelConfig(), nodeTunnelConfig()
	cs, err := yamux.Client(a, ccfg)
	if err != nil {
		t.Fatal(err)
	}
	ss, err := yamux.Server(b, scfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cs.Close()
		_ = ss.Close()
		_ = a.Close()
		_ = b.Close()
	})
	st, err := cs.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Real yamux stream: only pre-queue errors prove zero bytes entered sendCh.
	for _, err := range []error{yamux.ErrStreamClosed, yamux.ErrConnectionReset, yamux.ErrTimeout} {
		if !promptWriteConfirmedNotQueued(st, 0, err) {
			t.Errorf("yamux pre-queue err %v should be confirmed not queued", err)
		}
	}
	for _, err := range []error{
		yamux.ErrConnectionWriteTimeout,
		yamux.ErrSessionShutdown,
		syscall.EPIPE,
		io.EOF,
		os.ErrDeadlineExceeded,
	} {
		if promptWriteConfirmedNotQueued(st, 0, err) {
			t.Errorf("yamux stream err %v with n=0 must be treated as ambiguous", err)
		}
	}
	// Wrapped yamux errors (even on a non-*yamux.Stream wrapper) stay ambiguous.
	if promptWriteConfirmedNotQueued(a, 0, yamux.ErrConnectionWriteTimeout) {
		t.Error("ErrConnectionWriteTimeout on wrapped conn must be ambiguous")
	}
	if promptWriteConfirmedNotQueued(a, 0, yamux.ErrSessionShutdown) {
		t.Error("ErrSessionShutdown on wrapped conn must be ambiguous")
	}
	// Non-yamux connection: known zero-byte errors are not queued, unknown/partial errors are ambiguous.
	for _, err := range []error{io.EOF, io.ErrClosedPipe, net.ErrClosed, syscall.EPIPE, syscall.ECONNRESET, os.ErrDeadlineExceeded} {
		if !promptWriteConfirmedNotQueued(a, 0, err) {
			t.Errorf("non-yamux zero-byte err %v should be confirmed not queued", err)
		}
	}
	if promptWriteConfirmedNotQueued(a, 1, syscall.EPIPE) {
		t.Error("partial write n=1 must be ambiguous")
	}
	if promptWriteConfirmedNotQueued(a, 0, errors.New("unknown transport failure")) {
		t.Error("unknown error with n=0 must be ambiguous")
	}
}

func TestDeliveryTimeoutLateArrivalWithinWindow(t *testing.T) {
	// Late arrival on the real clock, after the first tick has looked, for both
	// log and nolog.
	for _, withAgentLog := range []bool{true, false} {
		name := "realtime_nolog"
		if withAgentLog {
			name = "realtime_log"
		}
		t.Run(name, func(t *testing.T) {
			f, sp, p := simAgent(t)
			if withAgentLog {
				withLog(t, sp, p)
			}
			const target, pane = "worker-1", "wA:p1"
			sp.st.Workers[target] = &Worker{Name: target, Kind: "claude", Thread: mainThread, Status: "idle", PaneID: pane}
			tr := sp.Ingest("timer", mainThread, "timer", "late realtime", "", target, "")

			var once, down atomic.Bool
			var delayed []byte
			sp.s.herdr.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
				c, err := f.dial(ctx)
				if err != nil {
					return nil, err
				}
				return &writeHookConn{Conn: c, onWrite: func(q []byte, _ net.Conn) (int, error, bool) {
					if bytes.Contains(q, []byte(`"agent.prompt"`)) && !once.Swap(true) {
						delayed = bytes.Clone(q)
						down.Store(true)
						return len(q), nil, true
					}
					if down.Load() {
						return 0, os.ErrDeadlineExceeded, true
					}
					return 0, nil, false
				}}, nil
			}

			sp.deliverWithoutCompact(t.Context(), target, []*Trigger{tr})
			if len(delayed) == 0 {
				t.Fatal("the message was never sent")
			}
			down.Store(false)
			sp.tick(t.Context())
			if tr.Status != "queued" || countFakePaneProbe(f, p, tr.ID) != 0 {
				t.Fatalf("first tick settled prematurely: status=%q said=%d", tr.Status, countFakePaneProbe(f, p, tr.ID))
			}

			late, err := f.dial(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer late.Close()
			if err := late.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := late.Write(delayed); err != nil {
				t.Fatal(err)
			}
			// The reply comes once the pane has taken the message.
			if _, err := bufio.NewReader(late).ReadBytes('\n'); err != nil {
				t.Fatal(err)
			}
			sp.tick(t.Context())
			if n := countFakePaneProbe(f, p, tr.ID); n != 1 {
				t.Fatalf("late arrival delivered %d times, want 1", n)
			}
			if tr.Status != "delivered" {
				t.Fatalf("status = %q, want delivered", tr.Status)
			}
		})
	}

	// Simulated-clock late arrival across 0.5s, 1.5s, 5s, 14s and never-arrives,
	// verifying ordering of subsequent queued messages within and past 15s.
	for _, withAgentLog := range []bool{false, true} {
		logLabel := "nolog"
		if withAgentLog {
			logLabel = "log"
		}
		for _, delay := range []time.Duration{
			500 * time.Millisecond,
			1500 * time.Millisecond,
			5 * time.Second,
			14 * time.Second,
		} {
			t.Run(logLabel+"_late_"+delay.String(), func(t *testing.T) {
				f, sp, p := simAgent(t)
				if withAgentLog {
					withLog(t, sp, p)
				}
				advance := newTestFakeClock(sp)
				const target, pane = "worker-1", "wA:p1"
				sp.st.Workers[target] = &Worker{Name: target, Kind: "claude", Thread: mainThread, Status: "idle", PaneID: pane}

				t1 := sp.Ingest("timer", mainThread, "timer", "late msg one", "", target, "")
				var captured []byte
				var capMu sync.Mutex
				var once, down atomic.Bool
				sp.s.herdr.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
					c, err := f.dial(ctx)
					if err != nil {
						return nil, err
					}
					return &writeHookConn{Conn: c, onWrite: func(q []byte, _ net.Conn) (int, error, bool) {
						if bytes.Contains(q, []byte(`"agent.prompt"`)) && !once.Swap(true) {
							down.Store(true)
							capMu.Lock()
							captured = bytes.Clone(q)
							capMu.Unlock()
							return len(q), nil, true
						}
						if down.Load() {
							return 0, os.ErrDeadlineExceeded, true
						}
						return 0, nil, false
					}}, nil
				}

				sp.deliverWithoutCompact(t.Context(), target, []*Trigger{t1})
				down.Store(false)

				t2 := sp.Ingest("timer", mainThread, "timer", "queued msg two", "", target, "")
				t2.At = t1.At.Add(time.Second)

				// Before arrival (inside 15s window): t1 waits and t2 stays blocked behind it.
				if delay > 200*time.Millisecond {
					advance(delay - 200*time.Millisecond)
					sp.tick(t.Context())
					if t1.Status != "queued" || t2.Status != "queued" || countFakePaneProbe(f, p, t1.ID) != 0 || countFakePaneProbe(f, p, t2.ID) != 0 {
						t.Fatalf("settled before arrival: t1=%q t2=%q said1=%d said2=%d",
							t1.Status, t2.Status, countFakePaneProbe(f, p, t1.ID), countFakePaneProbe(f, p, t2.ID))
					}
					advance(200 * time.Millisecond)
				} else {
					advance(delay)
				}

				// The original in-flight frame finally arrives at `delay`.
				capMu.Lock()
				payload := captured
				capMu.Unlock()
				if len(payload) == 0 {
					t.Fatal("the message was never sent")
				}
				lateConn, err := f.dial(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				defer lateConn.Close()
				if err := lateConn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
					t.Fatal(err)
				}
				if _, err := lateConn.Write(payload); err != nil {
					t.Fatal(err)
				}
				// Wait for fakeHerdr goroutine to process the request line.
				var resp [4096]byte
				if _, err := lateConn.Read(resp[:]); err != nil {
					t.Fatalf("the late message got no answer: %v", err)
				}

				sp.tick(t.Context())
				if t1.Status != "delivered" || t2.Status != "delivered" {
					t.Fatalf("after arrival at %v: t1=%q t2=%q", delay, t1.Status, t2.Status)
				}
				if countFakePaneProbe(f, p, t1.ID) != 1 || countFakePaneProbe(f, p, t2.ID) != 1 {
					t.Fatalf("counts after arrival at %v: t1=%d t2=%d",
						delay, countFakePaneProbe(f, p, t1.ID), countFakePaneProbe(f, p, t2.ID))
				}
				f.mu.Lock()
				joined := strings.Join(p.said, "\n---\n")
				f.mu.Unlock()
				if strings.Index(joined, receiptProbe(t1.ID)) >= strings.Index(joined, receiptProbe(t2.ID)) {
					t.Fatalf("out of order after arrival at %v:\n%s", delay, joined)
				}
			})
		}

		t.Run(logLabel+"_never_arrives", func(t *testing.T) {
			f, sp, p := simAgent(t)
			if withAgentLog {
				withLog(t, sp, p)
			}
			advance := newTestFakeClock(sp)
			const target, pane = "worker-1", "wA:p1"
			sp.st.Workers[target] = &Worker{Name: target, Kind: "claude", Thread: mainThread, Status: "idle", PaneID: pane}

			t1 := sp.Ingest("timer", mainThread, "timer", "never arrives", "", target, "")
			var once, down atomic.Bool
			sp.s.herdr.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
				c, err := f.dial(ctx)
				if err != nil {
					return nil, err
				}
				return &writeHookConn{Conn: c, onWrite: func(q []byte, _ net.Conn) (int, error, bool) {
					if bytes.Contains(q, []byte(`"agent.prompt"`)) && !once.Swap(true) {
						down.Store(true)
						return len(q), nil, true
					}
					if down.Load() {
						return 0, os.ErrDeadlineExceeded, true
					}
					return 0, nil, false
				}}, nil
			}
			sp.deliverWithoutCompact(t.Context(), target, []*Trigger{t1})
			down.Store(false)

			t2 := sp.Ingest("timer", mainThread, "timer", "queued second", "", target, "")
			t2.At = t1.At.Add(time.Second)
			t3 := sp.Ingest("timer", mainThread, "timer", "queued third", "", target, "")
			t3.At = t1.At.Add(2 * time.Second)

			// At 14s: still inside window, t2 and t3 remain queued behind t1.
			advance(14 * time.Second)
			sp.tick(t.Context())
			if t1.Status != "queued" || t2.Status != "queued" || t3.Status != "queued" {
				t.Fatalf("at 14s: t1=%q t2=%q t3=%q, want all queued", t1.Status, t2.Status, t3.Status)
			}

			// Past 15s cap: must settle and unblock t2 and t3 in order.
			advance(time.Second)
			sp.tick(t.Context())
			f.mu.Lock()
			joined := strings.Join(p.said, "\n---\n")
			f.mu.Unlock()
			if withAgentLog {
				// Authoritative log proves absence while idle -> auto-retry delivers 1, 2, 3 in order.
				if t1.Status != "delivered" || t2.Status != "delivered" || t3.Status != "delivered" {
					t.Fatalf("log never_arrives past 15s: t1=%q t2=%q t3=%q", t1.Status, t2.Status, t3.Status)
				}
				if countFakePaneProbe(f, p, t1.ID) != 1 || countFakePaneProbe(f, p, t2.ID) != 1 || countFakePaneProbe(f, p, t3.ID) != 1 {
					t.Fatalf("counts wrong: t1=%d t2=%d t3=%d",
						countFakePaneProbe(f, p, t1.ID), countFakePaneProbe(f, p, t2.ID), countFakePaneProbe(f, p, t3.ID))
				}
				i1, i2, i3 := strings.Index(joined, receiptProbe(t1.ID)), strings.Index(joined, receiptProbe(t2.ID)), strings.Index(joined, receiptProbe(t3.ID))
				if i1 < 0 || i1 >= i2 || i2 >= i3 {
					t.Fatalf("order wrong (%d,%d,%d):\n%s", i1, i2, i3, joined)
				}
			} else {
				// Without log: cannot prove absence -> mark unconfirmed (failed), no resend, unblock t2 and t3 in order.
				if t1.Status != "failed" || t2.Status != "delivered" || t3.Status != "delivered" {
					t.Fatalf("nolog never_arrives past 15s: t1=%q t2=%q t3=%q", t1.Status, t2.Status, t3.Status)
				}
				if df, ok := t1.DeliveryFailures[target]; !ok || df.Reason == "" {
					t.Fatalf("expected DeliveryFailures for unconfirmed t1, got %+v", t1.DeliveryFailures)
				}
				if countFakePaneProbe(f, p, t1.ID) != 0 || countFakePaneProbe(f, p, t2.ID) != 1 || countFakePaneProbe(f, p, t3.ID) != 1 {
					t.Fatalf("counts wrong: t1=%d t2=%d t3=%d",
						countFakePaneProbe(f, p, t1.ID), countFakePaneProbe(f, p, t2.ID), countFakePaneProbe(f, p, t3.ID))
				}
				i2, i3 := strings.Index(joined, receiptProbe(t2.ID)), strings.Index(joined, receiptProbe(t3.ID))
				if i2 < 0 || i2 >= i3 {
					t.Fatalf("order wrong (%d,%d):\n%s", i2, i3, joined)
				}
			}
		})
	}
}

func TestDeliveryTimeoutLostWhileWorkingRetriesOnceIdleAtWindowEnd(t *testing.T) {
	f, sp, p := simAgent(t)
	withLog(t, sp, p)
	advance := newTestFakeClock(sp)
	const target, pane = "worker-1", "wA:p1"
	sp.st.Workers[target] = &Worker{Name: target, Kind: "claude", Thread: mainThread, Status: "idle", PaneID: pane}

	tr := sp.Ingest("timer", mainThread, "timer", "lost while busy", "", target, "")
	var once, down atomic.Bool
	sp.s.herdr.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
		c, err := f.dial(ctx)
		if err != nil {
			return nil, err
		}
		return &writeHookConn{Conn: c, onWrite: func(q []byte, _ net.Conn) (int, error, bool) {
			if bytes.Contains(q, []byte(`"agent.prompt"`)) && !once.Swap(true) {
				down.Store(true)
				return len(q), nil, true
			}
			if down.Load() {
				return 0, os.ErrDeadlineExceeded, true
			}
			return 0, nil, false
		}}, nil
	}
	sp.deliverWithoutCompact(t.Context(), target, []*Trigger{tr})
	down.Store(false)

	// Agent is working during the first tick inside the 15s window: must wait, not fail immediately.
	f.mu.Lock()
	p.status = "working"
	f.mu.Unlock()
	advance(2 * time.Second)
	sp.tick(t.Context())
	if tr.Status != "queued" {
		t.Fatalf("status while working inside window = %q, want queued", tr.Status)
	}

	// Agent becomes idle before window ends; once 15s elapses, log proves absence and retries.
	f.mu.Lock()
	p.status = "idle"
	f.mu.Unlock()
	advance(receiptReadBackWait)
	sp.tick(t.Context())
	if tr.Status != "delivered" || countFakePaneProbe(f, p, tr.ID) != 1 {
		t.Fatalf("status=%q said=%d, want delivered once", tr.Status, countFakePaneProbe(f, p, tr.ID))
	}
}

func TestDeliveryTimeoutSameTextAndIDLineQuote(t *testing.T) {
	for _, quote := range []string{"", "plain", "idline"} {
		t.Run("quote="+quote, func(t *testing.T) {
			f, sp, p := simAgent(t)
			withLog(t, sp, p)
			advance := newTestFakeClock(sp)
			const target, pane = "worker-1", "wA:p1"
			sp.st.Workers[target] = &Worker{Name: target, Kind: "claude", Thread: mainThread, Status: "idle", PaneID: pane}

			t1 := sp.Ingest("timer", mainThread, "timer", "same words", "", target, "")
			sp.deliverWithoutCompact(t.Context(), target, []*Trigger{t1})
			if t1.Status != "delivered" {
				t.Fatalf("t1 status = %q", t1.Status)
			}

			t2 := sp.Ingest("timer", mainThread, "timer", "same words", "", target, "")
			var once, down atomic.Bool
			sp.s.herdr.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
				c, err := f.dial(ctx)
				if err != nil {
					return nil, err
				}
				return &writeHookConn{Conn: c, onWrite: func(q []byte, _ net.Conn) (int, error, bool) {
					if bytes.Contains(q, []byte(`"agent.prompt"`)) && !once.Swap(true) {
						down.Store(true)
						return len(q), nil, true
					}
					if down.Load() {
						return 0, os.ErrDeadlineExceeded, true
					}
					return 0, nil, false
				}}, nil
			}
			sp.deliverWithoutCompact(t.Context(), target, []*Trigger{t2})
			down.Store(false)

			f.mu.Lock()
			switch quote {
			case "plain":
				p.said = append(p.said, "earlier I said: same words, see #"+t2.ID)
			case "idline":
				p.sim = false
				p.screen = "● Bash(duomu show " + t2.ID + ")\n  ⎿ \n     #" + t2.ID + " · chat:main · timer · queued\n\n────\n❯\n────\n"
			}
			f.mu.Unlock()

			advance(receiptReadBackWait)
			sp.tick(t.Context())
			if t2.Status == "delivered" && f.count("agent.prompt") < 2 {
				t.Fatalf("second message swallowed by quote=%q: status=%q prompts=%d", quote, t2.Status, f.count("agent.prompt"))
			}
		})
	}
}

func TestDeliveryDirectPromptUnknownDeadlinePreservesLegacyBehavior(t *testing.T) {
	_, sp, p := simAgent(t)
	p.status, p.quiet = "working", true
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	p.onPrompt = func(string) {}
	if err := sp.s.herdr.Prompt(ctx, "wA:p1", "hello direct caller"); err != nil {
		t.Fatalf("direct Herdr.Prompt returned %v on read-back deadline without tracker, want nil", err)
	}
}

func TestDeliveryTimeoutQueuedWhileBusyConfirmsWithoutLogEntry(t *testing.T) {
	for _, kind := range []string{"codex", "agy"} {
		t.Run(kind, func(t *testing.T) {
			_, sp, _ := simAgent(t)
			rf := newFakeHerdr(t)
			rf.add("wR", "remote", "worker-remote", kind, "/")
			p := rf.panes["wR:p1"]
			p.sim = true
			advance := newTestFakeClock(sp)

			var once, down atomic.Bool
			sp.s.herdr.attach(&Machine{
				ID:     "node-q",
				Name:   "node-q",
				Online: true,
				conn: &herdrConn{dial: func(ctx context.Context) (net.Conn, error) {
					c, err := rf.dial(ctx)
					if err != nil {
						return nil, err
					}
					return &writeHookConn{Conn: c, onWrite: func(q []byte, _ net.Conn) (int, error, bool) {
						if bytes.Contains(q, []byte(`"agent.prompt"`)) && !once.Swap(true) {
							down.Store(true)
							return len(q), nil, true
						}
						if down.Load() {
							return 0, os.ErrDeadlineExceeded, true
						}
						return 0, nil, false
					}}, nil
				}},
				client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"size":1,"found":false,"event_probe":true}`)),
						Request:    r,
					}, nil
				})},
			})

			const target, pane = "worker-remote", "wR:p1@node-q"
			sp.st.Workers[target] = &Worker{Name: target, Kind: kind, Machine: "node-q", Thread: mainThread, Status: "idle", PaneID: pane}

			tr := sp.Ingest("timer", mainThread, "timer", "queued while busy", "", target, "")
			sp.deliverWithoutCompact(t.Context(), target, []*Trigger{tr})
			down.Store(false)

			if _, found, ok := sp.s.promptLogged(t.Context(), pane, "\n"+receiptProbe(tr.ID), -promptLogTail); !ok || found {
				t.Fatalf("precondition: promptLogged = (found=%v, ok=%v), want (false, true)", found, ok)
			}

			// Agent accepted the prompt into its input queue while working;
			// the structured log does not contain it yet, but the screen shows
			// the attributed queued item for this trigger ID.
			rf.mu.Lock()
			p.sim = false
			p.status = "working"
			if kind == "codex" {
				p.screen = strings.Join([]string{
					"• Working (4s • esc to interrupt)",
					"",
					"Messages to be submitted after next tool call (press esc to interrupt and send immediately)",
					"↳ [collie] " + receiptProbe(tr.ID) + "chat:main",
					"",
					"› ",
					"",
					"  gpt-5 · 90% left",
				}, "\n")
			} else {
				p.screen = "⠋ Running... (4s · esc to cancel)\n────────\n>\n────────\n▸ [collie] " + receiptProbe(tr.ID) + "chat:main (alt+m to send immediately)\n  Press up to edit queued messages   auto"
			}
			rf.mu.Unlock()

			sp.tick(t.Context())
			if tr.Status != "delivered" {
				t.Fatalf("first tick status = %q, want delivered from attributable queued screen item", tr.Status)
			}
			advance(16 * time.Second)
			sp.tick(t.Context())
			if tr.Status != "delivered" {
				t.Fatalf("after 16s status = %q, want delivered", tr.Status)
			}
		})
	}
}

func TestDeliveryRecoveryTwentyPendingSlowLogAllConfirm(t *testing.T) {
	_, sp, _ := simAgent(t)
	rf := newFakeHerdr(t)
	rf.add("wR", "remote", "worker-remote", "claude", "/")
	rf.panes["wR:p1"].sim = true

	sp.s.herdr.attach(&Machine{
		ID:     "node-r",
		Name:   "node-r",
		Online: true,
		conn:   &herdrConn{dial: rf.dial},
		client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			select {
			case <-time.After(150 * time.Millisecond):
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"size":1,"found":true,"event_probe":true}`)),
				Request:    r,
			}, nil
		})},
	})

	const target, pane = "worker-remote", "wR:p1@node-r"
	sp.st.Workers[target] = &Worker{Name: target, Kind: "claude", Machine: "node-r", Thread: mainThread, Status: "idle", PaneID: pane}

	// Simulate 20 persisted pending deliveries left across a Hub restart
	// (Outcome == ""), scrolled off screen, each taking 150ms to confirm in log
	// (20 * 150ms = 3s > promptLogWait). All 20 must confirm as delivered.
	now := sp.now()
	list := make([]*Trigger, 0, 20)
	for range 20 {
		tr := sp.Ingest("timer", mainThread, "timer", "restart pending", "", target, "")
		tr.Deliveries = map[string]deliveryAttempt{
			target: {Pane: pane, At: now},
		}
		list = append(list, tr)
	}

	sp.tick(t.Context())
	for i, tr := range list {
		if tr.Status != "delivered" {
			t.Fatalf("trigger[%d] (%s) status = %q, want delivered (failures=%+v)", i, tr.ID, tr.Status, tr.DeliveryFailures)
		}
	}
}
