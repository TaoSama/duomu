package duomu

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"
)

// Without an arbiter only a person can tell that the primary is off. What they
// confirm holds for the state of that moment, but the request may arrive much
// later. So the page first gets a ticket from the standby, then asks, and sends
// the ticket with the answer. It is good for one takeover, and void once the
// primary has claimed the standby again or the standby has restarted.
const (
	haTicketPath  = "/api/ha/outage-ticket"
	haTicketValid = 5 * time.Minute
)

var errHAStaleTicket = errors.New("the state changed since the takeover was confirmed: check that the primary is off and confirm again")

// haTakeover is the ticket given out last, and what it was given out for.
type haTakeover struct {
	ticket     string
	claim      haClaim
	epoch      uint64
	contactGen uint64
	at         time.Duration
}

// takeoverWaitLocked is how long a person has to wait before this hub can take
// over, because its primary may have been there just now. An arbiter settles
// that by itself.
func (m *haManager) takeoverWaitLocked() time.Duration {
	if m.cfg.Owner == nil || strings.TrimSpace(m.opts.LeaseURL) != "" {
		return 0
	}
	return max(0, m.claim.at+haClaimQuiet-m.clock())
}

func (s *Server) haOutageTicket(w http.ResponseWriter, r *http.Request) {
	setHACORS(w, r)
	m := s.ensureHA()
	if !m.VerifyOutagePromoteToken(strings.TrimSpace(r.Header.Get("X-Duomu-Outage-Token"))) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized outage promotion request"})
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.role == "standby" {
		if m.unpairedLocked() {
			writeHAError(w, errHAUnpaired)
			return
		}
		if sec := int(math.Ceil(m.takeoverWaitLocked().Seconds())); sec > 0 {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":    fmt.Sprintf("the primary may have been in contact just now: try again in %d s", sec),
				"code":     "primary_was_there",
				"wait_sec": sec,
			})
			return
		}
	} else if !m.acceptsBusinessWritesLocked() {
		writeHAError(w, errHANotStandby)
		return
	}
	m.takeover = haTakeover{randomToken(), m.claim, m.cfg.Lease.Epoch, m.contactGen, m.clock()}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "ticket": m.takeover.ticket})
}

// takeOver promotes this hub because a person said that the primary is off.
func (m *haManager) takeOver(ticket string) (HALease, error) {
	m.syncCommitMu.Lock()
	defer m.syncCommitMu.Unlock()
	m.mu.Lock()
	if m.acceptsBusinessWritesLocked() { // asked twice
		defer m.mu.Unlock()
		return m.cfg.Lease, nil
	}
	got := m.takeover
	good := got.ticket != "" && subtle.ConstantTimeCompare([]byte(got.ticket), []byte(ticket)) == 1 &&
		got.claim == m.claim && got.epoch == m.cfg.Lease.Epoch && got.contactGen == m.contactGen &&
		m.clock() <= got.at+haTicketValid
	if good {
		m.takeover = haTakeover{}
	}
	m.mu.Unlock()
	if !good {
		return HALease{}, errHAStaleTicket
	}
	return m.promoteUnasked(got.epoch+1, "outage-promote", m.primaryName(), m.opts.AdvertiseURL, "", 0)
}
