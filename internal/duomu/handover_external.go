package duomu

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"syscall"
	"time"
)

// interruptExternalProcess stops a live external agent the way Ctrl-C would:
// SIGINT first, SIGTERM after a grace wait, then verifies the conversation is
// no longer held by a live process so a new agent cannot double-open it. It is
// shared by takeover (which resumes the native session) and handover (which
// starts a fresh agent from a brief).
func (s *Server) interruptExternalProcess(ctx context.Context, e *External) error {
	sameAlive := func() bool {
		return alive(e.PID) && (e.Kind != "agy" || agyProcessStart(ctx, e.PID).Equal(e.agyStarted))
	}
	if e.PID > 0 && sameAlive() {
		if err := syscall.Kill(e.PID, syscall.SIGINT); err != nil && !errors.Is(err, syscall.ESRCH) {
			return err
		}
		for i := 0; i < 30 && sameAlive(); i++ {
			if i == 10 {
				if err := syscall.Kill(e.PID, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
					return err
				}
			}
			if err := sleepCtx(ctx, 200*time.Millisecond); err != nil {
				return err
			}
		}
		if sameAlive() {
			return &handoverError{status: http.StatusConflict, code: handoverCodeProcessWontExit,
				msg: "原来的进程没有退出（PID " + strconv.Itoa(e.PID) + "），请先在那个终端里退出它"}
		}
	}
	kind := kinds[e.Kind]
	if live, reason, checkErr := s.checkSessionLive(ctx, "", kind, e.Session); checkErr != nil {
		return &handoverError{status: http.StatusServiceUnavailable, code: handoverCodeSessionCheck,
			msg: "无法确认该会话是否已退出，请稍后重试：" + checkErr.Error()}
	} else if live {
		return &handoverError{status: http.StatusConflict, code: handoverCodeSessionLive,
			msg: reason + "，不能重复启动"}
	}
	return nil
}

// stopExternalForHandover stops an external source before the new agent starts.
// Collie-started headless turns get their manager stop; ordinary CLI processes
// get the SIGINT/SIGTERM path. Desktop app rows are not signalled: killing the
// whole app from here is not a safe migration.
func (s *Server) stopExternalForHandover(ctx context.Context, e *External) error {
	if e.Session != "" && s.headless.stop(e.Session) {
		forgetExternal()
		return nil
	}
	// desktop is also set for records rebuilt from the CLI session index;
	// only an actual desktop surface needs in-app stopping. An exited CLI
	// record remains a valid, already-stopped handover source.
	if e.desktop && e.Surface != surfaceCLI {
		return &handoverError{status: http.StatusConflict, code: handoverCodeUnsafeSource,
			msg: "桌面应用里的会话请先在应用内停止，再交接切换"}
	}
	return s.interruptExternalProcess(ctx, e)
}

// handoverExternalStop is the node-side half of stopping a remote external
// source. The hub orchestrator calls it through the node client.
func (s *Server) handoverExternalStop(w http.ResponseWriter, r *http.Request) {
	e := s.externalByID(r.PathValue("id"))
	if e == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "这个会话已经结束了"})
		return
	}
	release, ok := s.sessionLaunches.tryAcquire("", kinds[e.Kind], e.Session)
	if !ok {
		writeHandoverError(w, handoverErr(http.StatusConflict, handoverCodeInProgress, "这个会话正在接管或交接中，请稍候"))
		return
	}
	defer release()
	if err := s.stopExternalForHandover(r.Context(), e); err != nil {
		writeHandoverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
