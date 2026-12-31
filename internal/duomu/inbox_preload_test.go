package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// preloadHub is a hub with eight Feishu chats whose reads wait until let through.
type preloadHub struct {
	s       *Server
	h       *extHost
	convs   []string
	through chan struct{} // one read of a chat goes on for each

	mu          sync.Mutex
	now, most   int
	asked       []string
	ahead       []bool // whether each was told to keep nothing
	limited     bool
	fail        bool
	onlySource  bool            // the two above are about the read in the source locale
	unlimitedOf map[string]bool // chats that need no letting through
}

func newPreloadHub(t *testing.T) *preloadHub {
	sp, h, _ := newExtTestHub(t)
	m := fakeManifest(larkxID, "receive")
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capInboxRecent)
	p := &preloadHub{s: sp.s, h: h, through: make(chan struct{}), unlimitedOf: map[string]bool{}}
	hubConn, extConn := net.Pipe()
	t.Cleanup(func() { hubConn.Close(); extConn.Close() })
	at := time.Now().Truncate(time.Second)
	peer := extproto.NewPeer(hubConn, hubConn, "h", nil, nil)
	remote := extproto.NewPeer(extConn, extConn, "p", func(ctx context.Context, _ string, raw json.RawMessage) (any, error) {
		var req extproto.InboxRecentRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		p.mu.Lock()
		p.asked, p.ahead = append(p.asked, req.ChatID), append(p.ahead, req.Prefetch)
		p.now++
		p.most = max(p.most, p.now)
		free, limited, fail := p.unlimitedOf[req.ChatID], p.limited, p.fail
		edited := p.onlySource // makes an opening read the source locale too, for a stored message
		if p.onlySource && req.Lang != "" {
			limited, fail = false, false
		}
		p.mu.Unlock()
		if !free {
			select {
			case <-p.through:
			case <-ctx.Done():
			}
		}
		p.mu.Lock()
		p.now--
		p.mu.Unlock()
		if fail {
			return nil, errors.New("offline")
		}
		return extproto.InboxRecentResult{ProcessingMS: 0.001, RateLimited: limited,
			Messages: []extproto.Message{{ID: "8", ChatID: req.ChatID, At: at.Format(time.RFC3339), Text: "示例", Updated: edited}}}, nil
	}, nil)
	go peer.Serve(t.Context())
	go remote.Serve(t.Context())
	h.mu.Lock()
	h.cat[larkxID] = m
	h.runs[larkxID] = &extRun{h: h, man: m, peer: peer, proc: extProcState{State: extRunning, Capabilities: []string{capInboxPrefetch}}}
	h.mu.Unlock()
	for i := range 8 {
		c, _, err := h.fileIncoming(m, incomingMsg{Chat: strconv.Itoa(100 + i), ID: "8", Text: "示例", At: at, Live: true})
		if err != nil {
			t.Fatal(err)
		}
		p.convs = append(p.convs, c.ID)
	}
	return p
}

func (p *preloadHub) get(ctx context.Context, conv, extra string) int {
	rec := httptest.NewRecorder()
	p.s.inboxConv(rec, httptest.NewRequest(http.MethodGet, "/api/inbox/conv?lang=zh&id="+url.QueryEscape(conv)+extra, nil).WithContext(ctx))
	return rec.Code
}

func (p *preloadHub) reads() (n, most int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.asked), p.most
}

func (p *preloadHub) set(fn func()) { p.mu.Lock(); defer p.mu.Unlock(); fn() }

func (p *preloadHub) signIn(account string) {
	p.h.mu.Lock()
	p.h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true}
	p.h.mu.Unlock()
	run := p.h.run(larkxID)
	run.mu.Lock()
	run.status, run.statusAt = extproto.Status{State: "ok", AccountID: account}, time.Now()
	run.mu.Unlock()
}

func (p *preloadHub) begun(t *testing.T, want int) {
	t.Helper()
	waitFor(t, strconv.Itoa(want)+" reads", func() bool { n, _ := p.reads(); return n >= want })
}

