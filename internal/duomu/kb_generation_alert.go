package duomu

import (
	"fmt"
	"time"
)

const (
	kbGenerationAlertKind  = "kb_generation"
	kbGenerationAlertDelay = 5 * time.Minute
	// Longer than the longest normal job retry interval (eight minutes).
	kbGenerationQuietPeriod = 15 * time.Minute
)

// Observe settled jobs only. The existing per-job retry schedule owns all
// backoff and terminal decisions. This state never gates delivery or execution.
type kbGenerationFailures struct {
	first, last time.Time
	lateJob     string
	code        string
}

func (e *kbEngine) observeGeneration(id, code string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	f := &e.generationFailures
	now := e.clock()
	switch {
	case code == "":
		*f = kbGenerationFailures{}
	case f.first.IsZero() || now.Before(f.last) || now.Sub(f.last) > kbGenerationQuietPeriod:
		*f = kbGenerationFailures{first: now, last: now}
	default:
		f.last = now
		// Require two distinct failures after the grace period. A lone
		// bad job remaining after a short outage must not keep it alive.
		if now.Sub(f.first) < kbGenerationAlertDelay {
			return
		}
		if f.lateJob == "" {
			f.lateJob = id
		} else if id != f.lateJob {
			f.code = code
		}
	}
}

func (e *kbEngine) generationWarning() (int64, string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	f := e.generationFailures
	if f.code == "" || e.clock().Sub(f.last) > kbGenerationQuietPeriod {
		return 0, ""
	}
	return f.first.Unix(), fmt.Sprintf("知识库整理持续失败（%s），新消息入库不受此错误影响。请检查整理模型和任务错误。", f.code)
}

func (v *kbPlacementView) generationAlert() (resourceAlertView, bool) {
	if v == nil || v.Status != kbStatusOn || v.Owner.Generation.WarningSince == 0 {
		return resourceAlertView{}, false
	}
	since := v.Owner.Generation.WarningSince
	return resourceAlertView{
		ID:        fmt.Sprintf("%s:%d:%d", kbGenerationAlertKind, v.Epoch, since),
		MachineID: orStr(v.Machine, "hub"), Machine: orStr(v.Machine, "hub"),
		Kind: kbGenerationAlertKind, Severity: "warning", Summary: "知识库整理持续失败",
		Reason: v.Owner.Error, Since: time.Unix(since, 0),
	}, true
}

func (sp *Super) kbGenerationAlert() (resourceAlertView, bool) {
	if sp.s == nil || sp.s.kbPlacement == nil {
		return resourceAlertView{}, false
	}
	return sp.s.kbPlacement.view.Load().generationAlert()
}
