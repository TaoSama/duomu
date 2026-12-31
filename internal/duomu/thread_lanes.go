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
	users int // the one inside and those waiting, under threadLanes.mu
}

// enter waits for its turn, or without wait gives up on a lane in use. leave
// must be called once after entering.
func (l *threadLanes) enter(thread string, wait bool) (leave func(), entered bool) {
	l.mu.Lock()
	lane := l.lanes[thread]
	if lane != nil && !wait {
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
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if lane.users--; lane.users == 0 {
			delete(l.lanes, thread)
		}
		lane.Unlock()
	}, true
}
