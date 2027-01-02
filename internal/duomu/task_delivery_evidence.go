package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	deliveryEvidenceBytes = 5 << 20
	deliveryEvidenceLimit = 50
)

func deliveryEvidenceKind(file deliveryArtifact) string {
	if file.Kind == "image" {
		return "screenshot"
	}
	name := strings.ToLower(file.Name)
	for _, word := range []string{"report", "review", "verification", "regression", "验收", "回归", "测试报告"} {
		if file.Kind == "document" && strings.Contains(name, word) {
			return "report"
		}
	}
	return ""
}

// Use the worktree HEAD reflog to reject files produced before this checkout
// moved to the observed revision.
func deliveryCheckoutVersion(ctx context.Context, dir string, files []deliveryArtifact) (string, int64) {
	head := localDeliveryHead(ctx, dir)
	if head == "" {
		return "", 0
	}
	root, err := deliveryGit(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", 0
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", 0
	}
	status, err := deliveryGit(ctx, root, "-c", "core.fsmonitor=false", "--no-optional-locks", "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return "", 0
	}
	outputs := make(map[string]bool, len(files))
	for _, file := range files {
		if deliveryEvidenceKind(file) != "" {
			outputs[file.Path] = true
		}
	}
	for row := range strings.SplitSeq(status, "\x00") {
		if row != "" && (!strings.HasPrefix(row, "?? ") || !outputs[filepath.Join(root, row[3:])]) {
			return "", 0
		}
	}
	line, err := deliveryGit(ctx, dir, "reflog", "-1", "--date=unix", "--format=%H %gD", "HEAD")
	prefix := head + " HEAD@{"
	if err != nil || !strings.HasPrefix(line, prefix) || !strings.HasSuffix(line, "}") {
		return "", 0
	}
	changed, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(line, prefix), "}"), 10, 64)
	if err != nil || changed <= 0 {
		return "", 0
	}
	return head, changed
}