func TestInboxPreloadsOfAllPagesShareTwoTurns(t *testing.T) {
	p := newPreloadHub(t)
	codes := make(chan int, len(p.convs))
	for _, conv := range p.convs { // eight pages, each with another chat
		go func() { codes <- p.get(t.Context(), conv, "&prefetch=1") }()
	}
	p.begun(t, 2)
	// Opening one of them, or any chat, does not wait for a turn.
	p.set(func() { p.unlimitedOf["107"] = true })
	if code := p.get(t.Context(), p.convs[7], ""); code != http.StatusOK {
		t.Fatalf("open: %d", code)
	}
	if n, _ := p.reads(); n != 3 {
		t.Fatalf("%d reads, want the opening and two ahead", n)
	}
	p.set(func() { p.most = 0 })
	go func() {
		for range p.convs {
			select {
			case p.through <- struct{}{}:
			case <-t.Context().Done():
			}
		}
	}()
	for range p.convs {
		if code := <-codes; code != http.StatusOK {
			t.Fatalf("read ahead: %d", code)
		}
	}
	if _, most := p.reads(); most > 2 {
		t.Fatalf("%d reads ahead at a time", most)
	}
}

func TestInboxPreloadChecksAgainAfterItsWait(t *testing.T) {
	for _, on := range []bool{true, false} {
		for name, change := range map[string]func(p *preloadHub, conv string){
			"handling switched": func(p *preloadHub, conv string) {
				p.h.store.update(conv, func(c *InboxConv) { c.On = !on })
			},
			"ability gone": func(p *preloadHub, _ string) {
				run := p.h.run(larkxID)
				run.mu.Lock()
				run.proc.Capabilities = nil
				run.mu.Unlock()
			},
			"another connection": func(p *preloadHub, _ string) {
				run := p.h.run(larkxID)
				run.mu.Lock()
				run.peer = extproto.NewPeer(strings.NewReader(""), io.Discard, "h", nil, nil)
				run.mu.Unlock()
			},
			"another account": func(p *preloadHub, _ string) { p.signIn("b") },
		} {
			t.Run(name+", on="+strconv.FormatBool(on), func(t *testing.T) {
				p := newPreloadHub(t)
				p.signIn("a")
				for _, conv := range p.convs {
					p.h.store.update(conv, func(c *InboxConv) { c.On = on })
				}
				for i, conv := range p.convs[:2] {
					go p.get(t.Context(), conv, "&prefetch=1")
					p.begun(t, i+1)
				}
				line := p.h.preloadLine(larkxID)
				code := make(chan int, 1)
				go func() { code <- p.get(t.Context(), p.convs[2], "&prefetch=1") }()
				waitFor(t, "the third waits", func() bool { line.mu.Lock(); defer line.mu.Unlock(); return len(line.waiting) == 1 })
				change(p, p.convs[2])
				p.through <- struct{}{}
				select {
				case got := <-code:
					if got != http.StatusNoContent {
						t.Errorf("answered %d", got)
					}
				case <-time.After(3 * time.Second):
					t.Error("no answer: it was asked for")
				}
				p.mu.Lock()
				if slices.Contains(p.asked, "102") {
					t.Error("the extension was asked for it")
				}
				if slices.Contains(p.ahead, false) {
					t.Errorf("reads told not to write: %v, want all", p.ahead)
				}
				p.mu.Unlock()
				waitFor(t, "its turn is given back", func() bool { line.mu.Lock(); defer line.mu.Unlock(); return len(line.running) == 1 })
				p.through <- struct{}{}
			})
		}
	}
}

// Switched off while its read is under way: the hub does not store what came.
func TestInboxPreloadSwitchedOffUnderWayStoresNothing(t *testing.T) {
	p := newPreloadHub(t)
	p.set(func() { p.onlySource = true }) // its message comes back edited
	id := p.convs[0]
	p.h.store.update(id, func(c *InboxConv) { c.On = true })
	p.h.store.addMsg(InboxMsg{ID: "8", Conv: id, At: time.Now(), Text: "原来的消息"})
	before := p.h.store.msgs(id, time.Time{})
	code := make(chan int, 1)
	go func() { code <- p.get(t.Context(), id, "&prefetch=1") }()
	p.begun(t, 1)
	p.h.store.update(id, func(c *InboxConv) { c.On = false })
	conv, _ := p.h.store.conv(id)
	p.through <- struct{}{}
	if got := <-code; got != http.StatusNoContent {
		t.Fatalf("answered %d", got)
	}
	after, _ := p.h.store.conv(id)
	if !reflect.DeepEqual(conv, after) || !reflect.DeepEqual(before, p.h.store.msgs(id, time.Time{})) {
		t.Fatal("what was read is stored")
	}
}

