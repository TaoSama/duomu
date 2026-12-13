package collie

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// This whole backfill surface is an approval-only ledger: plan/resume/stop
// record the human-authorized scope and its state, but no execution engine
// consumes those plans yet. A "running" state therefore means "approved and
// awaiting a future executor", never an in-progress data copy, and stop only
// moves the ledger to the resting/stopping state.
const kbHistoryApprovalOnly = true

const kbHistoryKey = "kb_history_state"

// History backfill states.
const (
	kbHistoryRunning  = "running"
	kbHistoryResting  = "resting"
	kbHistoryPaused   = "paused"
	kbHistoryStopping = "stopping"
	kbHistoryDone     = "done"
)

// kbHistoryPlan is one source's approved backfill scope. Widening read,
// switching on store or increasing days invalidates the approval and requires
// a fresh plan/resume approval.
type kbHistoryPlan struct {
	Source string `json:"source"`
	Read   bool   `json:"read"`
	Store  bool   `json:"store"`
	Days   int    `json:"days"`
}

type kbHistoryState struct {
	Status string                   `json:"status"`
	Plans  map[string]kbHistoryPlan `json:"plans"`
}

func loadKBHistory(db *sql.DB) (kbHistoryState, error) {
	state := kbHistoryState{Status: kbHistoryDone, Plans: map[string]kbHistoryPlan{}}
	raw, err := kbKVString(db, kbHistoryKey)
	if err != nil {
		return state, err
	}
	if raw == "" {
		return state, nil
	}
	if err := json.Unmarshal([]byte(raw), &state); err != nil {
		return state, fmt.Errorf("load history state: %w", err)
	}
	if state.Plans == nil {
		state.Plans = map[string]kbHistoryPlan{}
	}
	return state, nil
}

// planBackfill validates and stores a plan without starting it.
func (e *kbEngine) kbPlanBackfill(plans []kbHistoryPlan) (kbHistoryState, error) {
	if !e.isOn() {
		return kbHistoryState{}, errKBOff
	}
	state, err := loadKBHistory(e.db)
	if err != nil {
		return state, err
	}
	next := map[string]kbHistoryPlan{}
	for _, p := range plans {
		if p.Source == "" {
			return state, errors.New("回填计划缺少来源")
		}
		if p.Days < 0 || p.Days > kbRetentionDaysMax {
			return state, fmt.Errorf("来源 %s 的天数不合法", p.Source)
		}
		next[p.Source] = p
	}
	state.Plans = next
	state.Status = kbHistoryPaused
	return state, e.saveKBHistory(state)
}

// kbResumeBackfill starts or resumes. A requested scope wider than the
// approved plan is rejected so a widened read can never run silently.
func (e *kbEngine) kbResumeBackfill(requests map[string]kbHistoryPlan) (kbHistoryState, error) {
	if !e.isOn() {
		return kbHistoryState{}, errKBOff
	}
	state, err := loadKBHistory(e.db)
	if err != nil {
		return state, err
	}
	if len(state.Plans) == 0 {
		return state, errors.New("还没有获批的回填计划，先创建计划")
	}
	for source, req := range requests {
		approved, ok := state.Plans[source]
		if !ok {
			return state, fmt.Errorf("来源 %s 不在获批计划内", source)
		}
		if req.Read && !approved.Read {
			return state, fmt.Errorf("来源 %s 扩大了读取范围，需要重新批准", source)
		}
		if req.Store && !approved.Store {
			return state, fmt.Errorf("来源 %s 请求保存未批准的内容，需要重新批准", source)
		}
		if req.Days > approved.Days {
			return state, fmt.Errorf("来源 %s 扩大了回填天数，需要重新批准", source)
		}
	}
	if state.Status == kbHistoryRunning {
		return state, nil
	}
	state.Status = kbHistoryRunning
	return state, e.saveKBHistory(state)
}

func (e *kbEngine) kbStopBackfill() (kbHistoryState, error) {
	state, err := loadKBHistory(e.db)
	if err != nil {
		return state, err
	}
	if state.Status == kbHistoryRunning {
		state.Status = kbHistoryStopping
	}
	return state, e.saveKBHistory(state)
}

func (e *kbEngine) saveKBHistory(state kbHistoryState) error {
	return kbPutKV(e.db, kbHistoryKey, state)
}
