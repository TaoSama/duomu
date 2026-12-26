package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
)

const (
	reportOutboxScanInterval      = 5 * time.Second
	reportOutboxBackoffBase       = time.Second
	reportOutboxBackoffMax        = 5 * time.Minute
	reportOutboxEmptyCacheSettle  = 2 * time.Second
	reportOutboxEndedCleanupGrace = 10 * time.Minute
)

type isolatedWorkerLiveness uint8

const (
	isolatedWorkerUnknown isolatedWorkerLiveness = iota
	isolatedWorkerActive
	isolatedWorkerEnded
)

type isolatedOutboxSig struct {
	size        int64
	modTime     time.Time
	reclaimable bool
}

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
	dir                   string
	store                 *reportOutboxStore
	target                func() (base, token string, err error)
	now                   func() time.Time
	workerStatus          func(instanceID string) (isolatedWorkerLiveness, time.Time)
	onIsolatedOpen        func(instanceID string)
	beforeIsolatedReclaim func(instanceID string)
	afterIsolatedRootOpen func(instanceID string)
	mu                    sync.Mutex
	cleanEmpty            map[string]isolatedOutboxSig
	wake                  chan struct{}
	done                  chan struct{}
}

func newReportOutboxService() (*reportOutboxService, error) {
	return newReportOutboxServiceIn(collieDir())
}

func newReportOutboxServiceIn(dir string) (*reportOutboxService, error) {
	if dir != "" {
		if abs, err := filepath.Abs(dir); err == nil {
			dir = abs
		}
	}
	store, err := openReportOutboxStore(dir)
	if err != nil {
		return nil, err
	}
	return &reportOutboxService{
		dir:        dir,
		store:      store,
		target:     cliTarget,
		now:        time.Now,
		cleanEmpty: map[string]isolatedOutboxSig{},
		wake:       make(chan struct{}, 1),
		done:       make(chan struct{}),
	}, nil
}

func (sp *Super) isolatedWorkerLiveness(instanceID string) (isolatedWorkerLiveness, time.Time) {
	if sp == nil || instanceID == "" {
		return isolatedWorkerUnknown, time.Time{}
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	for _, w := range sp.st.Workers {
		if w != nil && w.InstanceID == instanceID {
			if !w.Ended || w.launching || w.stopping || w.launchCleanupPending() || w.BotAgentRetiring {
				return isolatedWorkerActive, time.Time{}
			}
			// Pre-upgrade worker instances (OutboxLockProtocol == false) may
			// still have an older non-locking CLI process; conservatively
			// preserve their outbox files during mixed-version upgrades.
			if !w.OutboxLockProtocol {
				return isolatedWorkerUnknown, time.Time{}
			}
			return isolatedWorkerEnded, w.retentionStart()
		}
	}
	return isolatedWorkerUnknown, time.Time{}
}

func (s *reportOutboxService) currentTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *reportOutboxService) isolatedStatus(instanceID string) (isolatedWorkerLiveness, time.Time) {
	if s.workerStatus != nil {
		return s.workerStatus(instanceID)
	}
	return isolatedWorkerUnknown, time.Time{}
}

// isolatedCleanupEligible reports whether an isolated worker-home is confirmed
// ended and past the post-end grace window. Unknown instances (such as remote
// node scans without hub liveness) are conservatively preserved.
func (s *reportOutboxService) isolatedCleanupEligible(instanceID string, modTime, now time.Time) bool {
	status, endedAt := s.isolatedStatus(instanceID)
	if status != isolatedWorkerEnded || endedAt.IsZero() {
		return false
	}
	lastActivity := modTime
	if endedAt.After(lastActivity) {
		lastActivity = endedAt
	}
	return now.Sub(lastActivity) >= reportOutboxEndedCleanupGrace
}

func workerRootSidecarsAbsent(workerRoot *os.Root) bool {
	_, walErr := workerRoot.Lstat("report-outbox.db-wal")
	_, shmErr := workerRoot.Lstat("report-outbox.db-shm")
	return errors.Is(walErr, os.ErrNotExist) && errors.Is(shmErr, os.ErrNotExist)
}

func (s *reportOutboxService) getCleanEmpty(instanceID string) (isolatedOutboxSig, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sig, ok := s.cleanEmpty[instanceID]
	return sig, ok
}

