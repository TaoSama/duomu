package duomu

import "strings"

func workerFailedTrigger(w *Worker) string {
	if w != nil && w.RuntimeError && w.LastFailedTrigger != "" && (!w.Ended || w.Conv != "") {
		return w.LastFailedTrigger
	}
	return ""
}

func (s *Server) snapshotWorkerDefaultAndExtDispatchLocked(st Settings) (*routerFallbackTargetView, map[string]routerFallbackTargetView) {
	if st.WorkerKind == "" {
		return nil, nil
	}
	wd := routerFallbackTargetView{
		Kind:    st.WorkerKind,
		Machine: st.WorkerMachine,
		Alias:   st.WorkerAlias,
		Model:   st.WorkerModel,
	}
	if wd.Alias != "" {
		wd.Model = ""
	}
	var cd map[string]routerFallbackTargetView
	if s.ext != nil {
		if extIDs := s.ext.knownExtIDs(); len(extIDs) > 0 {
			cd = make(map[string]routerFallbackTargetView, len(extIDs))
			for _, id := range extIDs {
				cd[id] = fallbackTargetView(dispatchConvTarget(st, s.ext.convMachineWithSuperLocked(id)))
			}
		}
	}
	return &wd, cd
}

func (s *Server) populateConvDispatchSnapshotLocked(v *superView, st Settings) {
	if s.ext == nil || st.WorkerKind == "" {
		return
	}
	if v.ConvDispatch == nil {
		v.ConvDispatch = map[string]routerFallbackTargetView{}
	}
	add := func(convKey string) {
		if convKey == "" {
			return
		}
		if _, exists := v.ConvDispatch[convKey]; exists {
			return
		}
		baseID, _, _ := strings.Cut(convKey, "#")
		conv, ok := s.ext.store.conv(baseID)
		if !ok {
			return
		}
		target, _ := s.sup.convDispatchTargetLocked(conv)
		view := fallbackTargetView(target)
		v.ConvDispatch[convKey] = view
		if baseID != convKey {
			v.ConvDispatch[baseID] = view
		}
	}
	for _, w := range v.Workers {
		if w.Conv != "" {
			add(w.Conv)
		}
	}
	for _, e := range v.Entries {
		if e.RetryConv != "" {
			add(e.RetryConv)
		}
	}
}
