package duomu

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	extUpdateStartWait  = 90 * time.Second
	extUpdateStableWait = 15 * time.Second
	extUpdatePollWait   = 100 * time.Millisecond
	extUpdateStatusWait = 10 * time.Second
)

// extStatusNotReady is the connector.status state (and the not_ready error
// code) a still-starting extension reports; it must be retried, not rolled back.
const extStatusNotReady = extproto.ErrNotReady

var errExtUpdateDeferred = errors.New("extension update deferred")

type extUpdateOptions struct {
	trigger string
	retry   bool
	refresh bool
}

// installFromMarket keeps the original install entry point. Updates use the
// same transaction, so an enabled extension is healthy before the new version
// is committed.
func (h *extHost) installFromMarket(ctx context.Context, repo, id string) (*ExtManifest, error) {
	_, m, err := h.updateExtension(ctx, repo, id, extUpdateOptions{trigger: extUpdateTriggerManual, refresh: true})
	return m, err
}

func (h *extHost) marketForUpdate(ctx context.Context, repo string, refresh bool) (ExtMarket, error) {
	if refresh {
		h.marketMu.Lock()
		ms, err := h.readMarkets()
		if err == nil {
			i := indexOfMarket(ms, repo)
			if i < 0 {
				err = fmt.Errorf("没有这个市场：%s", repo)
			} else if ms[i].Disabled {
				err = fmt.Errorf("市场已停用：%s", repo)
			} else {
				h.readIndex(ctx, &ms[i])
				err = h.saveMarkets(ms)
				repo = ms[i].Repo
			}
		}
		h.marketMu.Unlock()
		if err != nil {
			return ExtMarket{}, err
		}
	}
	ms, err := h.readMarkets()
	if err != nil {
		return ExtMarket{}, err
	}
	i := indexOfMarket(ms, repo)
	if i < 0 {
		return ExtMarket{}, fmt.Errorf("没有这个市场：%s", repo)
	}
	mk := ms[i]
	if mk.Disabled {
		return ExtMarket{}, fmt.Errorf("市场已停用：%s", repo)
	}
	if mk.Error != "" {
		return ExtMarket{}, errors.New(mk.Error)
	}
	return mk, nil
}

func marketEntry(mk ExtMarket, id string) *MarketEntry {
	for i := range mk.Index {
		if mk.Index[i].ID == id {
			return &mk.Index[i]
		}
	}
	return nil
}

func (h *extHost) updateExtension(ctx context.Context, repo, id string, opt extUpdateOptions) (ExtUpdateRecord, *ExtManifest, error) {
	lock := h.updateLock(id)
	if !lock.TryLock() {
		return ExtUpdateRecord{}, nil, fmt.Errorf("%s 已有更新正在进行", id)
	}
	defer lock.Unlock()
	if opt.retry {
		h.clearBlockedUpdate(id)
	}
	h.beginUpdateJob(id, opt.retry || opt.trigger == extUpdateTriggerManual)

	mk, err := h.marketForUpdate(ctx, repo, opt.refresh)
	if err != nil {
		return ExtUpdateRecord{}, nil, err
	}
	entry := marketEntry(mk, id)
	if entry == nil {
		return ExtUpdateRecord{}, nil, fmt.Errorf("%s 里没有 %s", mk.Repo, id)
	}
	prev := h.manifest(id)
	if prev != nil && prev.Market == nil {
		return ExtUpdateRecord{}, nil, fmt.Errorf("%s 和自带或本地的扩展同名", id)
	}
	set := h.setting(id)
	from := ""
	if prev != nil {
		from = prev.Version
	}
	name := entry.Name
	if name == "" {
		name = id
	}
	job := ExtUpdateJob{ID: id, Name: name, Repo: mk.Repo, From: from, To: entry.Version,
		Trigger: opt.trigger, Phase: extUpdatePhaseDownload, StartedAt: time.Now()}
	h.setUpdateJob(job)

	if prev != nil && set.Enabled && !prev.declarative() {
		if h.extensionLoginBusy(id) {
			err := errors.New("请先完成或取消当前登录再更新")
			return h.failUpdateBeforeSwitch(job, err)
		}
		if !h.extensionMachineOnline(set.Machine) {
			err := errors.New("运行它的电脑当前离线，请上线后再更新")
			if opt.trigger == extUpdateTriggerAuto {
				return h.deferExtensionUpdate(job, err.Error())
			}
			return h.failUpdateBeforeSwitch(job, err)
		}
		if opt.trigger == extUpdateTriggerAuto {
			if busy, reason := h.isExtensionBusy(id); busy {
				return h.deferExtensionUpdate(job, reason)
			}
		} else if err := h.waitExtensionIdle(ctx, id); err != nil {
			return h.failUpdateBeforeSwitch(job, err)
		}
	}

	m, dir, backup, err := h.stageMarketPackage(ctx, mk, *entry, prev)
	if err != nil {
		return h.failUpdateBeforeSwitch(job, err)
	}
	h.setUpdateJobPhase(id, extUpdatePhaseRestart, "")
	if _, err := h.configureForUpgrade(id, m); err != nil {
		h.restoreFailedPackage(dir, backup)
		return h.failUpdateBeforeSwitch(job, err)
	}

	if prev == nil || !set.Enabled || m.declarative() {
		rec := h.completeUpdate(job, m, prev, dir, backup)
		return rec, m, nil
	}
	h.setUpdateJobPhase(id, extUpdatePhaseHealth, "")
	if err := h.waitExtensionHealth(ctx, id, m); err != nil {
		return h.rollbackExtension(ctx, job, prev, m, dir, backup, err)
	}
	rec := h.completeUpdate(job, m, prev, dir, backup)
	return rec, m, nil
}

