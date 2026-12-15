package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ---- Linux oom_score_adj=+500 (unprivileged, works on cgroup v1 and v2) ----

// bumpProcessOOMScoreAdjAt raises /proc/<pid>/oom_score_adj to targetAdj if lower.
// Returns (bumped, verified): verified is true iff the process is confirmed >= targetAdj.
func bumpProcessOOMScoreAdjAt(goos, procRoot string, selfPID, pid, targetAdj int) (bumped, verified bool) {
	if goos != "linux" || pid <= 1 || pid == selfPID || targetAdj <= 0 || targetAdj > 1000 {
		return false, false
	}
	p := filepath.Join(procRoot, strconv.Itoa(pid), "oom_score_adj")
	raw, err := os.ReadFile(p)
	if err != nil {
		return false, false
	}
	cur, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		return false, false
	}
	if cur >= targetAdj {
		return false, true
	}
	if err := os.WriteFile(p, []byte(strconv.Itoa(targetAdj)+"\n"), 0o644); err != nil {
		return false, false
	}
	after, err := os.ReadFile(p)
	if err != nil {
		return false, false
	}
	v, err := strconv.Atoi(strings.TrimSpace(string(after)))
	return err == nil && v >= targetAdj, err == nil && v >= targetAdj
}

// bumpProcessTreeOOMScoreAdjAt raises oom_score_adj for rootPID, its descendants,
// and extraPIDs. allOK is true iff rootPID was valid and every targeted process
// (excluding selfPID/PID<=1) is verified >= targetAdj.
func bumpProcessTreeOOMScoreAdjAt(goos, procRoot string, selfPID, rootPID int, extraPIDs []int, targetAdj int) (bumped int, allOK bool) {
	if goos != "linux" || targetAdj <= 0 || rootPID <= 1 || rootPID == selfPID {
		return 0, false
	}
	seen, targets := map[int]bool{}, []int{}
	add := func(pid int) {
		if pid > 1 && pid != selfPID && !seen[pid] {
			seen[pid] = true
			targets = append(targets, pid)
		}
	}
	children, _ := readLinuxProcTree(procRoot)
	add(rootPID)
	for q := []int{rootPID}; len(q) > 0; q = q[1:] {
		for _, ch := range children[q[0]] {
			if !seen[ch] {
				add(ch)
				q = append(q, ch)
			}
		}
	}
	for _, pid := range extraPIDs {
		add(pid)
	}
	if len(targets) == 0 {
		return 0, false
	}
	allOK = true
	for _, pid := range targets {
		b, ok := bumpProcessOOMScoreAdjAt(goos, procRoot, selfPID, pid, targetAdj)
		if b {
			bumped++
		}
		if !ok {
			allOK = false
		}
	}
	return bumped, allOK
}

// raiseWorkerPaneOOMScoreAdj raises Linux oom_score_adj=+500 for a non-Router
// worker pane's process tree, on both the local hub and remote Linux nodes.
func (s *Server) raiseWorkerPaneOOMScoreAdj(ctx context.Context, paneID, name string) {
	if s == nil || s.herdr == nil || paneID == "" || name == "" || name == routerName {
		return
	}
	rg := s.resGuardPtr()
	_, machine := split(paneID)
	if machine == "" && rg.goos() != "linux" {
		return
	}
	if machine != "" {
		m, err := s.herdr.machine(machine)
		if err != nil || !strings.HasPrefix(strings.ToLower(m.OS), "linux") {
			return
		}
	}
	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	pi, err := s.herdr.PaneProcessInfo(pctx, paneID)
	if err != nil || pi.ShellPID <= 1 {
		return
	}
	extra := make([]int, 0, len(pi.ForegroundProcesses))
	for _, p := range pi.ForegroundProcesses {
		if p.PID > 1 {
			extra = append(extra, p.PID)
		}
	}
	if machine == "" {
		bumpProcessTreeOOMScoreAdjAt(rg.goos(), rg.procRoot(), rg.selfPID(), pi.ShellPID, extra, workerOOMScoreAdj)
		return
	}
	s.postRemoteNodeOOMAdjRoots(pctx, machine, []oomAdjRoot{{PID: pi.ShellPID, Extra: extra}})
}

// ---- Node HTTP endpoints & remote clients ----

