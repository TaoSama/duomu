package collie

import (
	"context"
	"errors"
	"net/http"
	"time"
)

type kbPlacementStatus struct {
	Machine      string  `json:"machine"`
	Target       *string `json:"target,omitempty"`
	LegacyTarget string  `json:"legacy_target,omitempty"`
	State        string  `json:"state"`
	Error        string  `json:"error,omitempty"`
	SourceGaps   int64   `json:"source_gaps,omitempty"`
}

func (p *kbPlacement) uiStatus() kbPlacementStatus {
	view := p.view.Load()
	state := "ready"
	machine := view.Machine
	if view.Stage == kbPlacementActivate && view.Previous != nil {
		machine = view.Previous.Machine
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
	return kbPlacementStatus{Machine: machine, Target: view.Target, LegacyTarget: view.LegacyTarget, State: state, Error: errText, SourceGaps: p.sourceGaps()}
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
	if !p.mu.TryLock() {
		return errKBOwnerMoving
	}
	defer p.mu.Unlock()
	record := p.record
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
		return nil
	}
	if target != "" {
		ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		resp, err := p.nodeResponse(ctx, target, http.MethodGet, "capability", 0, nil, "")
		if err != nil {
			if nodeErr := new(nodeStatusError); errors.As(err, &nodeErr) && nodeErr.Code == http.StatusNotFound {
				return errors.New("目标电脑需要升级 Collie 才能运行知识库")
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
	return nil
}

func (p *kbPlacement) retryCurrent(ctx context.Context) error {
	view := p.view.Load()
	if view.Stage != kbPlacementReady {
		return errKBOwnerMoving
	}
	if view.Machine == "" {
		return p.local.retryGeneration(view.Epoch)
	}
	return p.nodeControl(ctx, view.Machine, "retry", view.Epoch, nil, nil)
}
