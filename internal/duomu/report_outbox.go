package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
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
	// targetCurrent re-reads the live pairing. Rows are claimed for the fixed
	// base/scope this sender was built with; a different live pairing freezes
	// those rows instead of delivering them to another hub.
	targetCurrent func() (base, token string, err error)
}

func newReportOutboxSender(store *reportOutboxStore, base, token string) (*reportOutboxSender, error) {
	owner, err := uuid.NewRandom()
	if err != nil {
		return nil, fmt.Errorf("create report outbox lease owner: %w", err)
	}
	sender := &reportOutboxSender{store: store, base: strings.TrimRight(base, "/"), token: token,
		scope: reportOutboxScopeForToken(token), owner: owner.String(), now: time.Now, jitter: rand.Float64,
		targetCurrent: cliTarget}
	sender.send = func(payload []byte) ([]byte, error) {
		return cliDoTo(sender.base, sender.token, http.MethodPost, "/api/super/report/v2",
			bytes.NewReader(payload), int64(len(payload)), "application/json", 30*time.Second, sender.pairingCurrent)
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
	instanceID, _ := ack["instance_id"].(string)
	reportID, _ := ack["report_id"].(string)
	triggerID, _ := ack["trigger_id"].(string)
	entryID, _ := ack["entry_id"].(string)
	// A present request_id must be a string matching this report; a non-string
	// value is a malformed acknowledgement rather than an absent optional field.
	requestMismatch := false
	if raw, present := ack["request_id"]; present {
		requestID, ok := raw.(string)
		requestMismatch = !ok || (requestID != "" && requestID != item.ReportID)
	}
	if ok, _ := ack["ok"].(bool); !ok || instanceID != item.InstanceID || reportID != item.ReportID ||
		requestMismatch || triggerID == "" || entryID == "" {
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
	// The retry is a second physical request. Only spend it while this sender
	// still owns the pairing: a switch during the first attempt must not push
	// the payload to the wire a second time under the old generation.
	if errors.As(err, &transport) && s.pairingCurrent() {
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
		// Guard before every claim: a sender only works rows its pairing owns.
		if !s.pairingCurrent() {
			return nil
		}
		item, err := s.store.claim(s.scope, s.base, instance, s.owner, s.now(), force)
		if err != nil {
			return err
		}
		if item.Seq == 0 {
			return nil
		}
		// Guard again before the send. A pairing switch between claim and send
		// freezes the lease back to pending instead of letting an old token turn
		// the row into a failure it never earned.
		if !s.pairingCurrent() {
			if err := s.store.requeueLease(item, s.now()); err != nil {
				return err
			}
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
		// The pairing may have changed while the request was in flight. An old
		// generation that could not prove commit must not turn the row into a
		// failure: freeze the lease back to pending so it stays reviewable under
		// the pairing the payload was actually addressed to.
		if !s.pairingCurrent() {
			if err := s.store.requeueLease(item, s.now()); err != nil {
				return err
			}
			return nil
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

func (s *reportOutboxSender) pairingCurrent() bool {
	base, token, err := s.targetCurrent()
	if err != nil {
		return false
	}
	// Normalize the same way newReportOutboxSender does so a trailing slash in
	// the configured address cannot make the comparison always fail.
	return strings.TrimRight(base, "/") == s.base && token == s.token
}

func (s *reportOutboxSender) drain(ctx context.Context, force bool) (map[reportOutboxKey]reportAck, error) {
	accepted := map[reportOutboxKey]reportAck{}
	if err := drainReportOutboxContext(ctx); err != nil {
		return accepted, err
	}
	if err := s.store.expire(s.now()); err != nil {
		return accepted, err
	}
	// The queue rows belong to the pairing captured when this sender was built.
	// A hub switch has no stable identity we can trust, so keep the old rows
	// pending for review instead of posting their payloads to another hub.
	if !s.pairingCurrent() {
		log.Printf("report outbox: pairing changed; keeping queued reports for %s pending", s.base)
		return accepted, nil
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

func (s *reportOutboxSender) drainSingleInstance(ctx context.Context, instance string, force bool) (map[reportOutboxKey]reportAck, error) {
	accepted := map[reportOutboxKey]reportAck{}
	if err := drainReportOutboxContext(ctx); err != nil {
		return accepted, err
	}
	if err := s.store.expireInstance(s.now(), s.scope, s.base, instance); err != nil {
		return accepted, err
	}
	if !s.pairingCurrent() {
		return accepted, nil
	}
	var mu sync.Mutex
	err := s.drainInstance(ctx, instance, force, accepted, &mu)
	return accepted, err
}

type reportOutboxService struct {
	dir    string
	store  *reportOutboxStore
	target func() (base, token string, err error)
	wake   chan struct{}
	done   chan struct{}
}

func newReportOutboxService() (*reportOutboxService, error) {
	return newReportOutboxServiceIn(collieDir())
}

func newReportOutboxServiceIn(dir string) (*reportOutboxService, error) {
	store, err := openReportOutboxStore(dir)
	if err != nil {
		return nil, err
	}
	return &reportOutboxService{dir: dir, store: store, target: cliTarget, wake: make(chan struct{}, 1), done: make(chan struct{})}, nil
}

func (s *reportOutboxService) kick() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *reportOutboxService) scan(ctx context.Context, force bool) {
	// Re-read the pairing on every scan so a hub switch takes effect without a
	// process restart; each sender only claims rows for the pairing it sees now.
	base, token, err := s.target()
	if err != nil {
		log.Printf("report outbox: %v", err)
		return
	}
	sender, err := newReportOutboxSender(s.store, base, token)
	if err != nil {
		log.Printf("report outbox: %v", err)
		return
	}
	sender.targetCurrent = s.target
	if _, err := sender.drain(ctx, force); err != nil && ctx.Err() == nil {
		log.Printf("report outbox: %v", err)
	}
	// Also claim worker-bound rows queued under reportOutboxBoundScope in both
	// the main store (non-isolated workers) and per-instance isolated worker
	// homes using the trusted local Hub/Node credential.
	if sender.scope != reportOutboxBoundScope {
		boundSender, berr := newReportOutboxSender(s.store, base, token)
		if berr == nil {
			boundSender.scope = reportOutboxBoundScope
			boundSender.targetCurrent = s.target
			if _, err := boundSender.drain(ctx, force); err != nil && ctx.Err() == nil {
				log.Printf("report outbox (bound): %v", err)
			}
		}
	}
	s.scanIsolatedWorkerOutboxes(ctx, base, token, force)
}

func (s *reportOutboxService) scanIsolatedWorkerOutboxes(ctx context.Context, base, token string, force bool) {
	if s.dir == "" {
		return
	}
	homesDir := filepath.Join(s.dir, "worker-homes")
	entries, err := os.ReadDir(homesDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return
		}
		if !entry.IsDir() || !validInstanceID(entry.Name()) {
			continue
		}
		instanceID := entry.Name()
		workerDir := filepath.Join(homesDir, instanceID)
		dbPath := filepath.Join(workerDir, "report-outbox.db")
		if _, err := os.Stat(dbPath); err != nil {
			continue
		}
		wStore, err := openReportOutboxStore(workerDir)
		if err != nil {
			log.Printf("report outbox (%s): %v", instanceID, err)
			continue
		}
		wSender, err := newReportOutboxSender(wStore, base, token)
		if err == nil {
			wSender.scope = reportOutboxBoundScope
			wSender.targetCurrent = s.target
			if _, derr := wSender.drainSingleInstance(ctx, instanceID, force); derr != nil && ctx.Err() == nil {
				log.Printf("report outbox (%s): %v", instanceID, derr)
			}
		}
		// A CLI may already be writing through its own connection, even if
		// this scan found no rows. Leave the database and its sidecars to SQLite.
		if err := wStore.close(); err != nil {
			log.Printf("report outbox (%s) close: %v", instanceID, err)
		}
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
