package collie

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
	Epoch       uint64              `json:"epoch"`
	Settings    kbSettings          `json:"settings"`
	Rules       kbRules             `json:"rules"`
	Provider    *SmallModelProvider `json:"provider,omitempty"`
	Key         string              `json:"key,omitempty"`
	SourceGrant string              `json:"source_grant,omitempty"`
}

type kbOwnerView struct {
	Status     string             `json:"status"`
	Error      string             `json:"error,omitempty"`
	Rev        uint64             `json:"rev"`
	Generation kbGenerationStatus `json:"generation"`
}

type kbOwnerRuntime struct {
	root string

	mu       sync.RWMutex
	epoch    uint64
	engine   *kbEngine
	model    *kbOwnerModel
	resource http.Handler
	timer    *time.Timer
	expires  time.Time
	expiry   atomic.Pointer[time.Time]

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
	if o.sources != nil {
		o.sources.grant.Store(&cfg.SourceGrant)
	}
	if err := o.applyConfigLocked(cfg); err != nil {
		return kbOwnerView{}, err
	}
	o.renewLocked(cfg.Epoch)
	o.engine.applyEnabled()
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

func (o *kbOwnerRuntime) renewLocked(epoch uint64) {
	if o.timer != nil {
		o.timer.Stop()
	}
	o.expires = time.Now().Add(kbOwnerLease)
	deadline := o.expires
	o.expiry.Store(&deadline)
	o.timer = time.AfterFunc(kbOwnerLease, func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		if o.epoch == epoch && o.expires.Equal(deadline) {
			o.pauseLocked()
		}
	})
}

func (o *kbOwnerRuntime) pauseLocked() {
	o.expires = time.Time{}
	o.expiry.Store(nil)
	if o.sources != nil {
		o.sources.grant.Store(nil)
	}
	if o.timer != nil {
		o.timer.Stop()
		o.timer = nil
	}
	if o.engine != nil {
		o.engine.stop()
		o.model.mu.Lock()
		o.model.key = ""
		o.model.mu.Unlock()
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
	return kbOwnerView{Status: status, Error: lastErr, Rev: rev, Generation: generation}, err
}

func (o *kbOwnerRuntime) serve(w http.ResponseWriter, r *http.Request, epoch uint64, caller kbResourceCaller) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	if o.epoch != epoch {
		kbRuntimeError(w, errKBOwnerGeneration)
		return
	}
	if o.engine == nil || !time.Now().Before(o.expires) {
		kbRuntimeError(w, errKBOwnerOffline)
		return
	}
	ctx, cancel := context.WithDeadline(r.Context(), o.expires)
	defer cancel()
	o.resource.ServeHTTP(w, withKBResourceCaller(r.WithContext(ctx), caller))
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
	return exportKBRuntimeSnapshot(ctx, dst, filepath.Join(live, kbRuntimeDBFile), filepath.Join(live, kbRuntimeArchiveDir))
}

func (o *kbOwnerRuntime) importStage(ctx context.Context, epoch uint64, body io.Reader) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := os.MkdirAll(o.root, 0o700); err != nil {
		return err
	}
	if err := o.checkImportEpoch(epoch); err != nil {
		return err
	}
	if err := discardKBStage(o.stagePath()); err != nil {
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
	if o.epoch != epoch || o.engine == nil || !time.Now().Before(o.expires) || !o.engine.isOn() {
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
