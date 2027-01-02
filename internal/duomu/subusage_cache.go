package duomu

import (
	"encoding/json"
	"log"
	"sort"
	"strings"
	"time"
)

const (
	usageCacheKVKey        = "subusage_cache_v1"
	subUsageLocalMachineID = "__hub__"
	subUsageErrorStaleMax  = 24 * time.Hour // stale-if-error / 429 / offline-node ceiling
	subUsagePersistMaxKeys = 64
)

type persistedSubUsageCache struct {
	Version int                              `json:"version"`
	Entries map[string]persistedSubUsageItem `json:"entries"`
}

type persistedSubUsageItem struct {
	Account     subUsageAccount `json:"account"`
	SavedAt     time.Time       `json:"saved_at"`
	MachineID   string          `json:"machine_id,omitempty"`
	MachineName string          `json:"machine_name,omitempty"`
	Machines    []string        `json:"machines,omitempty"`
}

func subUsageMachineKey(id string, local bool) string {
	id = strings.TrimSpace(id)
	if local || id == "" {
		return subUsageLocalMachineID
	}
	return id
}

func (u *subUsageHub) extStore() *extStore {
	if u == nil || u.retired.Load() {
		return nil
	}
	if st := u.boundStore.Load(); st != nil {
		if st.db == nil {
			return nil
		}
		return st
	}
	if u.s == nil {
		return nil
	}
	// Fallback only when a test creates subUsageHub before setExt: serialize
	// with resetDBBackedCaches under subUsageMu so a retired hub can never bind
	// to a newer generation's extStore.
	u.s.subUsageMu.Lock()
	defer u.s.subUsageMu.Unlock()
	if u.retired.Load() || u.s.subUsageAgg != u {
		return nil
	}
	st := u.boundStore.Load()
	if st == nil {
		if ext := u.s.currentExt(); ext != nil && ext.store != nil {
			u.boundStore.Store(ext.store)
			st = ext.store
		}
	}
	if st == nil || st.db == nil {
		return nil
	}
	return st
}

func (u *subUsageHub) markCacheDirtyLocked() {
	u.cacheGen++
}

func (u *subUsageHub) ensureCacheLoaded(now time.Time) {
	u.mu.Lock()
	loaded := u.cacheLoaded
	u.mu.Unlock()
	if loaded {
		return
	}

	u.storeMu.Lock()

	u.mu.Lock()
	if u.cacheLoaded {
		u.mu.Unlock()
		u.storeMu.Unlock()
		return
	}
	u.mu.Unlock()

	var raw string
	if st := u.extStore(); st != nil {
		var err error
		raw, err = st.readKV(usageCacheKVKey)
		if err != nil {
			log.Printf("subusage: load cache: %v", err)
		}
	}

	var parsed persistedSubUsageCache
	if strings.TrimSpace(raw) != "" {
		if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
			log.Printf("subusage: decode cache: %v", err)
		}
	}

	migrated := false
	u.mu.Lock()
	u.cacheLoaded = true
	for key, item := range parsed.Entries {
		if strings.TrimSpace(item.Account.Email) != "" {
			migrated = true
		}
		if !isValidPersistedSubAccount(item.Account, item.SavedAt, now) {
			continue
		}
		cur := u.acctState[key]
		if cur != nil && cur.lastGood != nil && !item.SavedAt.After(cur.lastGoodAt) {
			continue
		}
		if cur == nil {
			cur = &acctCacheEntry{}
			u.acctState[key] = cur
		}
		cp, _ := pruneStaleSubWindows(cleanGoodSubAccount(item.Account, item.SavedAt), item.SavedAt, now, subUsageErrorStaleMax)
		cp.Email = ""
		if !subAccountHasQuota(cp) {
			continue
		}
		cur.lastGood = &cp
		cur.lastGoodAt = item.SavedAt.UTC()
		mid := subUsageMachineKey(item.MachineID, item.MachineID == "" && len(item.Machines) == 0)
		if cur.lastMachine == "" {
			cur.lastMachine = mid
		}
		if cur.lastMachineName == "" {
			cur.lastMachineName = item.MachineName
		}
		cur.machines = normalizeMachineIDs(item.Machines, mid)
	}
	if migrated {
		u.markCacheDirtyLocked()
	}
	u.mu.Unlock()
	u.storeMu.Unlock()
	if migrated {
		u.persistCache(now)
	}
}