func TestInboxPreloadGivenUpKeepsItsTurnUntilItEnds(t *testing.T) {
	p := newPreloadHub(t)
	ctx, leave := context.WithCancel(t.Context())
	var pages sync.WaitGroup
	for _, conv := range p.convs[:2] {
		pages.Go(func() { p.get(ctx, conv, "&prefetch=1") })
	}
	p.begun(t, 2)
	leave()
	pages.Wait() // the page is not kept waiting
	third := make(chan int, 1)
	go func() { third <- p.get(t.Context(), p.convs[2], "&prefetch=1") }()
	time.Sleep(100 * time.Millisecond)
	if n, _ := p.reads(); n != 2 {
		t.Fatalf("%d reads while two are still under way over there", n)
	}
	// One that gives up while it waits leaves no trace.
	waiting, giveUp := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer giveUp()
	if code := p.get(waiting, p.convs[3], "&prefetch=1"); code != http.StatusNoContent {
		t.Fatalf("gave up waiting: %d", code)
	}
	p.through <- struct{}{}
	p.begun(t, 3)
	p.through <- struct{}{}
	p.through <- struct{}{}
	if code := <-third; code != http.StatusOK {
		t.Fatalf("next: %d", code)
	}
	if n, _ := p.reads(); n != 3 {
		t.Fatalf("%d reads, want 3", n)
	}
}

func TestInboxPreloadsStopForEveryPageOnceLimited(t *testing.T) {
	for _, how := range []string{"limited", "failed", "opening limited", "opening failed", "source limited", "source failed"} {
		p := newPreloadHub(t)
		p.set(func() {
			p.limited, p.fail = strings.HasSuffix(how, "limited"), strings.HasSuffix(how, "failed")
			p.onlySource = strings.HasPrefix(how, "source")
			for _, chat := range []string{"100", "101", "102"} {
				p.unlimitedOf[chat] = true
			}
		})
		// The copy an edit is still to change, so an opening reads the source too.
		p.h.store.addMsg(InboxMsg{ID: "8", Conv: p.convs[0], At: time.Now(), Text: "原来的消息"})
		line := p.h.preloadLine(larkxID)
		clock := time.Now()
		line.now = func() time.Time { return clock }
		ahead := "&prefetch=1"
		if strings.Contains(how, " ") {
			ahead = ""
		}
		p.get(t.Context(), p.convs[0], ahead)
		sourceReadsEnd(t, p.h)
		p.set(func() { p.limited, p.fail = false, false })
		before, _ := p.reads()
		for range 3 { // the page is loaded again, or another one opened
			if code := p.get(t.Context(), p.convs[1], "&prefetch=1"); code != http.StatusNoContent {
				t.Fatalf("%s: read ahead again at once: %d", how, code)
			}
		}
		if n, _ := p.reads(); n != before {
			t.Fatalf("%s: Feishu was asked %d times", how, n-before)
		}
		if code := p.get(t.Context(), p.convs[2], ""); code != http.StatusOK {
			t.Fatalf("%s: an opening was stopped too: %d", how, code)
		}
		clock = clock.Add(preloadPause)
		if code := p.get(t.Context(), p.convs[1], "&prefetch=1"); code != http.StatusOK {
			t.Fatalf("%s: still stopped: %d", how, code)
		}
	}
}

