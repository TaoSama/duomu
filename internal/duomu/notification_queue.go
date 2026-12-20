package duomu

import (
	"context"
	"log"
	"sync"
	"time"
)

const (
	notificationQueueBatches = 6
	notificationBatchMaxAge  = 3 * time.Minute
	notificationRetryDelay   = 5 * time.Second
	notificationMaxDelay     = time.Minute
)

type notificationJob struct {
	at      time.Time
	timeout time.Duration
	send    func(context.Context) error
}

type notificationLane struct {
	pending []notificationJob
	running bool
	delay   time.Duration
	next    time.Time
}

// Every destination has one drain worker. A queued batch expires and an
// ambiguous send is never retried. Failures pace subsequent batches.
type notificationQueue struct {
	collectMu sync.Mutex // preserve batch order across paced and forced flushes
	mu        sync.Mutex
	ctx       context.Context
	cancel    context.CancelFunc
	closed    bool
	lanes     map[string]*notificationLane
	wg        sync.WaitGroup
}

func (q *notificationQueue) enqueue(channel string, timeout time.Duration, send func(context.Context) error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	if q.ctx == nil {
		q.ctx, q.cancel = context.WithCancel(context.Background())
		q.lanes = make(map[string]*notificationLane)
	}
	lane := q.lanes[channel]
	if lane == nil {
		lane = &notificationLane{}
		q.lanes[channel] = lane
	}
	if len(lane.pending) == notificationQueueBatches {
		copy(lane.pending, lane.pending[1:])
		lane.pending = lane.pending[:len(lane.pending)-1]
		log.Printf("notify %s: queue full, skipping oldest batch", channel)
	}
	lane.pending = append(lane.pending, notificationJob{time.Now(), timeout, send})
	if !lane.running {
		lane.running = true
		q.wg.Go(func() { q.drain(q.ctx, channel, lane) })
	}
}

func (q *notificationQueue) drain(ctx context.Context, channel string, lane *notificationLane) {
	for {
		q.mu.Lock()
		if ctx.Err() != nil || len(lane.pending) == 0 {
			lane.running = false
			q.mu.Unlock()
			return
		}
		if wait := time.Until(lane.next); wait > 0 {
			q.mu.Unlock()
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			continue
		}
		job := lane.pending[0]
		lane.pending[0] = notificationJob{}
		lane.pending = lane.pending[1:]
		q.mu.Unlock()
		if time.Since(job.at) > notificationBatchMaxAge {
			log.Printf("notify %s: skipping expired batch", channel)
			continue
		}
		sendCtx, cancel := context.WithTimeout(ctx, job.timeout)
		err := job.send(sendCtx)
		cancel()
		if err != nil && ctx.Err() == nil {
			log.Printf("notify %s: %v", channel, err)
			lane.delay = min(max(notificationRetryDelay, 2*lane.delay), notificationMaxDelay)
			lane.next = time.Now().Add(lane.delay)
		} else {
			lane.delay, lane.next = 0, time.Time{}
		}
	}
}

func (q *notificationQueue) stop() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	if q.cancel != nil {
		q.cancel()
	}
	for _, lane := range q.lanes {
		lane.pending = nil
	}
}
