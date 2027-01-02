package duomu

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	reportV2Protocol      = "worker-report-v2"
	reportRetryWindow     = 7 * 24 * time.Hour
	reportV2MaxTextBytes  = 64 << 10
	workerInstanceEnv     = "DUOMU_WORKER_INSTANCE_ID"
	reportInstanceIDUsage = "instance_id must be a canonical UUID"
)

const reportInstanceSchema = `
CREATE TABLE IF NOT EXISTS worker_instances (
 instance_id TEXT PRIMARY KEY,
 principal TEXT NOT NULL,
 worker_name TEXT NOT NULL,
 worker_generation TEXT NOT NULL,
 created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS worker_instances_created_at ON worker_instances(created_at);
`

var (
	errReportUnknownInstance = errors.New("unknown worker instance")
	errReportInstanceAuth    = errors.New("worker instance belongs to another authenticated computer")
	errReportStaleInstance   = errors.New("stale_instance: the worker session has changed")
	errReportWorkerMismatch  = errors.New("worker name does not match the worker instance")
	errReportExpired         = errors.New("report_id is older than the retry window")
	errReportThreadDeleted   = errors.New("the report destination thread was deleted")
)

type workerInstance struct {
	ID         string
	Principal  string
	WorkerName string
	Generation string
}

func workerInstancePrincipal(w *Worker) string {
	if w.Machine == "" {
		return "master"
	}
	return "dev:" + w.Machine
}

func writeWorkerInstance(tx *sql.Tx, w *Worker) error {
	if w.InstanceID == "" {
		return nil
	}
	_, err := tx.Exec(`INSERT INTO worker_instances(instance_id,principal,worker_name,worker_generation,created_at)
		VALUES(?,?,?,?,?) ON CONFLICT(instance_id) DO UPDATE SET principal=excluded.principal,
		worker_name=excluded.worker_name,worker_generation=excluded.worker_generation,created_at=excluded.created_at
		WHERE excluded.created_at>=worker_instances.created_at`,
		w.InstanceID, workerInstancePrincipal(w), w.Name, workerGeneration(w), w.CreatedAt.UnixNano())
	return err
}

func (sp *Super) persistWorkerRegistrationLocked(w *Worker) error {
	tx, err := sp.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := writeWorker(tx, w); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if workerInherentlySearchExcluded(w) {
		sp.publishExcludedSessionKeysLocked(workerSearchSessionKeys(w))
	}
	return nil
}

func (sp *Super) bindReportInstanceLocked(req *reportRequest) error {
	if req.Protocol != reportV2Protocol {
		return nil
	}
	var binding workerInstance
	err := sp.db.QueryRow(`SELECT instance_id,principal,worker_name,worker_generation FROM worker_instances WHERE instance_id=?`, req.InstanceID).
		Scan(&binding.ID, &binding.Principal, &binding.WorkerName, &binding.Generation)
	if errors.Is(err, sql.ErrNoRows) {
		return errReportUnknownInstance
	}
	if err != nil {
		return err
	}
	if req.BoundInstanceID != "" {
		if binding.ID != req.BoundInstanceID {
			return errReportInstanceAuth
		}
	} else if binding.Principal != req.AuthPrincipal {
		return errReportInstanceAuth
	}
	if req.Worker != "" && req.Worker != binding.WorkerName {
		return errReportWorkerMismatch
	}
	req.Worker = binding.WorkerName
	req.WorkerGeneration = binding.Generation
	return nil
}

func validateReportWorkerLocked(req reportRequest, w *Worker, threadMissing bool) error {
	if req.Protocol != reportV2Protocol {
		if req.AuthPrincipal != "" && (w == nil || workerInstancePrincipal(w) != req.AuthPrincipal) {
			return errReportInstanceAuth
		}
		return nil
	}
	if w == nil || w.InstanceID != req.InstanceID || workerGeneration(w) != req.WorkerGeneration {
		return errReportStaleInstance
	}
	if w.Thread != mainThread && w.Thread != "" && threadMissing {
		return errReportThreadDeleted
	}
	return nil
}

