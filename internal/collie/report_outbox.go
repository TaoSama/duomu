package collie

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	reportOutboxScanInterval = 5 * time.Second
	reportOutboxBackoffBase  = time.Second
	reportOutboxBackoffMax   = 5 * time.Minute
)

type reportAck map[string]any

type reportOutboxKey struct {
	instanceID string
	reportID   string
}

func (item reportOutboxItem) key() reportOutboxKey {
	return reportOutboxKey{instanceID: item.InstanceID, reportID: item.ReportID}
}

type reportOutboxSender struct {
	store  *reportOutboxStore
	base   string
	token  string
	scope  string
	owner  string
	now    func() time.Time
	jitter func() float64
	send   func([]byte) ([]byte, error)
}

func newReportOutboxSender(store *reportOutboxStore, base, token string) (*reportOutboxSender, error) {
	owner, err := uuid.NewRandom()
	if err != nil {
		return nil, fmt.Errorf("create report outbox lease owner: %w", err)
	}
	sender := &reportOutboxSender{store: store, base: strings.TrimRight(base, "/"), token: token,
		scope: reportOutboxScope(token), owner: owner.String(), now: time.Now, jitter: rand.Float64}
	sender.send = func(payload []byte) ([]byte, error) {
		return cliDo(http.MethodPost, "/api/super/report/v2", bytes.NewReader(payload), int64(len(payload)), "application/json", 30*time.Second)
	}
	return sender, nil
}

func reportRetryable(err error) bool {
	var transport *cliTransportError
	if errors.As(err, &transport) {
		return true
	}
	var httpErr *cliHTTPError
	if errors.As(err, &httpErr) {
		if httpErr.Status == http.StatusNotFound && httpErr.Code == "" {
			// A hub deployed before V2 has no keyed fallback. Keep the original
			// report until the hub is upgraded rather than sending a V1 duplicate.
			return true
		}
		return httpErr.Status == http.StatusTooManyRequests || httpErr.Status >= 500
	}
	// A malformed or mismatched success response is not proof of commit. Keep
	// the original ID so a later attempt can retrieve the real receipt.
	return true
}

func (s *reportOutboxSender) sendOnce(item reportOutboxItem) (reportAck, error) {
	out, err := s.send(item.Payload)
	if err != nil {
		return nil, err
	}
	var ack reportAck
	if err := json.Unmarshal(out, &ack); err != nil {
		return nil, fmt.Errorf("decode report acknowledgement: %w", err)
	}
	if ok, _ := ack["ok"].(bool); !ok || ack["instance_id"] != item.InstanceID || ack["report_id"] != item.ReportID ||
		(ack["request_id"] != "" && ack["request_id"] != item.ReportID) || ack["trigger_id"] == "" || ack["entry_id"] == "" {
		return nil, fmt.Errorf("report acknowledgement did not match instance and report ID")
	}
	return ack, nil
}

func (s *reportOutboxSender) sendClaimed(item reportOutboxItem) (reportAck, error) {
	ack, err := s.sendOnce(item)
	if err == nil {
		return ack, nil
	}
	var transport *cliTransportError
	if errors.As(err, &transport) {
		return s.sendOnce(item)
	}
	return nil, err
}

func (s *reportOutboxSender) backoff(attempts int) time.Duration {
	shift := min(attempts, 8)
	delay := reportOutboxBackoffBase << shift
	delay = min(delay, reportOutboxBackoffMax)
	return delay/2 + time.Duration(s.jitter()*float64(delay))
}

func (s *reportOutboxSender) drainInstance(ctx context.Context, instance string, force bool, accepted map[reportOutboxKey]reportAck, mu *sync.Mutex) error {
	for {
		if err := drainReportOutboxContext(ctx); err != nil {
			return err
		}
		item, err := s.store.claim(s.scope, s.base, instance, s.owner, s.now(), force)
		if err != nil {
			return err
		}
		if item.Seq == 0 {
			return nil
		}
		ack, sendErr := s.sendClaimed(item)
		if sendErr == nil {
			if err := s.store.complete(item.Seq, item.LeaseOwner); err != nil {
				return err
			}
			mu.Lock()
			accepted[item.key()] = ack
			mu.Unlock()
			continue
		}
		failed := !reportRetryable(sendErr) || s.now().Sub(item.CreatedAt) >= reportRetryWindow
		next := s.now().Add(s.backoff(item.Attempts))
		if err := s.store.release(item, clip(sendErr.Error(), 500), next, failed, s.now()); err != nil {
			return err
		}
		if failed {
			continue // a permanent head failure releases this instance's queue
		}
		return nil // preserve FIFO and respect the new backoff until the next scan
	}
}

func (s *reportOutboxSender) drain(ctx context.Context, force bool) (map[reportOutboxKey]reportAck, error) {
	accepted := map[reportOutboxKey]reportAck{}
	if err := drainReportOutboxContext(ctx); err != nil {
		return accepted, err
	}
	if err := s.store.expire(s.now()); err != nil {
		return accepted, err
	}
	instances, err := s.store.instances(s.scope, s.base)
	if err != nil {
		return accepted, err
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	errs := make(chan error, len(instances))
	for _, instance := range instances {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.drainInstance(ctx, instance, force, accepted, &mu); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	var drainErr error
	for err := range errs {
		drainErr = errors.Join(drainErr, err)
	}
	return accepted, drainErr
}

type reportOutboxService struct {
	sender *reportOutboxSender
	store  *reportOutboxStore
	wake   chan struct{}
	done   chan struct{}
}

func newReportOutboxService() (*reportOutboxService, error) {
	base, token, err := cliTarget()
	if err != nil {
		return nil, err
	}
	store, err := openReportOutboxStore(collieDir())
	if err != nil {
		return nil, err
	}
	sender, err := newReportOutboxSender(store, base, token)
	if err != nil {
		return nil, errors.Join(err, store.close())
	}
	return &reportOutboxService{sender: sender, store: store, wake: make(chan struct{}, 1), done: make(chan struct{})}, nil
}

func (s *reportOutboxService) kick() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *reportOutboxService) scan(ctx context.Context, force bool) {
	if _, err := s.sender.drain(ctx, force); err != nil && ctx.Err() == nil {
		log.Printf("report outbox: %v", err)
	}
}

func (s *reportOutboxService) run(ctx context.Context) {
	defer close(s.done)
	defer func() {
		if err := s.store.close(); err != nil {
			log.Printf("report outbox close: %v", err)
		}
	}()
	s.scan(ctx, true)
	ticker := time.NewTicker(reportOutboxScanInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
			s.scan(ctx, true)
		case <-ticker.C:
			s.scan(ctx, false)
		}
	}
}

func (s *reportOutboxService) wait() { <-s.done }

func runReportOutbox(ctx context.Context) {
	service, err := newReportOutboxService()
	if err != nil {
		log.Printf("report outbox: %v", err)
		return
	}
	service.run(ctx)
}
