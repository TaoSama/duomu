package duomu

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

const kbOwnerPath = "/api/internal/kb/owner/"
const kbOwnerLease = 20 * time.Second

var errKBOwnerGeneration = errors.New("知识库运行代次已失效")
var errKBOwnerOffline = errors.New("知识库所在电脑离线")
var errKBOwnerMoving = errors.New("知识库正在迁移")

type kbOwnerConfig struct {
	Epoch                uint64              `json:"epoch"`
	Settings             kbSettings          `json:"settings"`
	Rules                kbRules             `json:"rules"`
	Provider             *SmallModelProvider `json:"provider,omitempty"`
	Key                  string              `json:"key,omitempty"`
	SourceGrant          string              `json:"source_grant,omitempty"`
	ModelOutcomeInstance string              `json:"model_outcome_instance,omitempty"`
	ModelOutcomeAck      uint64              `json:"model_outcome_ack,omitempty"`
}

type kbModelOutcomeEvent struct {
	Seq          uint64 `json:"seq"`
	ProviderID   string `json:"provider_id"`
	ProviderName string `json:"provider_name,omitempty"`
	Model        string `json:"model"`
	Failed       bool   `json:"failed,omitempty"`
	SafeError    string `json:"safe_error,omitempty"`
	RawError     string `json:"raw_error,omitempty"`
}

const kbModelOutcomeMaxQueued = 256

type kbOwnerView struct {
	Status               string                `json:"status"`
	Error                string                `json:"error,omitempty"`
	leaseUntil           time.Time
	Rev                  uint64                `json:"rev"`
	Generation           kbGenerationStatus    `json:"generation"`
	ModelOutcomeInstance string                `json:"model_outcome_instance,omitempty"`
	ModelOutcomes        []kbModelOutcomeEvent `json:"model_outcomes,omitempty"`
}

type kbOwnerRuntime struct {
	root string

	mu          sync.RWMutex
	epoch       uint64
	engine      *kbEngine
	model       *kbOwnerModel
	resource    *http.ServeMux
	leaseMu     sync.Mutex
	timer       *time.Timer
	leaseCtx    context.Context
	leaseCancel context.CancelFunc
	expires     time.Time
	expiry      atomic.Pointer[time.Time]

	// Local hub ownership shares the same runtime, with a synchronous caller.
	workbench func(context.Context, func(kbEvent) error) error
	host      *Server
	sources   *kbRemoteSources
}

type kbOwnerModel struct {
	mu       sync.RWMutex
	provider SmallModelProvider
	key      string
	client   *smallModelHost
	hub      *smallModelHost

	outcomeMu       sync.Mutex
	outcomeInstance string
	outcomeSeq      uint64
	outcomes        []kbModelOutcomeEvent
}

func (m *kbOwnerModel) observeOutcome(out smallModelOutcome) {
	if m == nil {
		return
	}
	if m.hub != nil {
		m.hub.observeCallOutcome(out)
		return
	}
	if out.err != nil && isSmallModelIgnoredError(out.err) {
		return
	}
	m.outcomeMu.Lock()
	defer m.outcomeMu.Unlock()
	if m.outcomeInstance == "" {
		m.outcomeInstance = randomToken()
	}
	m.outcomeSeq++
	ev := kbModelOutcomeEvent{
		Seq:          m.outcomeSeq,
		ProviderID:   out.providerID,
		ProviderName: out.providerName,
		Model:        out.model,
	}
	if out.err != nil {
		ev.Failed = true
		ev.SafeError = summarizeSmallModelErrorForNotice(out.err, out.apiKey, out.proxyURL)
		ev.RawError = sanitizeSmallModelError(out.err, out.apiKey, out.proxyURL, smallModelAlertRawErrMax)
	}
	m.outcomes = append(m.outcomes, ev)
	if len(m.outcomes) > kbModelOutcomeMaxQueued {
		trimmed := make([]kbModelOutcomeEvent, kbModelOutcomeMaxQueued)
		copy(trimmed, m.outcomes[len(m.outcomes)-kbModelOutcomeMaxQueued:])
		m.outcomes = trimmed
	}
}

