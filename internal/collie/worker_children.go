package collie

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// nodeChildProcsPath lists the live descendants of a process on a node.
const nodeChildProcsPath = "/api/node/child-processes"

// footerShells is a footer's count of shells an agent started. It leaves
// the next "·" alone so a second count on the line is matched too.
var footerShells = regexp.MustCompile(`(?i)·\s*[1-9]\d*\s+(?:background\s+)?shells?(?:\(s\))?(?:\s|$)`)

// shellOnlyFooter: every line of the footer counts shells and nothing else.
// Claude can keep "· 1 shell" there after the shell has exited.
func shellOnlyFooter(footer string) bool {
	for l := range strings.SplitSeq(footer, "\n") {
		if !footerShells.MatchString(l) {
			return false
		}
		rest := footerShells.ReplaceAllString(l, "·")
		if bgFooter.MatchString(rest) || bgRunningLine.MatchString(rest) {
			return false
		}
	}
	return footer != ""
}

// workerBackgroundLeft is the background work that keeps a settled worker's
// pane open: a footer that counts only shells is checked against the agent's
// process tree, and lets the pane close once no process runs under it.
func (s *Server) workerBackgroundLeft(ctx context.Context, pane, footer, status string) string {
	if !shellOnlyFooter(footer) || status != "idle" && status != "done" {
		return footer
	}
	n, err := s.paneAgentChildren(ctx, pane)
	switch {
	case err != nil:
		return footer + "（无法核对子进程：" + err.Error() + "）"
	case n > 0:
		return footer
	}
	return ""
}

// paneAgentChildren counts the processes running under the program in the
// foreground of a pane.
func (s *Server) paneAgentChildren(ctx context.Context, pane string) (int, error) {
	info, err := s.herdr.PaneProcessInfo(ctx, pane)
	if err != nil {
		return 0, err
	}
	if info.ForegroundGroup == nil || *info.ForegroundGroup <= 0 || *info.ForegroundGroup == info.ShellPID {
		return 0, errors.New("窗格没有前台程序")
	}
	pid := *info.ForegroundGroup
	_, machine := split(pane)
	if machine == "" {
		return localChildProcs(ctx, pid)
	}
	client, err := s.herdr.Client(machine)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://node"+nodeChildProcsPath+"?pid="+url.QueryEscape(strconv.Itoa(pid)), nil)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("%s 返回 %s", machine, resp.Status)
	}
	var body struct {
		Count int `json:"count"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return 0, err
	}
	return body.Count, nil
}

// localChildProcs counts the live descendants of pid on this machine.
func localChildProcs(ctx context.Context, pid int) (int, error) {
	ps, err := listProcsContext(ctx)
	if err != nil {
		return 0, err
	}
	if ps[pid] == nil {
		// Gone between the two reads, or never seen: its children are unknown.
		return 0, fmt.Errorf("进程 %d 不在进程表中", pid)
	}
	n := 0
	for _, p := range ps {
		for q, depth := ps[p.ppid], 0; q != nil && depth < 64; q, depth = ps[q.ppid], depth+1 {
			if q.pid == pid {
				n++
				break
			}
		}
	}
	return n, nil
}

func (s *Server) nodeChildProcs(w http.ResponseWriter, r *http.Request) {
	pid, err := strconv.Atoi(r.URL.Query().Get("pid"))
	if err != nil || pid <= 1 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "pid required"})
		return
	}
	n, err := localChildProcs(r.Context(), pid)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"count": n})
}
