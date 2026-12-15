package duomu

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

func workerBlocksThreadDeletion(w *Worker) bool {
	return w != nil && (!w.Ended || w.launching || w.stopping || w.resumeSending || w.BotAgentRetiring)
}

func (sp *Super) threadDeleteWorkersLocked(tx *sql.Tx, ids []string, threads map[string]bool) (map[string]bool, error) {
	for _, id := range ids {
		if th := sp.st.Threads[id]; th != nil {
			for _, name := range th.Subscribers {
				if workerBlocksThreadDeletion(sp.st.Workers[name]) {
					return nil, fmt.Errorf("%w: %s has active subscriber %s", errThreadInUse, id, name)
				}
			}
		}
	}
	workers := map[string]bool{}
	for name, worker := range sp.st.Workers {
		active := workerBlocksThreadDeletion(worker)
		if threads[worker.Thread] {
			if active {
				return nil, fmt.Errorf("%w: %s has worker %s; stop it first", errThreadInUse, worker.Thread, name)
			}
			workers[name] = true
			continue
		}
		if active {
			for _, id := range []string{worker.DraftTrigger, worker.LarkRequestTrigger, worker.ConvTrigger} {
				thread, err := threadDeleteTriggerThread(tx, threads, id, false)
				if err != nil {
					return nil, err
				}
				if thread != "" {
					return nil, fmt.Errorf("%w: %s has event %s referenced by worker %s", errThreadInUse, thread, id, name)
				}
			}
		}
	}
	if turn := sp.routerTurn; turn != nil {
		for _, id := range slices.Concat(turn.Triggers, turn.Rejected) {
			thread, err := threadDeleteTriggerThread(tx, threads, id, true)
			if err != nil {
				return nil, err
			}
			if thread != "" {
				return nil, fmt.Errorf("%w: %s has an unfinished Router turn", errThreadInUse, thread)
			}
		}
	}
	return workers, nil
}

func threadDeleteTriggerThread(tx *sql.Tx, threads map[string]bool, id string, checkAnchor bool) (string, error) {
	if id == "" {
		return "", nil
	}
	var thread, anchor sql.NullString
	err := tx.QueryRow(`SELECT t.thread, original.thread FROM triggers t
		LEFT JOIN triggers original ON :checkAnchor AND original.id = t.data->>'lark_request_trigger'
		WHERE t.id = :id`, sql.Named("checkAnchor", checkAnchor), sql.Named("id", id)).Scan(&thread, &anchor)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if threads[thread.String] {
		return thread.String, nil
	}
	if threads[anchor.String] {
		return anchor.String, nil
	}
	return "", nil
}

type retainedThreadPane struct {
	worker string
	pane   string
}

// A stopped or finished worker can still have a pane. Keep any external
// isolation signal that deleting the worker or its subscription would erase.
func (sp *Super) retainedThreadPanesLocked(threads map[string]bool) []retainedThreadPane {
	var panes []retainedThreadPane
	for name, worker := range sp.st.Workers {
		if workerBlocksThreadDeletion(worker) || worker.PaneID == "" {
			continue
		}
		if threads[worker.Thread] && (sp.workerOnExternalLocked(worker, false) || sp.workerOnExternalLocked(worker, true)) {
			panes = append(panes, retainedThreadPane{name, worker.PaneID})
			continue
		}
		for id := range threads {
			if th := sp.st.Threads[id]; th != nil && strings.HasPrefix(id, extThreadPrefix) && slices.Contains(th.Subscribers, name) {
				panes = append(panes, retainedThreadPane{name, worker.PaneID})
				break
			}
		}
	}
	return panes
}

func (sp *Super) closedThreadPanes(ctx context.Context, threads map[string]bool) map[string]bool {
	sp.mu.Lock()
	panes := sp.retainedThreadPanesLocked(threads)
	sp.mu.Unlock()
	closed := map[string]bool{}
	if len(panes) == 0 || sp.s == nil || sp.s.herdr == nil {
		return closed
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for _, p := range panes {
		if closed[p.pane] {
			continue
		}
		_, err := sp.s.herdr.Pane(ctx, p.pane)
		var he *HerdrError
		if !errors.As(err, &he) || he.Code != "pane_not_found" {
			return closed
		}
		closed[p.pane] = true
	}
	return closed
}