func (m *kbOwnerModel) ackOutcomes(instance string, seq uint64) {
	if m == nil || instance == "" || seq == 0 {
		return
	}
	m.outcomeMu.Lock()
	defer m.outcomeMu.Unlock()
	if m.outcomeInstance != instance || len(m.outcomes) == 0 {
		return
	}
	keep := 0
	for keep < len(m.outcomes) && m.outcomes[keep].Seq <= seq {
		keep++
	}
	if keep == 0 {
		return
	}
	if keep >= len(m.outcomes) {
		m.outcomes = nil
		return
	}
	rem := make([]kbModelOutcomeEvent, len(m.outcomes)-keep)
	copy(rem, m.outcomes[keep:])
	m.outcomes = rem
}

func (m *kbOwnerModel) snapshotOutcomes() (string, []kbModelOutcomeEvent) {
	if m == nil {
		return "", nil
	}
	m.outcomeMu.Lock()
	defer m.outcomeMu.Unlock()
	if len(m.outcomes) == 0 {
		return m.outcomeInstance, nil
	}
	return m.outcomeInstance, slices.Clone(m.outcomes)
}

func (m *kbOwnerModel) providerWithSecret(id string) (SmallModelProvider, string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.provider, m.key, id != "" && id == m.provider.ID
}

func (m *kbOwnerModel) callProtocol(ctx context.Context, call smallModelCall) (string, error) {
	if call.machine != "" && m.hub != nil {
		return m.hub.callProtocol(ctx, call)
	}
	return m.client.callProtocol(ctx, call)
}

func (o *kbOwnerRuntime) livePath() string  { return filepath.Join(o.root, "live") }
func (o *kbOwnerRuntime) stagePath() string { return filepath.Join(o.root, "stage") }

func (o *kbOwnerRuntime) createStage(ctx context.Context, legacyPath string) error {
	stage := o.stagePath()
	if err := os.MkdirAll(o.root, 0o700); err != nil {
		return err
	}
	if err := os.Mkdir(stage, 0o700); err != nil {
		return err
	}
	return createKBStageDB(ctx, stage, legacyPath)
}

func createKBStageDB(ctx context.Context, stage, legacyPath string) (err error) {
	db, err := openKBRuntimeDB(filepath.Join(stage, kbRuntimeDBFile))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	if legacyPath != "" {
		return importLegacyKBData(ctx, db, legacyPath)
	}
	return nil
}

func (o *kbOwnerRuntime) activate(ctx context.Context, cfg kbOwnerConfig, promote bool) (kbOwnerView, error) {
	if !promote {
		o.mu.RLock()
		if o.engine != nil && o.epoch == cfg.Epoch {
			defer o.mu.RUnlock()
			return o.refreshLocked(ctx, cfg)
		}
		o.mu.RUnlock()
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return kbOwnerView{}, err
	}
	if o.epoch > cfg.Epoch {
		return kbOwnerView{}, errKBOwnerGeneration
	}
	if promote {
		if err := o.promoteStageLocked(cfg.Epoch); err != nil {
			return kbOwnerView{}, err
		}
	}
	if err := o.openLocked(cfg.Epoch); err != nil {
		return kbOwnerView{}, err
	}
	return o.refreshLocked(ctx, cfg)
}

// Regular refreshes share the engine lifecycle lock with resource requests.
// Only opening, freezing and closing the database require it exclusively.
func (o *kbOwnerRuntime) refreshLocked(ctx context.Context, cfg kbOwnerConfig) (kbOwnerView, error) {
	o.leaseMu.Lock()
	defer o.leaseMu.Unlock()
	if err := ctx.Err(); err != nil {
		return kbOwnerView{}, err
	}
	if !cfg.Settings.Enabled {
		cfg.Provider, cfg.Key, cfg.SourceGrant = nil, "", ""
	}
	if err := o.applyConfigLocked(cfg); err != nil {
		return kbOwnerView{}, err
	}
	if cfg.Settings.Enabled {
		if o.sources != nil {
			o.sources.grant.Store(&cfg.SourceGrant)
		}
		o.renewLeaseLocked()
	} else {
		o.invalidateLeaseLocked()
	}
	o.engine.applyEnabled()
	if !cfg.Settings.Enabled {
		o.model.clear()
	}
	o.model.ackOutcomes(cfg.ModelOutcomeInstance, cfg.ModelOutcomeAck)
	return o.viewLocked()
}

