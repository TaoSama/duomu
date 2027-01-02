package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"time"
)

// A drill goes to the standby, checks it, stays there for a moment and comes
// back without anybody asking for it. The primary runs it and saves how far it
// is, so it goes on after a restart. It switches as a person would: nothing here
// starts or stops writes, or goes on against what a switch says.
const (
	haDrillPath      = "/api/ha/drill"
	haDrillStay      = 30 * time.Second
	haDrillNodesWait = 90 * time.Second // for the computers to connect again
	haDrillPoll      = time.Second
	haDrillRetry     = 10 * time.Second
	haDrillRetrySlow = time.Minute
	haDrillTries     = 3 // to come back, each of which stops the writes for a moment
)

// The stages of a drill. From "check" on it is at the standby.
const (
	haDrillGo        = "go"
	haDrillCheck     = "check"
	haDrillStaying   = "stay"
	haDrillBack      = "back"
	haDrillCheckBack = "check_back"
	haDrillDone      = "done"
	haDrillStopped   = "stopped" // still at the standby, or it is unclear
)

// Why a drill did not start or pass. The page has the words.
const (
	haDrillAI          = "ai"
	haDrillUpgrade     = "upgrade"
	haDrillBehind      = "behind"
	haDrillUnreachable = "unreachable"
	haDrillNotWriting  = "not_writing"
	haDrillNodes       = "nodes"
	haDrillSwitch      = "switch"
	haDrillUnclear     = "unclear"
)

type HADrill struct {
	Stage     string    `json:"stage"`
	Went      bool      `json:"went"` // the standby has taken writes
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at,omitzero"`
	StayUntil time.Time `json:"stay_until,omitzero"`
	RetryFrom time.Time `json:"retry_from,omitzero"` // the standby has not answered since
	Tries     int       `json:"tries,omitempty"`
	Reason    string    `json:"reason,omitempty"`
	Nodes     int       `json:"nodes"` // connected at the start
	Missing   int       `json:"missing,omitempty"`
	GoMS      int64     `json:"go_ms,omitempty"` // without writes
	BackMS    int64     `json:"back_ms,omitempty"`
	// Only in a status. LeftMS is as long as the last ones took.
	LeftMS  int64 `json:"left_ms,omitempty"`
	StayMS  int64 `json:"stay_ms,omitempty"`  // until it leaves the standby
	RetryMS int64 `json:"retry_ms,omitempty"` // since RetryFrom
}

func (d *HADrill) running() bool {
	return d != nil && d.Stage != haDrillDone && d.Stage != haDrillStopped
}

type haDrillRefused struct{ reason string }

func (e haDrillRefused) Error() string { return "the drill does not start: " + e.reason }

// startDrill returns once the drill is under way.
func (m *haManager) startDrill(ctx context.Context) error {
	if !m.switchMu.TryLock() {
		return errHASwitchBusy
	}
	err := m.reserveDrill(ctx)
	m.switchMu.Unlock()
	if err != nil {
		return err
	}
	go m.runDrill(context.WithoutCancel(ctx))
	return nil
}

func (m *haManager) reserveDrill(ctx context.Context) error {
	if err := m.mayDrill(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.drill.running() {
		return errHASwitchBusy
	}
	before := m.drill
	m.drill = &HADrill{Stage: haDrillGo, StartedAt: m.now(), Nodes: m.connectedNodes()}
	if err := m.saveLocalStateLocked(); err != nil {
		m.drill = before
		return err
	}
	return nil
}

func (m *haManager) mayDrill(ctx context.Context) error {
	if !m.AcceptsBusinessWrites() {
		return errors.New("already running on standby")
	}
	standby, ok := m.activeWarm()
	switch {
	case !ok:
		return errHANoWarmActive
	case !standby.Reachable:
		return haDrillRefused{haDrillUnreachable}
	case !standby.caughtUp():
		return haDrillRefused{haDrillBehind}
	case m.srv == nil:
		return nil
	case m.srv.upgradeRunning():
		return haDrillRefused{haDrillUpgrade}
	}
	busy, err := m.srv.currentSuper().aiWorkRunning(ctx)
	if err == nil && busy {
		err = haDrillRefused{haDrillAI}
	}
	return err
}

// forgetDrill drops how the last one ended, as another switch starts.
func (m *haManager) forgetDrill() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.drill.running() {
		m.drill = nil
	}
}

