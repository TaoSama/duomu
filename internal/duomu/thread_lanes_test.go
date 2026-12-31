package duomu

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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
			leave()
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
	other()
	leave()
	if again, ok := l.enter("a", false); !ok {
		t.Error("the lane is still taken")
	} else {
		again()
	}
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
