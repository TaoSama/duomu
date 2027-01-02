package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const nodeTaskDeliveryPath = "/api/task-delivery"
const (
	taskDeliveryTimeout      = 15 * time.Second
	deliveryRemotePRTimeout  = 8 * time.Second
	deliveryHubPRTimeout     = 7 * time.Second
	deliveryCursorTimeout    = 2 * time.Second
	deliveryArtifactsTimeout = 3 * time.Second
)

type taskDelivery struct {
	Candidate         string             `json:"candidate,omitempty"`
	Status            string             `json:"status"`
	PR                *deliveryPull      `json:"pr,omitempty"`
	Version           uint64             `json:"version"`
	Cursor            *deliveryCursor    `json:"cursor,omitempty"`
	Branch            *deliveryBranch    `json:"branch,omitempty"`
	Artifacts         []deliveryArtifact `json:"artifacts,omitempty"`
	ExternalArtifacts []deliveryArtifact `json:"external_artifacts"`
	Machine           string             `json:"machine,omitempty"`
	Head              string             `json:"head,omitempty"`
	Change            *deliveryChange    `json:"change,omitempty"`
}

type taskDeliveryRequest struct {
	PR           string          `json:"pr,omitempty"`
	Cwd          string          `json:"cwd,omitempty"`
	Session      string          `json:"session,omitempty"`
	Kind         string          `json:"kind,omitempty"`
	Capture      bool            `json:"capture,omitempty"`
	WorkOnly     bool            `json:"work_only,omitempty"`
	Cursor       *deliveryCursor `json:"cursor,omitempty"`
	Versions     bool            `json:"versions,omitempty"`
	EvidenceHead string          `json:"evidence_head,omitempty"`
}

func (s *Server) nodeTaskDelivery(w http.ResponseWriter, r *http.Request) {
	var req taskDeliveryRequest
	if decode(w, r, &req) {
		result, err := s.readTaskDelivery(r.Context(), req)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "暂时无法读取 GitHub PR"})
			return
		}
		writeJSON(w, http.StatusOK, result)
	}
}

func (s *Server) taskDeliveryOn(ctx context.Context, machine string, req taskDeliveryRequest) (taskDelivery, error) {
	if machine == "" {
		return s.readTaskDelivery(ctx, req)
	}
	var out taskDelivery
	client, err := s.herdr.Client(machine)
	if err == nil {
		err = nodeJSON(ctx, client, http.MethodPost, nodeTaskDeliveryPath, req, &out)
	}
	return out, err
}

type deliveryBinding struct {
	URL     string `json:"url"`
	Machine string `json:"machine"`
	Title   string `json:"title,omitempty"`
	Version uint64 `json:"version,omitempty"`
}

func (b deliveryBinding) revision() uint64 {
	if b.URL != "" && b.Version == 0 {
		return 1
	}
	return b.Version
}

func (s *Server) lookupTaskDelivery(ctx context.Context, machine string, req taskDeliveryRequest) (taskDelivery, string, error) {
	result, resolved, err := lookupTaskDelivery(ctx, machine, req, s.taskDeliveryOn)
	s.gateLarkArtifacts(&result)
	return result, resolved, err
}

func lookupTaskDelivery(ctx context.Context, machine string, req taskDeliveryRequest, on func(context.Context, string, taskDeliveryRequest) (taskDelivery, error)) (taskDelivery, string, error) {
	timeout := taskDeliveryTimeout
	if req.WorkOnly {
		timeout = deliveryArtifactsTimeout
	} else if machine != "" && req.PR != "" {
		timeout = deliveryRemotePRTimeout
	}
	first, cancel := context.WithTimeout(ctx, timeout)
	result, err := on(first, machine, req)
	cancel()
	if err == nil && req.PR != "" && result.PR == nil {
		err = errors.New("delivery endpoint returned no PR")
	}
	if err == nil || machine == "" || req.PR == "" || ctx.Err() != nil {
		return result, machine, err
	}
	// Use the original request to give the hub its own budget after a node timeout.
	fallback, done := context.WithTimeout(ctx, deliveryHubPRTimeout)
	defer done()
	result, err = on(fallback, "", req)
	if err == nil && result.PR == nil {
		err = errors.New("delivery endpoint returned no PR")
	}
	return result, "", err
}

// Resolve task and worker on the hub. The browser supplies neither a directory
// nor a node address. A manually linked PR stays with the task on reassignment.
func (s *Server) authorizeTaskDelivery(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	if master, device := s.identity(r); !master && (device == nil || device.Kind != "browser") {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "请在 Duomu 网页中查看交付"})
		return false
	}
	return true
}

