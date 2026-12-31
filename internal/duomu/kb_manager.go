package duomu

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"strconv"
	"sync"
	"time"
)

// kbEngine runs the knowledge-base experiment behind its default-off switch.
// It is always constructed (so the settings endpoint has somewhere to write)
// but its schema, file tree and worker only exist while enabled.
type kbEngine struct {
	db       *sql.DB
	store    *kbStore
	recovery *kbRecoveryMeter

	models          func() *smallModelHost
	modelAvailable  func(kbSettings) bool
	leaseValid      func() bool
	workbenchDocs   func(context.Context, func(kbEvent) error) error
	resolveDocTitle func(context.Context, string) (string, error)
	onChange        func()

	// mu protects the in-memory settings/rules documents and the status
	// fields. Every read and write of those documents goes through this one
	// lock, so HTTP writers and the worker share a happens-before edge.
	mu          sync.Mutex
	settings    kbSettings
	cancelModel context.CancelFunc
	rules       kbRules
	status      string
	lastErr     string
	rev         uint64

	generationFailures kbGenerationFailures
	channelRetries     map[string]int // job ID -> failures not counted as attempts

	// lifeMu serializes enable/disable/retry transitions. A generation
	// counter identifies each transition so a slow bring-up cannot publish
	// an "on" state after a newer disable, and a draining stop cannot clear
	// a newer generation's cancel.
	lifeMu                sync.Mutex
	reingestMu            sync.Mutex
	reingestAfterItemHook func(index int)
	gen                   uint64

	// Worker lifecycle; cancel is nil while the engine is off.
	cancel context.CancelFunc
	wg     sync.WaitGroup

	ingest *kbIngest
	group  *kbGroupChecker

	// executor is nil until wired to a small-model provider; a nil executor
	// means generation lanes stay pending while deterministic work continues.
	executor kbModelExecutor

	clock func() time.Time
}

func newKBEngine(sp *Super) (*kbEngine, error) {
	e, err := openKBEngine(sp.db, newKBStore(sp.dir), sp.now)
	if err != nil {
		return nil, err
	}
	e.models = func() *smallModelHost { return sp.s.kbModelHost() }
	e.workbenchDocs = sp.readKBWorkbenchDocs
	if sp.s != nil {
		e.resolveDocTitle = sp.s.resolveKBFeishuDocTitle
	}
	e.onChange = func() {
		sp.mu.Lock()
		sp.changed()
		sp.mu.Unlock()
	}
	return e, nil
}

func openKBEngine(db *sql.DB, store *kbStore, clock func() time.Time) (*kbEngine, error) {
	settings, err := loadKBSettings(db)
	if err != nil {
		return nil, err
	}
	rules, err := loadKBRules(db)
	if err != nil {
		return nil, err
	}
	if clock == nil {
		clock = time.Now
	}
	e := &kbEngine{
		db: db, store: store, settings: settings, rules: rules,
		status: kbStatusOff, clock: clock, ingest: &kbIngest{},
		group: newKBGroupChecker(),
	}
	e.ingest.engine = e
	return e, nil
}

// kbOn reports whether the experiment accepts work. The "starting" phase is
// not ready, so callers gate API and ingestion on the explicit on state.
func (sp *Super) kbOn() bool {
	sp.mu.Lock()
	kb := sp.kb
	sp.mu.Unlock()
	return kb != nil && kb.isOn()
}

func (e *kbEngine) snapshot() (status, lastErr string, rev uint64, enabled bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.status, e.lastErr, e.rev, e.settings.Enabled
}

func (e *kbEngine) isOn() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.status == kbStatusOn && e.canRun()
}

func (e *kbEngine) canRun() bool {
	return e.leaseValid == nil || e.leaseValid()
}

func (e *kbEngine) currentSettings() kbSettings {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.settings
}

func (e *kbEngine) currentRules() kbRules {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.rules
}

// kbRouterEnabled gates the {{KB}} section of the generated router manuals.
func (sp *Super) kbRouterEnabled() bool {
	if sp.s != nil && sp.s.kbPlacement != nil {
		return sp.kb != nil && sp.kb.currentSettings().Enabled
	}
	sp.mu.Lock()
	kb := sp.kb
	sp.mu.Unlock()
	return kb != nil && kb.isOn()
}

// kbStateView is the nil-safe snapshot used by the super view and settings.
func (sp *Super) kbStateView() (enabled bool, status, lastErr string, rev uint64) {
	if sp.s != nil && sp.s.kbPlacement != nil {
		view := sp.s.kbPlacement.view.Load()
		return sp.kb.currentSettings().Enabled, view.Status, view.Owner.Error, view.Rev
	}
	sp.mu.Lock()
	kb := sp.kb
	sp.mu.Unlock()
	if kb == nil {
		return false, kbStatusOff, "", 0
	}
	status, lastErr, rev, enabled = kb.snapshot()
	return enabled, status, lastErr, rev
}

