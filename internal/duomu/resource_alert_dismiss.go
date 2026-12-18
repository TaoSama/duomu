package duomu

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"
)

func (alert resourceAlertView) dismissalID() string {
	// Cache and model alerts reuse their source IDs across incidents.
	key := fmt.Sprintf("%q %q %q %q %s", alert.MachineID, alert.Kind, alert.ID,
		alert.Severity, alert.Since.UTC().Format(time.RFC3339Nano))
	return fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
}

func (sp *Super) applyResourceAlertDismissals(alerts []resourceAlertView) {
	if len(alerts) == 0 {
		return
	}
	ids := make([]string, len(alerts))
	for i := range alerts {
		ids[i] = alerts[i].dismissalID()
		alerts[i].DismissID = ids[i]
	}
	if sp.db == nil {
		return
	}
	if err := sp.readResourceAlertDismissals(alerts, ids); err != nil {
		log.Printf("read resource alert dismissals: %v", err)
	}
}

func (sp *Super) readResourceAlertDismissals(alerts []resourceAlertView, ids []string) error {
	keys, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	rows, err := sp.db.Query(`SELECT id FROM resource_alert_dismissals WHERE id IN (SELECT value FROM json_each(?))`, string(keys))
	if err != nil {
		return err
	}
	defer rows.Close()
	dismissed := make(map[string]bool)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		dismissed[id] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range alerts {
		alerts[i].Dismissed = dismissed[alerts[i].DismissID]
	}
	return nil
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
	sp.resourceAlertChanged()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