func (s *Server) nodeResources(w http.ResponseWriter, r *http.Request) {
	rg := s.resGuardPtr()
	sample, ok := rg.readHost(s.sysmon)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "host resource probe unavailable"})
		return
	}
	resp := nodeResourcesResponse{HostResourceSample: sample}
	if raw := strings.TrimSpace(r.URL.Query().Get("pids")); raw != "" {
		var pids []int
		for _, tok := range strings.Split(raw, ",") {
			if len(pids) >= guardMaxNodeQueryPIDs {
				break
			}
			if pid, err := strconv.Atoi(strings.TrimSpace(tok)); err == nil && pid > 0 {
				pids = append(pids, pid)
			}
		}
		if len(pids) > 0 {
			resp.TreeRSS = rg.readTreeRSS(pids)
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) nodeOOMAdj(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Roots []oomAdjRoot `json:"roots"`
		PIDs  []int        `json:"pids"`
	}
	if !decode(w, r, &body) {
		return
	}
	rg := s.resGuardPtr()
	if rg.goos() != "linux" {
		writeJSON(w, http.StatusOK, oomAdjResponse{})
		return
	}
	roots := body.Roots
	if len(roots) == 0 && len(body.PIDs) > 0 {
		for _, pid := range body.PIDs {
			roots = append(roots, oomAdjRoot{PID: pid})
		}
	}
	resp := oomAdjResponse{}
	limit := min(len(roots), guardMaxNodeQueryPIDs)
	for _, root := range roots[:limit] {
		if root.PID <= 1 {
			continue
		}
		b, ok := bumpProcessTreeOOMScoreAdjAt(rg.goos(), rg.procRoot(), rg.selfPID(), root.PID, root.Extra, workerOOMScoreAdj)
		resp.Bumped += b
		if ok {
			resp.OKRoots = append(resp.OKRoots, root.PID)
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) fetchRemoteNodeResources(ctx context.Context, machineID string, pids []int) (nodeResourcesResponse, bool) {
	if s == nil || s.herdr == nil || machineID == "" {
		return nodeResourcesResponse{}, false
	}
	client, err := s.herdr.Client(machineID)
	if err != nil {
		return nodeResourcesResponse{}, false
	}
	u := "http://node" + nodeResourcesPath
	if len(pids) > 0 {
		parts := make([]string, 0, min(len(pids), guardMaxNodeQueryPIDs))
		for _, pid := range pids {
			if pid > 0 {
				parts = append(parts, strconv.Itoa(pid))
				if len(parts) >= guardMaxNodeQueryPIDs {
					break
				}
			}
		}
		if len(parts) > 0 {
			u += "?pids=" + url.QueryEscape(strings.Join(parts, ","))
		}
	}
	rctx, cancel := context.WithTimeout(ctx, guardRemoteTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, u, nil)
	if err != nil {
		return nodeResourcesResponse{}, false
	}
	resp, err := client.Do(req)
	if err != nil {
		return nodeResourcesResponse{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nodeResourcesResponse{}, false
	}
	var out nodeResourcesResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.TotalBytes == 0 {
		return nodeResourcesResponse{}, false
	}
	return out, true
}

// postRemoteNodeOOMAdjRoots sends complete worker roots in batches of guardOOMBatchRoots
// so no worker tree is truncated mid-way, returning total bumped and confirmed root PIDs.
func (s *Server) postRemoteNodeOOMAdjRoots(ctx context.Context, machineID string, roots []oomAdjRoot) (int, map[int]bool) {
	confirmed := map[int]bool{}
	if s == nil || s.herdr == nil || machineID == "" || len(roots) == 0 {
		return 0, confirmed
	}
	client, err := s.herdr.Client(machineID)
	if err != nil {
		return 0, confirmed
	}
	totalBumped := 0
	for start := 0; start < len(roots); start += guardOOMBatchRoots {
		if ctx.Err() != nil {
			break
		}
		end := min(start+guardOOMBatchRoots, len(roots))
		payload, _ := json.Marshal(map[string]any{"roots": roots[start:end]})
		rctx, cancel := context.WithTimeout(ctx, guardRemoteTimeout)
		req, err := http.NewRequestWithContext(rctx, http.MethodPost, "http://node"+nodeOOMAdjPath, bytes.NewReader(payload))
		if err != nil {
			cancel()
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			continue
		}
		if resp.StatusCode == http.StatusOK {
			var out oomAdjResponse
			if json.NewDecoder(resp.Body).Decode(&out) == nil {
				totalBumped += out.Bumped
				for _, pid := range out.OKRoots {
					confirmed[pid] = true
				}
			}
		}
		resp.Body.Close()
		cancel()
	}
	return totalBumped, confirmed
}
