package duomu

import (
	"context"
	"errors"
	"log"
	"maps"
	"reflect"
	"slices"
)

func (o *kbOwnerRuntime) activate(ctx context.Context, cfg kbOwnerConfig, promote bool) (kbOwnerView, error) {
	return o.activateWithRefresh(ctx, cfg, promote, false)
}

func (o *kbOwnerRuntime) activateWithRefresh(ctx context.Context, cfg kbOwnerConfig, promote, async bool) (kbOwnerView, error) {
	if !promote {
		o.mu.RLock()
		if o.engine != nil && o.epoch == cfg.Epoch {
			defer o.mu.RUnlock()
			return o.refreshLocked(ctx, cfg, async)
		}
		o.mu.RUnlock()
	}
	o.mu.Lock()
	if err := o.openForActivationLocked(ctx, cfg.Epoch, promote); err != nil {
		o.mu.Unlock()
		return kbOwnerView{}, err
	}
	if !async {
		defer o.mu.Unlock()
		return o.refreshLocked(ctx, cfg, false)
	}
	o.mu.Unlock()
	o.mu.RLock()
	defer o.mu.RUnlock()
	if o.engine == nil || o.epoch != cfg.Epoch {
		return kbOwnerView{}, errKBOwnerGeneration
	}
	return o.refreshLocked(ctx, cfg, async)
}

func (o *kbOwnerRuntime) openForActivationLocked(ctx context.Context, epoch uint64, promote bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if o.epoch > epoch {
		return errKBOwnerGeneration
	}
	if promote {
		if err := o.promoteStageLocked(epoch); err != nil {
			return err
		}
	}
	return o.openLocked(epoch)
}

// The caller pins the engine with o.mu. Lease operations only touch the
// in-memory grant, timer and last view. Catalog work can wait for SQLite
// without blocking a resource's lease check or another heartbeat.
func (o *kbOwnerRuntime) refreshLocked(ctx context.Context, cfg kbOwnerConfig, async bool) (kbOwnerView, error) {
	lease, err := o.configureLease(ctx, cfg)
	if err != nil {
		return kbOwnerView{}, err
	}
	o.model.ackOutcomes(cfg.ModelOutcomeInstance, cfg.ModelOutcomeAck)
	var view kbOwnerView
	if async && lease != nil {
		o.leaseMu.Lock()
		if err := lease.Err(); err != nil {
			o.leaseMu.Unlock()
			return kbOwnerView{}, errKBOwnerOffline
		}
		view = o.view
		if view.Status == "" {
			view.Status = kbStatusStarting
			view.Generation.State = "paused"
		}
		o.queueViewLocked(lease)
		o.leaseMu.Unlock()
	} else {
		o.engine.applyEnabled()
		view, err = o.readViewLocked(ctx)
		if err != nil {
			return kbOwnerView{}, err
		}
		o.leaseMu.Lock()
		if lease != nil && o.leaseCtx == lease {
			o.view = view
		}
		o.leaseMu.Unlock()
	}
	if cfg.Recovery != nil {
		view.Recovery = o.model.recovery.current.Load()
	}
	view.ModelOutcomeInstance, view.ModelOutcomes, view.FailoverEvents = o.model.snapshotOutcomes()
	return view, nil
}

func (o *kbOwnerRuntime) configureLease(ctx context.Context, cfg kbOwnerConfig) (context.Context, error) {
	o.configMu.Lock()
	defer o.configMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Reject stale / out-of-order configs and revisionless backup configs:
	// - Any ConfigRevision==0 arriving after a positive revision is stale and
	//   ignored so an unversioned/late message cannot roll back newer state.
	// - A ConfigRevision==0 message (e.g. from an older Hub) is never allowed
	//   to carry or apply backup failover configuration.
	// - Within the same Hub instance (or unnamed test instance), any
	//   ConfigRevision < o.configRevision is rejected; late messages from an
	//   already-superseded Hub instance are also rejected.
	if cfg.ConfigRevision == 0 {
		if o.configRevision > 0 {
			o.leaseMu.Lock()
			lease := o.leaseCtx
			o.leaseMu.Unlock()
			return lease, nil
		}
		cfg.FallbackPolicy = nil
		cfg.FallbackProviders = nil
		cfg.FallbackKeys = nil
		cfg.ProviderEpochs = nil
		cfg.RestoreEpochs = nil
	} else if cfg.ConfigInstance != "" && o.retiredInstances[cfg.ConfigInstance] {
		o.leaseMu.Lock()
		lease := o.leaseCtx
		o.leaseMu.Unlock()
		return lease, nil
	} else if cfg.ConfigInstance != "" && o.configInstance != "" && cfg.ConfigInstance != o.configInstance {
		ensureMap(&o.retiredInstances)
		o.retiredInstances[o.configInstance] = true
		o.configInstance = cfg.ConfigInstance
		o.configRevision = 0
	} else if cfg.ConfigRevision < o.configRevision {
		o.leaseMu.Lock()
		lease := o.leaseCtx
		o.leaseMu.Unlock()
		return lease, nil
	}
	if err := o.model.recovery.configure(ctx, cfg.Recovery); err != nil {
		return nil, err
	}
	if !cfg.Settings.Enabled {
		cfg.Provider, cfg.Key, cfg.SourceGrant = nil, "", ""
		cfg.FallbackPolicy, cfg.FallbackProviders, cfg.FallbackKeys = nil, nil, nil
	}
	o.leaseMu.Lock()
	applied := o.applied
	o.leaseMu.Unlock()
	if applied == nil || applied.Settings != cfg.Settings || applied.Rules.Version != cfg.Rules.Version ||
		!reflect.DeepEqual(applied.Provider, cfg.Provider) || applied.Key != cfg.Key ||
		!reflect.DeepEqual(applied.FallbackPolicy, cfg.FallbackPolicy) ||
		!reflect.DeepEqual(applied.FallbackProviders, cfg.FallbackProviders) ||
		!maps.Equal(applied.FallbackKeys, cfg.FallbackKeys) ||
		!maps.Equal(applied.ProviderEpochs, cfg.ProviderEpochs) ||
		!maps.Equal(applied.RestoreEpochs, cfg.RestoreEpochs) {
		o.leaseMu.Lock()
		o.applied = nil
		o.leaseMu.Unlock()
		if err := o.applyConfigLocked(cfg); err != nil {
			return nil, err
		}
	}
	if cfg.ConfigRevision > 0 {
		o.configRevision = cfg.ConfigRevision
		if cfg.ConfigInstance != "" {
			o.configInstance = cfg.ConfigInstance
		}
	}
	if !cfg.Settings.Enabled {
		o.model.clear()
	}
	o.leaseMu.Lock()
	defer o.leaseMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !cfg.Settings.Enabled {
		o.invalidateLeaseLocked()
		return nil, nil
	}
	o.applied = &cfg
	if o.sources != nil {
		o.sources.grant.Store(&cfg.SourceGrant)
	}
	o.renewLeaseLocked()
	return o.leaseCtx, nil
}

