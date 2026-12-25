package duomu

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

const (
	reportV1Protocol       = "worker-report-v1"
	reportReceiptRetention = 90 * 24 * time.Hour
)

const reportReceiptSchema = `
CREATE TABLE IF NOT EXISTS report_receipts (
 protocol TEXT NOT NULL,
 principal TEXT NOT NULL,
 request_id TEXT NOT NULL,
 digest TEXT NOT NULL,
 worker_name TEXT NOT NULL,
 worker_generation TEXT NOT NULL,
 trigger_id TEXT NOT NULL,
 entry_id TEXT NOT NULL,
 accepted_at INTEGER NOT NULL,
 PRIMARY KEY(protocol, principal, request_id)
);
CREATE INDEX IF NOT EXISTS report_receipts_accepted_at ON report_receipts(accepted_at);
`

var (
	errReportRequestConflict = errors.New("request_id already used for a different report")
	errReportWorkerIdentity  = errors.New("could not tell which worker you are; pass --worker <name>")
)

type reportRequest struct {
	Protocol         string
	Principal        string
	AuthPrincipal    string
	BoundInstanceID  string
	RequestID        string
	InstanceID       string
	Worker           string
	WorkerGeneration string
	Pane             string
	Text             string
	Re               string
	Outcome          string
}

func (r reportRequest) keyed() bool {
	return r.RequestID != ""
}

func (r reportRequest) digest() string {
	var value any = struct {
		Worker string `json:"worker"`
		Pane   string `json:"pane"`
		Text   string `json:"text"`
		Re     string `json:"re"`
	}{r.Worker, r.Pane, r.Text, r.Re}
	if r.Protocol == reportV2Protocol {
		// The worker name is only a consistency check in V2. The authenticated
		// instance and report ID own the deduplication key.
		value = [2]string{r.Text, r.Re}
	}
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type reportReceipt struct {
	Protocol         string
	Principal        string
	RequestID        string
	InstanceID       string
	Digest           string
	WorkerName       string
	WorkerGeneration string
	TriggerID        string
	EntryID          string
	AcceptedAt       time.Time
}

func (r *reportReceipt) response(replayed bool) map[string]any {
	response := map[string]any{
		"ok":          true,
		"request_id":  r.RequestID,
		"trigger_id":  r.TriggerID,
		"entry_id":    r.EntryID,
		"accepted_at": r.AcceptedAt,
		"replayed":    replayed,
	}
	if r.InstanceID != "" {
		response["instance_id"] = r.InstanceID
		response["report_id"] = r.RequestID
	}
	return response
}

func reportPrincipal(master bool, d *Device) string {
	if master {
		return "master"
	}
	if d != nil && d.ID != "" {
		return "dev:" + d.ID
	}
	return ""
}

func workerGeneration(w *Worker) string {
	return w.Name + "@" + w.CreatedAt.UTC().Format(time.RFC3339Nano)
}

func (sp *Super) replayReportLocked(req reportRequest) (*reportReceipt, bool, error) {
	if !req.keyed() {
		return nil, false, nil
	}
	var rec reportReceipt
	var accepted int64
	err := sp.db.QueryRow(`SELECT protocol,principal,request_id,digest,worker_name,worker_generation,trigger_id,entry_id,accepted_at
		FROM report_receipts WHERE protocol=? AND principal=? AND request_id=?`, req.Protocol, req.Principal, req.RequestID).
		Scan(&rec.Protocol, &rec.Principal, &rec.RequestID, &rec.Digest, &rec.WorkerName, &rec.WorkerGeneration, &rec.TriggerID, &rec.EntryID, &accepted)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	rec.AcceptedAt = time.Unix(0, accepted)
	if rec.Protocol == reportV2Protocol {
		rec.InstanceID = rec.Principal
	}
	if rec.Digest != req.digest() {
		return nil, false, errReportRequestConflict
	}
	return &rec, true, nil
}

func writeReportReceipt(tx *sql.Tx, rec *reportReceipt) error {
	if rec == nil {
		return nil
	}
	_, err := tx.Exec(`INSERT INTO report_receipts
		(protocol,principal,request_id,digest,worker_name,worker_generation,trigger_id,entry_id,accepted_at)
		VALUES(?,?,?,?,?,?,?,?,?)`, rec.Protocol, rec.Principal, rec.RequestID, rec.Digest, rec.WorkerName,
		rec.WorkerGeneration, rec.TriggerID, rec.EntryID, rec.AcceptedAt.UnixNano())
	return err
}

func (sp *Super) pruneReportReceipts(now time.Time) error {
	tx, err := sp.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	cutoff := now.Add(-reportReceiptRetention).UnixNano()
	if _, err := tx.Exec(`DELETE FROM report_receipts WHERE accepted_at < ?`, cutoff); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM worker_instances WHERE created_at < ? AND NOT EXISTS
		(SELECT 1 FROM workers WHERE json_extract(workers.data,'$.instance_id')=worker_instances.instance_id) AND NOT EXISTS
		(SELECT 1 FROM report_receipts WHERE protocol=? AND principal=worker_instances.instance_id)`, cutoff, reportV2Protocol); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Server) superReportCapabilities(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"request_id": true, "report_v2": true})
}

func reportHTTPError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errReportInstanceAuth):
		writeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error()})
	case errors.Is(err, errReportWorkerIdentity):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
	case errors.Is(err, errUnknownWorker):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
	case errors.Is(err, errReportRequestConflict):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
	default:
		queuedWriteError(w, err)
	}
}