func (o *kbOwnerRuntime) openLocked(epoch uint64) error {
	if o.engine != nil {
		if o.epoch != epoch {
			return errKBOwnerGeneration
		}
		return nil
	}
	if err := o.checkGeneration(epoch); err != nil {
		return err
	}
	db, err := openKBRuntimeDB(filepath.Join(o.livePath(), kbRuntimeDBFile))
	if err != nil {
		return err
	}
	if _, err := db.Exec(`UPDATE kb_jobs SET status=?, lease_until=0 WHERE status=?`, kbJobPending, kbJobRunning); err != nil {
		return errors.Join(err, db.Close())
	}
	e, err := openKBEngine(db, newKBStore(o.livePath()), nil)
	if err != nil {
		return errors.Join(err, db.Close())
	}
	model := &kbOwnerModel{client: &smallModelHost{httpClient: &http.Client{}}}
	e.leaseValid = func() bool {
		expiry := o.expiry.Load()
		return expiry != nil && time.Now().Before(*expiry)
	}
	e.executor = &kbSmallModelExecutor{host: model, settingsFn: e.currentSettings}
	e.modelAvailable = func(cfg kbSettings) bool {
		p, _, ok := model.providerWithSecret(cfg.ProviderID)
		return ok && slices.Contains(p.Models, cfg.Model)
	}
	e.workbenchDocs = o.workbench
	if o.sources != nil {
		o.sources.epoch.Store(epoch)
		e.workbenchDocs = o.sources.workbenchDocs
	}
	if o.host != nil {
		model.hub = o.host.kbModelHost()
		e.onChange = o.host.sup.kb.notifyChanged
		e.resolveDocTitle = o.host.resolveKBFeishuDocTitle
	} else if o.sources != nil {
		e.resolveDocTitle = func(ctx context.Context, rawURL string) (string, error) {
			return kbResolveFeishuDocTitle(ctx, "", rawURL)
		}
	}
	api := &Server{kbOwnerEngine: e, kbSourceHost: o.host, kbRemoteSources: o.sources}
	mux := http.NewServeMux()
	api.kbResourceRoutes(mux)
	o.epoch, o.engine, o.model, o.resource = epoch, e, model, mux
	return nil
}

