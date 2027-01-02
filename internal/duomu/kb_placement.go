package duomu

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const kbPlacementKey = "kb_runtime_placement"

const (
	kbPlacementInit     = "init"
	kbPlacementCopy     = "copy"
	kbPlacementActivate = "activate"
	kbPlacementResume   = "resume"
	kbPlacementReady    = "ready"
)

type kbPlacementRecord struct {
	Recovery     *kbRecoveryState `json:"recovery,omitempty"`
	Machine      string           `json:"machine"`
	Epoch        uint64           `json:"epoch"`
	Stage        string           `json:"stage"`
	Target       *string          `json:"target,omitempty"`
	LegacyTarget string           `json:"legacy_target,omitempty"`
	PendingClean []kbOldOwner     `json:"pending_clean,omitempty"`
	Previous     *kbOldOwner      `json:"previous,omitempty"`
	Error        string           `json:"error,omitempty"`
}

type kbOldOwner struct {
	Machine string `json:"machine"`
	Epoch   uint64 `json:"epoch"`
	Stage   bool   `json:"stage,omitempty"`
}

type kbPlacementView struct {
	HAUnverified bool
	kbPlacementRecord
	Owner      kbOwnerView
	LeaseUntil time.Time
	Status     string
	Rev        uint64
}

type kbPlacement struct {
	host         *Server
	local        *kbOwnerRuntime
	sourceSecret string

	ingressMu       sync.Mutex
	wake            chan struct{}
	mu              sync.Mutex
	record          kbPlacementRecord
	verifyHAOwner   bool
	view            atomic.Pointer[kbPlacementView]
	groupList       atomic.Pointer[kbGroupCheckedList]
	lastPrune       time.Time
	outcomeInstance string
	outcomeAck      uint64
	router          kbModelRouter
	issuer          string
	issueSeq        uint64

	lastGenerationAlert string
}

func newKBPlacement(s *Server, dir string) (*kbPlacement, error) {
	if err := ensureKBIngressDeliverySchema(s.currentSuper().db); err != nil {
		return nil, err
	}
	record, err := readKBPlacement(s.currentSuper().db)
	if err != nil {
		return nil, err
	}
	if record.Epoch == 0 {
		record = kbPlacementRecord{Epoch: 1, Stage: kbPlacementInit, LegacyTarget: s.currentSuper().kb.currentSettings().Machine}
		if s.ha == nil || s.ha.Role() != "standby" {
			if err := kbPutKV(s.currentSuper().db, kbPlacementKey, record); err != nil {
				return nil, err
			}
		}
	}
	p := &kbPlacement{
		host: s, record: record, sourceSecret: randomToken(), wake: make(chan struct{}, 1),
		local: &kbOwnerRuntime{root: filepath.Join(dir, "kb-runtime"), host: s, workbench: s.currentSuper().readKBWorkbenchDocs},
	}
	p.local.router = &p.router
	if s.ha != nil {
		p.verifyHAOwner = s.ha.kbNeedsVerification(record)
	}
	p.view.Store(&kbPlacementView{kbPlacementRecord: record, HAUnverified: p.verifyHAOwner, Status: kbStatusStarting})
	return p, nil
}

func (p *kbPlacement) log(what string, err error) {
	log.Printf("knowledge-base placement %s: %v", what, err)
}

func (p *kbPlacement) save(record kbPlacementRecord) error {
	if err := kbPutKV(p.host.currentSuper().db, kbPlacementKey, record); err != nil {
		return err
	}
	p.record = record
	return nil
}

func (p *kbPlacement) publish(status string, owner kbOwnerView) {
	last := p.view.Load()
	// Response is a fresh pointer on every local read; it never leaves the owner,
	// and comparing it would publish a change on every heartbeat.
	owner.Generation.Response = nil
	owner.ModelOutcomes = nil
	next := &kbPlacementView{kbPlacementRecord: p.record, HAUnverified: p.verifyHAOwner, Status: status, Owner: owner, LeaseUntil: owner.leaseUntil, Rev: last.Rev}
	if next.Status != last.Status || next.Owner.Rev != last.Owner.Rev || next.Owner.Generation != last.Owner.Generation ||
		next.Owner.Ingestion != last.Owner.Ingestion || next.Owner.Issue != last.Owner.Issue || next.Owner.Error != last.Owner.Error ||
		next.Machine != last.Machine || next.Epoch != last.Epoch || next.Stage != last.Stage || next.Error != last.Error {
		next.Rev++
		p.view.Store(next)
		if a, ok := next.generationAlert(); ok && a.ID != p.lastGenerationAlert {
			p.lastGenerationAlert = a.ID
			p.host.currentSuper().resourceAlertBecameVisible(a.Reason, a.ID, false)
		}
		p.host.currentSuper().kb.notifyChanged()
		return
	}
	p.view.Store(next)
}

