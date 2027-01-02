package duomu

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// Conversations read before anyone opens them share one line with those being
// opened, whatever page asks. In memory only.
const (
	preloadAtOnce  = 2
	preloadHeldUp  = 300 * time.Millisecond // an opening this much later than the line's best was held up
	preloadLineAge = 30 * time.Minute       // how long the line's best time, and an opening that did not come in time, are remembered
	// Two reads at a time are often this late by themselves, so one held up says
	// little about the line.
	preloadHeldUpFor = 3 * time.Minute
	preloadPause     = 30 * time.Second // after a failure or a limit, twice as long each time in a row
	preloadPauseMost = 10 * time.Minute
)

type inboxPreloads struct {
	mu    sync.Mutex
	lines map[string]*preloadLine // by extension
}

type preloadLine struct {
	account     string // who is signed in there; another account starts afresh
	now         func() time.Time
	mu          sync.Mutex
	running     []string // conversations under way
	waiting     []preloadWaiter
	singleUntil time.Time
	best        time.Duration
	bestAt      time.Time
	pausedUntil time.Time
	pauses      int
}

type preloadWaiter struct {
	conv string
	turn chan bool
}

func (h *extHost) preloadLine(ext string) *preloadLine {
	h.mu.Lock()
	_, _, _, account := h.inboxChannelHealthLocked(ext, time.Now())
	h.mu.Unlock()
	h.preloads.mu.Lock()
	defer h.preloads.mu.Unlock()
	line := h.preloads.lines[ext]
	// An extension that has just connected does not say yet who is signed in.
	if line == nil || account != "" && line.account != "" && account != line.account {
		ensureMap(&h.preloads.lines)
		line = &preloadLine{now: time.Now}
		h.preloads.lines[ext] = line
	}
	line.account = cmp.Or(account, line.account)
	return line
}

// enter waits for its turn. false: not now, or ctx ended.
func (l *preloadLine) enter(ctx context.Context, conv string) bool {
	l.mu.Lock()
	if l.now().Before(l.pausedUntil) || ctx.Err() != nil {
		l.mu.Unlock()
		return false
	}
	turn := make(chan bool, 1)
	l.waiting = append(l.waiting, preloadWaiter{conv, turn})
	l.grantLocked()
	l.mu.Unlock()
	select {
	case ok := <-turn:
		return ok
	case <-ctx.Done():
	}
	l.mu.Lock()
	l.waiting = slices.DeleteFunc(l.waiting, func(w preloadWaiter) bool { return w.turn == turn })
	l.mu.Unlock()
	select {
	case ok := <-turn: // it came at the same moment
		if ok {
			l.leave(conv)
		}
	default:
	}
	return false
}

func (l *preloadLine) leave(conv string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if i := slices.Index(l.running, conv); i >= 0 {
		l.running = slices.Delete(l.running, i, i+1)
	}
	l.grantLocked()
}

func (l *preloadLine) grantLocked() {
	most := preloadAtOnce
	if l.now().Before(l.singleUntil) {
		most = 1
	}
	for len(l.waiting) > 0 && len(l.running) < most {
		next := l.waiting[0]
		l.waiting = l.waiting[1:]
		l.running = append(l.running, next.conv)
		next.turn <- true
	}
}

// ahead is how many reads an opening of conv comes behind. It joins its own.
func (l *preloadLine) ahead(conv string) (n int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, id := range l.running {
		if id != conv {
			n++
		}
	}
	return n
}

// single: an opening did not come in time, so the line has room for one only.
func (l *preloadLine) single() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.singleLocked(preloadLineAge, "the page gave up waiting for an opening")
}

// singleLocked never shortens an earlier one.
func (l *preloadLine) singleLocked(wait time.Duration, why string) {
	now := l.now()
	if !now.Before(l.singleUntil) {
		log.Printf("inbox read ahead: one at a time for %v: %s", wait, why)
	}
	if until := now.Add(wait); until.After(l.singleUntil) {
		l.singleUntil = until
	}
}

// read notes how a read of the latest window went. ahead is 0 for a preload.
func (l *preloadLine) read(r inboxRecentResult, outcome string, ahead int) {
	if outcome == "browser_left" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if outcome == "deadline" && ahead > 0 {
		l.singleLocked(preloadLineAge, "an opening timed out")
	}
	if outcome != "ok" || r.rateLimited {
		if !now.Before(l.pausedUntil) { // two under way fail together
			l.pausedUntil = now.Add(min(preloadPause<<l.pauses, preloadPauseMost))
			l.pauses = min(l.pauses+1, 8)
		}
		for _, w := range l.waiting {
			w.turn <- false
		}
		l.waiting = nil
		return
	}
	if !now.Before(l.pausedUntil) {
		l.pauses = 0
	}
	if r.extension <= 0 {
		return
	}
	line := r.connector - r.extension
	if l.best == 0 || line < l.best || now.Sub(l.bestAt) > preloadLineAge {
		l.best, l.bestAt = line, now
	} else if late := line - l.best; ahead >= preloadAtOnce && late > preloadHeldUp {
		l.singleLocked(preloadHeldUpFor, fmt.Sprintf("an opening was held up by %d ms", late.Milliseconds()))
	}
}

// preloadTerms is what a read ahead is allowed on. It holds as long as they stay the same.
type preloadTerms struct {
	on           bool
	line         *preloadLine // of the account signed in
	peer         *extproto.Peer
	keepsNothing bool
}

func (s *Server) preloadTerms(c *InboxConv) preloadTerms {
	extHost := s.currentExt()
	terms := preloadTerms{on: c.On, line: extHost.preloadLine(c.Ext)}
	if run := extHost.run(c.Ext); run != nil {
		run.mu.Lock()
		terms.peer = run.peer
		run.mu.Unlock()
		terms.keepsNothing = run.prefetches()
	}
	return terms
}

// inboxReadAhead reads for a page that may go away meanwhile. The extension
// goes on then, so the turn ends with its answer and not with the page's request.
func (s *Server) inboxReadAhead(ctx context.Context, c *InboxConv, msgs []InboxMsg, outs map[string]*OutboxItem, lang string) (inboxRecentResult, bool) {
	// A chat Duomu does not handle is read ahead only where the extension keeps
	// nothing either: the answer goes to the page and stays nowhere.
	terms := s.preloadTerms(c)
	if !terms.on && !terms.keepsNothing || !terms.line.enter(ctx, c.ID) {
		return inboxRecentResult{}, false
	}
	type answer struct {
		conv   InboxConv
		result inboxRecentResult
		read   bool
	}
	done := make(chan answer, 1)
	conv := *c
	go func() {
		defer terms.line.leave(conv.ID)
		// The wait can be long: the chat may be switched off by now, or another
		// program or account be there.
		if now, ok := s.currentExt().store.conv(conv.ID); !ok || s.preloadTerms(&now) != terms {
			done <- answer{}
			return
		}
		result := s.inboxRecentWindow(context.WithoutCancel(ctx), &conv, msgs, outs, "", lang, true)
		done <- answer{conv, result, true}
	}()
	select {
	case got := <-done:
		if got.read {
			*c = got.conv
		}
		return got.result, got.read
	case <-ctx.Done():
		return inboxRecentResult{}, false
	}
}