func (o *kbOwnerRuntime) applyConfigLocked(cfg kbOwnerConfig) error {
	e := o.engine
	if o.host == nil {
		cfg.Settings.Machine = ""
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	var provider SmallModelProvider
	if cfg.Provider != nil {
		provider = *cfg.Provider
	}
	o.model.mu.RLock()
	providerChanged := !reflect.DeepEqual(o.model.provider, provider) || o.model.key != cfg.Key
	o.model.mu.RUnlock()
	if e.settings == cfg.Settings && e.rules.Version == cfg.Rules.Version && !providerChanged {
		return nil
	}
	tx, err := e.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := kbPutKV(tx, kbSettingsKey, cfg.Settings); err != nil {
		return err
	}
	if err := kbPutKV(tx, kbRulesKey, cfg.Rules); err != nil {
		return err
	}
	if e.rules.Version != cfg.Rules.Version {
		if _, err := tx.Exec("DELETE FROM kb_jobs WHERE status=?", kbJobSkipped); err != nil {
			return err
		}
	}
	if cfg.Settings.ProviderID != "" && (providerChanged ||
		e.settings.ProviderID != cfg.Settings.ProviderID || e.settings.Model != cfg.Settings.Model) {
		if _, err := tx.Exec(`UPDATE kb_jobs SET next_run_at=0
			WHERE status='pending' AND attempt=0 AND last_error=''`); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if e.cancelModel != nil {
		e.cancelModel()
	}
	e.settings, e.rules = cfg.Settings, cfg.Rules
	o.model.mu.Lock()
	o.model.provider = provider
	o.model.key = cfg.Key
	o.model.mu.Unlock()
	return nil
}

func (o *kbOwnerRuntime) renewLeaseLocked() {
	if o.timer != nil {
		o.timer.Stop()
	}
	if o.leaseCtx == nil {
		o.leaseCtx, o.leaseCancel = context.WithCancel(context.Background())
	}
	deadline := time.Now().Add(kbOwnerLease)
	o.expires = deadline
	o.expiry.Store(&deadline)
	o.timer = time.AfterFunc(kbOwnerLease, func() {
		o.leaseMu.Lock()
		if o.expires != deadline {
			o.leaseMu.Unlock()
			return
		}
		o.invalidateLeaseLocked()
		o.leaseMu.Unlock()

		o.mu.Lock()
		defer o.mu.Unlock()
		// A successful refresh may have granted a new lease while the
		// expired one was releasing its in-flight resource requests.
		if o.expiry.Load() == nil {
			o.pauseLocked()
		}
	})
}

func (o *kbOwnerRuntime) invalidateLeaseLocked() {
	o.expires = time.Time{}
	o.expiry.Store(nil)
	if o.sources != nil {
		o.sources.grant.Store(nil)
	}
	if o.leaseCancel != nil {
		o.leaseCancel()
		o.leaseCtx, o.leaseCancel = nil, nil
	}
	if o.timer != nil {
		o.timer.Stop()
		o.timer = nil
	}
}

func (o *kbOwnerRuntime) liveLease() (context.Context, bool) {
	o.leaseMu.Lock()
	defer o.leaseMu.Unlock()
	return o.leaseCtx, time.Now().Before(o.expires)
}

func (m *kbOwnerModel) clear() {
	m.mu.Lock()
	m.provider, m.key = SmallModelProvider{}, ""
	m.mu.Unlock()
	m.client.mu.Lock()
	for _, client := range m.client.proxyClients {
		client.CloseIdleConnections()
	}
	m.client.proxyClients = nil
	m.client.mu.Unlock()
}

func (o *kbOwnerRuntime) pauseLocked() {
	o.leaseMu.Lock()
	o.invalidateLeaseLocked()
	o.leaseMu.Unlock()
	if o.engine != nil {
		o.engine.stop()
		o.model.clear()
	}
}

func (o *kbOwnerRuntime) pause() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.pauseLocked()
}

func (o *kbOwnerRuntime) closeLocked() error {
	o.pauseLocked()
	if o.engine == nil {
		return nil
	}
	db := o.engine.db
	o.engine, o.resource, o.model = nil, nil, nil
	return db.Close()
}

func (o *kbOwnerRuntime) viewLocked() (kbOwnerView, error) {
	status, lastErr, rev, _ := o.engine.snapshot()
	settings := o.engine.currentSettings()
	generation, err := o.engine.generationStatus(settings, status)
	inst, outcomes := o.model.snapshotOutcomes()
	return kbOwnerView{
		Status: status, Error: lastErr, Rev: rev, Generation: generation,
		ModelOutcomeInstance: inst, ModelOutcomes: outcomes,
	}, err
}

func (o *kbOwnerRuntime) serve(w http.ResponseWriter, r *http.Request, epoch uint64, caller kbResourceCaller) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	if o.epoch != epoch {
		kbRuntimeError(w, errKBOwnerGeneration)
		return
	}
	leaseCtx, live := o.liveLease()
	if o.engine == nil || !live {
		kbRuntimeError(w, errKBOwnerOffline)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	if leaseCtx != nil {
		stop := context.AfterFunc(leaseCtx, cancel)
		defer stop()
	}
	kbDispatchResource(o.resource, w, withKBResourceCaller(r.WithContext(ctx), caller), caller)
}

func (o *kbOwnerRuntime) export(ctx context.Context, epoch uint64, dst io.Writer) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := o.freezeGeneration(epoch); err != nil {
		return err
	}
	if err := o.closeLocked(); err != nil {
		return err
	}
	live := o.livePath()
	return exportKBRuntimeSnapshot(ctx, dst, o.root, filepath.Join(live, kbRuntimeDBFile), filepath.Join(live, kbRuntimeArchiveDir))
}

func (o *kbOwnerRuntime) importStage(ctx context.Context, epoch uint64, body io.Reader) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := o.prepareStageLocked(epoch); err != nil {
		return err
	}
	if err := importKBRuntimeSnapshot(ctx, body, o.stagePath()); err != nil {
		return err
	}
	return writeKBOwnerRecord(o.stagePath(), kbOwnerRecord{Epoch: epoch, Frozen: true})
}

func (o *kbOwnerRuntime) ingest(epoch uint64, events []kbIngressDelivery) (int64, error) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	_, live := o.liveLease()
	if o.epoch != epoch || o.engine == nil || !live || !o.engine.isOn() {
		return 0, errKBOwnerOffline
	}
	return o.engine.acceptIngress(events)
}

func kbRuntimeError(w http.ResponseWriter, err error) {
	code := http.StatusServiceUnavailable
	if !errors.Is(err, errKBOwnerMoving) && !errors.Is(err, errKBOwnerOffline) && !errors.Is(err, errKBOwnerGeneration) {
		log.Printf("knowledge-base runtime: %v", err)
		writeJSON(w, code, map[string]string{"error": "知识库暂不可用，请重试"})
		return
	}
	writeJSON(w, code, map[string]string{"error": err.Error()})
}
