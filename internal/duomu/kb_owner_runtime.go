package duomu

import (
	"context"
	"errors"
	"io"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	Recovery             *kbRecoveryBudget         `json:"recovery,omitempty"`
	Epoch                uint64                    `json:"epoch"`
	ConfigInstance       string                    `json:"config_instance,omitempty"`
	ConfigRevision       uint64                    `json:"config_revision,omitempty"`
	Settings             kbSettings                `json:"settings"`
	Rules                kbRules                   `json:"rules"`
	Provider             *SmallModelProvider       `json:"provider,omitempty"`
	Key                  string                    `json:"key,omitempty"`
	FallbackPolicy       *SmallModelFailoverPolicy `json:"fallback_policy,omitempty"`
	FallbackProviders    []SmallModelProvider      `json:"fallback_providers,omitempty"`
	FallbackKeys         map[string]string         `json:"fallback_keys,omitempty"`
	ProviderEpochs       map[string]uint64         `json:"provider_epochs,omitempty"`
	RestoreEpochs        map[string]uint64         `json:"restore_epochs,omitempty"`
	SourceGrant          string                    `json:"source_grant,omitempty"`
	ModelOutcomeInstance string                    `json:"model_outcome_instance,omitempty"`
	ModelOutcomeAck      uint64                    `json:"model_outcome_ack,omitempty"`
}

type kbFailoverEvent struct {
	Seq               uint64    `json:"seq"`
	Kind              string    `json:"kind"` // switch | restore
	PolicyVersion     uint64    `json:"policy_version,omitempty"`
	PrimaryEpoch      uint64    `json:"primary_epoch,omitempty"`
	BackupEpoch       uint64    `json:"backup_epoch,omitempty"`
	RestoreEpoch      uint64    `json:"restore_epoch,omitempty"`
	PrimaryProviderID string    `json:"primary_provider_id"`
	PrimaryModel      string    `json:"primary_model"`
	SlotID            string    `json:"slot_id,omitempty"`
	SlotNumber        int       `json:"slot_number,omitempty"`
	BackupProviderID  string    `json:"backup_provider_id,omitempty"`
	BackupModel       string    `json:"backup_model,omitempty"`
	Reason            string    `json:"reason,omitempty"`
	ErrorSummary      string    `json:"error_summary,omitempty"`
	CooldownEnd       time.Time `json:"cooldown_end,omitzero"`
}

type kbModelOutcomeEvent struct {
	Seq           uint64 `json:"seq"`
	ProviderID    string `json:"provider_id"`
	ProviderName  string `json:"provider_name,omitempty"`
	Model         string `json:"model"`
	Failed        bool   `json:"failed,omitempty"`
	BackupHandled bool   `json:"backup_handled,omitempty"`
	PrimaryFailed bool   `json:"primary_failed,omitempty"`
	SafeError     string `json:"safe_error,omitempty"`
	RawError      string `json:"raw_error,omitempty"`
}

const kbModelOutcomeMaxQueued = 256

type kbOwnerView struct {
	Issue                string            `json:"issue,omitempty"`
	Ingestion            kbIngestionStatus `json:"ingestion"`
	Recovery             *kbRecoveryBudget `json:"recovery,omitempty"`
	Status               string            `json:"status"`
	Error                string            `json:"error,omitempty"`
	leaseUntil           time.Time
	Rev                  uint64                `json:"rev"`
	Generation           kbGenerationStatus    `json:"generation"`
	ModelOutcomeInstance string                `json:"model_outcome_instance,omitempty"`
	ModelOutcomes        []kbModelOutcomeEvent `json:"model_outcomes,omitempty"`
	FailoverEvents       []kbFailoverEvent     `json:"failover_events,omitempty"`
}

type kbOwnerRuntime struct {
	root string

	mu          sync.RWMutex
	epoch       uint64
	engine      *kbEngine
	model       *kbOwnerModel
	resource    *http.ServeMux
	configMu         sync.Mutex
	configInstance   string
	configRevision   uint64
	retiredInstances map[string]bool
	leaseMu          sync.Mutex
	applied     *kbOwnerConfig
	view        kbOwnerView
	viewPending bool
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
	recovery *kbRecoveryMeter
	mu       sync.RWMutex
	provider SmallModelProvider
	key      string
	fbPolicy       SmallModelFailoverPolicy
	fbProvs        []SmallModelProvider
	fbKeys         map[string]string
	providerEpochs map[string]uint64
	restoreEpochs  map[string]uint64
	client         *smallModelHost
	hub      *smallModelHost

	outcomeMu       sync.Mutex
	outcomeInstance string
	outcomeSeq      uint64
	outcomes        []kbModelOutcomeEvent
	failoverEvents  []kbFailoverEvent
}