func (m *haManager) connectedNodes() int {
	if m.srv == nil {
		return 0
	}
	return m.srv.herdr.OnlineRemoteCount()
}

// setDrill saves what change does. A drill that cannot be saved goes on: after a
// restart it would be at an earlier stage, from which it comes back as well.
func (m *haManager) setDrill(change func(*HADrill)) HADrill {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := *m.drill // a status may have the old one
	change(&d)
	if !d.running() {
		d.EndedAt = m.now()
	}
	m.drill = &d
	if err := m.saveLocalStateLocked(); err != nil {
		log.Printf("ha: save the drill: %v", err)
	}
	return d
}

// resumeDrill goes on with the one that a restart broke off.
func (m *haManager) resumeDrill(ctx context.Context) {
	m.mu.RLock()
	d := m.drill
	m.mu.RUnlock()
	if !d.running() {
		return
	}
	if d.Stage == haDrillGo { // it may have come to nothing, or half way
		m.setDrill(func(d *HADrill) { m.drillLeftLocked(d, false) })
	} else if d.Stage == haDrillBack && m.AcceptsBusinessWrites() {
		// Failback completed across an in-place exec and resumed before resumeDrill.
		m.setDrill(func(d *HADrill) {
			d.Stage, d.RetryFrom = haDrillCheckBack, time.Time{}
			d.BackMS = m.timings["failback"].StoppedMS
		})
	} else if m.drillUnclear() {
		m.setDrill(func(d *HADrill) {
			d.Stage, d.Reason, d.RetryFrom = haDrillStopped, haDrillUnclear, time.Time{}
		})
	}
	go m.runDrill(ctx)
}

func (m *haManager) runDrill(ctx context.Context) {
	m.mu.RLock()
	d := *m.drill
	m.mu.RUnlock()
	log.Printf("ha: drill at stage %q", d.Stage)
	for d.running() && ctx.Err() == nil {
		switch d.Stage {
		case haDrillGo:
			d = m.drillGo(ctx)
		case haDrillCheckBack:
			missing := m.waitNodes(ctx, d.Nodes, func() (int, bool) { return m.connectedNodes(), true })
			d = m.setDrill(func(d *HADrill) {
				d.Stage = haDrillDone
				if missing > 0 && d.Reason == "" {
					d.Reason, d.Missing = haDrillNodes, missing
				}
			})
		default:
			d = m.drillBack(ctx)
		}
	}
	log.Printf("ha: drill ended at stage %q, reason %q", d.Stage, d.Reason)
}

func (m *haManager) drillGo(ctx context.Context) HADrill {
	_, err := m.triggerFailoverWithOp(ctx, "drill", "", true, nil, nil)
	if err != nil {
		log.Printf("ha: the drill did not get to the standby: %v", err)
	}
	return m.setDrill(func(d *HADrill) { m.drillLeftLocked(d, err == nil) })
}

func (m *haManager) drillUnclearLocked() bool {
	if m.configLost || m.role == "unknown" || m.bootLoadErr != "" {
		return true
	}
	if m.failover.State != "uncertain" {
		return false
	}
	if m.failover.StandbyRole == "unknown" {
		return true
	}
	return isPromoteSentPending(m.cfg.Pending) && m.failover.StandbyRole != "" && m.failover.StandbyRole != "primary"
}

func (m *haManager) drillUnclear() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.drillUnclearLocked()
}

func (m *haManager) drillLeftLocked(d *HADrill, there bool) {
	switch {
	case there:
		d.Stage, d.Went = haDrillCheck, true
		d.GoMS = m.timings["drill"].StoppedMS
		d.StayUntil = m.now().Add(m.drillStay)
	case m.acceptsBusinessWritesLocked():
		d.Stage, d.Reason = haDrillDone, haDrillSwitch
	case m.drillUnclearLocked():
		// nextOfSwitch could not prove peer state (e.g. promote was sent and
		// standby answered unknown / possible rollback). Stop immediately with
		// a clear reason rather than auto-failing back or looping.
		d.Stage, d.Reason, d.RetryFrom = haDrillStopped, haDrillUnclear, time.Time{}
	default: // the way back finds out what happened
		d.Stage, d.Reason = haDrillBack, haDrillSwitch
	}
}