// kbViewLocked renders the snapshot fields while sp.mu is already held. The
// engine's own mutex is taken only in the sp.mu -> e.mu order, never reverse.
func (sp *Super) kbViewLocked() (bool, uint64, string) {
	if sp.s != nil && sp.s.kbPlacement != nil {
		view := sp.s.kbPlacement.view.Load()
		status := view.Status
		if view.Owner.Generation.WarningSince != 0 && status == kbStatusOn {
			status = "degraded"
		}
		return sp.kb.currentSettings().Enabled && view.Status == kbStatusOn, view.Rev, status
	}
	kb := sp.kb
	if kb == nil {
		return false, 0, kbStatusOff
	}
	status, _, rev, _ := kb.snapshot()
	return status == kbStatusOn, rev, status
}

func (e *kbEngine) bumpRev() {
	e.rev++
}

func (e *kbEngine) notifyChanged() {
	if e.onChange != nil {
		e.onChange()
	}
}

func (e *kbEngine) hasModel(settings kbSettings) bool {
	if e.modelAvailable != nil {
		return e.modelAvailable(settings)
	}
	return kbModelAvailable(e.modelHost(), settings.ProviderID, settings.Model)
}

func (e *kbEngine) modelHost() *smallModelHost {
	if e.models == nil {
		return nil
	}
	return e.models()
}

func (e *kbEngine) publishArchiveChange() {
	e.mu.Lock()
	e.bumpRev()
	e.mu.Unlock()
	e.notifyChanged()
}

// start performs the lazy, crash-safe bring-up: schema, file tree, then the
// worker. Transitions are serialized and generation-tagged.
func (e *kbEngine) start() {
	e.lifeMu.Lock()
	defer e.lifeMu.Unlock()
	e.startLocked()
}

func (e *kbEngine) applyEnabled() {
	e.lifeMu.Lock()
	defer e.lifeMu.Unlock()
	if e.currentSettings().Enabled {
		e.startLocked()
	} else {
		e.stopLocked()
	}
}

func (e *kbEngine) startLocked() {
	e.mu.Lock()
	if e.status == kbStatusOn || e.status == kbStatusStarting {
		e.mu.Unlock()
		return
	}
	gen := e.gen + 1
	e.gen = gen
	e.status = kbStatusStarting
	e.lastErr = ""
	ctx, cancel := context.WithCancel(context.Background())
	e.cancel = cancel
	e.mu.Unlock()
	e.notifyChanged()

	if err := e.bringUp(ctx); err != nil {
		cancel()
		e.failGeneration(gen, err)
		return
	}

	e.mu.Lock()
	// A newer disable/enable cycle may have superseded this bring-up.
	if e.gen != gen || e.status != kbStatusStarting {
		e.mu.Unlock()
		cancel()
		return
	}
	e.status = kbStatusOn
	e.bumpRev()
	e.wg.Add(1)
	go e.run(ctx, &e.wg)
	e.wg.Add(1)
	go e.runGroupChecks(ctx, &e.wg)
	if resolveFn := e.resolveDocTitle; resolveFn != nil {
		e.wg.Add(1)
		go e.runItemTitleResolver(ctx, &e.wg, resolveFn)
	}
	e.mu.Unlock()

	e.notifyChanged()
}

// bringUp creates the schema and authoritative file tree. Both are inert on a
// closed install and are only reached on an explicit enable.
func (e *kbEngine) bringUp(ctx context.Context) error {
	if err := ensureKBSchema(e.db, e.store); err != nil {
		return err
	}
	// Wire the production model executor unless a test injected a fake. When
	// no small-model provider is configured the executor reports unbound and
	// generation lanes simply stay pending.
	if host := e.modelHost(); e.executor == nil && host != nil {
		e.executor = &kbSmallModelExecutor{host: host, settingsFn: e.currentSettings}
	}
	if err := e.store.ensureRoot("", 0); err != nil {
		return err
	}
	if err := e.pruneStaleOnce(); err != nil {
		log.Printf("knowledge-base: stale node cleanup: %v", err)
	}
	if err := e.migrateB1B2Once(); err != nil {
		log.Printf("knowledge-base: b1b2 migration: %v", err)
	}
	if err := e.backfillB4B5Once(); err != nil {
		log.Printf("knowledge-base: b4b5 backfill: %v", err)
	}
	if err := e.ingest.initTopicRepairBaseline(); err != nil {
		return err
	}
	if err := e.repairAuditV1Once(); err != nil {
		log.Printf("knowledge-base: audit v1 repair: %v", err)
	}
	return nil
}

func (e *kbEngine) failGeneration(gen uint64, err error) {
	log.Printf("knowledge-base: start failed: %v", err)
	e.mu.Lock()
	if e.gen == gen {
		e.status = kbStatusError
		e.lastErr = err.Error()
		e.bumpRev()
		e.cancel = nil
	}
	e.mu.Unlock()
	e.notifyChanged()
}

// stop rejects new work, cancels the worker and waits for in-flight work to
// drain before reporting off, so a settings save only confirms once stopped.
// It holds lifeMu for the whole transition, blocking any concurrent start
// from observing the intermediate "stopping" state.
func (e *kbEngine) stop() {
	e.lifeMu.Lock()
	defer e.lifeMu.Unlock()
	e.stopLocked()
}