func (m *kbOwnerModel) recordRemoteFailover(ev kbFailoverEvent) {
	if m == nil || m.hub != nil {
		return
	}
	m.outcomeMu.Lock()
	defer m.outcomeMu.Unlock()
	if m.outcomeInstance == "" {
		m.outcomeInstance = randomToken()
	}
	m.outcomeSeq++
	ev.Seq = m.outcomeSeq
	m.failoverEvents = append(m.failoverEvents, ev)
	if len(m.failoverEvents) > kbModelOutcomeMaxQueued {
		trimmed := make([]kbFailoverEvent, kbModelOutcomeMaxQueued)
		copy(trimmed, m.failoverEvents[len(m.failoverEvents)-kbModelOutcomeMaxQueued:])
		m.failoverEvents = trimmed
	}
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
		Seq:           m.outcomeSeq,
		ProviderID:    out.providerID,
		ProviderName:  out.providerName,
		Model:         out.model,
		BackupHandled: out.backupHandled,
		PrimaryFailed: out.primaryFailed,
	}
	if out.err != nil {
		ev.Failed = true
		ev.SafeError = summarizeSmallModelErrorForNotice(out.err, out.apiKey, out.proxyURL)
		ev.RawError = ev.SafeError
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
	if m.outcomeInstance != instance {
		return
	}
	if len(m.outcomes) > 0 {
		keep := 0
		for keep < len(m.outcomes) && m.outcomes[keep].Seq <= seq {
			keep++
		}
		if keep >= len(m.outcomes) {
			m.outcomes = nil
		} else if keep > 0 {
			rem := make([]kbModelOutcomeEvent, len(m.outcomes)-keep)
			copy(rem, m.outcomes[keep:])
			m.outcomes = rem
		}
	}
	if len(m.failoverEvents) > 0 {
		keep := 0
		for keep < len(m.failoverEvents) && m.failoverEvents[keep].Seq <= seq {
			keep++
		}
		if keep >= len(m.failoverEvents) {
			m.failoverEvents = nil
		} else if keep > 0 {
			rem := make([]kbFailoverEvent, len(m.failoverEvents)-keep)
			copy(rem, m.failoverEvents[keep:])
			m.failoverEvents = rem
		}
	}
}

func (m *kbOwnerModel) snapshotOutcomes() (string, []kbModelOutcomeEvent, []kbFailoverEvent) {
	if m == nil {
		return "", nil, nil
	}
	m.outcomeMu.Lock()
	defer m.outcomeMu.Unlock()
	var outs []kbModelOutcomeEvent
	if len(m.outcomes) > 0 {
		outs = slices.Clone(m.outcomes)
	}
	var fbs []kbFailoverEvent
	if len(m.failoverEvents) > 0 {
		fbs = slices.Clone(m.failoverEvents)
	}
	return m.outcomeInstance, outs, fbs
}

func (m *kbOwnerModel) failoverHost() *smallModelHost {
	if m == nil {
		return nil
	}
	if m.hub != nil {
		return m.hub
	}
	return m.client
}

func (m *kbOwnerModel) syncClientFailover(primary SmallModelProvider, key string, pol SmallModelFailoverPolicy, fbProvs []SmallModelProvider, fbKeys map[string]string, hubProvEpochs map[string]uint64, hubRestoreEpochs map[string]uint64) {
	if m.client == nil {
		return
	}
	m.client.mu.Lock()
	defer m.client.mu.Unlock()
	seen := map[string]bool{}
	var providers []SmallModelProvider
	secrets := map[string]string{}
	if primary.ID != "" {
		cp := primary
		cp.Models = slices.Clone(primary.Models)
		providers = append(providers, cp)
		seen[cp.ID] = true
		if strings.TrimSpace(key) != "" {
			secrets[cp.ID] = key
		}
	}
	for _, p := range fbProvs {
		if p.ID == "" || seen[p.ID] {
			continue
		}
		cp := p
		cp.Models = slices.Clone(p.Models)
		providers = append(providers, cp)
		seen[cp.ID] = true
		if k := strings.TrimSpace(fbKeys[cp.ID]); k != "" {
			secrets[cp.ID] = k
		}
	}
	prevByID := make(map[string]SmallModelProvider, len(m.client.providers))
	for _, p := range m.client.providers {
		prevByID[p.ID] = p
	}
	prevSecrets := m.client.memSecrets
	prevHubEpochs := m.client.hubProviderEpochs

	m.client.providers = providers
	m.client.memSecrets = secrets
	m.client.hubProviderEpochs = maps.Clone(hubProvEpochs)
	for _, p := range providers {
		prev, existed := prevByID[p.ID]
		hubEpochChanged := hubProvEpochs[p.ID] != 0 && prevHubEpochs[p.ID] != 0 && hubProvEpochs[p.ID] != prevHubEpochs[p.ID]
		if !existed || hubEpochChanged || prev.Protocol != p.Protocol || prev.BaseURL != p.BaseURL || prev.ProxyURL != p.ProxyURL || prevSecrets[p.ID] != secrets[p.ID] {
			m.client.bumpProviderEpochLocked(p.ID)
			if existed {
				m.client.clearFailoverRuntimeForProviderLocked(p.ID)
			}
		} else if len(p.Models) > 0 {
			m.client.pruneFailoverRuntimeForProviderModelsLocked(p.ID, p.Models)
		}
	}
	for id := range prevByID {
		if !seen[id] {
			m.client.bumpProviderEpochLocked(id)
			m.client.clearFailoverRuntimeForProviderLocked(id)
		}
	}
	m.client.failoverPolicy = pol.clone()
	m.client.pruneInvalidTakeoversLocked()
	if !pol.Enabled {
		m.client.failoverRuntime.Takeovers = nil
	}
	// Idempotently apply Hub-issued per-primary restore generations so manual
	// or automatic restores on Hub clear remote manual takeovers & cooldowns.
	for pKey, rev := range hubRestoreEpochs {
		if rev == 0 {
			continue
		}
		if rev > m.client.appliedRestoreEpochs[pKey] {
			delete(m.client.failoverRuntime.Takeovers, pKey)
			delete(m.client.failoverRuntime.Targets, pKey)
			ensureMap(&m.client.appliedRestoreEpochs)
			m.client.appliedRestoreEpochs[pKey] = rev
		}
	}
}

