package duomu

type cacheWorkerIdentity struct {
	owner   cacheOwner
	ptr     *Worker
	machine string
	session string
	ended   bool
}

func (sp *Super) cacheWorkerSnapshot() (map[string]cacheWorkerIdentity, map[cacheSessionKey]cacheWorkerIdentity) {
	byName := map[string]cacheWorkerIdentity{}
	bySession := map[cacheSessionKey]cacheWorkerIdentity{}
	if sp == nil {
		return byName, bySession
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.st == nil {
		return byName, bySession
	}
	for name, w := range sp.st.Workers {
		if w == nil {
			continue
		}
		identity := cacheWorkerIdentity{
			owner: cacheOwner{Role: cacheRoleWorker, Name: name}, ptr: w,
			machine: w.Machine, session: w.Session, ended: w.Ended,
		}
		byName[name] = identity
		if w.Ended || w.Session == "" {
			continue
		}
		key := cacheSessionKey{Machine: w.Machine, Session: w.Session}
		if previous, ok := bySession[key]; ok && previous.owner.Name < name {
			continue
		}
		bySession[key] = identity
	}
	return byName, bySession
}

func cacheWorkerMatches(st *cacheSessionState, key cacheSessionKey, workers map[string]cacheWorkerIdentity) bool {
	if st.owner.Role != cacheRoleWorker {
		return true
	}
	w, ok := workers[st.owner.Name]
	return ok && !w.ended && w.machine == key.Machine && w.session == key.Session &&
		(st.worker == nil || w.ptr == st.worker)
}