func (s *reportOutboxService) setCleanEmpty(instanceID string, sig isolatedOutboxSig) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cleanEmpty == nil {
		s.cleanEmpty = map[string]isolatedOutboxSig{}
	}
	s.cleanEmpty[instanceID] = sig
}

func (s *reportOutboxService) deleteCleanEmpty(instanceID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.cleanEmpty, instanceID)
}

func (s *reportOutboxService) pruneCleanEmpty(seen map[string]struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range s.cleanEmpty {
		if _, ok := seen[id]; !ok {
			delete(s.cleanEmpty, id)
		}
	}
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
	homesRoot, err := openIsolatedHomesRoot(s.dir)
	if err != nil {
		return
	}
	defer homesRoot.Close()
	entries, err := fs.ReadDir(homesRoot.FS(), ".")
	if err != nil {
		return
	}
	now := s.currentTime()
	seen := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if ctx.Err() != nil {
			return
		}
		instanceID := entry.Name()
		if !validInstanceID(instanceID) {
			continue
		}
		entryInfo, lstatErr := homesRoot.Lstat(instanceID)
		if lstatErr != nil || !entryInfo.IsDir() {
			continue
		}
		seen[instanceID] = struct{}{}
		workerRoot, openErr := homesRoot.OpenRoot(instanceID)
		if openErr != nil {
			continue
		}
		dbStat, statErr := workerRoot.Lstat("report-outbox.db")
		if statErr != nil {
			workerRoot.Close()
			if errors.Is(statErr, os.ErrNotExist) {
				s.deleteCleanEmpty(instanceID)
				if s.isolatedCleanupEligible(instanceID, entryInfo.ModTime(), now) {
					if s.beforeIsolatedReclaim != nil {
						s.beforeIsolatedReclaim(instanceID)
					}
					s.reclaimIsolatedWorkerOutbox(homesRoot, instanceID, now)
				}
			}
			continue
		}
		if !dbStat.Mode().IsRegular() {
			workerRoot.Close()
			continue
		}
		sidecarsAbsent := workerRootSidecarsAbsent(workerRoot)
		cleanupReady := sidecarsAbsent && s.isolatedCleanupEligible(instanceID, dbStat.ModTime(), now)
		if !force && sidecarsAbsent {
			if cached, ok := s.getCleanEmpty(instanceID); ok && cached.size == dbStat.Size() && cached.modTime.Equal(dbStat.ModTime()) {
				if !cleanupReady || !cached.reclaimable {
					workerRoot.Close()
					continue
				}
			}
		}
		if s.onIsolatedOpen != nil {
			s.onIsolatedOpen(instanceID)
		}
		dbPath := filepath.Join(s.dir, "worker-homes", instanceID, "report-outbox.db")
		reclaimableDB := true
		if !sidecarsAbsent {
			// When -wal/-shm sidecars exist, use the existing-file-only mode=rw
			// path (no DDL, never creates missing files) so SQLite can drain
			// queued rows or checkpoint and unlink orphaned sidecars on close.
			wStore, ready, openErr := openExistingReportOutboxStoreRW(dbPath)
			if openErr != nil {
				workerRoot.Close()
				log.Printf("report outbox (%s): %v", instanceID, openErr)
				continue
			}
			if ready {
				hasRows, rowErr := wStore.hasAnyRows()
				if rowErr != nil {
					_ = wStore.close()
					workerRoot.Close()
					log.Printf("report outbox (%s): %v", instanceID, rowErr)
					continue
				}
				if hasRows {
					wSender, serr := newReportOutboxSender(wStore, base, token)
					if serr == nil {
						wSender.scope = reportOutboxBoundScope
						wSender.targetCurrent = s.target
						if _, derr := wSender.drainSingleInstance(ctx, instanceID, force); derr != nil && ctx.Err() == nil {
							log.Printf("report outbox (%s): %v", instanceID, derr)
						}
					}
					if err := wStore.close(); err != nil {
						log.Printf("report outbox (%s) close: %v", instanceID, err)
					}
					workerRoot.Close()
					s.deleteCleanEmpty(instanceID)
					continue
				}
				if uv, uerr := wStore.userVersion(); uerr != nil || uv < reportOutboxLockProtocolVersion {
					reclaimableDB = false
				}
				if err := wStore.close(); err != nil {
					workerRoot.Close()
					log.Printf("report outbox (%s) close: %v", instanceID, err)
					continue
				}
			}
		} else {
			probeState, userVersion, probeErr := probeReportOutboxDB(dbPath, true)
			if probeErr != nil {
				workerRoot.Close()
				log.Printf("report outbox (%s): %v", instanceID, probeErr)
				continue
			}
			switch probeState {
			case reportOutboxProbeMissing:
				workerRoot.Close()
				s.deleteCleanEmpty(instanceID)
				continue
			case reportOutboxProbeHasRows:
				wStore, ready, openErr := openExistingReportOutboxStoreRW(dbPath)
				if openErr != nil {
					workerRoot.Close()
					log.Printf("report outbox (%s): %v", instanceID, openErr)
					continue
				}
				if !ready {
					workerRoot.Close()
					continue
				}
				wSender, serr := newReportOutboxSender(wStore, base, token)
				if serr == nil {
					wSender.scope = reportOutboxBoundScope
					wSender.targetCurrent = s.target
					if _, derr := wSender.drainSingleInstance(ctx, instanceID, force); derr != nil && ctx.Err() == nil {
						log.Printf("report outbox (%s): %v", instanceID, derr)
					}
				}
				if err := wStore.close(); err != nil {
					workerRoot.Close()
					log.Printf("report outbox (%s) close: %v", instanceID, err)
					continue
				}
				// Never reclaim in the same scan that just drained rows; let the
				// freshly-emptied DB settle and wait for a later scan past grace.
				workerRoot.Close()
				s.deleteCleanEmpty(instanceID)
				continue
			case reportOutboxProbeEmpty:
				reclaimableDB = userVersion >= reportOutboxLockProtocolVersion
			case reportOutboxProbeNoTable:
				reclaimableDB = true
			}
		}
		afterStat, afterErr := workerRoot.Lstat("report-outbox.db")
		sidecarsAfter := workerRootSidecarsAbsent(workerRoot)
		workerRoot.Close()
		if afterErr != nil || !afterStat.Mode().IsRegular() || !sidecarsAfter {
			s.deleteCleanEmpty(instanceID)
			continue
		}
		if reclaimableDB && s.isolatedCleanupEligible(instanceID, afterStat.ModTime(), now) {
			if s.beforeIsolatedReclaim != nil {
				s.beforeIsolatedReclaim(instanceID)
			}
			s.reclaimIsolatedWorkerOutbox(homesRoot, instanceID, now)
			continue
		}
		if now.Sub(afterStat.ModTime()) >= reportOutboxEmptyCacheSettle {
			s.setCleanEmpty(instanceID, isolatedOutboxSig{size: afterStat.Size(), modTime: afterStat.ModTime(), reclaimable: reclaimableDB})
		} else {
			s.deleteCleanEmpty(instanceID)
		}
	}
	s.pruneCleanEmpty(seen)
}