func (h *extHost) failUpdateBeforeSwitch(job ExtUpdateJob, cause error) (ExtUpdateRecord, *ExtManifest, error) {
	h.finishUpdateJob(job.ID)
	rec := ExtUpdateRecord{ID: job.ID, Name: job.Name, Repo: job.Repo, From: job.From, To: job.To,
		Trigger: job.Trigger, Status: extUpdateStatusFailed, Reason: cause.Error(), Error: cause.Error(), At: time.Now()}
	return rec, nil, cause
}

func (h *extHost) deferExtensionUpdate(job ExtUpdateJob, reason string) (ExtUpdateRecord, *ExtManifest, error) {
	first := h.deferUpdate(job.ID, time.Now())
	h.setUpdateJobPhase(job.ID, extUpdatePhaseDeferred, reason)
	rec := ExtUpdateRecord{ID: job.ID, Name: job.Name, Repo: job.Repo, From: job.From, To: job.To,
		Trigger: job.Trigger, Status: extUpdateStatusDeferred, Reason: reason, At: time.Now()}
	if first {
		h.appendUpdateRecord(rec)
	}
	return rec, nil, errExtUpdateDeferred
}

// stageMarketPackage downloads and verifies a package beside the preserved
// versions, then atomically moves the verified directory into place.
func (h *extHost) stageMarketPackage(ctx context.Context, mk ExtMarket, entry MarketEntry, prev *ExtManifest) (*ExtManifest, string, string, error) {
	base := filepath.Join(marketPackagesDir(h.home), entry.ID)
	if err := os.MkdirAll(base, 0o700); err != nil {
		return nil, "", "", err
	}
	tmp, err := os.MkdirTemp(base, ".install-")
	if err != nil {
		return nil, "", "", err
	}
	defer os.RemoveAll(tmp)
	if err := h.fetchEntry(ctx, mk.Repo, mk.Commit, &entry, tmp); err != nil {
		return nil, "", "", err
	}
	m, err := readStrictManifest(filepath.Join(tmp, "collie-extension.json"))
	if err != nil {
		return nil, "", "", err
	}
	if m.ID != entry.ID || m.Version != entry.Version {
		return nil, "", "", fmt.Errorf("清单是 %s %s，索引写的是 %s %s", m.ID, m.Version, entry.ID, entry.Version)
	}
	files, err := hashFiles(tmp)
	if err != nil {
		return nil, "", "", err
	}
	m.Market = &ExtMarketRef{Repo: mk.Repo, Commit: mk.Commit, Path: entry.Path, Files: files}
	if entry.Package != nil {
		m.Market.Package = entry.Package.URL
	}
	if err := m.validate(); err != nil {
		return nil, "", "", err
	}
	if err := writePrivate(filepath.Join(tmp, ".market.json"), marketPackageMeta{ExtMarketRef: *m.Market, Pending: true}); err != nil {
		return nil, "", "", err
	}

	dir := filepath.Join(base, m.Version)
	if !validExtVersion(m.Version) {
		return nil, "", "", fmt.Errorf("清单版本 %q 不是合法的单路径段", m.Version)
	}
	backup := ""
	if _, err := os.Stat(dir); err == nil {
		if prev == nil || prev.Version != m.Version {
			if err := os.RemoveAll(dir); err != nil { // an unselected stale copy, not the running version
				return nil, "", "", err
			}
		} else {
			backup, err = os.MkdirTemp(base, ".rollback-")
			if err == nil {
				err = os.Remove(backup)
			}
			if err == nil {
				err = os.Rename(dir, backup)
			}
			if err != nil {
				return nil, "", "", err
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, "", "", err
	}
	if err := os.Rename(tmp, dir); err != nil {
		if backup != "" {
			if restoreErr := os.Rename(backup, dir); restoreErr != nil {
				err = errors.Join(err, restoreErr)
			}
		}
		return nil, "", "", err
	}
	return m, dir, backup, nil
}

func (h *extHost) restoreFailedPackage(dir, backup string) error {
	err := os.RemoveAll(dir)
	if backup != "" {
		if restoreErr := os.Rename(backup, dir); restoreErr != nil {
			err = errors.Join(err, restoreErr)
		}
	}
	if err != nil {
		log.Printf("ext: restore package after failed update: %v", err)
	}
	return err
}

func (h *extHost) completeUpdate(job ExtUpdateJob, m, prev *ExtManifest, dir, backup string) ExtUpdateRecord {
	if err := writePrivate(filepath.Join(dir, ".market.json"), marketPackageMeta{ExtMarketRef: *m.Market}); err != nil {
		log.Printf("ext %s: mark package healthy: %v", job.ID, err)
	}
	if backup != "" {
		if err := os.RemoveAll(backup); err != nil {
			log.Printf("ext %s: remove replaced package: %v", job.ID, err)
		}
	}
	keep := []string{m.Version}
	if prev != nil && prev.Version != m.Version {
		keep = append(keep, prev.Version)
	}
	if err := cleanPackageVersions(filepath.Join(marketPackagesDir(h.home), m.ID), keep); err != nil {
		log.Printf("ext %s: clean hub packages: %v", job.ID, err)
	}
	if r := h.run(m.ID); r != nil {
		r.mu.Lock()
		current := r.man.Version == m.Version
		r.mu.Unlock()
		if current {
			ctx, cancel := context.WithTimeout(context.Background(), extCallWait)
			if err := r.call(ctx, "$proc.keep", map[string]any{"versions": keep}, nil); err != nil {
				log.Printf("ext %s: clean node packages: %v", job.ID, err)
			}
			cancel()
		}
	}
	h.clearBlockedUpdate(m.ID)
	h.finishUpdateJob(m.ID)
	rec := ExtUpdateRecord{ID: job.ID, Name: job.Name, Repo: job.Repo, From: job.From, To: job.To,
		Trigger: job.Trigger, Status: extUpdateStatusOK, At: time.Now()}
	h.appendUpdateRecord(rec)
	return rec
}

func (h *extHost) rollbackExtension(ctx context.Context, job ExtUpdateJob, prev, next *ExtManifest, dir, backup string, healthErr error) (ExtUpdateRecord, *ExtManifest, error) {
	canceled := errors.Is(healthErr, context.Canceled)
	rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), h.updateStartWait+h.updateStableWait+extUpdateStatusWait)
	defer cancel()
	packageErr := h.restoreFailedPackage(dir, backup)
	_, configureErr := h.configureForUpgrade(prev.ID, prev)
	waitErr := h.waitExtensionHealth(rollbackCtx, prev.ID, prev)
	rollbackErr := errors.Join(configureErr, waitErr, packageErr)
	h.finishUpdateJob(prev.ID)
	if canceled {
		// The restore above already put the previous package back; a
		// cancellation (hub shutdown or a detached operation context going
		// away) is not a verdict on the version, so do not blacklist it or
		// append a failure record.
		return ExtUpdateRecord{}, prev, healthErr
	}
	if rollbackShouldBlockUpdate(healthErr, rollbackErr) {
		h.blockUpdate(prev.ID, next.Version, healthErr.Error())
	}

	rec := ExtUpdateRecord{ID: job.ID, Name: job.Name, Repo: job.Repo, From: job.From, To: job.To,
		Trigger: job.Trigger, Status: extUpdateStatusRolledBack, RolledBack: true, At: time.Now(),
		Reason: fmt.Sprintf("新版本健康检查未通过，已自动恢复 %s：%v", prev.Version, healthErr), Error: healthErr.Error()}
	if rollbackErr != nil {
		rec.Status = extUpdateStatusFailed
		rec.RolledBack = false
		rec.Reason = fmt.Sprintf("新版本健康检查未通过，恢复 %s 也未完成：%v", prev.Version, errors.Join(healthErr, rollbackErr))
		rec.Error = errors.Join(healthErr, rollbackErr).Error()
	}
	h.appendUpdateRecord(rec)
	return rec, prev, errors.New(rec.Reason)
}

