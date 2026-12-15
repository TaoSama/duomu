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

// workerOrphansPath is the machine route that ends what a closed worker pane
// left running on that machine.
const workerOrphansPath = "/api/worker-orphans"

// reapLocalOrphans ends this machine's tagged processes; tests replace it so
// unit tests never scan the real process table.
var reapLocalOrphans = reapPaneProcesses

// orphanGrace is how long a process gets to exit on SIGTERM before SIGKILL.
const orphanGrace = 3 * time.Second

// An agent CLI runs its tool commands in sessions of their own, away from the
// terminal. Killed with SIGKILL it cannot end them, and closing its pane does
// not reach them: they live on under init. Every one of them still carries the
// worker's instance ID and pane ID in its environment, which no human terminal
// and no other worker has. Only processes carrying both are ended.

// reapWorkerOrphans ends the processes a just-closed worker pane left behind,
// on the machine that ran it. Errors are logged: the pane is closed either way.
func (h *Herdr) reapWorkerOrphans(ctx context.Context, pane, instance string) {
	if instance == "" || pane == "" {
		return // a worker without an instance ID tags nothing
	}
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

// endWorkerOrphans serves workerOrphansPath on the machine that ran the pane.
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
	n, err := reapLocalOrphans(r.Context(), body.Pane, body.Instance)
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
	deadline := time.Now().Add(orphanGrace)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		left, err := paneOrphans(ctx, pane, instance)
		if err != nil {
			return len(pids), err
		}
		if len(left) == 0 {
			return len(pids), nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	// Re-read before SIGKILL: a pid that exited may have been reused.
	left, err := paneOrphans(ctx, pane, instance)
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
		env := envOf(pid)
		if env[workerInstanceEnv] == instance && env["HERDR_PANE_ID"] == pane {
			pids = append(pids, pid)
		}
	}
	return pids
}
