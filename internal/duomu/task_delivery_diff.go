package duomu

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const nodeTaskDeliveryDiffPath = "/api/task-delivery/diff"
const deliveryDiffLimit = 1 << 20

var deliveryFullSHA = regexp.MustCompile(`^(?:[a-f0-9]{40}|[a-f0-9]{64})$`)

func fullDeliverySHA(sha string) bool { return deliveryFullSHA.MatchString(sha) }

func localDeliveryHead(ctx context.Context, dir string) string {
	head, err := deliveryGit(ctx, dir, "rev-parse", "--verify", "HEAD")
	if err != nil || !fullDeliverySHA(head) {
		return ""
	}
	return head
}

type deliveryChange struct {
	Title string `json:"title"`
	Head  string `json:"head"`
	Base  string `json:"base"`
	dir   string
}

type deliveryDiff struct {
	Change    *deliveryChange `json:"change,omitempty"`
	Patch     string          `json:"patch,omitempty"`
	Truncated bool            `json:"truncated,omitempty"`
}

func findDeliveryChange(ctx context.Context, cwd string, cursor *deliveryCursor, branch *deliveryBranch) *deliveryChange {
	if cursor == nil {
		return nil
	}
	dir, head, title := cwd, "", ""
	var bases []string
	if branch != nil {
		dir, head, title = branch.push.Dir, branch.SHA, branch.Title
	} else {
		if !fullDeliverySHA(cursor.Head) {
			return nil
		}
		commit, err := deliveryGit(ctx, cwd, "show", "-s", "--format=%H%x09%s", "HEAD", "--")
		if err != nil {
			return nil
		}
		head, title, _ = strings.Cut(commit, "\t")
		if head == cursor.Head {
			return nil
		}
	}
	if !fullDeliverySHA(head) {
		return nil
	}
	if fullDeliverySHA(cursor.Head) {
		if _, err := deliveryGit(ctx, dir, "merge-base", "--is-ancestor", cursor.Head, head); err == nil {
			bases = append(bases, cursor.Head)
		}
	}
	if branch != nil {
		if branch.target != "" {
			if base, err := deliveryGit(ctx, dir, "merge-base", branch.target, head); err == nil {
				bases = append(bases, base)
			}
		}
		if branch.push.Previous != "" {
			if base, err := deliveryGit(ctx, dir, "rev-parse", "--verify", branch.push.Previous+"^{commit}"); err == nil {
				bases = append(bases, base)
			}
		}
		if base, err := deliveryGit(ctx, dir, "rev-parse", "--verify", head+"^"); err == nil {
			bases = append(bases, base)
		}
	}
	for _, base := range bases {
		if fullDeliverySHA(base) && base != head {
			return &deliveryChange{Title: clip(title, 200), Head: head, Base: base, dir: dir}
		}
	}
	return nil
}

func (s *Server) readTaskDeliveryDiff(ctx context.Context, req taskDeliveryRequest) (deliveryDiff, error) {
	if req.Cwd == "" || req.Cursor == nil {
		return deliveryDiff{}, nil
	}
	cwd := s.expand(req.Cwd)
	if s.isWorkbenchRouterDir(cwd) {
		return deliveryDiff{}, nil
	}
	if dir, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = dir
	}
	paths := newDeliveryArtifacts(s)
	if paths.privatePath(cwd) {
		return deliveryDiff{}, nil
	}
	pushes, complete := s.deliveryPushes(ctx, req, cwd, nil)
	branch := discoverDeliveryBranch(ctx, cwd, pushes)
	if !complete && branch == nil {
		return deliveryDiff{}, nil
	}
	change := findDeliveryChange(ctx, cwd, req.Cursor, branch)
	if change == nil || paths.privatePath(change.dir) {
		return deliveryDiff{}, nil
	}
	diff := deliveryDiff{Change: change}
	cmd := exec.CommandContext(ctx, "git", "-c", "core.fsmonitor=false", "diff", "--no-ext-diff", "--no-textconv",
		"--no-color", change.Base, change.Head, "--")
	cmd.Dir = change.dir
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return diff, err
	}
	if err := cmd.Start(); err != nil {
		return diff, err
	}
	body, err := io.ReadAll(io.LimitReader(stdout, deliveryDiffLimit+1))
	if len(body) > deliveryDiffLimit {
		diff.Truncated = true
		end := deliveryDiffLimit
		for end > deliveryDiffLimit-(utf8.UTFMax-1) && !utf8.RuneStart(body[end]) {
			end--
		}
		diff.Patch = string(body[:end])
		killErr := cmd.Process.Kill()
		waitErr := cmd.Wait()
		if killErr != nil && waitErr != nil {
			return diff, waitErr
		}
		return diff, err
	}
	waitErr := cmd.Wait()
	if err != nil {
		return diff, err
	}
	diff.Patch = string(body)
	return diff, waitErr
}

func (s *Server) nodeTaskDeliveryDiff(w http.ResponseWriter, r *http.Request) {
	var req taskDeliveryRequest
	if !decode(w, r, &req) {
		return
	}
	result, err := s.readTaskDeliveryDiff(r.Context(), req)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "暂时无法计算改动"})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) superTaskDeliveryDiff(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeTaskDelivery(w, r) {
		return
	}
	path := r.URL.Query().Get("path")
	sp := s.sup
	task, worker, binding, err := sp.taskDeliverySnapshot(path)
	if errors.Is(err, errTaskMissing) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "找不到任务"})
		return
	}
	if err != nil || worker == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "找不到任务的工作目录"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	req := worker.request(task.DeliveryCursor)
	var result deliveryDiff
	if worker.Machine == "" {
		result, err = s.readTaskDeliveryDiff(ctx, req)
	} else {
		var client *http.Client
		client, err = s.herdr.Client(worker.Machine)
		if err == nil {
			err = nodeJSON(ctx, client, http.MethodPost, nodeTaskDeliveryDiffPath, req, &result)
		}
	}
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "暂时无法从任务所在电脑读取改动"})
		return
	}
	current, currentWorker, currentBinding, err := sp.taskDeliverySnapshot(path)
	if err != nil || !sameTaskDeliveryRun(task, worker, current, currentWorker) || currentBinding != binding {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "任务已更新，请重新打开交付"})
		return
	}
	if result.Change == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "本轮没有可核实的改动"})
		return
	}
	writeJSON(w, http.StatusOK, result)
}