func (a *deliveryArtifacts) captureEvidence(ctx context.Context, dir, delivered string) string {
	head, changed := deliveryCheckoutVersion(ctx, dir, a.items)
	if head == "" || delivered != "" && delivered != head {
		return ""
	}
	var snapshots []struct {
		index int
		body  []byte
		kind  string
	}
	budget := 20 << 20
	for i := len(a.items) - 1; i >= 0 && budget > 0 && ctx.Err() == nil; i-- {
		file := a.items[i]
		kind := deliveryEvidenceKind(file)
		if kind == "" || file.observed.Unix() <= changed {
			continue
		}
		if body := readDeliveryEvidence(file, changed, min(budget, deliveryEvidenceBytes)); body != nil {
			snapshots = append(snapshots, struct {
				index int
				body  []byte
				kind  string
			}{i, body, kind})
			budget -= len(body)
		}
	}
	// A concurrent checkout or edit invalidates this observation.
	if end, moved := deliveryCheckoutVersion(ctx, dir, a.items); end != head || moved != changed {
		return ""
	}
	dir = filepath.Join(collieDir(), "delivery-evidence")
	if a.server.currentSuper() != nil {
		dir = filepath.Join(a.server.currentSuper().dir, "delivery-evidence")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	for _, item := range snapshots {
		if ctx.Err() != nil {
			return ""
		}
		file := &a.items[item.index]
		digest := sha256Hex(item.body)
		folder := filepath.Join(dir, digest)
		path := filepath.Join(folder, file.Name)
		if err := os.MkdirAll(folder, 0o700); err != nil {
			continue
		}
		if _, err := os.Stat(path); err != nil {
			if !errors.Is(err, os.ErrNotExist) || replaceArchiveFile(path, item.body, 0o600) != nil {
				continue
			}
		}
		file.Kind, file.Version, file.Digest, file.Snapshot, file.Captured = item.kind, head, digest, path, file.observed
	}
	return head
}

func readDeliveryEvidence(file deliveryArtifact, changed int64, limit int) []byte {
	current, err := filepath.EvalSymlinks(file.Path)
	if err != nil || current != file.Path {
		return nil
	}
	f, err := os.Open(file.Path)
	if err != nil {
		return nil
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || !before.Mode().IsRegular() || before.Size() <= 0 || before.Size() > int64(limit) ||
		before.ModTime().Unix() <= changed || before.ModTime().After(file.observed) {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil || int64(len(body)) != before.Size() {
		return nil
	}
	after, err := os.Stat(file.Path)
	if err != nil || !os.SameFile(before, after) || !after.ModTime().Equal(before.ModTime()) || after.Size() != before.Size() {
		return nil
	}
	return body
}

type deliveryEvidenceIndex struct {
	Head  string             `json:"head,omitempty"`
	At    time.Time          `json:"at,omitzero"`
	Items []deliveryArtifact `json:"items,omitempty"`
}

type deliveryEvidenceKey struct {
	machine, path, digest, version string
}

func (sp *Super) mergeDeliveryEvidence(ctx context.Context, path string, head string, machine string, files []deliveryArtifact, at time.Time) ([]deliveryArtifact, error) {
	key := "task-delivery-evidence:" + path
	var index deliveryEvidenceIndex
	var raw string
	switch err := sp.db.QueryRowContext(ctx, "SELECT v FROM kv WHERE k=?", key).Scan(&raw); {
	case err == nil:
		if err := json.Unmarshal([]byte(raw), &index); err != nil {
			return files, err
		}
	case !errors.Is(err, sql.ErrNoRows):
		return files, err
	}
	if head != "" && !at.Before(index.At) && (head != index.Head || len(files) > 0) {
		index.Head, index.At = head, at
	}
	known := make(map[deliveryEvidenceKey]bool, len(index.Items))
	for _, item := range index.Items {
		known[deliveryEvidenceKey{item.Machine, item.Path, item.Digest, item.Version}] = true
	}
	for i := range files {
		file := &files[i]
		file.Machine = machine
		if file.Version == "" || file.Digest == "" || file.Snapshot == "" {
			continue
		}
		id := deliveryEvidenceKey{machine, file.Path, file.Digest, file.Version}
		if !known[id] {
			index.Items = append(index.Items, *file)
			known[id] = true
		}
	}
	slices.SortStableFunc(index.Items, func(a, b deliveryArtifact) int { return a.Captured.Compare(b.Captured) })
	if len(index.Items) > deliveryEvidenceLimit {
		index.Items = index.Items[len(index.Items)-deliveryEvidenceLimit:]
	}
	buf, err := json.Marshal(index)
	if err != nil {
		return files, err
	}
	if len(index.Items) > 0 && string(buf) != raw {
		if _, err := sp.db.ExecContext(ctx, "INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v", key, string(buf)); err != nil {
			return files, err
		}
	}

	// Return the immutable record for any captured content. An unversioned
	// live file may share a path with an older snapshot.
	current := make(map[deliveryEvidenceKey]bool, len(files))
	type source struct{ machine, path string }
	newest := make(map[source]deliveryEvidenceKey, len(index.Items))
	for _, item := range index.Items {
		id := deliveryEvidenceKey{item.Machine, item.Path, item.Digest, item.Version}
		newest[source{item.Machine, item.Path}] = id
	}
	for i := range files {
		file := &files[i]
		id := deliveryEvidenceKey{machine, file.Path, file.Digest, file.Version}
		origin := source{machine, file.Path}
		if _, known := newest[origin]; !at.Before(index.At) || !known {
			newest[origin] = id
		}
		if file.Version != "" {
			file.Old = (index.Head != "" && file.Version != index.Head) || newest[origin] != id
			current[id] = true
		}
	}
	for _, item := range index.Items {
		id := deliveryEvidenceKey{item.Machine, item.Path, item.Digest, item.Version}
		if !current[id] {
			item.Old = index.Head != "" && item.Version != index.Head || newest[source{item.Machine, item.Path}] != id
			files = append(files, item)
		}
	}
	return files, nil
}

type deliveryEvidenceJob struct {
	task   TaskFollowup
	worker deliveryWorker
}

func (sp *Super) deliveryEvidenceJobsLocked(w *Worker) []deliveryEvidenceJob {
	worker := workerDeliveryIdentity(w)
	if worker == nil || worker.Session == "" {
		return nil
	}
	var jobs []deliveryEvidenceJob
	for _, task := range sp.st.TaskFollowups {
		if task.DeliveryCursor != nil && task.ClosedAt.IsZero() && sp.taskWorkerLocked(task) == w {
			jobs = append(jobs, deliveryEvidenceJob{*task, *worker})
		}
	}
	return jobs
}

func (sp *Super) captureWorkerDeliveryEvidence(ctx context.Context, job deliveryEvidenceJob, at time.Time) {
	if sp.s == nil || ctx.Err() != nil {
		return
	}
	task, worker, binding, err := sp.taskDeliverySnapshot(job.task.Path)
	if err != nil || !sameTaskDeliveryRun(job.task, &job.worker, task, worker) {
		return
	}
	req := worker.request(task.DeliveryCursor)
	req.WorkOnly, req.Versions = true, true
	result, _, err := sp.s.lookupTaskDelivery(ctx, worker.Machine, req)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("capture task delivery evidence: %v", err)
		}
		return
	}
	if len(result.Artifacts) > 0 {
		result.Machine = worker.Machine
	}
	// Let the PR lookup advance the displayed head of a manual link.
	if binding.URL != "" {
		result.Head = ""
	}
	if ctx.Err() == nil {
		sp.finishTaskDelivery(ctx, task.Path, task, worker, binding, result, at)
	}
}
