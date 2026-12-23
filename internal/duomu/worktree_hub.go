package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	nodeWorktreeCreatePath      = "/api/node/worktree/create"
	nodeWorktreeReclaimPath     = "/api/node/worktree/reclaim"
	nodeWorktreeScanPath        = "/api/node/worktree/scan"
	nodeWorktreeResolveRepoPath = "/api/node/worktree/resolve-repo"

	managedWorktreeSchema = `
CREATE TABLE IF NOT EXISTS managed_worktrees (
	key TEXT PRIMARY KEY,
	machine TEXT NOT NULL,
	repo TEXT NOT NULL,
	path TEXT NOT NULL,
	data TEXT NOT NULL
);
`
)

func loadManagedWorktrees(db *sql.DB) (map[string]*ManagedWorktree, error) {
	out := map[string]*ManagedWorktree{}
	if err := loadRows(db, `SELECT data FROM managed_worktrees`, func(wt *ManagedWorktree) {
		if wt.Path != "" {
			out[worktreeKey(wt.Machine, wt.Path)] = wt
		}
	}); err != nil {
		return nil, err
	}
	return out, nil
}

func writeManagedWorktree(tx *sql.Tx, wt *ManagedWorktree) error {
	if wt == nil || wt.Path == "" {
		return nil
	}
	b, err := json.Marshal(wt)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO managed_worktrees(key,machine,repo,path,data) VALUES(?,?,?,?,?)
		ON CONFLICT(key) DO UPDATE SET machine=excluded.machine, repo=excluded.repo, path=excluded.path, data=excluded.data
		WHERE managed_worktrees.data IS NOT excluded.data`,
		worktreeKey(wt.Machine, wt.Path), wt.Machine, wt.Repo, wt.Path, string(b))
	return err
}

func persistManagedWorktree(db *sql.DB, wt *ManagedWorktree) {
	if db == nil || wt == nil || wt.Path == "" {
		return
	}
	b, err := json.Marshal(wt)
	if err != nil {
		return
	}
	if _, err := db.Exec(`INSERT INTO managed_worktrees(key,machine,repo,path,data) VALUES(?,?,?,?,?)
		ON CONFLICT(key) DO UPDATE SET machine=excluded.machine, repo=excluded.repo, path=excluded.path, data=excluded.data
		WHERE managed_worktrees.data IS NOT excluded.data`,
		worktreeKey(wt.Machine, wt.Path), wt.Machine, wt.Repo, wt.Path, string(b)); err != nil {
		log.Printf("persist managed worktree %s: %v", wt.Path, err)
	}
}

func cloneManagedWorktree(wt *ManagedWorktree) *ManagedWorktree {
	if wt == nil {
		return nil
	}
	cp := *wt
	return &cp
}

func mergeTaskWorktrees(existing []TaskWorktree, add TaskWorktree) []TaskWorktree {
	if add.Path == "" {
		return existing
	}
	add.Path = filepath.Clean(add.Path)
	for i := range existing {
		if existing[i].Machine == add.Machine && filepath.Clean(existing[i].Path) == add.Path {
			existing[i] = add
			return existing
		}
	}
	return append(existing, add)
}

// ---------------------------------------------------------------- node handlers & RPC

func (s *Server) nodeWorktreeCreate(w http.ResponseWriter, r *http.Request) {
	var req worktreeCreateRequest
	if !decode(w, r, &req) {
		return
	}
	s.worktreeMu.Lock()
	res, err := createManagedWorktreeLocal(r.Context(), s.home, req)
	s.worktreeMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) nodeWorktreeReclaim(w http.ResponseWriter, r *http.Request) {
	var req worktreeReclaimRequest
	if !decode(w, r, &req) {
		return
	}
	s.worktreeMu.Lock()
	res := evaluateAndReclaimWorktreeLocal(r.Context(), req, s.worktreeProcCheck())
	s.worktreeMu.Unlock()
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) nodeWorktreeScan(w http.ResponseWriter, r *http.Request) {
	var req worktreeScanRequest
	if !decode(w, r, &req) {
		return
	}
	res, err := scanRepoWorktreesLocal(r.Context(), s.home, req.Repo)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) nodeWorktreeResolveRepo(w http.ResponseWriter, r *http.Request) {
	var req worktreeResolveRepoRequest
	if !decode(w, r, &req) {
		return
	}
	writeJSON(w, http.StatusOK, worktreeResolveRepoResult{
		Repo: resolveRepoRootLocal(r.Context(), s.home, req.Repo),
	})
}

func (s *Server) worktreeProcCheck() func(string) ([]int, error) {
	if s != nil && s.sup != nil && s.sup.worktreeProcCheck != nil {
		return s.sup.worktreeProcCheck
	}
	return findProcessesInDir
}

func (s *Server) createManagedWorktreeOn(ctx context.Context, m *Machine, cwd, slug, branch string) (worktreeCreateResult, error) {
	req := worktreeCreateRequest{
		Cwd:    cwd,
		Slug:   slug,
		Branch: branch,
	}
	if m.Local {
		s.worktreeMu.Lock()
		res, err := createManagedWorktreeLocal(ctx, m.Home, req)
		s.worktreeMu.Unlock()
		if err != nil {
			return worktreeCreateResult{}, launchError("configuration", err)
		}
		return res, nil
	}
	req.Cwd = s.rehomeFromFleet(m, cwd)
	client, err := s.herdr.Client(m.ID)
	if err != nil {
		return worktreeCreateResult{}, err
	}
	var out worktreeCreateResult
	err = nodeJSONWithStatusError(ctx, client, http.MethodPost, nodeWorktreeCreatePath, req, &out, func(resp *http.Response) error {
		msg := resp.Status
		if resp.StatusCode == http.StatusBadRequest {
			var result struct{ Error string }
			if err := json.NewDecoder(resp.Body).Decode(&result); err == nil && result.Error != "" {
				msg = result.Error
			}
		}
		return &nodeStatusError{Code: resp.StatusCode, msg: msg}
	})
	var status *nodeStatusError
	switch {
	case errors.As(err, &status) && status.Code == http.StatusNotFound:
		return worktreeCreateResult{}, launchError("configuration", fmt.Errorf("%s 的 node 需要升级才能支持 --worktree", m.Name))
	case errors.As(err, &status) && status.Code == http.StatusBadRequest:
		return worktreeCreateResult{}, launchError("configuration", fmt.Errorf("在 %s 创建托管 worktree：%w", m.Name, err))
	case err != nil:
		return worktreeCreateResult{}, fmt.Errorf("在 %s 创建托管 worktree：%w", m.Name, err)
	case out.Path == "":
		return worktreeCreateResult{}, fmt.Errorf("%s 未返回托管 worktree 路径", m.Name)
	}
	return out, nil
}

func (s *Server) reclaimManagedWorktreeOn(ctx context.Context, machine string, req worktreeReclaimRequest) (worktreeReclaimResult, error) {
	if machine == "" {
		s.worktreeMu.Lock()
		res := evaluateAndReclaimWorktreeLocal(ctx, req, s.worktreeProcCheck())
		s.worktreeMu.Unlock()
		return res, nil
	}
	client, err := s.herdr.Client(machine)
	if err != nil {
		return worktreeReclaimResult{}, err
	}
	var out worktreeReclaimResult
	if err := nodeJSON(ctx, client, http.MethodPost, nodeWorktreeReclaimPath, req, &out); err != nil {
		return worktreeReclaimResult{}, err
	}
	out.Machine = machine
	return out, nil
}

func (s *Server) scanRepoWorktreesOn(ctx context.Context, machine, repo string) (worktreeScanResult, error) {
	if machine == "" {
		return scanRepoWorktreesLocal(ctx, s.home, repo)
	}
	m, err := s.herdr.machine(machine)
	if err != nil {
		return worktreeScanResult{}, err
	}
	client, err := s.herdr.Client(machine)
	if err != nil {
		return worktreeScanResult{}, err
	}
	var out worktreeScanResult
	err = nodeJSONWithStatusError(ctx, client, http.MethodPost, nodeWorktreeScanPath,
		worktreeScanRequest{Repo: s.rehomeFromFleet(m, repo)}, &out, func(resp *http.Response) error {
			msg := resp.Status
			if resp.StatusCode == http.StatusBadRequest {
				var result struct{ Error string }
				if err := json.NewDecoder(resp.Body).Decode(&result); err == nil && result.Error != "" {
					msg = result.Error
				}
			}
			return &nodeStatusError{Code: resp.StatusCode, msg: msg}
		})
	return out, err
}

func (s *Server) resolveRepoRootOn(ctx context.Context, machine, repo string) string {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return ""
	}
	if machine == "" {
		return resolveRepoRootLocal(ctx, s.home, repo)
	}
	m, err := s.herdr.machine(machine)
	if err != nil {
		return filepath.Clean(repo)
	}
	client, err := s.herdr.Client(machine)
	if err != nil {
		return filepath.Clean(repo)
	}
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var out worktreeResolveRepoResult
	if err := nodeJSON(rctx, client, http.MethodPost, nodeWorktreeResolveRepoPath,
		worktreeResolveRepoRequest{Repo: s.rehomeFromFleet(m, repo)}, &out); err == nil && out.Repo != "" {
		return filepath.Clean(out.Repo)
	}
	return filepath.Clean(s.rehomeFromFleet(m, repo))
}

// ---------------------------------------------------------------- Hub reservation & concurrency guards

// isWorktreeReclaimingLocked reports whether a non-dry-run reclamation is
// currently in flight for any worktree containing dir on machine.
func (sp *Super) isWorktreeReclaimingLocked(machine, dir string) bool {
	return sp.isWorktreeReclaimingWithSnapLocked(sp.machinePathSnapshot(machine), dir)
}

func (sp *Super) isWorktreeReclaimingWithSnapLocked(snap machinePathSnapshot, dir string) bool {
	if dir == "" || len(sp.worktreeReclaiming) == 0 {
		return false
	}
	clean := snap.normalize(dir)
	prefix := snap.machine + "\x00"
	for key, active := range sp.worktreeReclaiming {
		if !active || !strings.HasPrefix(key, prefix) {
			continue
		}
		wtPath := snap.normalize(strings.TrimPrefix(key, prefix))
		if pathWithinDir(clean, wtPath) || pathWithinDir(wtPath, clean) {
			return true
		}
	}
	return false
}

// reserveWorktreeDirLocked prevents a concurrent prune/reclaim from deleting a
// directory while a spawn or resume targeting it is in progress, and fails fast
// if a non-dry-run reclamation is already running for that directory.
func (sp *Super) reserveWorktreeDirLocked(machine, dir string) (string, error) {
	if dir == "" {
		return "", nil
	}
	clean := filepath.Clean(dir)
	if sp.isWorktreeReclaimingLocked(machine, clean) {
		return "", launchError("retry", fmt.Errorf("worktree %q is currently being reclaimed; retry shortly", clean))
	}
	if sp.worktreePending == nil {
		sp.worktreePending = map[string]int{}
	}
	key := worktreeKey(machine, clean)
	sp.worktreePending[key]++
	return key, nil
}

func (sp *Super) releaseWorktreeDirLocked(key string) {
	if key == "" || sp.worktreePending == nil {
		return
	}
	if n := sp.worktreePending[key]; n <= 1 {
		delete(sp.worktreePending, key)
	} else {
		sp.worktreePending[key] = n - 1
	}
}

func (sp *Super) hasPendingWorktreeReservationLocked(machine, wtPath string) bool {
	return sp.hasPendingWorktreeReservationWithSnapLocked(sp.machinePathSnapshot(machine), wtPath)
}

func (sp *Super) hasPendingWorktreeReservationWithSnapLocked(snap machinePathSnapshot, wtPath string) bool {
	if len(sp.worktreePending) == 0 {
		return false
	}
	cleanWT := snap.normalize(wtPath)
	prefix := snap.machine + "\x00"
	for key, count := range sp.worktreePending {
		if count <= 0 || !strings.HasPrefix(key, prefix) {
			continue
		}
		reserved := snap.normalize(strings.TrimPrefix(key, prefix))
		if pathWithinDir(reserved, cleanWT) || pathWithinDir(cleanWT, reserved) {
			return true
		}
	}
	return false
}

func (sp *Super) beginWorktreeCreateLocked(machine string) {
	if sp.worktreeCreating == nil {
		sp.worktreeCreating = map[string]int{}
	}
	sp.worktreeCreating[machine]++
}

func (sp *Super) endWorktreeCreateLocked(machine string) {
	if sp.worktreeCreating == nil {
		return
	}
	if n := sp.worktreeCreating[machine]; n <= 1 {
		delete(sp.worktreeCreating, machine)
	} else {
		sp.worktreeCreating[machine] = n - 1
	}
}

func (sp *Super) hasWorktreeCreateInFlightLocked(machine string) bool {
	return sp.worktreeCreating[machine] > 0
}

// ---------------------------------------------------------------- Hub lifecycle & reclamation

func (sp *Super) worktreeReclaimCooldown() time.Duration {
	if sp.worktreeCooldownSet {
		return sp.worktreeCooldown
	}
	return defaultWorktreeCooldown
}

func (sp *Super) setWorktreeCooldown(d time.Duration) {
	sp.mu.Lock()
	sp.worktreeCooldown = d
	sp.worktreeCooldownSet = true
	sp.mu.Unlock()
}

func (sp *Super) ensureManagedWorktreesMapLocked() {
	if sp.st.ManagedWorktrees == nil {
		sp.st.ManagedWorktrees = map[string]*ManagedWorktree{}
	}
}

func (sp *Super) registerManagedWorktreeLocked(wt *ManagedWorktree) {
	if wt == nil || wt.Path == "" {
		return
	}
	sp.ensureManagedWorktreesMapLocked()
	wt.Path = filepath.Clean(wt.Path)
	wt.Repo = filepath.Clean(wt.Repo)
	wt.Managed = true
	sp.st.ManagedWorktrees[worktreeKey(wt.Machine, wt.Path)] = wt
	persistManagedWorktree(sp.db, wt)
	sp.changed()
}

func (sp *Super) checkResumeWorktreeAvailableLocked(machine, cwd string) error {
	if cwd == "" || len(sp.st.ManagedWorktrees) == 0 {
		return nil
	}
	snap := sp.machinePathSnapshot(machine)
	cleanCwd := snap.normalize(cwd)
	for _, wt := range sp.st.ManagedWorktrees {
		if wt == nil || !wt.Managed || wt.Machine != machine {
			continue
		}
		if !pathWithinDir(cleanCwd, snap.normalize(wt.Path)) {
			continue
		}
		if !wt.ReclaimedAt.IsZero() {
			return launchError("configuration", fmt.Errorf("managed worktree %q has already been reclaimed", wt.Path))
		}
		if sp.isWorktreeReclaimingWithSnapLocked(snap, wt.Path) {
			return launchError("retry", fmt.Errorf("managed worktree %q is currently being reclaimed; retry shortly", wt.Path))
		}
	}
	return nil
}

func (sp *Super) rebindResumedWorktreeLocked(w *Worker) error {
	if w == nil || w.Cwd == "" || len(sp.st.ManagedWorktrees) == 0 {
		return nil
	}
	snap := sp.machinePathSnapshot(w.Machine)
	cleanCwd := snap.normalize(w.Cwd)
	for _, wt := range sp.st.ManagedWorktrees {
		if wt == nil || !wt.Managed || wt.Machine != w.Machine {
			continue
		}
		if !pathWithinDir(cleanCwd, snap.normalize(wt.Path)) {
			continue
		}
		if !wt.ReclaimedAt.IsZero() {
			return launchError("configuration", fmt.Errorf("managed worktree %q has already been reclaimed", wt.Path))
		}
		if sp.isWorktreeReclaimingWithSnapLocked(snap, wt.Path) {
			return launchError("retry", fmt.Errorf("managed worktree %q is currently being reclaimed; retry shortly", wt.Path))
		}
		w.WorktreeRepo = wt.Repo
		w.WorktreePath = wt.Path
		w.WorktreeBranch = wt.Branch
		w.WorktreeManaged = true
		w.WorktreeReclaimAfter = time.Time{}
		w.WorktreeReclaimNote = ""
		wt.Worker = w.Name
		wt.WorkerCreated = w.CreatedAt
		wt.ReclaimAfter = time.Time{}
		wt.LastSkipGate = ""
		wt.LastSkipReason = ""
		persistManagedWorktree(sp.db, wt)
		sp.changed()
		return nil
	}
	return nil
}

func (sp *Super) bindTaskWorktreeLocked(task *TaskFollowup, w *Worker) {
	if task == nil || w == nil || !w.WorktreeManaged || w.WorktreePath == "" {
		return
	}
	task.Worktrees = mergeTaskWorktrees(task.Worktrees, TaskWorktree{
		Machine: w.Machine,
		Repo:    w.WorktreeRepo,
		Path:    w.WorktreePath,
		Branch:  w.WorktreeBranch,
		Managed: true,
	})
	sp.ensureManagedWorktreesMapLocked()
	key := worktreeKey(w.Machine, w.WorktreePath)
	wt := sp.st.ManagedWorktrees[key]
	if wt == nil {
		wt = &ManagedWorktree{
			Machine:       w.Machine,
			Repo:          w.WorktreeRepo,
			Path:          filepath.Clean(w.WorktreePath),
			Branch:        w.WorktreeBranch,
			Managed:       true,
			Worker:        w.Name,
			WorkerCreated: w.CreatedAt,
			CreatedAt:     w.CreatedAt,
		}
		sp.st.ManagedWorktrees[key] = wt
	}
	wt.TaskPath = task.Path
	wt.ReclaimAfter = time.Time{} // open task keeps the worktree alive
	w.WorktreeReclaimAfter = time.Time{}
	persistManagedWorktree(sp.db, wt)
	sp.changed()
}

func (sp *Super) openTaskForWorktreeLocked(machine, wtPath, workerName string, workerCreated time.Time) string {
	snap := sp.machinePathSnapshot(machine)
	cleanPath := snap.normalize(wtPath)
	for _, task := range sp.st.TaskFollowups {
		if !task.ClosedAt.IsZero() {
			continue
		}
		for _, tw := range task.Worktrees {
			if tw.Machine == machine && snap.normalize(tw.Path) == cleanPath {
				return task.Path
			}
		}
		if workerName != "" && task.Worker == workerName && !workerCreated.IsZero() && task.WorkerCreated.Equal(workerCreated) {
			return task.Path
		}
		if w := sp.taskWorkerLocked(task); w != nil && w.Machine == machine {
			if (w.WorktreePath != "" && snap.normalize(w.WorktreePath) == cleanPath) ||
				(w.Cwd != "" && pathWithinDir(snap.normalize(w.Cwd), cleanPath)) {
				return task.Path
			}
		}
	}
	return ""
}

func (sp *Super) activeWorkerForWorktreeLocked(machine, wtPath string) *Worker {
	snap := sp.machinePathSnapshot(machine)
	cleanPath := snap.normalize(wtPath)
	for _, w := range sp.st.Workers {
		if w.Machine != machine {
			continue
		}
		if w.Ended && !w.launching && !w.stopping && !w.BotAgentRetiring {
			continue
		}
		if (w.WorktreePath != "" && snap.normalize(w.WorktreePath) == cleanPath) ||
			(w.Cwd != "" && pathWithinDir(snap.normalize(w.Cwd), cleanPath)) {
			return w
		}
	}
	return nil
}

// onWorkerEndedLocked schedules reclamation when a worker using a managed
// worktree stops or exits, unless an open task still binds the worktree.
func (sp *Super) onWorkerEndedLocked(w *Worker, now time.Time) bool {
	if w == nil || !w.WorktreeManaged || w.WorktreePath == "" {
		return false
	}
	sp.ensureManagedWorktreesMapLocked()
	key := worktreeKey(w.Machine, w.WorktreePath)
	wt := sp.st.ManagedWorktrees[key]
	if wt == nil {
		wt = &ManagedWorktree{
			Machine:       w.Machine,
			Repo:          w.WorktreeRepo,
			Path:          filepath.Clean(w.WorktreePath),
			Branch:        w.WorktreeBranch,
			Managed:       true,
			Worker:        w.Name,
			WorkerCreated: w.CreatedAt,
			CreatedAt:     w.CreatedAt,
		}
		sp.st.ManagedWorktrees[key] = wt
	}
	if !wt.ReclaimedAt.IsZero() {
		return false
	}
	if active := sp.activeWorkerForWorktreeLocked(wt.Machine, wt.Path); active != nil {
		wt.LastCheckAt = now
		wt.LastSkipGate = worktreeGateActiveUse
		wt.LastSkipReason = fmt.Sprintf("worker %s is still active (%s)", active.Name, workerDisplayStatus(active))
		w.WorktreeReclaimNote = wt.LastSkipReason
		persistManagedWorktree(sp.db, wt)
		sp.changed()
		return false
	}
	if openTask := sp.openTaskForWorktreeLocked(wt.Machine, wt.Path, wt.Worker, wt.WorkerCreated); openTask != "" {
		wt.TaskPath = openTask
		wt.ReclaimAfter = time.Time{}
		wt.LastCheckAt = now
		wt.LastSkipGate = worktreeGateActiveUse
		wt.LastSkipReason = fmt.Sprintf("bound to open task %s", openTask)
		w.WorktreeReclaimAfter = time.Time{}
		w.WorktreeReclaimNote = wt.LastSkipReason
		persistManagedWorktree(sp.db, wt)
		sp.changed()
		return false
	}
	if wt.ReclaimAfter.IsZero() {
		wt.ReclaimAfter = now.Add(sp.worktreeReclaimCooldown())
	}
	wt.LastSkipGate = ""
	wt.LastSkipReason = ""
	w.WorktreeReclaimAfter = wt.ReclaimAfter
	w.WorktreeReclaimNote = ""
	persistManagedWorktree(sp.db, wt)
	sp.changed()
	return !now.Before(wt.ReclaimAfter)
}

// onTaskClosedLocked marks any managed worktrees bound to the closed task as
// eligible for reclamation once their workers are also inactive.
func (sp *Super) onTaskClosedLocked(task *TaskFollowup, now time.Time) bool {
	if task == nil {
		return false
	}
	sp.ensureManagedWorktreesMapLocked()
	var matched []*ManagedWorktree
	seen := map[string]bool{}
	add := func(wt *ManagedWorktree) {
		if wt == nil || !wt.ReclaimedAt.IsZero() {
			return
		}
		k := worktreeKey(wt.Machine, wt.Path)
		if !seen[k] {
			seen[k] = true
			matched = append(matched, wt)
		}
	}
	for _, tw := range task.Worktrees {
		if wt := sp.st.ManagedWorktrees[worktreeKey(tw.Machine, tw.Path)]; wt != nil {
			add(wt)
		}
	}
	for _, wt := range sp.st.ManagedWorktrees {
		if wt.TaskPath == task.Path ||
			(task.Worker != "" && wt.Worker == task.Worker && !task.WorkerCreated.IsZero() && wt.WorkerCreated.Equal(task.WorkerCreated)) {
			add(wt)
		}
	}
	dueNow := false
	for _, wt := range matched {
		wt.TaskPath = task.Path
		if active := sp.activeWorkerForWorktreeLocked(wt.Machine, wt.Path); active != nil {
			wt.LastCheckAt = now
			wt.LastSkipGate = worktreeGateActiveUse
			wt.LastSkipReason = fmt.Sprintf("worker %s is still active (%s)", active.Name, workerDisplayStatus(active))
			persistManagedWorktree(sp.db, wt)
			sp.changed()
			continue
		}
		if other := sp.openTaskForWorktreeLocked(wt.Machine, wt.Path, wt.Worker, wt.WorkerCreated); other != "" {
			wt.LastCheckAt = now
			wt.LastSkipGate = worktreeGateActiveUse
			wt.LastSkipReason = fmt.Sprintf("still bound to open task %s", other)
			persistManagedWorktree(sp.db, wt)
			sp.changed()
			continue
		}
		if wt.ReclaimAfter.IsZero() {
			wt.ReclaimAfter = now.Add(sp.worktreeReclaimCooldown())
		}
		wt.LastSkipGate = ""
		wt.LastSkipReason = ""
		if w := sp.st.Workers[wt.Worker]; w != nil && w.CreatedAt.Equal(wt.WorkerCreated) {
			w.WorktreeReclaimAfter = wt.ReclaimAfter
			w.WorktreeReclaimNote = ""
		}
		persistManagedWorktree(sp.db, wt)
		sp.changed()
		if !now.Before(wt.ReclaimAfter) {
			dueNow = true
		}
	}
	return dueNow
}

func (sp *Super) collectBusyWorktreePathsLocked(machine string) map[string]string {
	return sp.collectBusyWorktreePathsWithSnapLocked(sp.machinePathSnapshot(machine))
}

func (sp *Super) collectBusyWorktreePathsWithSnapLocked(snap machinePathSnapshot) map[string]string {
	machine := snap.machine
	busy := map[string]string{}
	add := func(p, reason string) {
		if p == "" {
			return
		}
		p = filepath.Clean(p)
		if _, exists := busy[p]; !exists {
			busy[p] = reason
		}
	}
	for _, w := range sp.st.Workers {
		if w.Machine != machine {
			continue
		}
		if !w.Ended || w.launching || w.stopping || w.BotAgentRetiring {
			reason := fmt.Sprintf("active worker %s (%s)", w.Name, workerDisplayStatus(w))
			if w.WorktreePath != "" {
				add(w.WorktreePath, reason)
			}
			if w.Cwd != "" {
				add(w.Cwd, reason)
			}
		}
	}
	for _, task := range sp.st.TaskFollowups {
		if !task.ClosedAt.IsZero() {
			continue
		}
		reason := fmt.Sprintf("bound to open task %s", task.Path)
		for _, tw := range task.Worktrees {
			if tw.Machine == machine && tw.Path != "" {
				add(tw.Path, reason)
			}
		}
		if w := sp.taskWorkerLocked(task); w != nil && w.Machine == machine {
			if w.WorktreePath != "" {
				add(w.WorktreePath, fmt.Sprintf("bound to open task %s (worker %s)", task.Path, w.Name))
			}
			if w.Cwd != "" {
				add(w.Cwd, fmt.Sprintf("bound to open task %s (worker %s)", task.Path, w.Name))
			}
		}
	}
	prefix := machine + "\x00"
	for key, count := range sp.worktreePending {
		if count <= 0 || !strings.HasPrefix(key, prefix) {
			continue
		}
		raw := strings.TrimPrefix(key, prefix)
		const reason = "worker spawn or resume is in progress for this worktree"
		add(raw, reason)
		add(snap.normalize(raw), reason)
	}
	return busy
}

func (sp *Super) evaluateAndReclaimRecord(ctx context.Context, wt ManagedWorktree, dryRun, allowUnregistered bool) worktreeReclaimResult {
	key := worktreeKey(wt.Machine, wt.Path)
	baseRes := worktreeReclaimResult{
		Machine:  wt.Machine,
		Repo:     wt.Repo,
		Path:     wt.Path,
		Branch:   wt.Branch,
		Worker:   wt.Worker,
		TaskPath: wt.TaskPath,
		Managed:  wt.Managed,
		DryRun:   dryRun,
	}

	sp.mu.Lock()
	// Re-verify live registration & mutual exclusion atomically before leaving sp.mu.
	if wt.Managed {
		cur := sp.st.ManagedWorktrees[key]
		if cur == nil || !cur.ReclaimedAt.IsZero() || !cur.CreatedAt.Equal(wt.CreatedAt) || cur.WorktreeID != wt.WorktreeID {
			sp.mu.Unlock()
			baseRes.Gate = worktreeGateOwnership
			baseRes.Reason = "worktree registration changed or was already reclaimed"
			return baseRes
		}
		wt = *cur
	} else {
		// Unregistered candidates must never touch a worktree that is currently
		// being created or was just registered by a concurrent spawn.
		if sp.st.ManagedWorktrees[key] != nil {
			sp.mu.Unlock()
			baseRes.Gate = worktreeGateActiveUse
			baseRes.Reason = "worktree is registered as Duomu-managed"
			return baseRes
		}
		if sp.hasWorktreeCreateInFlightLocked(wt.Machine) {
			sp.mu.Unlock()
			baseRes.Gate = worktreeGateActiveUse
			baseRes.Reason = "managed worktree creation is in progress on this machine"
			return baseRes
		}
	}
	snap := sp.machinePathSnapshot(wt.Machine)
	busy := sp.collectBusyWorktreePathsWithSnapLocked(snap)
	if wt.TaskPath != "" {
		if task := sp.st.TaskFollowups[wt.TaskPath]; task != nil && task.ClosedAt.IsZero() {
			busy[filepath.Clean(wt.Path)] = fmt.Sprintf("bound to open task %s", wt.TaskPath)
		}
	}
	if sp.hasPendingWorktreeReservationWithSnapLocked(snap, wt.Path) {
		busy[filepath.Clean(wt.Path)] = "worker spawn or resume is in progress for this worktree"
	}
	if !dryRun {
		if sp.worktreeReclaiming[key] || sp.isWorktreeReclaimingWithSnapLocked(snap, wt.Path) {
			sp.mu.Unlock()
			baseRes.Gate = worktreeGateActiveUse
			baseRes.Reason = "worktree reclamation is already in progress"
			return baseRes
		}
		// If already known busy on Hub, return immediately without entering node reclaim.
		cleanWT := snap.normalize(wt.Path)
		for bp, reason := range busy {
			if pathWithinDir(snap.normalize(bp), cleanWT) {
				sp.mu.Unlock()
				baseRes.Gate = worktreeGateActiveUse
				baseRes.Reason = reason
				sp.recordWorktreeSkip(wt, baseRes)
				return baseRes
			}
		}
		if sp.worktreeReclaiming == nil {
			sp.worktreeReclaiming = map[string]bool{}
		}
		sp.worktreeReclaiming[key] = true
	}
	sp.mu.Unlock()

	if !dryRun {
		defer func() {
			sp.mu.Lock()
			delete(sp.worktreeReclaiming, key)
			sp.mu.Unlock()
		}()
	}

	req := worktreeReclaimRequest{
		Repo:              wt.Repo,
		Path:              wt.Path,
		Branch:            wt.Branch,
		BaseRef:           wt.BaseRef,
		GitDir:            wt.GitDir,
		WorktreeID:        wt.WorktreeID,
		Managed:           wt.Managed,
		AllowUnregistered: allowUnregistered,
		DryRun:            dryRun,
		BusyPaths:         busy,
	}
	res, err := sp.s.reclaimManagedWorktreeOn(ctx, wt.Machine, req)
	if err != nil {
		baseRes.Gate = worktreeGateActiveUse
		baseRes.Reason = fmt.Sprintf("cannot reach machine %q to verify safety gates: %v", orStr(wt.Machine, "hub"), err)
		return baseRes
	}
	res.Machine = wt.Machine
	res.Worker = wt.Worker
	res.TaskPath = wt.TaskPath

	if !dryRun && wt.Managed {
		sp.recordWorktreeOutcome(wt, res)
	}
	return res
}

func (sp *Super) recordWorktreeSkip(wt ManagedWorktree, res worktreeReclaimResult) {
	if !wt.Managed {
		return
	}
	sp.recordWorktreeOutcome(wt, res)
}

func (sp *Super) recordWorktreeOutcome(wt ManagedWorktree, res worktreeReclaimResult) {
	now := sp.now()
	key := worktreeKey(wt.Machine, wt.Path)
	sp.mu.Lock()
	if cur := sp.st.ManagedWorktrees[key]; cur != nil && cur.CreatedAt.Equal(wt.CreatedAt) && cur.WorktreeID == wt.WorktreeID {
		cur.LastCheckAt = now
		if res.Reclaimed {
			cur.ReclaimedAt = now
			cur.LastSkipGate = ""
			cur.LastSkipReason = ""
		} else {
			cur.LastSkipGate = res.Gate
			cur.LastSkipReason = res.Reason
		}
		persistManagedWorktree(sp.db, cur)
		if w := sp.st.Workers[cur.Worker]; w != nil && w.CreatedAt.Equal(cur.WorkerCreated) {
			if res.Reclaimed {
				w.WorktreeReclaimedAt = now
				w.WorktreeReclaimNote = ""
			} else {
				w.WorktreeReclaimNote = fmt.Sprintf("[%s] %s", res.Gate, res.Reason)
			}
		}
		sp.changed()
	}
	sp.mu.Unlock()
	sp.flush()
}

// reclaimDueWorktrees evaluates every managed worktree whose ReclaimAfter has
// elapsed on the given online machines (nil online map means all machines).
func (sp *Super) reclaimDueWorktrees(ctx context.Context, online map[string]bool, now time.Time) []worktreeReclaimResult {
	sp.mu.Lock()
	var due []ManagedWorktree
	for _, wt := range sp.st.ManagedWorktrees {
		if wt == nil || !wt.Managed || !wt.ReclaimedAt.IsZero() {
			continue
		}
		// Backfill ReclaimAfter for ended workers that have no open task.
		if wt.ReclaimAfter.IsZero() && wt.Worker != "" {
			if w := sp.st.Workers[wt.Worker]; w != nil && w.CreatedAt.Equal(wt.WorkerCreated) && w.Ended {
				if sp.openTaskForWorktreeLocked(wt.Machine, wt.Path, wt.Worker, wt.WorkerCreated) == "" {
					base := w.EndedAt
					if base.IsZero() {
						base = now
					}
					wt.ReclaimAfter = base.Add(sp.worktreeReclaimCooldown())
					w.WorktreeReclaimAfter = wt.ReclaimAfter
					persistManagedWorktree(sp.db, wt)
					sp.changed()
				}
			}
		}
		if wt.ReclaimAfter.IsZero() || now.Before(wt.ReclaimAfter) {
			continue
		}
		if online != nil && !online[wt.Machine] {
			continue
		}
		due = append(due, *wt)
	}
	sp.mu.Unlock()

	if len(due) == 0 {
		return nil
	}
	results := make([]worktreeReclaimResult, 0, len(due))
	for _, wt := range due {
		rctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		res := sp.evaluateAndReclaimRecord(rctx, wt, false, false)
		cancel()
		if res.Reclaimed {
			log.Printf("worktree: safely reclaimed %s (branch %s, deleted_branch=%v)", res.Path, res.Branch, res.BranchDeleted)
		} else if res.Gate != "" {
			log.Printf("worktree: kept %s (gate=%s: %s)", res.Path, res.Gate, res.Reason)
		}
		results = append(results, res)
	}
	return results
}

// tickManagedWorktrees runs the periodic worktree reclamation sweep off the
// tick goroutine so git/node I/O never stalls the main scheduler loop.
func (sp *Super) tickManagedWorktrees(parent context.Context, answered map[string]bool, now time.Time) {
	sp.mu.Lock()
	if sp.worktreeSweeping || len(sp.st.ManagedWorktrees) == 0 {
		sp.mu.Unlock()
		return
	}
	if !sp.worktreeSweepAt.IsZero() && now.Sub(sp.worktreeSweepAt) < worktreeSweepInterval {
		sp.mu.Unlock()
		return
	}
	hasDue := false
	for _, wt := range sp.st.ManagedWorktrees {
		if wt != nil && wt.Managed && wt.ReclaimedAt.IsZero() &&
			((!wt.ReclaimAfter.IsZero() && !now.Before(wt.ReclaimAfter)) || wt.ReclaimAfter.IsZero()) {
			hasDue = true
			break
		}
	}
	if !hasDue {
		sp.worktreeSweepAt = now
		sp.mu.Unlock()
		return
	}
	sp.worktreeSweeping = true
	sp.worktreeSweepAt = now
	online := make(map[string]bool, len(answered))
	for k, v := range answered {
		online[k] = v
	}
	sp.mu.Unlock()

	go func() {
		defer func() {
			sp.mu.Lock()
			sp.worktreeSweeping = false
			sp.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(parent, time.Minute)
		defer cancel()
		sp.reclaimDueWorktrees(ctx, online, now)
	}()
}

// resolveRepoFilters canonicalizes a --repo filter on every relevant machine
// (local hub and any target remote node) so symlink aliases and subdirectories
// match stored canonical ManagedWorktree.Repo values consistently.
func (sp *Super) resolveRepoFilters(ctx context.Context, machineFilter string, hasMachineFilter bool, repoFilter string) map[string]string {
	repoFilter = strings.TrimSpace(repoFilter)
	if repoFilter == "" {
		return nil
	}
	machines := map[string]bool{}
	if hasMachineFilter {
		machines[machineFilter] = true
	} else {
		machines[""] = true
		sp.mu.Lock()
		for _, wt := range sp.st.ManagedWorktrees {
			if wt != nil {
				machines[wt.Machine] = true
			}
		}
		sp.mu.Unlock()
	}
	resolved := make(map[string]string, len(machines))
	for m := range machines {
		resolved[m] = sp.s.resolveRepoRootOn(ctx, m, repoFilter)
	}
	return resolved
}

func repoFilterMatches(wtRepo, rawFilter, resolvedForMachine string) bool {
	if rawFilter == "" {
		return true
	}
	cleanWT := filepath.Clean(wtRepo)
	if cleanWT == filepath.Clean(rawFilter) {
		return true
	}
	return resolvedForMachine != "" && cleanWT == filepath.Clean(resolvedForMachine)
}

// ListWorktrees returns a sorted snapshot of tracked managed worktrees.
func (sp *Super) ListWorktrees(machine, repo string, includeReclaimed bool) []ManagedWorktree {
	return sp.ListWorktreesCtx(context.Background(), machine, repo, includeReclaimed)
}

// ListWorktreesCtx resolves --repo on the target machine(s) before filtering
// managed worktrees so symlink aliases and subdirectories match consistently.
func (sp *Super) ListWorktreesCtx(ctx context.Context, machine, repo string, includeReclaimed bool) []ManagedWorktree {
	hasMachine := strings.TrimSpace(machine) != ""
	machineFilter := ""
	if hasMachine {
		machineFilter = sp.s.machineByName(machine)
	}
	repoFilter := strings.TrimSpace(repo)
	resolved := sp.resolveRepoFilters(ctx, machineFilter, hasMachine, repoFilter)

	sp.mu.Lock()
	defer sp.mu.Unlock()
	out := make([]ManagedWorktree, 0, len(sp.st.ManagedWorktrees))
	for _, wt := range sp.st.ManagedWorktrees {
		if wt == nil {
			continue
		}
		if !includeReclaimed && !wt.ReclaimedAt.IsZero() {
			continue
		}
		if hasMachine && wt.Machine != machineFilter {
			continue
		}
		if repoFilter != "" && !repoFilterMatches(wt.Repo, repoFilter, resolved[wt.Machine]) {
			continue
		}
		out = append(out, *wt)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].Path < out[j].Path
	})
	return out
}

// PruneWorktrees evaluates matching worktrees immediately against all 5 safety
// gates (ignoring the 24h auto-reclaim cooldown, while strictly enforcing every
// safety gate). When req.IncludeUnregistered is true and req.Repo is provided,
// it also scans <repo>/.claude/worktrees/* for historical orphan worktrees.
func (sp *Super) PruneWorktrees(ctx context.Context, req worktreePruneRequest) (worktreePruneResult, error) {
	if req.IncludeUnregistered && strings.TrimSpace(req.Repo) == "" {
		return worktreePruneResult{}, errors.New("--include-unregistered requires --repo <path>")
	}
	hasMachine := strings.TrimSpace(req.Machine) != ""
	machineFilter := ""
	if hasMachine {
		machineFilter = sp.s.machineByName(req.Machine)
	}
	repoFilter := strings.TrimSpace(req.Repo)
	resolved := sp.resolveRepoFilters(ctx, machineFilter, hasMachine, repoFilter)

	sp.mu.Lock()
	var candidates []ManagedWorktree
	seen := map[string]bool{}
	for _, wt := range sp.st.ManagedWorktrees {
		if wt == nil || !wt.ReclaimedAt.IsZero() {
			continue
		}
		if hasMachine && wt.Machine != machineFilter {
			continue
		}
		if req.Worker != "" && wt.Worker != req.Worker {
			continue
		}
		if repoFilter != "" && !repoFilterMatches(wt.Repo, repoFilter, resolved[wt.Machine]) {
			continue
		}
		k := worktreeKey(wt.Machine, wt.Path)
		seen[k] = true
		candidates = append(candidates, *wt)
	}
	sp.mu.Unlock()

	if req.IncludeUnregistered && req.Worker == "" {
		scan, err := sp.s.scanRepoWorktreesOn(ctx, machineFilter, repoFilter)
		if err != nil {
			return worktreePruneResult{}, err
		}
		for _, entry := range scan.Entries {
			k := worktreeKey(machineFilter, entry.Path)
			if seen[k] {
				continue
			}
			seen[k] = true
			candidates = append(candidates, ManagedWorktree{
				Machine: machineFilter,
				Repo:    entry.Repo,
				Path:    entry.Path,
				Branch:  entry.Branch,
				Managed: false,
			})
		}
	}

	sort.Slice(candidates, func(i, j int) bool { return candidates[i].Path < candidates[j].Path })

	out := worktreePruneResult{
		DryRun:  req.DryRun,
		Results: make([]worktreeReclaimResult, 0, len(candidates)),
	}
	for _, wt := range candidates {
		allowUnreg := req.IncludeUnregistered && !wt.Managed
		res := sp.evaluateAndReclaimRecord(ctx, wt, req.DryRun, allowUnreg)
		out.Checked++
		if res.Eligible {
			out.Eligible++
		}
		if res.Reclaimed {
			out.Reclaimed++
		} else if !req.DryRun || !res.Eligible {
			out.Kept++
		}
		out.Results = append(out.Results, res)
	}
	return out, nil
}

// ---------------------------------------------------------------- Hub HTTP endpoints

func (s *Server) superWorktreesList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	list := s.sup.ListWorktreesCtx(r.Context(), strings.TrimSpace(q.Get("machine")), strings.TrimSpace(q.Get("repo")), q.Get("all") == "1")
	writeJSON(w, http.StatusOK, map[string]any{"worktrees": list})
}

func (s *Server) superWorktreesPrune(w http.ResponseWriter, r *http.Request) {
	var req worktreePruneRequest
	if !decode(w, r, &req) {
		return
	}
	res, err := s.sup.PruneWorktrees(r.Context(), req)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}
