package duomu

import (
	"context"
	"errors"
	"net/http"
	"time"
)

type kbPlacementStatus struct {
	Epoch        uint64  `json:"epoch"`
	Issue        string  `json:"issue,omitempty"`
	HAWarning    string  `json:"ha_warning,omitempty"`
	Machine      string  `json:"machine"`
	Target       *string `json:"target,omitempty"`
	LegacyTarget string  `json:"legacy_target,omitempty"`
	State        string  `json:"state"`
	Error        string  `json:"error,omitempty"`
	SourceGaps   int64   `json:"source_gaps,omitempty"`
}

func (p *kbPlacement) uiStatus() kbPlacementStatus {
	return p.statusFor(p.view.Load())
}

func (p *kbPlacement) statusFor(view *kbPlacementView) kbPlacementStatus {
	state := "ready"
	machine, epoch := view.Machine, view.Epoch
	if view.Stage == kbPlacementActivate && view.Previous != nil {
		machine, epoch = view.Previous.Machine, view.Previous.Epoch
	}
	switch {
	case view.Status == "offline":
		state = "offline"
	case view.Stage == kbPlacementCopy || view.Stage == kbPlacementActivate || view.Stage == kbPlacementResume:
		state = "moving"
	case view.Error != "" || view.Status == kbStatusError:
		state = "error"
	}
	errText := view.Error
	if errText == "" {
		errText = view.Owner.Error
	}
	legacy := view.LegacyTarget
	if state == "error" && machine == "" && legacy == "" {
		// Historical settings may help locate a missing owner after failover.
		// They are only a hint, never authority to activate or move a catalog.
		legacy = p.host.currentSuper().kb.currentSettings().Machine
	}
	return kbPlacementStatus{
		Machine: machine, Epoch: epoch, Target: view.Target, LegacyTarget: legacy,
		State: state, Error: errText, Issue: view.Owner.Issue, SourceGaps: p.sourceGaps(), HAWarning: p.haWarning(),
	}
}

func (s *Server) moveKBMachine(w http.ResponseWriter, r *http.Request) {
	if !s.humanLeaderAction(w, r) {
		return
	}
	var input struct {
		Machine *string `json:"machine"`
	}
	if !decode(w, r, &input) {
		return
	}
	if input.Machine == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请选择知识库运行电脑"})
		return
	}
	if err := s.kbPlacement.requestMove(r.Context(), *input.Machine); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	s.getKBSettings(w, r)
}

func (p *kbPlacement) requestMove(ctx context.Context, target string) error {
	if err := p.lockReady(ctx); err != nil {
		return err
	}
	defer p.mu.Unlock()
	record := p.record
	if record.Recovery != nil {
		return errKBRecoveryActive
	}
	if p.verifyHAOwner {
		return errKBHAUnverified
	}
	if record.Stage != kbPlacementReady && record.Stage != kbPlacementInit {
		return errKBOwnerMoving
	}
	if target == record.Machine {
		record.LegacyTarget, record.Error, record.Target = "", "", nil
		if err := p.save(record); err != nil {
			return err
		}
		view := p.view.Load()
		p.publish(view.Status, view.Owner)
		p.poke()
		return nil
	}
	if target != "" {
		ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		resp, err := p.nodeResponse(ctx, target, http.MethodGet, "capability", 0, nil, "")
		if err != nil {
			if nodeErr := new(nodeStatusError); errors.As(err, &nodeErr) && nodeErr.Code == http.StatusNotFound {
				return errors.New("目标电脑需要升级 Duomu 才能运行知识库")
			}
			return errors.New("目标电脑离线或暂不可用")
		}
		resp.Body.Close()
	}
	record.Target, record.Error = &target, ""
	if record.Stage == kbPlacementReady {
		record.Stage = kbPlacementCopy
	}
	if err := p.save(record); err != nil {
		return err
	}
	p.publish("moving", kbOwnerView{})
	p.poke()
	return nil
}

func (p *kbPlacement) retryCurrent(ctx context.Context) error {
	view := p.view.Load()
	if view.Recovery != nil {
		return errKBRecoveryActive
	}
	if view.HAUnverified {
		return errKBHAUnverified
	}
	if view.Stage == kbPlacementInit && p.host.currentSuper().kb.currentSettings().Enabled {
		p.syncConfiguration(ctx)
		return nil
	}
	if view.Stage != kbPlacementReady {
		return errKBOwnerMoving
	}
	if view.Machine == "" {
		return p.local.retryGeneration(view.Epoch)
	}
	return p.nodeControl(ctx, view.Machine, "retry", view.Epoch, nil, nil)
}

// A heartbeat holding the controller lock is not a migration. Wait for
// that bounded operation, while actual moves remain immediately visible.
func (p *kbPlacement) lockReady(ctx context.Context) error {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		switch p.view.Load().Stage {
		case kbPlacementCopy, kbPlacementActivate, kbPlacementResume:
			return errKBOwnerMoving
		}
		if p.mu.TryLock() {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (p *kbPlacement) syncConfiguration(ctx context.Context) {
	p.poke()
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if err := p.lockReady(ctx); err != nil {
		return
	}
	defer p.mu.Unlock()
	var err error
	switch p.record.Stage {
	case kbPlacementReady:
		_, err = p.refreshReady(ctx)
	case kbPlacementInit:
		err = p.step(ctx)
	}
	if err != nil && ctx.Err() == nil {
		p.log("sync settings", err)
	}
}
