package duomu

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"syscall"
	"time"
)

// workerOrphansPath is the node route that ends what a closed worker pane
// left running on that machine.
const workerOrphansPath = "/api/worker-orphans"

// reapLocalOrphans ends this machine's tagged processes; tests replace it so
// unit tests never scan the real process table.
var reapLocalOrphans = reapPaneProcesses

// orphanGrace is how long a process gets to exit on SIGTERM before SIGKILL;
// orphanBudget bounds a whole reap, SIGKILL included, whatever its caller has
// left. Variables so tests can shorten them.
var (
	orphanGrace  = 3 * time.Second
	orphanBudget = orphanGrace + 2*orphanKillRead
)

// An agent CLI runs its tool commands in sessions of their own, away from the
// terminal. Killed with SIGKILL it cannot end them, and closing its pane does
// not reach them: they live on under init. Every one of them still carries the
// worker's instance ID and pane ID in its environment, which no human terminal
// and no other worker has. Only processes carrying both are ended.

// reapWorkerOrphans ends, in the background, the processes a just-closed
// worker pane left behind on the machine that ran it: the tick and the
// closing request do not wait for the grace period. Errors are logged; the
// pane is closed either way.
func (h *Herdr) reapWorkerOrphans(ctx context.Context, pane, instance string) {
	if instance == "" || pane == "" {
		return // a worker without an instance ID tags nothing
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), orphanBudget)
	h.orphanReaps.Add(1)
	go func() {
		defer h.orphanReaps.Done()
		defer cancel()
		h.reapWorkerOrphansNow(ctx, pane, instance)
	}()
}

func (h *Herdr) reapWorkerOrphansNow(ctx context.Context, pane, instance string) {
	local, machine := split(pane)
	if machine == "" {
		if n, err := reapLocalOrphans(ctx, local, instance); err != nil {
			log.Printf("worker pane %s: end leftover processes: %v", pane, err)
		} else if n > 0 {
			log.Printf("worker pane %s: ended %d leftover process(es)", pane, n)
		}
		return
	}
	client, err := h.Client(machine)
	if err != nil {
		log.Printf("worker pane %s: end leftover processes: %v", pane, err)
		return
	}
	var out struct {
		Ended int `json:"ended"`
	}
	err = nodeJSON(ctx, client, http.MethodPost, workerOrphansPath, map[string]string{"pane": local, "instance": instance}, &out)
	var status *nodeStatusError
	switch {
	case errors.As(err, &status) && status.Code == http.StatusNotFound:
		// An older node has no such route; its leftovers stay as before.
	case err != nil:
		log.Printf("worker pane %s: end leftover processes: %v", pane, err)
	case out.Ended > 0:
		log.Printf("worker pane %s: ended %d leftover process(es)", pane, out.Ended)
	}
}

// endWorkerOrphans serves workerOrphansPath on the node, for its hub only
// (NodeRoutes). The reap outlives a hub that stops waiting for the answer.
func (s *Server) endWorkerOrphans(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Pane     string `json:"pane"`
		Instance string `json:"instance"`
	}
	if !decode(w, r, &body) {
		return
	}
	if body.Pane == "" || body.Instance == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "pane and instance are required"})
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), orphanBudget)
	defer cancel()
	n, err := reapLocalOrphans(ctx, body.Pane, body.Instance)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ended": n})
}

// reapPaneProcesses ends this machine's processes tagged with pane and
// instance: SIGTERM, then SIGKILL for what is still there and still tagged.
func reapPaneProcesses(ctx context.Context, pane, instance string) (int, error) {
	pids, err := paneOrphans(ctx, pane, instance)
	if err != nil || len(pids) == 0 {
		return 0, err
	}
	for _, pid := range pids {
		if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
			log.Printf("end pid %d of pane %s: %v", pid, pane, err)
		}
	}
	// Wait on the signalled pids alone, not the whole process table.
	waiting := pids
	for deadline := time.Now().Add(orphanGrace); len(waiting) > 0 && time.Now().Before(deadline); {
		time.Sleep(orphanPoll)
		var still []int
		for _, pid := range waiting {
			if paneTagged(procEnv(pid), pane, instance) {
				still = append(still, pid)
			}
		}
		waiting = still
	}
	if len(waiting) == 0 {
		return len(pids), nil
	}
	// One full read before SIGKILL: a pid that exited may have been reused.
	// Its own deadline: a caller out of time must not skip the SIGKILL.
	killCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), orphanKillRead)
	defer cancel()
	left, err := paneOrphans(killCtx, pane, instance)
	if err != nil {
		return len(pids), err
	}
	for _, pid := range left {
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			log.Printf("kill pid %d of pane %s: %v", pid, pane, err)
		}
	}
	return len(pids), nil
}

// orphanPoll is how often a signalled pid is checked during the grace period;
// orphanKillRead bounds the process table read before SIGKILL.
const (
	orphanPoll     = 250 * time.Millisecond
	orphanKillRead = 5 * time.Second
)

// paneOrphans lists the processes tagged with pane and instance, never this
// process or its ancestors (a hub started inside a worker pane carries its tags).
func paneOrphans(ctx context.Context, pane, instance string) ([]int, error) {
	ps, err := listProcsContext(ctx)
	if err != nil {
		return nil, err
	}
	return taggedProcs(ps, os.Getpid(), pane, instance, procEnv), nil
}

func procEnv(pid int) map[string]string {
	_, env, err := procArgs(pid)
	if err != nil {
		return nil // gone, or another user's
	}
	return env
}

func taggedProcs(ps map[int]*proc, self int, pane, instance string, envOf func(int) map[string]string) []int {
	mine := map[int]bool{}
	for pid := self; pid > 1 && !mine[pid]; {
		mine[pid] = true
		p := ps[pid]
		if p == nil {
			break
		}
		pid = p.ppid
	}
	var pids []int
	for pid := range ps {
		if pid <= 1 || mine[pid] {
			continue
		}
		if paneTagged(envOf(pid), pane, instance) {
			pids = append(pids, pid)
		}
	}
	return pids
}

// paneTagged: the environment of a process started in pane by that worker.
func paneTagged(env map[string]string, pane, instance string) bool {
	return env[workerInstanceEnv] == instance && env["HERDR_PANE_ID"] == pane
}
