package duomu

import (
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestThreadLanesOneAtATimeAndNoneLeft(t *testing.T) {
	var (
		l       threadLanes
		inside  [3]atomic.Int32
		entered atomic.Int32
		wg      sync.WaitGroup
	)
	for i := range 300 {
		wg.Go(func() {
			n := i % len(inside)
			leave, ok := l.enter(fmt.Sprint("thread", n), i%5 != 0)
			if !ok {
				return
			}
			if inside[n].Add(1) != 1 {
				t.Errorf("two runs in thread %d", n)
			}
			time.Sleep(100 * time.Microsecond)
			inside[n].Add(-1)
			entered.Add(1)
			for leave() {
			}
		})
	}
	wg.Wait()
	if len(l.lanes) != 0 || entered.Load() < 240 {
		t.Errorf("%d lanes left, %d entered", len(l.lanes), entered.Load())
	}
}

func TestThreadLanesInUse(t *testing.T) {
	var l threadLanes
	leave, _ := l.enter("a", false)
	if _, ok := l.enter("a", false); ok {
		t.Error("entered a lane in use")
	}
	other, ok := l.enter("b", false)
	if !ok {
		t.Fatal("another thread had to wait")
	}
	if other() {
		t.Error("the other thread was asked to look again")
	}
	if !leave() {
		t.Error("the one inside does not hear of the one that gave up")
	}
	if _, ok := l.enter("a", false); ok {
		t.Error("entered a lane whose user looks again")
	}
	if !leave() || leave() {
		t.Error("each time in use is told once")
	}
	if again, ok := l.enter("a", false); !ok {
		t.Error("the lane is still taken")
	} else {
		again()
	}
}

// Feishu is back while the call it refused is still on its way out of the hub:
// that status is the only one for a minute, so the run looks again itself.
func TestOwnerConfirmHearsTheConnectorIsBack(t *testing.T) {
	d := newDirectConfirm(t)
	d.asks("/ai 发给elsewhere群", sendElsewhere("一"))
	approved := d.approves()
	leave, _ := d.h.ownerConfirmRuns.enter(approved.Thread, true) // the run that was refused
	d.h.run(larkxID).refreshStatus(t.Context())
	waitFor(t, "the status to find the run", func() bool {
		d.h.ownerConfirmRuns.mu.Lock()
		defer d.h.ownerConfirmRuns.mu.Unlock()
		return d.h.ownerConfirmRuns.lanes[approved.Thread].again
	})
	if !leave() {
		t.Fatal("the run ends without hearing of the status")
	}
	leave()
}

// The connector is back just as it turns a call away: the run that is giving up
// on it is the one that sends it.
func TestOwnerConfirmRunSendsWhatWasRefusedJustBefore(t *testing.T) {
	d := newDirectConfirm(t)
	d.asks("/ai 发给elsewhere群", sendElsewhere("一"))
	approved := d.approves()
	d.beforeRun = func() {
		d.refuses = extproto.Errorf(errNotConnected, "飞书没有连上")
		d.beforeRun = func() { d.refuses = nil }
		d.h.resumeOwnerConfirms()
		waitFor(t, "the status to find the run", func() bool {
			d.h.ownerConfirmRuns.mu.Lock()
			defer d.h.ownerConfirmRuns.mu.Unlock()
			return d.h.ownerConfirmRuns.lanes[approved.Thread].again
		})
	}
	d.h.runOwnerConfirms(approved.Thread, approved.ID)
	if got := d.texts(); !slices.Equal(got, []string{"一"}) {
		t.Fatalf("the run ended having sent %q", got)
	}
	d.waitStatus(approved.Ref, "delivered")
}

// However many runs race for an approval, it goes out once and no lane stays.
func TestOwnerConfirmRunsLeaveNoLane(t *testing.T) {
	d := newDirectConfirm(t)
	d.asks("/ai 发给elsewhere群", sendElsewhere("一"))
	approved := d.approves()
	thread, id := approved.Thread, approved.ID
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { d.h.runOwnerConfirms(thread, id) })
		wg.Go(func() { d.h.resumeOwnerConfirms() })
	}
	wg.Wait()
	if got := d.texts(); len(got) != 1 {
		t.Errorf("sent %v", got)
	}
	waitFor(t, "the lanes to go", func() bool {
		d.h.ownerConfirmRuns.mu.Lock()
		defer d.h.ownerConfirmRuns.mu.Unlock()
		return len(d.h.ownerConfirmRuns.lanes) == 0
	})
}
