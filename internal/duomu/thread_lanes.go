package duomu

import "sync"

// threadLanes lets one run at a time into each thread, and keeps a lane only
// while someone is in it or waits for it.
type threadLanes struct {
	mu    sync.Mutex
	lanes map[string]*threadLane
}

type threadLane struct {
	sync.Mutex
	users int  // the one inside and those waiting, under threadLanes.mu
	again bool // someone gave up on it in use, under threadLanes.mu
}

// enter waits for its turn, or without wait gives up on a lane in use. The one
// inside may already have passed what the other came for, so its leave then
// returns true and keeps it in: it must look once more before it calls leave again.
func (l *threadLanes) enter(thread string, wait bool) (leave func() (again bool), entered bool) {
	l.mu.Lock()
	lane := l.lanes[thread]
	if lane != nil && !wait {
		lane.again = true
		l.mu.Unlock()
		return nil, false
	}
	if lane == nil {
		lane = &threadLane{}
		ensureMap(&l.lanes)
		l.lanes[thread] = lane
	}
	lane.users++
	l.mu.Unlock()
	lane.Lock()
	return func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		if lane.again {
			lane.again = false
			return true
		}
		if lane.users--; lane.users == 0 {
			delete(l.lanes, thread)
		}
		lane.Unlock()
		return false
	}, true
}