func (s *Server) superTaskDelivery(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeTaskDelivery(w, r) {
		return
	}
	path := r.URL.Query().Get("path")
	at := time.Now()
	var manual string
	var version uint64
	if r.Method == http.MethodPost {
		var form struct {
			URL     string `json:"url"`
			Version uint64 `json:"version"`
		}
		if !decode(w, r, &form) {
			return
		}
		manual, version = parseDeliveryPR(form.URL).URL(), form.Version
		if manual == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请粘贴 GitHub PR 链接"})
			return
		}
	}

	sp := s.currentSuper()
	task, worker, binding, err := sp.taskDeliverySnapshot(path)
	if errors.Is(err, errTaskMissing) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "找不到任务"})
		return
	}
	if err != nil {
		queuedWriteError(w, err)
		return
	}
	if manual != "" && version != binding.revision() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "PR 绑定已有更新，请重新打开交付"})
		return
	}
	var req taskDeliveryRequest
	var machine string
	if worker != nil {
		machine = worker.Machine
		req = worker.request(task.DeliveryCursor)
		req.Versions = true
	}
	if manual != "" {
		req = taskDeliveryRequest{PR: manual}
	} else if binding.URL != "" {
		req = taskDeliveryRequest{PR: binding.URL}
		machine = binding.Machine
	}

	result, machine, err := s.lookupTaskDelivery(r.Context(), machine, req)
	if err != nil && manual != "" {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "无法读取此 PR，请检查链接及 GitHub 访问权限"})
		return
	}
	if err != nil {
		result = taskDelivery{Status: "unknown"}
		if binding.URL != "" {
			ref := parseDeliveryPR(binding.URL)
			result.Status = "unavailable"
			result.PR = &deliveryPull{URL: ref.URL(), Title: binding.Title, Status: "unavailable", Repository: filepath.Base(ref.repo), Number: ref.number}
		}
	}
	// The manual PR can live on a different node from the worker's files.
	if manual == "" && binding.URL != "" && worker != nil {
		work := worker.request(task.DeliveryCursor)
		work.WorkOnly, work.Versions = true, true
		if result.PR != nil {
			work.EvidenceHead = result.PR.Head
		}
		if files, _, readErr := s.lookupTaskDelivery(r.Context(), worker.Machine, work); readErr == nil {
			result.Artifacts = files.Artifacts
			result.ExternalArtifacts = files.ExternalArtifacts
			result.Head, result.Change = files.Head, files.Change
		}
	}
	if worker != nil && (len(result.Artifacts) > 0 || len(result.ExternalArtifacts) > 0) {
		result.Machine = worker.Machine
	}
	result.Version = binding.revision()
	if manual != "" {
		next := deliveryBinding{URL: manual, Machine: machine, Title: result.PR.Title, Version: version + 1}
		if err := sp.saveDeliveryBinding(path, binding, next); err != nil {
			switch {
			case errors.Is(err, errTaskMissing):
				writeJSON(w, http.StatusConflict, map[string]string{"error": "任务已关闭"})
			case errors.Is(err, errTaskConflict):
				writeJSON(w, http.StatusConflict, map[string]string{"error": "PR 绑定已有更新，请重新打开交付"})
			default:
				queuedWriteError(w, err)
			}
			return
		}
		result.Version = next.revision()
	} else {
		result = sp.finishTaskDelivery(r.Context(), path, task, worker, binding, result, at)
	}
	s.gateLarkArtifacts(&result)
	writeJSON(w, http.StatusOK, result)
}

// Archived tasks keep their delivery records under the original task path.
func (sp *Super) taskDeliveryKeyLocked(path string) string {
	dir := sp.memDir()
	if validTaskPath(path) {
		task := sp.st.TaskFollowups[path]
		info, err := os.Stat(filepath.Join(dir, path))
		if err != nil || !info.Mode().IsRegular() {
			return ""
		}
		if task == nil || task.ClosedAt.IsZero() {
			return path
		}
		if task.Outcome == taskOutcomeDone && task.ArchivedAt.IsZero() {
			if _, err := os.Lstat(filepath.Join(dir, taskArchivePath(path))); os.IsNotExist(err) {
				return path
			}
		}
		return ""
	}
	name, archived := strings.CutPrefix(path, "tasks/done/")
	key := "tasks/" + name
	if !archived || !validTaskPath(key) {
		return ""
	}
	task := sp.st.TaskFollowups[key]
	if task == nil || task.ClosedAt.IsZero() || task.Outcome != taskOutcomeDone {
		return ""
	}
	if _, err := os.Lstat(filepath.Join(dir, key)); !os.IsNotExist(err) {
		return ""
	}
	info, err := os.Lstat(filepath.Join(dir, path))
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	if task.ArchivedAt.IsZero() {
		if err := sp.markTasksArchivedLocked([]string{key}, time.Now()); err != nil {
			log.Printf("persist archived task state %s: %v", key, err)
		}
	}
	return key
}

type deliveryWorker struct {
	Machine, Cwd, Session, Kind, FirstSession string
	CreatedAt                                 time.Time
}

