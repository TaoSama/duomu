package duomu

import (
	"errors"
	"time"
)

const workerStartResultWait = 8 * time.Second

// waitWorkerStart returns the immediate launch outcome when one is available.
// After the caller stops waiting, it keeps listening so a later launch failure
// still wakes the Router instead of being stranded in the buffered result.
func (sp *Super) waitWorkerStart(w *Worker, started <-chan error, wait time.Duration) (string, error) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case err := <-started:
		if err != nil {
			return "starting", err
		}
		return "started", nil
	case <-timer.C:
		sp.announceLateWorkerLaunchFailure(w, started)
		return "starting", nil
	}
}

func (sp *Super) announceLateWorkerLaunchFailure(w *Worker, started <-chan error) {
	go func() {
		err := <-started
		var failure *workerLaunchError
		if !errors.As(err, &failure) {
			return
		}
		sp.mu.Lock()
		name, thread, pane := w.Name, w.Thread, w.PaneID
		sp.mu.Unlock()
		msg := workerLaunchDetailText(name, pane, failure)
		sp.Ingest("worker", thread, name, msg, "", "", name)
	}()
}