func (u *subUsageHub) persistCache(now time.Time) bool {
	u.storeMu.Lock()
	defer u.storeMu.Unlock()
	if u.retired.Load() {
		return false
	}

	store := u.extStore()
	if u.retired.Load() {
		return false
	}
	if store == nil {
		u.mu.Lock()
		u.persistedGen = u.cacheGen
		u.mu.Unlock()
		return true
	}

	type kvRow struct {
		key  string
		item persistedSubUsageItem
	}

	u.mu.Lock()
	gen := u.cacheGen
	if gen == u.persistedGen {
		u.mu.Unlock()
		return true
	}
	rows := make([]kvRow, 0, len(u.acctState))
	for key, st := range u.acctState {
		if st == nil || st.lastGood == nil || !isValidPersistedSubAccount(*st.lastGood, st.lastGoodAt, now) {
			continue
		}
		pruned, _ := pruneStaleSubWindows(cleanGoodSubAccount(*st.lastGood, st.lastGoodAt), st.lastGoodAt, now, subUsageErrorStaleMax)
		if !subAccountHasQuota(pruned) {
			continue
		}
		pruned.Email = ""
		rows = append(rows, kvRow{
			key: key,
			item: persistedSubUsageItem{
				Account:     pruned,
				SavedAt:     st.lastGoodAt.UTC(),
				MachineID:   st.lastMachine,
				MachineName: st.lastMachineName,
				Machines:    normalizeMachineIDs(st.machines, st.lastMachine),
			},
		})
	}
	u.mu.Unlock()

	sort.Slice(rows, func(i, j int) bool {
		if !rows[i].item.SavedAt.Equal(rows[j].item.SavedAt) {
			return rows[i].item.SavedAt.After(rows[j].item.SavedAt)
		}
		return rows[i].key < rows[j].key
	})
	if len(rows) > subUsagePersistMaxKeys {
		rows = rows[:subUsagePersistMaxKeys]
	}

	var err error
	if len(rows) == 0 {
		err = store.deleteKV(usageCacheKVKey)
		if err != nil {
			log.Printf("subusage: delete cache: %v", err)
			return false
		}
	} else {
		payload := persistedSubUsageCache{
			Version: 1,
			Entries: make(map[string]persistedSubUsageItem, len(rows)),
		}
		for _, r := range rows {
			payload.Entries[r.key] = r.item
		}
		var raw []byte
		raw, err = json.Marshal(payload)
		if err != nil {
			log.Printf("subusage: encode cache: %v", err)
			return false
		}
		if err = store.writeKV(usageCacheKVKey, string(raw)); err != nil {
			log.Printf("subusage: save cache: %v", err)
			return false
		}
	}

	u.mu.Lock()
	if gen > u.persistedGen {
		u.persistedGen = gen
	}
	u.mu.Unlock()
	return true
}

func (u *subUsageHub) clearPersistedCache(gen uint64) {
	u.storeMu.Lock()
	defer u.storeMu.Unlock()
	if u.retired.Load() {
		return
	}
	store := u.extStore()
	if u.retired.Load() {
		return
	}
	if store != nil {
		if err := store.deleteKV(usageCacheKVKey); err != nil {
			log.Printf("subusage: clear cache: %v", err)
			return
		}
	}
	u.mu.Lock()
	if gen > u.persistedGen {
		u.persistedGen = gen
	}
	u.mu.Unlock()
}

func subAccountHasQuota(a subUsageAccount) bool {
	return len(a.Windows) > 0 || a.Credit != nil
}

func isValidPersistedSubAccount(a subUsageAccount, savedAt, now time.Time) bool {
	if strings.TrimSpace(a.Provider) == "" || savedAt.IsZero() {
		return false
	}
	if a.Status != "ok" && a.Status != "limited" {
		return false
	}
	if !subAccountHasQuota(a) {
		return false
	}
	if now.Sub(savedAt) > subUsageErrorStaleMax {
		return false
	}
	return !savedAt.After(now.Add(5 * time.Minute))
}

