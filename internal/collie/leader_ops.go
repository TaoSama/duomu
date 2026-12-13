package collie

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode"
)

const (
	leaderProceed = "继续"
	leaderExtend  = "延长 240 分钟"
	leaderStop    = "停止任务"
)

func leaderTextOK(text string) bool {
	return strings.TrimSpace(text) != "" && strings.IndexFunc(text, func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\t'
	}) < 0
}

func (sp *Super) leaderLaunchArgs(run leaderRun) []string {
	args := withBypass(modelArgs(run.Kind, run.Model, run.Effort), run.Kind, run.Ask)
	m, err := sp.s.herdr.machine(run.Machine)
	if err != nil {
		return args
	}
	bin := sp.machineBin(m)
	cmd := shellQuote(bin)
	switch run.Kind {
	case "claude":
		// herdr rejects agent.start args containing embedded newlines.
		brief := leaderSingleLineBrief(cmd, run.ID, run.Parent != "", run.Primitive == "/loop", run.Primitive != "/ultracode")
		return append(args, "--append-system-prompt", brief, "--allowedTools", strings.Join(collieAllow(bin), ","))
	case "codex":
		brief := leaderBrief(cmd, run.ID, run.Parent != "", run.Primitive == "/loop", run.Primitive != "/ultracode")
		b, err := json.Marshal(brief)
		if err != nil {
			log.Printf("encode Leader session instructions: %v", err)
			return args
		}
		return append(args, "--no-daemon", "-c", "developer_instructions="+string(b))
	}
	return args
}

func (sp *Super) leaderReportLocked(run leaderRun, op leaderOp, text string) error {
	text = clip(strings.TrimSpace(text), 4000)
	run.Report, op.State = text, "confirmed"
	if run.Parent != "" {
		op.Target, op.State = run.Parent, "prepared"
		label := run.Label
		if label == "" {
			label = run.Name
		}
		op.Text = fmt.Sprintf("子会话 %s（%s）回报：\n%s", label, run.MachineName, text)
	} else if reason, blocked := strings.CutPrefix(text, "BLOCKED:"); blocked && strings.TrimSpace(reason) != "" && run.Decision == "" {
		return sp.newLeaderDecisionLocked(run, &op, "blocked", strings.TrimSpace(reason), leaderProceed)
	}
	if proof, done := strings.CutPrefix(text, "DONE:"); done && strings.TrimSpace(proof) != "" && run.Decision == "" &&
		(run.Parent != "" || run.Primitive != "/loop" && (run.State == "running" || run.State == "uncertain" || run.State == "activating") && !sp.leaderHasUnfinishedChildrenLocked(run.ID)) {
		run.State = "completed"
	}
	return sp.saveLeaderLocked(&run, &op)
}

func (sp *Super) leaderHasUnfinishedChildrenLocked(parent string) bool {
	for _, child := range sp.leaders.runs {
		if child.Parent == parent && child.State != "stopped" && child.State != "completed" {
			return true
		}
	}
	return false
}

func (sp *Super) newLeaderDecisionLocked(run leaderRun, op *leaderOp, kind, reason, proceed string) error {
	e := &Entry{ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, At: time.Now(), Ref: run.ID, Tone: "leader-decision",
		Text: run.Title + "\n\n" + reason, Options: []string{proceed, leaderStop}}
	run.Decision, run.DecisionType, run.DecisionFrom, run.State = e.ID, kind, run.State, "waiting_human"
	return sp.saveLeaderLocked(&run, op, e)
}

func (sp *Super) tickLeaderDecisionsLocked() {
	now := time.Now()
	for _, run := range sp.leaders.runs {
		if run.Role != "leader" || run.Decision != "" || now.Before(run.Deadline) || sp.leaders.busy[run.ID] {
			continue
		}
		switch run.State {
		case "creating", "booting", "ready", "activating", "running", "uncertain":
			if err := sp.newLeaderDecisionLocked(run, nil, "expired", "已运行 240 分钟，请确认是否继续。", leaderExtend); err != nil {
				log.Printf("save Leader review: %v", err)
			}
		}
	}
}

func (sp *Super) tickLeaderOpsLocked(ctx context.Context) {
	var ops []leaderOp
	err := loadRows(sp.db, `SELECT data FROM leader_ops WHERE json_extract(data,'$.target') <> ''
		AND json_extract(data,'$.state') IN ('prepared','sending') ORDER BY rowid`, func(op *leaderOp) { ops = append(ops, *op) })
	if err != nil {
		log.Printf("load Leader operations: %v", err)
		return
	}
	for _, op := range ops {
		run := sp.leaders.runs[op.Target]
		if sp.leaders.busy[run.ID] {
			continue
		}
		if op.State == "sending" || leaderRevoked(run) || leaderRevoked(sp.leaders.runs[run.RootID]) {
			op.State = "uncertain"
			if err := sp.saveLeaderLocked(nil, &op); err != nil {
				log.Printf("reconcile Leader operation: %v", err)
			}
			continue
		}
		if op.Action == "send" && !leaderCanDispatch(sp.leaders.runs[run.RootID], sp.leaders.settings.Enabled) {
			continue
		}
		if run.Pane == "" || run.State == "booting" || run.State == "ready" || run.State == "activating" {
			continue
		}
		// A due receipt reconciliation claims this run later in tickLeaders.
		// Do not let a prepared report consume the read slot first.
		if run.State == "uncertain" && sp.leaderRecheckDueLocked(run, time.Now()) {
			continue
		}
		sp.leaders.busy[run.ID] = true
		go sp.deliverLeaderOp(ctx, run, op)
	}
}

func (sp *Super) deliverLeaderOp(parent context.Context, run leaderRun, op leaderOp) {
	defer sp.releaseLeaderIO(run.ID)
	ctx, cancel := context.WithTimeout(parent, leaderActivationWindow)
	defer cancel()
	h := sp.s.herdr
	look, _, ok := h.lookPrompt(ctx, run.Pane, "")
	if !ok || (look.status != "idle" && look.status != "done") || !h.leaderEmptyInput(ctx, run.Pane, run.Kind) || h.ScreenAsks(ctx, run.Pane) {
		return
	}
	if !sp.beginLeaderDelivery(op, run) {
		return
	}
	var receipt deliveryReceipt
	if err := h.prompt(ctx, run.Pane, op.Text, "", &receipt); err != nil {
		op.State, op.Receipt = "uncertain", "待核实消息是否送达"
		log.Printf("Leader %s operation %s: %v", run.ID, op.Action, err)
	} else {
		op.State, op.Receipt = "confirmed", "已送进会话"
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if err := sp.saveLeaderLocked(nil, &op); err != nil {
		log.Printf("save Leader operation receipt: %v", err)
	}
}

func (sp *Super) beginLeaderDelivery(op leaderOp, run leaderRun) bool {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	current := sp.leaders.runs[run.ID]
	root := sp.leaders.runs[run.RootID]
	if leaderRevoked(current) || leaderRevoked(root) || current.Pane != run.Pane ||
		(op.Action == "send" && !leaderCanDispatch(root, sp.leaders.settings.Enabled)) {
		return false
	}
	op.State = "sending"
	if err := sp.saveLeaderLocked(nil, &op); err != nil {
		log.Printf("save Leader operation intent: %v", err)
		return false
	}
	return true
}