func (p *kbPlacement) configuration(epoch uint64) kbOwnerConfig {
	settings := p.host.currentSuper().kb.currentSettings()
	if p.record.Machine == "" && p.record.LegacyTarget != "" {
		settings.Machine = p.record.LegacyTarget
	} else {
		settings.Machine = ""
	}
	if p.issuer == "" {
		p.issuer = randomToken()
	}
	p.issueSeq++
	cfg := kbOwnerConfig{
		Epoch: epoch, Settings: settings, Rules: p.host.currentSuper().kb.currentRules(),
		Issuer: p.issuer, IssueSeq: p.issueSeq,
		ModelOutcomeInstance: p.outcomeInstance, ModelOutcomeAck: p.outcomeAck,
	}
	if host := p.host.kbModelHost(); settings.Enabled && host != nil {
		if provider, key, ok := host.providerWithSecret(settings.ProviderID); ok {
			cfg.Provider = &provider
			cfg.Key = key
			// An older node cannot report which channel failed; it keeps the primary.
			if p.record.Machine == "" || p.host.herdr.SupportsKBModelRoute(p.record.Machine) {
				p.router.choose(host, &cfg)
			}
		}
	}
	if cfg.Route.ID == "" {
		p.router.reset()
	}
	cfg.GroupBlock, cfg.GroupRevision = p.groupBlock()
	if recovery := p.record.Recovery; recovery != nil {
		cfg.Recovery = &kbRecoveryBudget{ID: recovery.ID, Limit: recovery.Limit, Extended: recovery.Extended, Release: recovery.Releasing}
	}
	return cfg
}

// groupBlock is the owner's list, also while the switch is off, so that turning
// it on finds the entries checked. A damaged list is none; the settings page
// tells the owner. It is asked for every few seconds and slow to check.
func (p *kbPlacement) groupBlock() ([]kbGroupBlock, string) {
	last := p.groupList.Load()
	raw, err := kbKVString(p.host.currentSuper().db, kbGroupSettingsKey)
	if err != nil {
		p.log("group search settings", err)
	}
	if last != nil && (err != nil || last.raw == raw) {
		return last.block, last.revision
	}
	if err != nil {
		return nil, ""
	}
	list := &kbGroupCheckedList{raw: raw}
	if cfg, err := decodeKBGroupSettings(raw); err == nil {
		list.block, list.revision = cfg.Block, cfg.revision
	}
	p.groupList.Store(list)
	return list.block, list.revision
}

func (p *kbPlacement) notifyGroupBlock() {
	p.groupList.Store(nil)
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

type kbGroupCheckedList struct {
	revision string
	raw      string
	block    []kbGroupBlock
}

func (p *kbPlacement) run(ctx context.Context) {
	defer p.local.pause()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		before := p.view.Load().Status
		p.mu.Lock()
		err := p.step(ctx)
		p.mu.Unlock()
		if err != nil && ctx.Err() == nil && (before != "offline" || p.view.Load().Status != "offline") {
			p.log("reconcile", err)
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		case <-p.wake:
		}
	}
}

func (p *kbPlacement) step(ctx context.Context) error {
	if p.record.Stage == kbPlacementInit && p.record.Target == nil && !p.host.currentSuper().kb.currentSettings().Enabled {
		p.publish(kbStatusOff, kbOwnerView{})
		return nil
	}
	// Expired ingress only matters while the KB runs; a minute of slack is fine.
	held := p.record.Recovery != nil && !p.record.Recovery.Started
	if !held && !p.verifyHAOwner && p.host.currentSuper().kb.currentSettings().Enabled && time.Since(p.lastPrune) >= kbIngressPruneEvery {
		if err := p.pruneIngress(ctx); err != nil {
			return err
		}
		p.lastPrune = time.Now()
	}
	var err error
	switch p.record.Stage {
	case kbPlacementInit:
		err = p.initialize(ctx)
		if err == nil && p.record.Stage == kbPlacementCopy {
			return nil
		}
	case kbPlacementCopy:
		return p.copyToTarget(ctx)
	case kbPlacementActivate:
		return p.finishActivation(ctx)
	case kbPlacementResume:
		return p.resumeSource(ctx)
	case kbPlacementReady:
	default:
		err = errors.New("unknown KB placement stage")
	}
	if err != nil {
		p.publish(kbStatusError, kbOwnerView{Error: "知识库初始化失败，可重试"})
		return err
	}
	owner, err := p.refreshReady(ctx)
	if err != nil {
		return err
	}
	if recovery := p.record.Recovery; recovery != nil {
		meter := owner.Recovery
		if meter == nil || meter.ID != recovery.ID || meter.Release || meter.Limit != recovery.Limit || meter.Limit > 0 && meter.Used >= meter.Limit {
			return nil
		}
	}
	ctx, cancel := context.WithTimeout(ctx, kbHeartbeatTimeout)
	defer cancel()
	if owner.Status == kbStatusOn {
		if err := p.deliverIngress(ctx); err != nil {
			return err
		}
	}
	return p.cleanPrevious(ctx)
}