func (h *extHost) waitExtensionHealth(ctx context.Context, id string, want *ExtManifest) error {
	if want.declarative() {
		return nil
	}
	startWait, stableWait, pollWait := h.updateStartWait, h.updateStableWait, h.updatePollWait
	if startWait <= 0 {
		startWait = extUpdateStartWait
	}
	if stableWait <= 0 {
		stableWait = extUpdateStableWait
	}
	if pollWait <= 0 {
		pollWait = extUpdatePollWait
	}
	startCtx, cancel := context.WithTimeout(ctx, startWait)
	defer cancel()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		r := h.run(id)
		if r == nil {
			return errors.New("扩展没有启动")
		}
		r.mu.Lock()
		proc, peer, man := r.proc, r.peer, r.man
		r.mu.Unlock()
		if man == want && proc.State == extFailed {
			return extProcFailedHealthError(proc)
		}
		if man == want && proc.State == extRunning && peer != nil && !proc.Paused {
			statusCtx, statusCancel := context.WithTimeout(startCtx, extUpdateStatusWait)
			var st extproto.Status
			err := r.call(statusCtx, extproto.MStatus, r.contribution(), &st)
			statusCancel()
			if startErr := startCtx.Err(); startErr != nil && err != nil {
				if err := ctx.Err(); err != nil {
					return err
				}
				return fmt.Errorf("新版本启动健康检查超时：%w", startErr)
			}
			switch {
			case err == nil && st.State == extStatusNotReady:
				// The connector is still starting; keep polling until startCtx ends.
			case err == nil && st.State != extproto.StateOK && st.State != extproto.StateNotSignedIn:
				return fmt.Errorf("connector.status 返回 %s：%s", st.State, st.Error)
			case err != nil && extproto.IsCode(err, extproto.ErrNotReady):
				// Same startup state reported as a call error; retry.
			case err != nil:
				return fmt.Errorf("新版本状态检查失败：%w", err)
			default:
				r.rememberStatus(st, time.Now())
				return h.observeExtensionStable(ctx, r, want, stableWait, pollWait)
			}
		}
		select {
		case <-startCtx.Done():
			if err := ctx.Err(); err != nil {
				return err
			}
			return fmt.Errorf("%w：%w", errExtStartTimeout, startCtx.Err())
		case <-time.After(pollWait):
		}
	}
}

func (h *extHost) observeExtensionStable(ctx context.Context, r *extRun, want *ExtManifest, stable, poll time.Duration) error {
	timer := time.NewTimer(stable)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		case <-time.After(poll):
			r.mu.Lock()
			proc, peer, man := r.proc, r.peer, r.man
			r.mu.Unlock()
			if man == want && proc.State == extFailed {
				return extProcFailedHealthError(proc)
			}
			if man != want || proc.State != extRunning || proc.Paused || peer == nil {
				return errors.New("新版本在稳定观察期内退出或断连")
			}
		}
	}
}

func (h *extHost) extensionMachineOnline(machine string) bool {
	if machine == "" {
		return true
	}
	for _, m := range h.s.herdr.Machines() {
		if m.ID == machine {
			return m.Online
		}
	}
	return false
}

func cleanPackageVersions(dir string, keep []string) error {
	allowed := map[string]bool{}
	for _, version := range keep {
		if !validExtVersion(version) {
			return fmt.Errorf("invalid package version %q", version)
		}
		allowed[version] = true
	}
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, entry := range entries {
		if allowed[entry.Name()] {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