// drillBack prepares the way back while the drill checks the standby and stays,
// so the data has been sent by then.
func (m *haManager) drillBack(ctx context.Context) HADrill {
	if m.AcceptsBusinessWrites() {
		return m.setDrill(func(d *HADrill) {
			d.Stage, d.RetryFrom = haDrillCheckBack, time.Time{}
			d.BackMS = m.timings["failback"].StoppedMS
		})
	}
	checkCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ready := make(chan struct{})
	go func() {
		defer close(ready)
		m.drillCheckAndStay(checkCtx)
	}()
	_, err := m.triggerFailoverWithOp(ctx, "failback", "", true, ready, nil)
	cancel()
	<-ready
	if m.AcceptsBusinessWrites() {
		return m.setDrill(func(d *HADrill) {
			d.Stage, d.RetryFrom = haDrillCheckBack, time.Time{}
			d.BackMS = m.timings["failback"].StoppedMS
		})
	}
	log.Printf("ha: the drill did not get back: %v", err)
	d := m.setDrill(m.drillFailed(ctx, err))
	if d.running() {
		wait := haDrillRetry
		if !d.RetryFrom.IsZero() && m.now().Sub(d.RetryFrom) > haTransferTimeout {
			wait = haDrillRetrySlow
		}
		if err := sleepCtx(ctx, wait); err != nil {
			return d // runDrill stops when its context is canceled
		}
	}
	return d
}

func (m *haManager) drillFailed(ctx context.Context, err error) func(*HADrill) {
	if errors.Is(err, errHAStateUnknown) || errors.Is(err, errHAConfigLost) || errors.Is(err, errHABootLoadFailed) {
		return func(d *HADrill) {
			d.RetryFrom = time.Time{}
			d.Stage, d.Reason = haDrillStopped, haDrillUnclear
		}
	}
	ph, reached := m.askStandby(context.WithoutCancel(ctx))
	return func(d *HADrill) {
		switch {
		case errors.Is(err, errHASwitchBusy) || errors.Is(err, context.Canceled):
		case !reached:
			if d.RetryFrom.IsZero() {
				d.RetryFrom = m.now()
			}
		default:
			d.RetryFrom = time.Time{}
			if d.Tries++; d.Tries >= haDrillTries {
				d.Stage, d.Reason = haDrillStopped, haDrillSwitch
				if ph.Role != "primary" {
					d.Reason = haDrillUnclear
				}
			}
		}
	}
}

func (m *haManager) askStandby(ctx context.Context) (ph peerHealthPayload, reached bool) {
	standby, ok := m.activeWarm()
	if !ok {
		return ph, false
	}
	ctx, cancel := context.WithTimeout(ctx, haClaimTimeout)
	defer cancel()
	ph, _, err := m.queryConfirmedPeerHealth(ctx, standby)
	return ph, err == nil
}

// drillCheckAndStay returns when the drill may go back.
func (m *haManager) drillCheckAndStay(ctx context.Context) {
	m.mu.RLock()
	d := *m.drill
	m.mu.RUnlock()
	if d.Stage == haDrillCheck {
		var ph peerHealthPayload
		var reached bool
		missing := m.waitNodes(ctx, d.Nodes, func() (int, bool) {
			ph, reached = m.askStandby(ctx)
			return ph.ConnectedNodes, reached && ph.Role == "primary"
		})
		if ctx.Err() != nil {
			return
		}
		d = m.setDrill(func(d *HADrill) {
			d.Stage = haDrillStaying
			switch {
			case !reached:
				d.Reason = haDrillUnreachable
			case ph.Role != "primary":
				d.Reason = haDrillNotWriting
			case missing > 0:
				d.Reason, d.Missing = haDrillNodes, missing
			}
		})
	}
	if d.Stage == haDrillStaying {
		if d.Reason == "" {
			if sleepCtx(ctx, d.StayUntil.Sub(m.now())) != nil {
				return
			}
		}
		m.setDrill(func(d *HADrill) { d.Stage = haDrillBack })
	}
}