func (m *kbOwnerModel) matchesPrimary(id, key string) bool {
	if m == nil {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return id != "" && m.provider.ID == id && m.key == key
}

func (m *kbOwnerModel) providerWithSecret(id string) (SmallModelProvider, string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.provider, m.key, id != "" && id == m.provider.ID
}

func (m *kbOwnerModel) callProtocol(ctx context.Context, call smallModelCall) (string, error) {
	return m.callProtocolWithCheck(ctx, call, nil)
}

func (m *kbOwnerModel) callProtocolWithCheck(ctx context.Context, call smallModelCall, verify func() error) (string, error) {
	if budget := m.recovery.active(); budget != nil {
		// The owner must count each upstream attempt itself.
		if call.machine != "" {
			return "", errKBModelUnbound
		}
		call.beforeSend = func() error {
			if verify != nil {
				if err := verify(); err != nil {
					return err
				}
			}
			if err := m.recovery.reserve(ctx, budget.ID); err != nil {
				return err
			}
			// Re-verify right after waiting for recovery budget so a backup
			// disabled/deleted/rotated during the wait never sends upstream.
			if verify != nil {
				return verify()
			}
			return nil
		}
	} else if verify != nil {
		if err := verify(); err != nil {
			return "", err
		}
	}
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
	path := filepath.Join(o.livePath(), kbRuntimeDBFile)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) || err == nil && info.Size() == 0 {
		return errors.Join(errKBCatalogMissing, err)
	}
	if err != nil {
		return errors.Join(errKBCatalogOpen, err)
	}
	db, err := openExistingKBRuntimeDB(path)
	if err != nil {
		return errors.Join(errKBCatalogOpen, err)
	}
	if _, err := db.Exec(`UPDATE kb_jobs SET status=?, lease_until=0 WHERE status=?`, kbJobPending, kbJobRunning); err != nil {
		return errors.Join(err, db.Close())
	}
	e, err := openKBEngine(db, newKBStore(o.livePath()), nil)
	if err != nil {
		return errors.Join(err, db.Close())
	}
	meter, err := openKBRecoveryMeter(db)
	if err != nil {
		return errors.Join(err, db.Close())
	}
	e.recovery = meter
	model := &kbOwnerModel{recovery: meter, client: &smallModelHost{httpClient: &http.Client{}}}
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
	o.configMu.Lock()
	o.configInstance = ""
	o.configRevision = 0
	o.configMu.Unlock()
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
	o.applied = nil
	o.view = kbOwnerView{}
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
	m.fbPolicy = defaultSmallModelFailoverPolicy()
	m.fbProvs, m.fbKeys = nil, nil
	m.providerEpochs, m.restoreEpochs = nil, nil
	m.mu.Unlock()
	if m.client == nil {
		return
	}
	m.client.mu.Lock()
	for _, client := range m.client.proxyClients {
		client.CloseIdleConnections()
	}
	m.client.proxyClients = nil
	m.client.providers = nil
	m.client.memSecrets = nil
	m.client.hubProviderEpochs = nil
	m.client.appliedRestoreEpochs = nil
	m.client.failoverPolicy = defaultSmallModelFailoverPolicy()
	m.client.failoverRuntime = smallModelFailoverRuntime{}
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
	if errors.Is(err, context.Canceled) {
		return
	}
	code := http.StatusServiceUnavailable
	if issue, message := kbOwnerProblem(err); issue != "" {
		writeJSON(w, code, map[string]string{"error": message, "issue": issue})
		return
	}
	if !errors.Is(err, errKBOwnerMoving) && !errors.Is(err, errKBOwnerOffline) && !errors.Is(err, errKBOwnerGeneration) {
		log.Printf("knowledge-base runtime: %v", err)
		writeJSON(w, code, map[string]string{"error": "知识库暂不可用，请重试"})
		return
	}
	writeJSON(w, code, map[string]string{"error": err.Error()})
}