func workerDeliveryIdentity(w *Worker) *deliveryWorker {
	if w == nil || w.Restricted || w.Conv != "" {
		return nil
	}
	return &deliveryWorker{w.Machine, w.Cwd, w.Session, w.Kind, w.FirstSession, w.CreatedAt}
}

func sameDeliveryWorker(a, b *deliveryWorker) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (w *deliveryWorker) request(cursor *deliveryCursor) taskDeliveryRequest {
	if cursor != nil && cursor.FromStart {
		// Only the first session belongs to an assignment made before launch.
		head := cursor.Head
		cursor = nil
		if w.Session != "" && w.Session == w.FirstSession {
			cursor = &deliveryCursor{Session: w.Session, FromStart: true, Head: head}
		}
	}
	return taskDeliveryRequest{Cwd: w.Cwd, Session: w.Session, Kind: w.Kind, Cursor: cursor}
}

func (s *Server) captureTaskDelivery(ctx context.Context, update *TaskUpdate) {
	if update.Worker == "" {
		return
	}
	sp := s.currentSuper()
	sp.mu.Lock()
	worker := workerDeliveryIdentity(sp.st.Workers[update.Worker])
	current := sp.st.TaskFollowups[update.Path]
	assigned := current != nil && current.Worker == update.Worker && worker != nil && current.WorkerCreated.Equal(worker.CreatedAt) && current.DeliveryCursor != nil && (current.DeliveryCursor.FromStart || current.DeliveryCursor.Session == worker.Session)
	sp.mu.Unlock()
	if worker == nil || assigned {
		return
	}
	update.deliveryWorker = worker
	req := worker.request(nil)
	req.Capture = true
	ctx, cancel := context.WithTimeout(ctx, deliveryCursorTimeout)
	defer cancel()
	result, err := s.taskDeliveryOn(ctx, worker.Machine, req)
	if err == nil {
		update.deliveryCursor = result.Cursor
	}
}

func (sp *Super) taskDeliverySnapshot(path string) (TaskFollowup, *deliveryWorker, deliveryBinding, error) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	return sp.taskDeliverySnapshotLocked(path)
}

func (sp *Super) taskDeliverySnapshotLocked(path string) (TaskFollowup, *deliveryWorker, deliveryBinding, error) {
	key := sp.taskDeliveryKeyLocked(path)
	if key == "" {
		return TaskFollowup{}, nil, deliveryBinding{}, errTaskMissing
	}
	task := TaskFollowup{Path: key}
	var worker *deliveryWorker
	if t := sp.st.TaskFollowups[key]; t != nil {
		task = *t
		worker = workerDeliveryIdentity(sp.taskWorkerLocked(t))
	}
	var raw string
	var binding deliveryBinding
	err := sp.db.QueryRow("SELECT v FROM kv WHERE k=?", "task-delivery:"+key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	} else if err == nil {
		err = json.Unmarshal([]byte(raw), &binding)
	}
	return task, worker, binding, err
}

func sameTaskDeliveryRun(task TaskFollowup, worker *deliveryWorker, current TaskFollowup, currentWorker *deliveryWorker) bool {
	return current.Worker == task.Worker && current.WorkerCreated.Equal(task.WorkerCreated) &&
		current.DeliveryCursor == task.DeliveryCursor && sameDeliveryWorker(currentWorker, worker)
}

func (sp *Super) finishTaskDelivery(ctx context.Context, path string, task TaskFollowup, worker *deliveryWorker, binding deliveryBinding, result taskDelivery, at time.Time) taskDelivery {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if ctx.Err() != nil {
		return result
	}
	current, currentWorker, bound, err := sp.taskDeliverySnapshotLocked(path)
	if err != nil || bound != binding || !sameTaskDeliveryRun(task, worker, current, currentWorker) {
		return taskDelivery{Status: "unknown"}
	}
	head := result.Head
	if result.PR != nil && result.PR.Head != "" {
		head = result.PR.Head
	}
	files, err := sp.mergeDeliveryEvidence(ctx, current.Path, head, result.Machine, result.Artifacts, at)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("load task delivery evidence: %v", err)
		}
	} else {
		result.Artifacts = files
	}
	return result
}

func (sp *Super) saveDeliveryBinding(path string, before, binding deliveryBinding) error {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	key := sp.taskDeliveryKeyLocked(path)
	if key == "" {
		return errTaskMissing
	}
	raw, err := json.Marshal(binding)
	if err != nil {
		return err
	}
	key = "task-delivery:" + key
	var written sql.Result
	if before.URL == "" {
		written, err = sp.db.Exec("INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO NOTHING", key, string(raw))
	} else {
		previous, err := json.Marshal(before)
		if err != nil {
			return err
		}
		written, err = sp.db.Exec("UPDATE kv SET v=? WHERE k=? AND v=?", string(raw), key, string(previous))
		if err != nil {
			return err
		}
	}
	if err != nil {
		return err
	}
	rows, err := written.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return errTaskConflict
	}
	return nil
}
