package duomu

import (
	"context"
	"time"
)

// A login read is evidence only for the Router and revocation version that
// were current when the read began.
type routerLoginObservation struct {
	pane, workspace, session, kind string
	machine, name                  string
	launchGen, revokeSeq           uint64
	cacheGen, epoch                uint64
}

func (observation routerLoginObservation) forAgent(a agentDetail) routerLoginObservation {
	if observation.pane != a.PaneID || observation.workspace != a.WorkspaceID ||
		observation.kind != normalizeAuthKind(deref(a.Agent)) || a.Status != "blocked" ||
		observation.session != workerAgentSession(Agent{Session: a.Session}) {
		return routerLoginObservation{}
	}
	return observation
}

func sameRouterLoginAgent(a, b liveAgent) bool {
	return a.Pane == b.Pane && a.WorkspaceID == b.WorkspaceID &&
		a.Session == b.Session && a.Kind == b.Kind
}

func (sp *Super) routerLoginObservationLocked(pane string) routerLoginObservation {
	a, ok := sp.cachedRouterLiveLocked(time.Now())
	if !ok || a.Pane != pane || a.Status != "blocked" || sp.listedRouterPaneLocked() != pane ||
		sp.routerStartupCancelled || sp.routerRestarting || sp.routerLaunching || sp.routerSwitch != nil ||
		sp.handover != nil || sp.dream != nil || sp.routerBusySendingLocked() {
		return routerLoginObservation{}
	}
	c := sp.lastRouterLive
	return routerLoginObservation{
		pane: pane, workspace: a.WorkspaceID, session: a.Session, kind: normalizeAuthKind(a.Kind),
		machine: c.machine, name: c.name, launchGen: sp.routerLaunchGen,
		revokeSeq: sp.routerLoginRevokeSeq, cacheGen: c.gen, epoch: c.epoch,
	}
}

func (s *Server) observeRouterLogin(pane string) routerLoginObservation {
	curSup := s.currentSuper()
	if curSup == nil {
		return routerLoginObservation{}
	}
	sp := curSup
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.routerLoginObservationLocked(pane)
}

func (s *Server) readApprovalScreen(ctx context.Context, pane string, observation routerLoginObservation) (string, error) {
	if observation.pane != "" {
		// Do not join a read that may have started before this observation.
		return s.herdr.readAsk(ctx, pane, s.herdr.ReadFresh)
	}
	return s.herdr.ReadAsk(ctx, pane)
}

func (s *Server) invalidateRouterLoginForDialogWrite(pane string) {
	curSup := s.currentSuper()
	if curSup == nil {
		return
	}
	sp := curSup
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.clearRouterConfirmedLoginLocked(pane)
}
