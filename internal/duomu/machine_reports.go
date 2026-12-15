package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

const machineReportContentType = "application/x-ndjson"

func machineReportError(w http.ResponseWriter, status int, message, code string) {
	writeJSON(w, status, map[string]string{"error": message, "code": code})
}

func machineReportFrames(w http.ResponseWriter) (func(any) error, error) {
	w.Header().Set("Content-Type", machineReportContentType)
	w.Header().Set("Cache-Control", "no-store, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	flush := http.NewResponseController(w).Flush
	if err := flush(); err != nil {
		return nil, err
	}
	enc := json.NewEncoder(w)
	return func(frame any) error {
		if err := enc.Encode(frame); err != nil {
			return err
		}
		return flush()
	}, nil
}

func (s *Server) machineReportDevice(r *http.Request) (Device, bool) {
	id := r.URL.Query().Get("machine")
	if id == "" {
		return Device{}, true
	}
	for _, d := range s.auths.list() {
		if d.ID == id && d.Kind == "machine" {
			return d, true
		}
	}
	return Device{}, false
}

func machineReportKey(prefix string, d Device) string {
	if d.ID == "" {
		return prefix
	}
	// A removed device's name and ID can be reused by a different pairing.
	return prefix + d.ID + ":" + d.CreatedAt.UTC().Format(time.RFC3339Nano)
}

func (s *Server) loadMachineReport(ctx context.Context, key string, report any) (bool, error) {
	var raw []byte
	err := s.auths.db.QueryRowContext(ctx, "SELECT v FROM kv WHERE k=?", key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(raw, report)
}

func (s *Server) saveMachineReport(ctx context.Context, device Device, key string, report any) error {
	raw, err := json.Marshal(report)
	if err != nil {
		return err
	}
	a := s.auths
	if device.ID != "" && !a.has(device.Hash) {
		return errors.New("report device removed")
	}
	_, err = a.db.ExecContext(ctx, `INSERT INTO kv(k,v) VALUES(?,?)
		ON CONFLICT(k) DO UPDATE SET v=excluded.v`, key, string(raw))
	if err == nil && device.ID != "" && !a.has(device.Hash) {
		// Removal can race the unlocked write. This key belongs to that pairing.
		_, err = a.db.ExecContext(ctx, "DELETE FROM kv WHERE k=?", key)
	}
	return err
}