func (p *kbPlacement) observeRemoteModelOutcomes(owner kbOwnerView) {
	if p == nil || p.host == nil || p.host.currentSuper() == nil || owner.ModelOutcomeInstance == "" || len(owner.ModelOutcomes) == 0 {
		return
	}
	if p.outcomeInstance != owner.ModelOutcomeInstance {
		p.outcomeInstance = owner.ModelOutcomeInstance
		p.outcomeAck = 0
	}
	for _, ev := range owner.ModelOutcomes {
		if ev.Seq <= p.outcomeAck {
			continue
		}
		p.outcomeAck = ev.Seq
		out := smallModelOutcome{
			providerID:   ev.ProviderID,
			providerName: ev.ProviderName,
			model:        ev.Model,
			caller:       "知识库整理",
		}
		if ev.Failed {
			out.err = &smallModelRemoteError{safe: ev.SafeError, raw: ev.RawError, fault: ev.Fault}
		}
		if ev.local != nil && ev.Fault == nil {
			out = *ev.local
		}
		if ev.Fault != nil {
			p.poke() // the owner waits for this answer
		}
		if ev.Route != "" && !p.router.settle(p.host.kbModelHost(), ev.Route, &out) {
			continue
		}
		p.host.currentSuper().observeSmallModelOutcome(out)
	}
}

// publishUnavailable reports offline only when a remote owner could not be
// reached; a node that answered with an error status is online but failing.
func (p *kbPlacement) publishUnavailable(machine string, err error, offline kbOwnerView) {
	var statusErr *nodeStatusError
	if machine != "" && !errors.As(err, &statusErr) {
		p.publish("offline", offline)
		return
	}
	issue, message := kbOwnerProblem(err)
	if message == "" {
		message = "知识库暂不可用，可重试"
	}
	p.publish(kbStatusError, kbOwnerView{Issue: issue, Error: message})
}

func (p *kbPlacement) poke() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *kbPlacement) activate(ctx context.Context, machine string, request kbOwnerActivation) (kbOwnerView, error) {
	cfg := &request.Config
	var owner kbOwnerView
	var err error
	deadline := time.Now().Add(kbOwnerLease)
	if machine == "" {
		owner, err = p.local.activate(ctx, *cfg, request.Promote)
	} else {
		if cfg.Settings.Enabled {
			cfg.SourceGrant = p.sourceGrant(machine, cfg.Epoch)
		}
		err = p.nodeControl(ctx, machine, "activate", cfg.Epoch, request, &owner)
	}
	if err == nil && cfg.Settings.Enabled &&
		(owner.Status == kbStatusOn || (machine != "" && request.AsyncRefresh && owner.Status == kbStatusStarting)) {
		owner.leaseUntil = deadline
	}
	return owner, err
}

func (p *kbPlacement) client(machine string) (*http.Client, error) {
	if p.host.herdr == nil {
		return nil, errKBOwnerOffline
	}
	return p.host.herdr.Client(machine)
}

func kbOwnerRequest(ctx context.Context, method, path string, epoch uint64, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://node"+kbOwnerPath+path, body)
	if err != nil {
		return nil, err
	}
	setDualHeader(req.Header, kbEpochHeader, strconv.FormatUint(epoch, 10))
	return req, nil
}

func (p *kbPlacement) serveResource(w http.ResponseWriter, r *http.Request, _ http.HandlerFunc, agent bool) {
	if r.Pattern == "POST /api/kb/sources/forget" {
		if !p.host.humanLeaderAction(w, r) {
			return
		}
		p.serveForgetSource(w, r, func(w http.ResponseWriter, r *http.Request) {
			p.forwardResource(w, r, agent)
		})
		return
	}
	p.forwardResource(w, r, agent)
}