func reportIDTime(id string) (time.Time, error) {
	parsed, err := uuid.Parse(id)
	if err != nil || parsed.String() != id || parsed.Version() != 7 {
		return time.Time{}, fmt.Errorf("report_id must be a canonical UUIDv7")
	}
	sec, nsec := parsed.Time().UnixTime()
	return time.Unix(sec, nsec), nil
}

func validInstanceID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed.String() == id && parsed.Version() == 4
}

func (s *Server) superReportV2(w http.ResponseWriter, r *http.Request) {
	var body struct {
		InstanceID string `json:"instance_id"`
		ReportID   string `json:"report_id"`
		Worker     string `json:"worker"`
		Text       string `json:"text"`
		Re         string `json:"re"`
		Outcome    string `json:"outcome"`
	}
	if !decode(w, r, &body) {
		return
	}
	body.InstanceID = strings.TrimSpace(body.InstanceID)
	body.ReportID = strings.TrimSpace(body.ReportID)
	body.Text = strings.TrimSpace(body.Text)
	if !validInstanceID(body.InstanceID) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": reportInstanceIDUsage})
		return
	}
	if _, err := reportIDTime(body.ReportID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if body.Text == "" || len(body.Text) > reportV2MaxTextBytes {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "report text must be between 1 and 65536 bytes"})
		return
	}
	var principal, boundInstanceID string
	if bc, isBound, valid := s.boundCaller(r); isBound {
		if !valid || bc.Kind != "worker" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "report authentication required"})
			return
		}
		if bc.InstanceID != body.InstanceID {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": errReportInstanceAuth.Error(), "code": "instance_auth"})
			return
		}
		boundInstanceID = bc.InstanceID
		principal = "worker:" + bc.InstanceID
	} else {
		master, device := s.identity(r)
		principal = reportPrincipal(master, device)
		if principal == "" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "report authentication required"})
			return
		}
	}
	req := reportRequest{Protocol: reportV2Protocol, Principal: body.InstanceID, AuthPrincipal: principal, BoundInstanceID: boundInstanceID,
		InstanceID: body.InstanceID, RequestID: body.ReportID, Worker: body.Worker, Text: body.Text, Re: body.Re, Outcome: strings.TrimSpace(body.Outcome)}
	receipt, replayed, err := s.currentSuper().submitReport(r.Context(), req)
	if err != nil {
		reportV2HTTPError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, receipt.response(replayed))
}

func reportV2HTTPError(w http.ResponseWriter, err error) {
	status, code := http.StatusInternalServerError, "internal"
	switch {
	case errors.Is(err, errReportUnknownInstance):
		status, code = http.StatusNotFound, "unknown_instance"
	case errors.Is(err, errReportInstanceAuth):
		status, code = http.StatusForbidden, "instance_auth"
	case errors.Is(err, errReportStaleInstance):
		status, code = http.StatusConflict, "stale_instance"
	case errors.Is(err, errReportWorkerMismatch):
		status, code = http.StatusConflict, "worker_mismatch"
	case errors.Is(err, errReportRequestConflict):
		status, code = http.StatusConflict, "report_conflict"
	case errors.Is(err, errReportExpired):
		status, code = http.StatusConflict, "report_expired"
	case errors.Is(err, errReportThreadDeleted):
		status, code = http.StatusConflict, "thread_deleted"
	default:
		queuedWriteError(w, err)
		return
	}
	writeJSON(w, status, map[string]string{"error": err.Error(), "code": code})
}

func encodeReportPayload(req reportRequest) ([]byte, error) {
	return json.Marshal(map[string]string{"instance_id": req.InstanceID, "report_id": req.RequestID,
		"worker": req.Worker, "text": req.Text, "re": req.Re})
}