// waitNodes returns how many of the computers are not connected in the end.
func (m *haManager) waitNodes(ctx context.Context, want int, connected func() (n int, ok bool)) int {
	for end := time.Now().Add(m.drillNodesWait); ; {
		n, ok := connected()
		if ok && n >= want || !time.Now().Before(end) {
			return max(0, want-n)
		}
		if sleepCtx(ctx, haDrillPoll) != nil {
			return 0
		}
	}
}

// drillStatusLocked adds the times that a page shows.
func (m *haManager) drillStatusLocked() *HADrill {
	if m.drill == nil {
		return nil
	}
	d := *m.drill
	if !d.running() { // how it ended, unless it is no longer so
		if m.acceptsBusinessWritesLocked() == (d.Stage == haDrillStopped) {
			return nil
		}
		return &d
	}
	if !d.RetryFrom.IsZero() {
		d.RetryMS = max(1, m.now().Sub(d.RetryFrom).Milliseconds())
	}
	if d.RetryMS > 0 || d.Tries > 0 {
		return &d
	}
	there, back := m.timings["drill"], m.timings["failback"].TotalMS
	// At the standby it prepares the way back, which took this long on the way there.
	atStandby := m.drillStay
	for _, s := range there.Steps {
		if s.Name == "prepare" {
			atStandby = max(atStandby, time.Duration(s.MS)*time.Millisecond)
		}
	}
	arrived := d.StartedAt.Add(time.Duration(there.TotalMS) * time.Millisecond)
	if !d.StayUntil.IsZero() {
		arrived = d.StayUntil.Add(-m.drillStay)
		d.StayMS = max(1, arrived.Add(atStandby).Sub(m.now()).Milliseconds())
	}
	if there.TotalMS > 0 && back > 0 { // the way back is timed from when it starts to prepare
		end := arrived.Add(max(m.drillStay, time.Duration(back)*time.Millisecond))
		d.LeftMS = max(1, end.Sub(m.now()).Milliseconds())
	}
	return &d
}

func (s *Server) haStartDrill(w http.ResponseWriter, r *http.Request) {
	ha := s.ensureHA()
	var refused haDrillRefused
	switch err := ha.startDrill(r.Context()); {
	case errors.As(err, &refused):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "drill_refused", "reason": refused.reason})
	case err != nil:
		writeHAError(w, err)
	default:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": ha.Status()})
	}
}

func (s *Server) upgradeRunning() bool {
	l := &s.upgradeRun
	l.mu.Lock()
	defer l.mu.Unlock()
	s.loadUpgradeRunLocked()
	return l.heldLocked(s.restartNow())
}

// aiWorkRunning tells whether stopping the writes now would cut an /ai request or
// a message on its way out, by the same rules as a restart in deploy_fleet.py.
func (sp *Super) aiWorkRunning(ctx context.Context) (bool, error) {
	if sp == nil || sp.db == nil {
		return false, nil
	}
	sp.mu.Lock()
	for _, w := range sp.st.Workers {
		if _, _, conv := channelOf(w.Thread); conv && !w.Ended && !w.Stopped && !w.Hibernated && w.Status != "idle" && w.Status != "done" {
			sp.mu.Unlock()
			return true, nil
		}
	}
	sp.mu.Unlock()
	var n int
	err := sp.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM triggers WHERE status = 'held') +
		(SELECT count(*) FROM inbox_drafts WHERE status = 'pending') +
		(SELECT count(*) FROM ext_outbox WHERE state = 'pending')`).Scan(&n)
	if err != nil || n > 0 {
		return n > 0, err
	}
	rows, err := sp.db.QueryContext(ctx, `SELECT data FROM ext_convs WHERE instr(data, '"confirm') > 0`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var data []byte
		var conv InboxConv
		if err := rows.Scan(&data); err != nil {
			return false, err
		}
		if err := json.Unmarshal(data, &conv); err != nil {
			return false, err
		}
		for _, topic := range conv.askTopics() {
			ask := conv.askOf(topic)
			if ask.running() || slices.ContainsFunc(ask.Confirms, func(c ownerConfirm) bool { return c.Approved }) {
				return true, nil
			}
		}
	}
	return false, rows.Err()
}
