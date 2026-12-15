package duomu

import (
	"log"
	"time"
)

const (
	// workerHardQuotaRule is the confirmation key gating a hard-quota terminal
	// abort through the short re-scan window, so a quota line that scrolls past
	// within one tick never kills a live worker.
	workerHardQuotaRule = "hard-quota"

	defaultAuthWallConfirmDelay = 2500 * time.Millisecond
	authWallPendingStaleWindow  = 15 * time.Second
)

// authWallPendingHit is a first-pass terminal wall candidate waiting for a
// second read to confirm it is still pinned.
type authWallPendingHit struct {
	paneID  string
	rule    string
	firstAt time.Time
	lastAt  time.Time
}

// confirmAuthWall enforces a short re-scan confirmation window on live running
// sessions before stopping a worker, so transient tool or search output that
// scrolls off within a tick never triggers a false kill. A negative
// authWallConfirmDelay disables the gate (tests only).
func (sp *Super) confirmAuthWall(targetKey, paneID, rule string, now time.Time) bool {
	if sp == nil {
		return true
	}
	delay := sp.authWallConfirmDelay
	if delay < 0 {
		return true
	}
	if delay == 0 {
		delay = defaultAuthWallConfirmDelay
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.authWallPending == nil {
		sp.authWallPending = map[string]authWallPendingHit{}
	}
	prev, ok := sp.authWallPending[targetKey]
	if !ok || prev.paneID != paneID || prev.rule != rule || now.Sub(prev.lastAt) > authWallPendingStaleWindow {
		sp.authWallPending[targetKey] = authWallPendingHit{paneID: paneID, rule: rule, firstAt: now, lastAt: now}
		log.Printf("auth-wall candidate on %s (pane=%s rule=%s); awaiting %.1fs re-scan confirmation", targetKey, paneID, rule, delay.Seconds())
		return false
	}
	if now.Sub(prev.firstAt) < delay {
		prev.lastAt = now
		sp.authWallPending[targetKey] = prev
		return false
	}
	delete(sp.authWallPending, targetKey)
	return true
}

func (sp *Super) clearAuthWallPending(targetKey string) {
	if sp == nil || targetKey == "" {
		return
	}
	sp.mu.Lock()
	delete(sp.authWallPending, targetKey)
	sp.mu.Unlock()
}
