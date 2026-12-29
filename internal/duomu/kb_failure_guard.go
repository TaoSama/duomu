package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sync"
)

const (
	kbFailureGuardKey  = "kb_pipeline_failures"
	kbFailureThreshold = 3
)

// Independent streaks keep healthy ingestion from masking a broken model
// (or vice versa). Only settled attempts count. Skips and cancellations don't.
type kbFailureState struct {
	Ingestion  int    `json:"ingestion"`
	Generation int    `json:"generation"`
	Diagnostic string `json:"diagnostic,omitempty"`
}

type kbFailureGuard struct {
	mu    sync.Mutex
	state kbFailureState
}

func (e *kbEngine) loadFailures() error {
	raw, err := kbKVString(e.db, kbFailureGuardKey)
	if err != nil || raw == "" {
		return err
	}
	return json.Unmarshal([]byte(raw), &e.failures.state)
}

func (e *kbEngine) pauseReason() string {
	g := &e.failures
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.state.reason()
}

func (s kbFailureState) reason() string {
	lane := "入库"
	if s.Generation >= kbFailureThreshold {
		lane = "整理"
	} else if s.Ingestion < kbFailureThreshold {
		return ""
	}
	return fmt.Sprintf("知识库%s连续失败 %d 次，已暂停自动处理（%s）", lane, kbFailureThreshold, decodeKBJobDiagnostic(s.Diagnostic).Code)
}

// Only update the catalog on a failure or a streak reset. Never persist an
// upstream response or event text in the guard, even for a malformed result.
func (e *kbEngine) recordAttempt(generation bool, failure kbJobDiagnostic) {
	g := &e.failures
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.state.reason() != "" {
		return
	}
	next := g.state
	n := &next.Ingestion
	if generation {
		n = &next.Generation
	}
	if failure.Code == "" {
		if *n == 0 {
			return
		}
		*n = 0
	} else {
		*n++
		if *n == kbFailureThreshold {
			next.Diagnostic = kbJobDiagnostic{Code: failure.Code, At: failure.At, HTTPStatus: failure.HTTPStatus}.encode()
		}
	}
	if err := kbPutKV(e.db, kbFailureGuardKey, next); err != nil {
		log.Printf("knowledge-base: save failure guard: %v", err)
		*n = kbFailureThreshold
		next.Diagnostic = kbJobDiagnostic{Code: kbJobErrorStorage, At: e.clock().Unix()}.encode()
	}
	g.state = next
}

// Resume never changes leases, budgets or any pending/failed job.
func (o *kbOwnerRuntime) resumeProcessing(epoch uint64) error {
	o.mu.RLock()
	defer o.mu.RUnlock()
	_, live := o.liveLease()
	if o.engine == nil || o.epoch != epoch || !live || !o.engine.isOn() {
		return errKBOwnerOffline
	}
	g := &o.engine.failures
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.state.reason() == "" {
		return nil
	}
	if err := kbPutKV(o.engine.db, kbFailureGuardKey, kbFailureState{}); err != nil {
		return err
	}
	g.state = kbFailureState{}
	return nil
}

func (p *kbPlacement) resumeProcessing(ctx context.Context) (any, error) {
	if p.verifyHAOwner || p.record.Stage != kbPlacementReady || !p.host.sup.kb.currentSettings().Enabled {
		return nil, errKBAdoptConflict
	}
	var err error
	if p.record.Machine == "" {
		err = p.local.resumeProcessing(p.record.Epoch)
	} else {
		err = p.nodeControl(ctx, p.record.Machine, "resume-processing", p.record.Epoch, nil, nil)
	}
	if err != nil {
		return nil, err
	}
	p.poke()
	return map[string]bool{"ok": true}, nil
}