// reclaimIsolatedWorkerOutbox deletes an empty or tableless outbox database and
// its empty worker-home directory while holding the shared cross-process GC
// lock and re-verifying liveness, anchored directory/file identity, sidecars,
// lock-protocol version, and empty state.
func (s *reportOutboxService) reclaimIsolatedWorkerOutbox(homesRoot *os.Root, instanceID string, now time.Time) bool {
	unlock, locked, err := tryLockIsolatedOutboxGC(homesRoot)
	if err != nil {
		log.Printf("report outbox (%s) gc lock: %v", instanceID, err)
		return false
	}
	if !locked {
		return false
	}
	defer func() {
		if uerr := unlock(); uerr != nil {
			log.Printf("report outbox (%s) gc unlock: %v", instanceID, uerr)
		}
	}()

	entryInfo, err := homesRoot.Lstat(instanceID)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.deleteCleanEmpty(instanceID)
		}
		return false
	}
	if !entryInfo.IsDir() {
		return false
	}
	workerRoot, err := homesRoot.OpenRoot(instanceID)
	if err != nil {
		return false
	}
	if s.afterIsolatedRootOpen != nil {
		s.afterIsolatedRootOpen(instanceID)
	}
	workerDirPath := filepath.Join(s.dir, "worker-homes", instanceID)
	dirBefore, dirBeforeErr := os.Lstat(workerDirPath)
	if dirBeforeErr != nil || !os.SameFile(entryInfo, dirBefore) {
		workerRoot.Close()
		s.deleteCleanEmpty(instanceID)
		return false
	}
	dbInfo, dbStatErr := workerRoot.Lstat("report-outbox.db")
	if errors.Is(dbStatErr, os.ErrNotExist) {
		sidecarsAbsent := workerRootSidecarsAbsent(workerRoot)
		dirAfter, dirAfterErr := os.Lstat(workerDirPath)
		workerRoot.Close()
		if !sidecarsAbsent || dirAfterErr != nil || !os.SameFile(entryInfo, dirAfter) ||
			!s.isolatedCleanupEligible(instanceID, entryInfo.ModTime(), now) {
			return false
		}
		if err := homesRoot.Remove(instanceID); err == nil || errors.Is(err, os.ErrNotExist) {
			s.deleteCleanEmpty(instanceID)
			return true
		}
		return false
	}
	if dbStatErr != nil || !dbInfo.Mode().IsRegular() {
		workerRoot.Close()
		return false
	}
	anchoredFile, openErr := workerRoot.OpenFile("report-outbox.db", os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if openErr != nil {
		workerRoot.Close()
		return false
	}
	anchoredInfo, anchoredStatErr := anchoredFile.Stat()
	if anchoredStatErr != nil || !anchoredInfo.Mode().IsRegular() || !os.SameFile(dbInfo, anchoredInfo) {
		_ = anchoredFile.Close()
		workerRoot.Close()
		return false
	}
	if !s.isolatedCleanupEligible(instanceID, anchoredInfo.ModTime(), now) || !workerRootSidecarsAbsent(workerRoot) {
		_ = anchoredFile.Close()
		workerRoot.Close()
		s.deleteCleanEmpty(instanceID)
		return false
	}
	dbPath := filepath.Join(workerDirPath, "report-outbox.db")
	pathBefore, pathBeforeErr := os.Lstat(dbPath)
	if pathBeforeErr != nil || !pathBefore.Mode().IsRegular() || !os.SameFile(anchoredInfo, pathBefore) {
		_ = anchoredFile.Close()
		workerRoot.Close()
		s.deleteCleanEmpty(instanceID)
		return false
	}
	probeState, userVersion, probeErr := probeAnchoredReportOutboxDB(anchoredFile, dbPath)
	_ = anchoredFile.Close()
	canReclaim := probeErr == nil && (probeState == reportOutboxProbeNoTable ||
		(probeState == reportOutboxProbeEmpty && userVersion >= reportOutboxLockProtocolVersion))
	if !canReclaim {
		workerRoot.Close()
		s.deleteCleanEmpty(instanceID)
		return false
	}
	dirAfter, dirAfterErr := os.Lstat(workerDirPath)
	pathAfter, pathAfterErr := os.Lstat(dbPath)
	afterInfo, afterErr := workerRoot.Lstat("report-outbox.db")
	if dirAfterErr != nil || !os.SameFile(entryInfo, dirAfter) ||
		pathAfterErr != nil || !pathAfter.Mode().IsRegular() || !os.SameFile(anchoredInfo, pathAfter) ||
		afterErr != nil || !afterInfo.Mode().IsRegular() || !workerRootSidecarsAbsent(workerRoot) ||
		!os.SameFile(anchoredInfo, afterInfo) || afterInfo.Size() != anchoredInfo.Size() || !afterInfo.ModTime().Equal(anchoredInfo.ModTime()) ||
		!s.isolatedCleanupEligible(instanceID, afterInfo.ModTime(), now) {
		workerRoot.Close()
		s.deleteCleanEmpty(instanceID)
		return false
	}
	if err := workerRoot.Remove("report-outbox.db"); err != nil && !errors.Is(err, os.ErrNotExist) {
		workerRoot.Close()
		return false
	}
	workerRoot.Close()
	_ = homesRoot.Remove(instanceID) // best-effort; preserves non-empty directories
	s.deleteCleanEmpty(instanceID)
	return true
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
	runReportOutboxWith(ctx, nil)
}

func runReportOutboxWith(ctx context.Context, workerStatus func(instanceID string) (isolatedWorkerLiveness, time.Time)) {
	service, err := newReportOutboxService()
	if err != nil {
		log.Printf("report outbox: %v", err)
		return
	}
	service.workerStatus = workerStatus
	service.run(ctx)
}
