// Package extproto is the wire protocol between Duomu and its extensions:
// one JSON frame a line over the extension's stdin and stdout. Both sides
// use the same Peer: either one may call the other and wait for an answer,
// or send an event that has none. See extensions/README.md.
package extproto

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/hashicorp/yamux"
)

// Protocol is the version both sides speak; initialize checks it.
const Protocol = 1

// MaxFrame bounds one line: a message with its pictures fits in it.
const MaxFrame = 64 << 20

// maxConcurrent is how many requests of the other side run at once.
const maxConcurrent = 16

// Frame is one line. A request has ID and Method, its answer the same ID and
// Result or Error, an event Event and no ID.
type Frame struct {
	ID     string          `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *Error          `json:"error,omitempty"`
	Event  string          `json:"event,omitempty"`
	// ResultGzip is Result on its way from a node to a hub that asked for it.
	ResultGzip []byte `json:"result_gzip,omitempty"`
}

// Error is an answer that failed. Message is for people and never carries a
// secret or a message body; Code is for programs (see the Err* codes).
type Error struct {
	Message string `json:"message"`
	Code    string `json:"code,omitempty"`
}

func (e *Error) Error() string {
	if e.Code != "" {
		return e.Code + ": " + e.Message
	}
	return e.Message
}

// Errorf makes an *Error with a code.
func Errorf(code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// IsCode reports whether err is an *Error with that code.
func IsCode(err error, code string) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}

// Handler answers one request of the other side. A returned *Error goes back
// as it is; any other error goes back as ErrInternal with its text.
type Handler func(ctx context.Context, method string, params json.RawMessage) (any, error)

// EventHandler takes one event of the other side.
type EventHandler func(event string, params json.RawMessage)

// Peer is one end of the connection.
type Peer struct {
	w       io.Writer
	r       io.Reader
	prefix  string
	handle  Handler
	onEvent EventHandler

	wsem         chan struct{}
	mu           sync.Mutex
	next         int
	calls        map[string]chan Frame
	done         chan struct{}
	err          error
	sem          chan struct{}
	onWriteAbort func()
}

// SetWriteAbort registers an optional callback invoked when a context-bounded
// write times out, is cancelled while blocked, or fails with uncertain delivery. Callers
// wrapping a multiplexed stream can use it to abort the underlying session.
func (p *Peer) SetWriteAbort(fn func()) {
	p.mu.Lock()
	p.onWriteAbort = fn
	p.mu.Unlock()
}

// NewPeer reads frames from r and writes to w. prefix starts the ids of its
// own requests ("h" for the host, "p" for a program), so the two sides'
// ids never meet. handle or onEvent may be nil.
func NewPeer(r io.Reader, w io.Writer, prefix string, handle Handler, onEvent EventHandler) *Peer {
	return &Peer{r: r, w: w, prefix: prefix, handle: handle, onEvent: onEvent,
		wsem: make(chan struct{}, 1), calls: map[string]chan Frame{}, done: make(chan struct{}), sem: make(chan struct{}, maxConcurrent)}
}

// Serve reads until the other side closes or ctx ends. Calls still waiting
// fail with ErrClosed.
func (p *Peer) Serve(ctx context.Context) error {
	sc := bufio.NewScanner(p.r)
	sc.Buffer(make([]byte, 0, 64<<10), MaxFrame)
	var wg sync.WaitGroup
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var f Frame
		if json.Unmarshal(line, &f) != nil {
			continue // a broken line is dropped, the stream goes on
		}
		switch {
		case f.Method != "":
			wg.Add(1)
			p.sem <- struct{}{}
			go func(f Frame) {
				defer func() { <-p.sem; wg.Done() }()
				p.answer(ctx, f)
			}(f)
		case f.Event != "":
			if p.onEvent != nil {
				p.onEvent(f.Event, f.Params)
			}
		case f.ID != "":
			p.mu.Lock()
			ch := p.calls[f.ID]
			delete(p.calls, f.ID)
			p.mu.Unlock()
			if ch != nil {
				ch <- f.expanded()
			}
		}
	}
	err := sc.Err()
	if err == nil {
		err = io.EOF
	}
	p.mu.Lock()
	p.err = err
	for id, ch := range p.calls {
		close(ch)
		delete(p.calls, id)
	}
	p.mu.Unlock()
	close(p.done)
	wg.Wait()
	return err
}

// Done is closed when Serve has returned.
func (p *Peer) Done() <-chan struct{} { return p.done }

func (p *Peer) answer(ctx context.Context, f Frame) {
	out := Frame{ID: f.ID}
	if p.handle == nil {
		out.Error = Errorf(ErrUnknownMethod, "unknown method %s", f.Method)
	} else if res, err := p.handle(ctx, f.Method, f.Params); err != nil {
		var e *Error
		if errors.As(err, &e) {
			out.Error = e
		} else {
			out.Error = &Error{Code: ErrInternal, Message: err.Error()}
		}
	} else {
		if res == nil {
			res = struct{}{}
		}
		b, err := json.Marshal(res)
		if err != nil {
			out.Error = &Error{Code: ErrInternal, Message: "answer is not JSON"}
		} else {
			out.Result = b
		}
	}
	if f.ID != "" {
		_ = p.writeCtx(ctx, out)
	}
}

type writeDeadliner interface {
	SetWriteDeadline(time.Time) error
}

func (p *Peer) abortWrite() {
	p.mu.Lock()
	fn := p.onWriteAbort
	p.mu.Unlock()
	if fn != nil {
		fn()
		return
	}
	if dw, ok := p.w.(writeDeadliner); ok {
		_ = dw.SetWriteDeadline(time.Unix(1, 0))
	}
	// yamux v0.1.2 ignores stream-level SetWriteDeadline once sendLoop blocks
	// on the underlying tunnel conn; closing the session unblocks both write
	// and read loops immediately.
	if ys, ok := p.w.(*yamux.Stream); ok {
		if sess := ys.Session(); sess != nil {
			_ = sess.Close()
			return
		}
	}
	if c, ok := p.w.(io.Closer); ok {
		_ = c.Close()
	}
}

func (p *Peer) write(f Frame) error {
	return p.writeCtx(context.Background(), f)
}

func (p *Peer) writeFrame(b []byte, abort func()) error {
	n, err := p.w.Write(b)
	if err == nil && n != len(b) {
		err = io.ErrShortWrite
	}
	if err != nil {
		// Yamux can report zero bytes after queueing a frame. Only the
		// stream-state checks and send-window deadline prove it never queued.
		if _, ok := p.w.(*yamux.Stream); ok && n == 0 &&
			(errors.Is(err, yamux.ErrStreamClosed) || errors.Is(err, yamux.ErrConnectionReset) || errors.Is(err, yamux.ErrTimeout)) {
			return err
		}
		abort()
	}
	return err
}

func (p *Peer) writeCtx(ctx context.Context, f Frame) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	select {
	case p.wsem <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		<-p.wsem
		return err
	}
	if ctx.Done() == nil {
		defer func() { <-p.wsem }()
		err := p.writeFrame(b, p.abortWrite)
		if errors.Is(err, yamux.ErrTimeout) {
			return context.DeadlineExceeded
		}
		return err
	}

	dw, _ := p.w.(writeDeadliner)
	if dw != nil {
		if dl, hasDL := ctx.Deadline(); hasDL {
			_ = dw.SetWriteDeadline(dl)
		}
	}
	abort := sync.OnceFunc(p.abortWrite)
	resCh := make(chan error, 1)
	go func() {
		defer func() { <-p.wsem }()
		err := p.writeFrame(b, abort)
		if dw != nil {
			_ = dw.SetWriteDeadline(time.Time{})
		}
		resCh <- err
	}()
	select {
	case err := <-resCh:
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, yamux.ErrTimeout) {
				return context.DeadlineExceeded
			}
			return err
		}
		return nil
	case <-ctx.Done():
		// The transport is still blocked in Write when ctx expired/cancelled:
		// framing and delivery state are indeterminate, so abort/close the
		// stream/session immediately to unblock the writer and return now.
		abort()
		return ctx.Err()
	}
}

// Call asks the other side and waits for its answer, decoded into out (which
// may be nil). It gives up when ctx ends.
func (p *Peer) Call(ctx context.Context, method string, params, out any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Errorf(ErrTimeout, "%s: %v", method, err)
	}
	raw, err := json.Marshal(orEmpty(params))
	if err != nil {
		return err
	}
	p.mu.Lock()
	if p.err != nil {
		p.mu.Unlock()
		return Errorf(ErrClosed, "connection closed")
	}
	p.next++
	id := p.prefix + strconv.Itoa(p.next)
	ch := make(chan Frame, 1)
	p.calls[id] = ch
	p.mu.Unlock()
	if err := p.writeCtx(ctx, Frame{ID: id, Method: method, Params: raw}); err != nil {
		p.forget(id)
		if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return Errorf(ErrTimeout, "%s: %v", method, err)
		}
		return Errorf(ErrClosed, "write: %v", err)
	}
	select {
	case f, ok := <-ch:
		if !ok {
			return Errorf(ErrClosed, "connection closed")
		}
		if f.Error != nil {
			return f.Error
		}
		if out != nil && len(f.Result) > 0 {
			return json.Unmarshal(f.Result, out)
		}
		return nil
	case <-ctx.Done():
		p.forget(id)
		return Errorf(ErrTimeout, "%s: %v", method, ctx.Err())
	}
}

func (p *Peer) forget(id string) {
	p.mu.Lock()
	delete(p.calls, id)
	p.mu.Unlock()
}

// Notify sends an event.
func (p *Peer) Notify(event string, params any) error {
	raw, err := json.Marshal(orEmpty(params))
	if err != nil {
		return err
	}
	return p.write(Frame{Event: event, Params: raw})
}

// Send writes a frame as it is: for relays that pass frames through.
func (p *Peer) Send(f Frame) error { return p.write(f) }

func orEmpty(v any) any {
	if v == nil {
		return struct{}{}
	}
	return v
}