// A remote heartbeat returns the last view and leaves one recovery/read in
// flight. TryRLock pins the same engine for that work without jumping ahead
// of a pending pause, migration or close.
func (o *kbOwnerRuntime) queueViewLocked(lease context.Context) {
	if o.viewPending || o.leaseCtx != lease || !o.mu.TryRLock() {
		return
	}
	o.viewPending = true
	go func() {
		defer o.mu.RUnlock()
		o.engine.applyEnabled()
		view, err := o.readViewLocked(lease)
		o.leaseMu.Lock()
		if o.leaseCtx == lease && lease.Err() == nil {
			if err != nil {
				// The last successful counts are no longer safe for recovery decisions.
				view = kbOwnerView{Status: kbStatusError, Issue: "status_unavailable", Error: "无法读取知识库任务状态，请检查运行电脑上的数据库"}
			}
			o.view = view
		}
		o.viewPending = false
		o.leaseMu.Unlock()
		if err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("knowledge-base runtime: read status: %v", err)
		}
	}()
}

func (o *kbOwnerRuntime) readViewLocked(ctx context.Context) (kbOwnerView, error) {
	status, lastErr, rev, _ := o.engine.snapshot()
	settings := o.engine.currentSettings()
	generation, err := o.engine.generationStatus(ctx, settings, status)
	if err != nil {
		return kbOwnerView{}, err
	}
	if since, warning := o.engine.generationWarning(); status == kbStatusOn && warning != "" {
		generation.WarningSince, generation.State, lastErr = since, "error", warning
	}
	ingestion, err := o.engine.ingestionStatus(ctx)
	return kbOwnerView{Status: status, Error: lastErr, Rev: rev, Generation: generation, Ingestion: ingestion}, err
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
	fbPolicy := defaultSmallModelFailoverPolicy()
	if cfg.FallbackPolicy != nil {
		fbPolicy = cfg.FallbackPolicy.clone()
	}
	o.model.mu.RLock()
	providerChanged := !reflect.DeepEqual(o.model.provider, provider) || o.model.key != cfg.Key
	failoverChanged := !reflect.DeepEqual(o.model.fbPolicy, fbPolicy) ||
		!reflect.DeepEqual(o.model.fbProvs, cfg.FallbackProviders) ||
		!maps.Equal(o.model.fbKeys, cfg.FallbackKeys) ||
		!maps.Equal(o.model.providerEpochs, cfg.ProviderEpochs) ||
		!maps.Equal(o.model.restoreEpochs, cfg.RestoreEpochs)
	o.model.mu.RUnlock()
	if e.settings == cfg.Settings && e.rules.Version == cfg.Rules.Version && !providerChanged && !failoverChanged {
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
	o.model.fbPolicy = fbPolicy
	o.model.fbProvs = slices.Clone(cfg.FallbackProviders)
	o.model.fbKeys = maps.Clone(cfg.FallbackKeys)
	o.model.providerEpochs = maps.Clone(cfg.ProviderEpochs)
	o.model.restoreEpochs = maps.Clone(cfg.RestoreEpochs)
	o.model.mu.Unlock()
	if o.model.hub == nil {
		o.model.syncClientFailover(provider, cfg.Key, fbPolicy, cfg.FallbackProviders, cfg.FallbackKeys, cfg.ProviderEpochs, cfg.RestoreEpochs)
	}
	return nil
}
