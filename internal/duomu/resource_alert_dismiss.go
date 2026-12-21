package duomu

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

type snapshotDegradedKey struct{}

func withSnapshotDegradedTracker(ctx context.Context, degraded *atomic.Bool) context.Context {
	return context.WithValue(ctx, snapshotDegradedKey{}, degraded)
}

func markSnapshotDegraded(ctx context.Context) {
	if ctx == nil {
		return
	}
	if flag, ok := ctx.Value(snapshotDegradedKey{}).(*atomic.Bool); ok && flag != nil {
		flag.Store(true)
	}
}

func (alert resourceAlertView) dismissalID() string {
	// Cache and model alerts reuse their source IDs across incidents.
	key := fmt.Sprintf("%q %q %q %q %s", alert.MachineID, alert.Kind, alert.ID,
		alert.Severity, alert.Since.UTC().Format(time.RFC3339Nano))
	return fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
}

func (sp *Super) applyResourceAlertDismissals(alerts []resourceAlertView) {
	sp.applyResourceAlertDismissalsCtx(context.Background(), alerts)
}

func (sp *Super) applyResourceAlertDismissalsCtx(ctx context.Context, alerts []resourceAlertView) {
	if len(alerts) == 0 {
		return
	}
	for i := range alerts {
		alerts[i].DismissID = alerts[i].dismissalID()
	}
	if sp.db == nil {
		return
	}
	dismissed, err := sp.loadResourceAlertDismissals(ctx)
	if err != nil {
		markSnapshotDegraded(ctx)
		log.Printf("read resource alert dismissals: %v", err)
	}
	for i := range alerts {
		alerts[i].Dismissed = dismissed[alerts[i].DismissID]
	}
}

func (sp *Super) loadResourceAlertDismissals(ctx context.Context) (map[string]bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		sp.resourceDismissMu.Lock()
		if sp.resourceDismissLoaded {
			set := sp.resourceDismissSet
			sp.resourceDismissMu.Unlock()
			return set, nil
		}
		if flight := sp.resourceDismissFlight; flight != nil {
			fallback := sp.resourceDismissSet
			sp.resourceDismissMu.Unlock()
			select {
			case <-flight:
				continue
			case <-ctx.Done():
				return fallback, ctx.Err()
			}
		}
		if err := ctx.Err(); err != nil {
			fallback := sp.resourceDismissSet
			sp.resourceDismissMu.Unlock()
			return fallback, err
		}
		flight := make(chan struct{})
		sp.resourceDismissFlight = flight
		fallback := sp.resourceDismissSet
		sp.resourceDismissMu.Unlock()

		var (
			dismissed map[string]bool
			loadErr   error
		)
		go func() {
			qctx, cancel := context.WithTimeout(context.Background(), sharedSuperBuildTimeout)
			defer cancel()
			dismissed, loadErr = sp.queryAllResourceAlertDismissals(qctx)
			sp.resourceDismissMu.Lock()
			if loadErr == nil {
				if sp.resourceDismissSet != nil {
					for id := range sp.resourceDismissSet {
						dismissed[id] = true
					}
				}
				sp.resourceDismissSet = dismissed
				sp.resourceDismissLoaded = true
			}
			if sp.resourceDismissFlight == flight {
				sp.resourceDismissFlight = nil
			}
			close(flight)
			sp.resourceDismissMu.Unlock()
		}()
		select {
		case <-flight:
			if loadErr != nil {
				return fallback, loadErr
			}
			sp.resourceDismissMu.Lock()
			set := sp.resourceDismissSet
			sp.resourceDismissMu.Unlock()
			return set, nil
		case <-ctx.Done():
			return fallback, ctx.Err()
		}
	}
}

func (sp *Super) queryAllResourceAlertDismissals(ctx context.Context) (map[string]bool, error) {
	rows, err := sp.db.QueryContext(ctx, `SELECT id FROM resource_alert_dismissals`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	dismissed := make(map[string]bool)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		dismissed[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return dismissed, nil
}

func (sp *Super) rememberResourceAlertDismissed(id string) {
	sp.resourceDismissMu.Lock()
	next := make(map[string]bool, len(sp.resourceDismissSet)+1)
	for k, v := range sp.resourceDismissSet {
		next[k] = v
	}
	next[id] = true
	sp.resourceDismissSet = next
	sp.resourceDismissMu.Unlock()
}

func (s *Server) superDismissResourceAlert(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil || strings.TrimSpace(body.ID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "alert id is required"})
		return
	}
	sp := s.sup
	if !slices.ContainsFunc(sp.resourceAlertViews(sp.now()), func(alert resourceAlertView) bool {
		return alert.DismissID == body.ID
	}) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "alert is no longer active"})
		return
	}
	if _, err := sp.db.ExecContext(r.Context(), `INSERT INTO resource_alert_dismissals(id) VALUES (?) ON CONFLICT(id) DO NOTHING`, body.ID); err != nil {
		log.Printf("dismiss resource alert: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not dismiss alert"})
		return
	}
	sp.rememberResourceAlertDismissed(body.ID)
	sp.resourceAlertChanged()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