func TestInboxPreloadAfterTimeoutsGoesOneAtATime(t *testing.T) {
	// The page gave the opening up, its headers read or not: the next read says so.
	p := newPreloadHub(t)
	p.set(func() { p.unlimitedOf["107"] = true })
	p.get(t.Context(), p.convs[7], "&timed_out=1")
	for _, conv := range p.convs[:2] {
		go p.get(t.Context(), conv, "&prefetch=1")
	}
	p.begun(t, 2) // the opening and one
	time.Sleep(100 * time.Millisecond)
	if n, _ := p.reads(); n != 2 {
		t.Fatalf("%d reads: more than one ahead", n-1)
	}
	p.through <- struct{}{}
	p.begun(t, 3)
	p.through <- struct{}{}

	ok := func(line time.Duration) inboxRecentResult {
		return inboxRecentResult{connector: line + time.Second, extension: time.Second}
	}
	for _, c := range []struct {
		name    string
		best    time.Duration // 0: no read has ended yet
		result  inboxRecentResult
		outcome string
		ahead   int
		want    int
		lasts   time.Duration
	}{
		{"timed out before any read ended", 0, inboxRecentResult{unavailable: true}, "deadline", 2, 1, preloadLineAge},
		{"held up", 300 * time.Millisecond, ok(601 * time.Millisecond), "ok", 2, 1, preloadHeldUpFor},
		{"not by much", 300 * time.Millisecond, ok(600 * time.Millisecond), "ok", 2, 2, 0},
		{"slow with one ahead, which stays", 300 * time.Millisecond, ok(900 * time.Millisecond), "ok", 1, 2, 0},
		{"two reads ahead that are slow themselves", 100 * time.Millisecond, ok(1180 * time.Millisecond), "ok", 0, 2, 0},
	} {
		clock := time.Now()
		line := &preloadLine{now: func() time.Time { return clock }}
		if c.best > 0 {
			line.read(ok(c.best), "ok", 0)
		}
		line.read(c.result, c.outcome, c.ahead)
		clock = clock.Add(preloadPause)
		if got := turns(t, line); got != c.want {
			t.Errorf("%s: %d at a time, want %d", c.name, got, c.want)
		}
		if c.lasts == 0 {
			continue
		}
		clock = clock.Add(c.lasts - preloadPause - time.Second)
		if got := turns(t, line); got != 1 {
			t.Errorf("%s: %d at a time before %v were over", c.name, got, c.lasts)
		}
		clock = clock.Add(time.Second)
		if got := turns(t, line); got != preloadAtOnce {
			t.Errorf("%s: %d at a time after %v", c.name, got, c.lasts)
		}
	}
}

// One held up during the half hour after a timeout leaves that half hour alone,
// and the log says once why the line changed, with nothing of the chat.
func TestInboxPreloadHeldUpDoesNotCutATimeoutShort(t *testing.T) {
	var logged bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(old) })
	clock := time.Now()
	line := &preloadLine{now: func() time.Time { return clock }, account: "a-secret"}
	late := func() {
		line.read(inboxRecentResult{connector: 1100 * time.Millisecond, extension: time.Second}, "ok", 0)
		line.read(inboxRecentResult{connector: 2 * time.Second, extension: time.Second}, "ok", 2)
	}
	line.single()
	late()
	clock = clock.Add(preloadLineAge - time.Second)
	if got := turns(t, line); got != 1 {
		t.Fatalf("%d at a time within half an hour of a timeout", got)
	}
	clock = clock.Add(time.Second)
	if got := turns(t, line); got != preloadAtOnce {
		t.Fatalf("%d at a time after it", got)
	}
	late()
	late()
	want := []string{"one at a time for 30m0s: the page gave up waiting for an opening", "one at a time for 3m0s: an opening was held up by 900 ms"}
	lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
	if len(lines) != len(want) || !strings.HasSuffix(lines[0], want[0]) || !strings.HasSuffix(lines[1], want[1]) || strings.Contains(logged.String(), "a-secret") {
		t.Fatalf("logged %q", lines)
	}
}

// turns counts the reads a line lets through at a time.
func turns(t *testing.T, line *preloadLine) (n int) {
	t.Helper()
	for ; ; n++ {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		ok := line.enter(ctx, "c")
		cancel()
		if !ok {
			break
		}
	}
	for range n {
		line.leave("c")
	}
	return n
}

func TestInboxPreloadPausesGrowAndBelongToTheAccount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		line := &preloadLine{now: time.Now}
		limited := inboxRecentResult{rateLimited: true}
		for _, want := range []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, preloadPauseMost, preloadPauseMost} {
			line.read(limited, "ok", 0)
			line.read(limited, "ok", 0) // two under way are limited together
			if got := line.pausedUntil.Sub(time.Now()); got != want {
				t.Fatalf("stopped for %v, want %v", got, want)
			}
			time.Sleep(want)
		}
		line.read(inboxRecentResult{}, "ok", 0)
		line.read(limited, "ok", 0)
		if got := line.pausedUntil.Sub(time.Now()); got != preloadPause {
			t.Fatalf("after one that worked: %v", got)
		}
	})

	p := newPreloadHub(t)
	p.h.mu.Lock()
	p.h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true}
	p.h.mu.Unlock()
	unknown := p.h.preloadLine(larkxID)
	p.signIn("a")
	if a := p.h.preloadLine(larkxID); a != unknown || a.account != "a" {
		t.Fatal("the account became known and the line started over")
	}
	p.signIn("b")
	if p.h.preloadLine(larkxID) == unknown {
		t.Fatal("another account waits for the one before")
	}
}