func cleanGoodSubAccount(a subUsageAccount, fallbackAt time.Time) subUsageAccount {
	cp := cloneSubAccount(a)
	cp.Stale = false
	cp.CachedAt = ""
	cp.Error = ""
	if !fallbackAt.IsZero() {
		stamp := fallbackAt.UTC().Format(time.RFC3339)
		for i := range cp.Windows {
			if strings.TrimSpace(cp.Windows[i].CheckedAt) == "" {
				cp.Windows[i].CheckedAt = stamp
			}
		}
	}
	return cp
}

func normalizeMachineIDs(list []string, extra string) []string {
	seen := make(map[string]bool, len(list)+1)
	out := make([]string, 0, len(list)+1)
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	for _, id := range list {
		add(id)
	}
	add(extra)
	sort.Strings(out)
	return out
}

func candidateMachineIDs(cands []probeCandidate) []string {
	ids := make([]string, 0, len(cands))
	for _, c := range cands {
		ids = append(ids, subUsageMachineKey(c.machineID, c.local))
	}
	return normalizeMachineIDs(ids, "")
}

// mergeSubUsageAccountWindows preserves missing windows (such as 7D when an
// upstream partial response only returns 5H) from a previous good snapshot of
// the same confirmed account identity. Carried-over windows keep their original
// CheckedAt frozen and are marked Stale=true so they never pose as live data or
// extend their 24h eviction deadline.
func mergeSubUsageAccountWindows(fresh subUsageAccount, prev *subUsageAccount, prevAt, now time.Time) subUsageAccount {
	out := cleanGoodSubAccount(fresh, now)
	for i := range out.Windows {
		out.Windows[i].Stale = false
	}
	if prev == nil {
		return out
	}
	prevHash := strings.TrimSpace(prev.AccountHash)
	curHash := strings.TrimSpace(out.AccountHash)
	if prevHash == "" || curHash == "" || !strings.EqualFold(prevHash, curHash) {
		return out
	}
	if out.Email == "" {
		out.Email = prev.Email
	}
	if out.PlanDisplay == "" && prev.PlanDisplay != "" {
		out.Plan = prev.Plan
		out.PlanRaw = prev.PlanRaw
		out.PlanDisplay = prev.PlanDisplay
	}
	seenKind := make(map[string]bool, len(out.Windows))
	seenLabel := make(map[string]bool, len(out.Windows))
	for _, w := range out.Windows {
		if k := strings.ToLower(strings.TrimSpace(w.Kind)); k != "" {
			seenKind[k] = true
		}
		if l := strings.TrimSpace(w.Label); l != "" {
			seenLabel[l] = true
		}
	}
	for _, pw := range prev.Windows {
		k := strings.ToLower(strings.TrimSpace(pw.Kind))
		l := strings.TrimSpace(pw.Label)
		if (k != "" && seenKind[k]) || (l != "" && seenLabel[l]) {
			continue
		}
		pwAt := prevAt
		if t, ok := parseSubTime(pw.CheckedAt); ok {
			pwAt = t
		}
		if pwAt.IsZero() || now.Sub(pwAt) > subUsageErrorStaleMax {
			continue
		}
		pw.CheckedAt = pwAt.UTC().Format(time.RFC3339)
		pw.Stale = true
		out.Windows = append(out.Windows, pw)
		if k != "" {
			seenKind[k] = true
		}
		if l != "" {
			seenLabel[l] = true
		}
	}
	return out
}

// pruneStaleSubWindows drops any window whose original CheckedAt exceeds maxAge
// so offline fallback, reload, and partial refreshes all share the same ceiling.
func pruneStaleSubWindows(a subUsageAccount, fallbackAt, now time.Time, maxAge time.Duration) (subUsageAccount, bool) {
	out := cloneSubAccount(a)
	if len(out.Windows) == 0 {
		return out, false
	}
	kept := make([]subUsageWindow, 0, len(out.Windows))
	pruned := false
	for _, w := range out.Windows {
		wAt := fallbackAt
		if t, ok := parseSubTime(w.CheckedAt); ok {
			wAt = t
		}
		if wAt.IsZero() || now.Sub(wAt) > maxAge {
			pruned = true
			continue
		}
		w.CheckedAt = wAt.UTC().Format(time.RFC3339)
		kept = append(kept, w)
	}
	if len(kept) == 0 {
		out.Windows = nil
	} else {
		out.Windows = kept
	}
	return out, pruned
}