func (p *kbPlacement) forwardResource(w http.ResponseWriter, r *http.Request, agent bool) {
	view := p.view.Load()
	switch {
	case !p.host.currentSuper().kb.currentSettings().Enabled:
		writeJSON(w, http.StatusConflict, map[string]string{"error": kbOffText})
		return
	case view.HAUnverified:
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": errKBHAUnverified.Error(), "issue": "ha_check_failed"})
		return
	case view.Status == "offline":
		kbRuntimeError(w, errKBOwnerOffline)
		return
	case view.Stage != kbPlacementReady:
		kbRuntimeError(w, errKBOwnerMoving)
		return
	}
	master, device := p.host.identity(r)
	caller := kbResourceCaller{human: master || device != nil && device.Kind == "browser", internal: true}
	if agent {
		caller.internal = !p.host.kbCallerExternal(r)
	}
	if view.Machine == "" {
		p.local.serve(w, r, view.Epoch, caller)
		return
	}
	client, err := p.client(view.Machine)
	if err != nil {
		kbRuntimeError(w, errKBOwnerOffline)
		return
	}
	if id := r.PathValue("id"); id != "" && !validKBObjectRouteID(id) {
		http.NotFound(w, r)
		return
	}
	req, err := kbOwnerRequest(r.Context(), r.Method, "resource", view.Epoch, r.Body)
	if err != nil {
		kbRuntimeError(w, err)
		return
	}
	req.URL.RawQuery = r.URL.RawQuery
	setDualHeader(req.Header, kbOperationHeader, r.Pattern)
	setDualHeader(req.Header, kbObjectHeader, r.PathValue("id"))
	req.Header.Set("Content-Type", r.Header.Get("Content-Type"))
	switch {
	case caller.human && caller.internal:
		setDualHeader(req.Header, kbCallerHeader, "human")
	case caller.human:
		setDualHeader(req.Header, kbCallerHeader, "human-external")
	case caller.internal:
		setDualHeader(req.Header, kbCallerHeader, "internal")
	default:
		setDualHeader(req.Header, kbCallerHeader, "external")
	}
	resp, err := kbDoNode(client, req)
	if err != nil {
		kbRuntimeError(w, errKBOwnerOffline)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		kbRuntimeError(w, errors.New("unexpected redirect from knowledge-base node"))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
	w.WriteHeader(resp.StatusCode)
	if _, err := io.Copy(w, resp.Body); err != nil {
		p.log("relay resource response", err)
	}
}

func (p *kbPlacement) initialize(ctx context.Context) error {
	current, err := readKBPlacement(p.host.currentSuper().db)
	if err != nil {
		return err
	}
	if current.Stage != kbPlacementInit || current.haOwner() != p.record.haOwner() {
		return errors.New("知识库归属已变更，停止初始化")
	}
	if _, err := readKBOwnerRecord(p.local.livePath()); errors.Is(err, os.ErrNotExist) {
		if err := discardKBStage(p.local.stagePath()); err != nil {
			return err
		}
		if err := p.local.createStage(ctx, filepath.Join(p.host.currentSuper().dir, "herd.db")); err != nil {
			return err
		}
		// A dedicated DB may have created the tree while initializing schema.
		to := filepath.Join(p.local.stagePath(), kbRuntimeArchiveDir)
		if err := os.RemoveAll(to); err != nil {
			return err
		}
		if err := copyLegacyKBArchive(ctx, filepath.Join(p.host.currentSuper().dir, "kb"), to); err != nil {
			return err
		}
		if err := writeKBOwnerRecord(p.local.stagePath(), kbOwnerRecord{Epoch: p.record.Epoch, Frozen: true}); err != nil {
			return err
		}
		p.local.mu.Lock()
		err = p.local.promoteStageLocked(p.record.Epoch)
		p.local.mu.Unlock()
		if err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	owner, err := p.local.activate(ctx, p.configuration(p.record.Epoch), false)
	if err != nil {
		return err
	}
	if p.host.currentSuper().kb.currentSettings().Enabled && owner.Status != kbStatusOn {
		return errors.New("local knowledge-base did not start after import")
	}
	if err := p.cleanLegacyDB(p.host.currentSuper().db); err != nil {
		return err
	}
	record := p.record
	record.Stage = kbPlacementReady
	if record.Target != nil {
		record.Stage = kbPlacementCopy
	}
	return p.save(record)
}

func (p *kbPlacement) cleanLegacyDB(db *sql.DB) error {
	if err := seedLegacyKBSourcePermits(db); err != nil {
		return err
	}
	if err := clearLegacyKBData(db); err != nil {
		return err
	}
	return os.RemoveAll(filepath.Join(p.host.currentSuper().dir, "kb"))
}