func (e *kbEngine) stopLocked() {
	e.mu.Lock()
	if e.status == kbStatusOff {
		e.mu.Unlock()
		return
	}
	gen := e.gen
	e.status = kbStatusStopping
	cancel := e.cancel
	e.mu.Unlock()

	e.notifyChanged() // browsers hide the entry immediately

	if cancel != nil {
		cancel()
	}
	e.wg.Wait()

	e.mu.Lock()
	// A newer generation that started while the worker drained owns the
	// current context; this stop only finalizes its own generation.
	if e.gen == gen {
		e.status = kbStatusOff
		e.cancel = nil
		e.bumpRev()
	}
	e.mu.Unlock()

	e.notifyChanged()
}

// run is the background worker. It drains the deterministic ingestion
// outbox on a short cadence; later stages attach model-driven lanes here
// without changing the lifecycle contract.
func (e *kbEngine) run(ctx context.Context, wg *sync.WaitGroup) {
	defer wg.Done()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	var nextMaintenance time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !e.canRun() {
				continue
			}
			now := e.clock()
			// During controlled recovery, only drain the approved input. Wait
			// for explicit release before scanning other sources or scheduling
			// unrelated background model work.
			recovering := e.recovery.active() != nil
			if !recovering {
				if !now.Before(nextMaintenance) {
					next, err := e.maintainIfDue(ctx, now)
					if err != nil && ctx.Err() == nil {
						log.Printf("knowledge-base: maintenance: %v", err)
					}
					nextMaintenance = next
				}
				if err := e.ingest.drainWorkbenchDocs(ctx); err != nil && ctx.Err() == nil {
					log.Printf("knowledge-base: workbench doc scan: %v", err)
				}
			}
			if err := e.ingest.drainDue(ctx, 50); err != nil && ctx.Err() == nil {
				log.Printf("knowledge-base: ingest drain: %v", err)
			}
			if e.ingest.generationBound() {
				if err := e.ingest.scheduleGeneration(); err != nil && ctx.Err() == nil {
					log.Printf("knowledge-base: schedule generation: %v", err)
				}
				if !recovering {
					if _, err := e.dedupeProjectsIfDue(ctx, now); err != nil && ctx.Err() == nil {
						log.Printf("knowledge-base: project dedupe: %v", err)
					}
					if _, err := e.tagDueItemsIfDue(ctx, now); err != nil && ctx.Err() == nil {
						log.Printf("knowledge-base: item tagging: %v", err)
					}
				}
			}
			if err := e.ingest.runDueJobs(ctx, 10); err != nil && ctx.Err() == nil {
				log.Printf("knowledge-base: job run: %v", err)
			}
		}
	}
}

// runItemTitleResolver upgrades generic Feishu document titles on its own
// goroutine so slow or offline lark-cli calls never delay ingest or generation.
func (e *kbEngine) runItemTitleResolver(ctx context.Context, wg *sync.WaitGroup, resolveFn func(context.Context, string) (string, error)) {
	defer wg.Done()
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !e.canRun() || e.recovery.active() != nil {
				continue
			}
			batchCtx, cancel := context.WithTimeout(ctx, kbItemsTitleResolveBatchTimeout)
			_, err := e.resolveItemTitlesIfDueWith(batchCtx, e.clock(), resolveFn)
			cancel()
			if err != nil && ctx.Err() == nil {
				log.Printf("knowledge-base: item title resolve: %v", err)
			}
		}
	}
}

// errKBNotInErrorState is returned when a human retries an engine that is
// already running or switched off.
var errKBNotInErrorState = errors.New("知识库不在出错状态，无需重试")

// retry re-enters the on state from an error after a human asks to retry.
func (e *kbEngine) retry() error {
	e.lifeMu.Lock()
	defer e.lifeMu.Unlock()
	e.mu.Lock()
	inError := e.status == kbStatusError
	e.mu.Unlock()
	if !inError {
		return errKBNotInErrorState
	}
	e.startLocked()
	return nil
}

const kbMaintenanceKey = "kb_last_maintenance_at"
const kbMaintenanceInterval = 24 * time.Hour

func (e *kbEngine) maintainIfDue(ctx context.Context, now time.Time) (time.Time, error) {
	retry := now.Add(time.Minute)
	raw, err := kbKVString(e.db, kbMaintenanceKey)
	if err != nil {
		return retry, err
	}
	if raw != "" {
		last, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return retry, err
		}
		next := time.Unix(last, 0).Add(kbMaintenanceInterval)
		if next.After(now) && !time.Unix(last, 0).After(now) {
			return next, nil
		}
	}
	if err := e.runKBMaintenance(ctx); err != nil {
		return retry, err
	}
	if err := e.checkMaintenance(ctx); err != nil {
		return retry, err
	}
	if err := kbPutKV(e.db, kbMaintenanceKey, now.Unix()); err != nil {
		return retry, err
	}
	return now.Add(kbMaintenanceInterval), nil
}