func buildCachedSubAccount(lastGood subUsageAccount, savedAt, now time.Time, reason string) subUsageAccount {
	cp, _ := pruneStaleSubWindows(lastGood, savedAt, now, subUsageErrorStaleMax)
	cp.Stale = true
	if !savedAt.IsZero() {
		cp.CachedAt = savedAt.UTC().Format(time.RFC3339)
	}
	cp.Error = formatSubUsageStaleError(savedAt, now, reason)
	return cp
}

func buildCachedSubAccountWithin(lastGood subUsageAccount, savedAt, now time.Time, maxAge time.Duration, reason string) (subUsageAccount, bool) {
	if savedAt.IsZero() || now.Sub(savedAt) > maxAge {
		return subUsageAccount{}, false
	}
	pruned, _ := pruneStaleSubWindows(lastGood, savedAt, now, subUsageErrorStaleMax)
	if !subAccountHasQuota(pruned) {
		return subUsageAccount{}, false
	}
	return buildCachedSubAccount(pruned, savedAt, now, reason), true
}

func (u *subUsageHub) collectOfflineCachedAccountsLocked(
	now time.Time,
	resolvedKeys map[string]bool,
	healthyByProvider map[string]map[string]bool,
	failedByProvider map[string]map[string]string,
) (cached []subUsageAccount, dirty bool) {
	keys := make([]string, 0, len(u.acctState))
	for k := range u.acctState {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, key := range keys {
		if resolvedKeys[key] {
			continue
		}
		st := u.acctState[key]
		if st == nil || st.lastGood == nil {
			continue
		}
		prunedAcct, prunedWins := pruneStaleSubWindows(*st.lastGood, st.lastGoodAt, now, subUsageErrorStaleMax)
		if now.Sub(st.lastGoodAt) > subUsageErrorStaleMax || !subAccountHasQuota(prunedAcct) {
			st.lastGood = nil
			dirty = true
			continue
		}
		if prunedWins {
			cp := prunedAcct
			st.lastGood = &cp
			dirty = true
		}
		machines := normalizeMachineIDs(st.machines, st.lastMachine)
		if len(machines) == 0 {
			continue
		}
		prov := strings.ToLower(strings.TrimSpace(prunedAcct.Provider))
		healthy := healthyByProvider[prov]
		failed := failedByProvider[prov]
		allHealthy := true
		reason := ""
		for _, mid := range machines {
			if !healthy[mid] {
				allHealthy = false
				if reason == "" && failed[mid] != "" {
					reason = failed[mid]
				}
			}
		}
		if allHealthy {
			// Every machine known to host this account answered inventory cleanly
			// for this provider without reporting it: treat as confirmed logout.
			delete(u.acctState, key)
			dirty = true
			continue
		}
		if reason == "" {
			reason = "节点暂离线"
		}
		cached = append(cached, buildCachedSubAccount(prunedAcct, st.lastGoodAt, now, reason))
	}
	return cached, dirty
}

func (u *subUsageHub) fallbackSnapshotLocked(now time.Time) subUsageSnapshot {
	keys := make([]string, 0, len(u.acctState))
	for k := range u.acctState {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var cached []subUsageAccount
	for _, key := range keys {
		st := u.acctState[key]
		if st == nil || st.lastGood == nil {
			continue
		}
		if cp, ok := buildCachedSubAccountWithin(*st.lastGood, st.lastGoodAt, now, subUsageErrorStaleMax, "采集超时"); ok {
			cached = append(cached, cp)
		}
	}
	return subUsageSnapshot{
		CollectedAt:    now,
		CachedAccounts: cached,
		TransientEmpty: true,
	}
}
