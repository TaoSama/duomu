package duomu

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

const (
	subRecentResetWindow = 2 * time.Hour
)
// aggSubAccount is a normalized subscription entry after optional cross-machine
// deduplication by (provider, account_hash).
type aggSubAccount struct {
	Provider    string
	AccountHash string
	Machines    []string
	Email       string
	Tier        string // canonical weight key: Ultra | Max | Pro | Free
	TierDisplay string // e.g. Max 20x ($200), Pro 20x, G1 Ultra Lite
	Status      string // ok | limited | expired | error
	Error       string
	Stale       bool
	CachedAt    time.Time
	AvailableAt *time.Time
	Windows     []parsedSubWindow
	Credit      *subUsageCredit
}

type parsedSubWindow struct {
	Label    string
	Model    string // "" for account-wide, or "gemini" / "partner" / "sonnet" / ...
	PctUsed  float64
	ResetsAt *time.Time
	Checked  time.Time
	Rank     float64
	Stale    bool
}

type subPoolWindow struct {
	Label          string
	AvgUsed        float64
	Remaining      float64
	NextResetAt    *time.Time
	JustReset      bool
	ExpiredStale   bool
	ExpiredResetAt *time.Time
	Stale          bool
	CheckedAt      *time.Time
}

type subPoolSummary struct {
	Provider        string
	Available       int
	Total           int
	SingleTier      string // populated when Total == 1
	SingleMachines  []string
	Windows         []subPoolWindow
	CreditLeft      float64 // summed open-ended credit balance (e.g. Codex credits)
	CreditUnit      string
	NextAvailableAt *time.Time
	SingleStatus    string // ok | limited | expired | error when Total == 1
	Stale           bool
	StaleNote       string
	HasStaleWindow  bool
	StaleWinNote    string
}

func aggregateSubSnapshotAccounts(snap subUsageSnapshot, dedupe bool, now time.Time) []aggSubAccount {
	return aggregateSubAccountsWithCached(snap.Machines, snap.CachedAccounts, dedupe, now)
}

func aggregateSubAccounts(nodes []subUsageMachineNode, dedupe bool, now time.Time) []aggSubAccount {
	return aggregateSubAccountsWithCached(nodes, nil, dedupe, now)
}

func aggregateSubAccountsWithCached(nodes []subUsageMachineNode, cached []subUsageAccount, dedupe bool, now time.Time) []aggSubAccount {
	var out []aggSubAccount
	byKey := map[string]int{}

	ingest := func(machineID, mName string, a subUsageAccount) {
		prov := strings.ToLower(strings.TrimSpace(a.Provider))
		if prov == "" {
			return
		}
		key := accountGroupKey(prov, a.AccountHash, machineID, dedupe)

		cand := aggSubAccount{
			Provider:    prov,
			AccountHash: a.AccountHash,
			Email:       strings.TrimSpace(a.Email),
			Tier:        resolveSubTier(prov, a.Plan, a.PlanRaw, a.PlanDisplay),
			TierDisplay: formatSubPlanDisplay(prov, a.Plan, a.PlanRaw, a.PlanDisplay),
			Status:      normalizeSubStatus(a.Status),
			Error:       strings.TrimSpace(a.Error),
			Stale:       a.Stale,
			Windows:     parseSubWindows(a.Windows, a.Stale),
			Credit:      a.Credit,
		}
		if mName != "" {
			cand.Machines = []string{mName}
		}
		if t, ok := parseSubTime(a.CachedAt); ok {
			cand.CachedAt = t
		}
		if t, ok := parseSubTime(a.AvailableAt); ok {
			cand.AvailableAt = &t
		}

		if idx, exists := byKey[key]; exists {
			existing := &out[idx]
			if mName != "" {
				existing.Machines = appendUniqueSorted(existing.Machines, mName)
			}
			if existing.Email == "" && cand.Email != "" {
				existing.Email = cand.Email
			}
			if existing.TierDisplay == "" && cand.TierDisplay != "" {
				existing.TierDisplay = cand.TierDisplay
				existing.Tier = cand.Tier
			}
			if shouldPreferSubReading(cand, *existing, now) {
				machines := existing.Machines
				email := existing.Email
				if cand.Email != "" {
					email = cand.Email
				}
				tier, tierDisp := existing.Tier, existing.TierDisplay
				if cand.TierDisplay != "" {
					tier, tierDisp = cand.Tier, cand.TierDisplay
				}
				*existing = cand
				existing.Machines = machines
				existing.Email = email
				existing.Tier = tier
				existing.TierDisplay = tierDisp
			}
			return
		}
		byKey[key] = len(out)
		out = append(out, cand)
	}

	for _, n := range nodes {
		mName := subMachineDisplayName(n)
		for _, a := range n.Report.Accounts {
			ingest(n.ID, mName, a)
		}
	}
	for i, a := range cached {
		ingest(fmt.Sprintf("cached:%d", i), "", a)
	}
	return out
}

func subMachineDisplayName(n subUsageMachineNode) string {
	mName := strings.TrimSpace(n.Name)
	if mName == "" {
		if n.Local {
			return "hub"
		}
		return n.ID
	}
	return mName
}

func appendUniqueSorted(list []string, v string) []string {
	for _, x := range list {
		if x == v {
			return list
		}
	}
	list = append(list, v)
	sort.Slice(list, func(i, j int) bool { return strings.ToLower(list[i]) < strings.ToLower(list[j]) })
	return list
}

func normalizeSubStatus(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "ok", "limited", "expired", "error":
		return strings.ToLower(strings.TrimSpace(s))
	default:
		return "ok"
	}
}

func subReadingQuality(a aggSubAccount) int {
	score := 0
	switch a.Status {
	case "ok":
		score += 40
	case "limited":
		score += 30
	case "expired":
		score += 10
	case "error":
		score += 5
	}
	if len(a.Windows) > 0 {
		score += 20
	}
	if !a.Stale {
		score += 10
	}
	if a.Error == "" {
		score += 5
	}
	return score
}

func newestWindowTime(ws []parsedSubWindow) time.Time {
	var best time.Time
	for _, w := range ws {
		if w.Checked.After(best) {
			best = w.Checked
		}
	}
	return best
}

func shouldPreferSubReading(cand, cur aggSubAccount, _ time.Time) bool {
	qc, qcur := subReadingQuality(cand), subReadingQuality(cur)
	if qc != qcur {
		return qc > qcur
	}
	return newestWindowTime(cand.Windows).After(newestWindowTime(cur.Windows))
}

func summarizeSubPools(accounts []aggSubAccount, model string, now time.Time, includeAllScoped bool) []subPoolSummary {
	hasProvider := map[string]bool{}
	groups := map[string][]aggSubAccount{}
	for _, a := range accounts {
		if a.Provider == "" {
			continue
		}
		hasProvider[a.Provider] = true
		groups[a.Provider] = append(groups[a.Provider], a)
	}

	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		oi, oj := subProviderOrder(keys[i]), subProviderOrder(keys[j])
		if oi != oj {
			return oi < oj
		}
		return keys[i] < keys[j]
	})

	poolModelFor := func(prov string) string {
		for _, c := range subProvidersForModel(model) {
			if hasProvider[c] {
				if c == prov {
					return model
				}
				return ""
			}
		}
		return model
	}

	pools := make([]subPoolSummary, 0, len(keys))
	for _, prov := range keys {
		members := groups[prov]
		pm := poolModelFor(prov)
		type accPair struct {
			weightedUsed  float64
			weight        float64
			totalCnt      int
			staleCnt      int
			oldestChecked time.Time
		}
		acc := map[string]*accPair{}
		earliestReset := map[string]time.Time{}
		expiredReset := map[string]time.Time{}
		var earliestAnyReset *time.Time
		availCount := 0
		staleCount := 0
		staleAvailCount := 0
		staleNote := ""

		var creditLeft float64
		var creditUnit string
		for _, a := range members {
			avail := subAccountAvailable(a, now)
			if avail {
				availCount++
			}
			if a.Stale {
				staleCount++
				if avail {
					staleAvailCount++
				}
				if staleNote == "" && a.Error != "" {
					staleNote = a.Error
				}
			}
			if a.Credit != nil && a.Credit.Left > 0 && a.Credit.Limit <= 0 {
				creditLeft += a.Credit.Left
				if creditUnit == "" && a.Credit.Unit != "" {
					creditUnit = a.Credit.Unit
				}
			}
		}

		includeLimitedDetail := includeAllScoped && prov == "antigravity" && availCount == 0
		collectWins := func(useModel string) {
			for _, a := range members {
				avail := subAccountAvailable(a, now)
				wgt := subAccountWeight(a)
				for _, w := range a.Windows {
					if !includeAllScoped && !subWindowAppliesToModel(w, useModel) {
						continue
					}
					if subWindowHasReset(w, now) {
						if (avail || (includeLimitedDetail && a.Status == "limited")) && w.ResetsAt != nil {
							if prev, ok := expiredReset[w.Label]; !ok || w.ResetsAt.After(prev) {
								expiredReset[w.Label] = *w.ResetsAt
							}
						}
						continue
					}
					if w.ResetsAt != nil && w.ResetsAt.After(now) {
						if prev, ok := earliestReset[w.Label]; !ok || w.ResetsAt.Before(prev) {
							earliestReset[w.Label] = *w.ResetsAt
						}
						if earliestAnyReset == nil || w.ResetsAt.Before(*earliestAnyReset) {
							t := *w.ResetsAt
							earliestAnyReset = &t
						}
					}
					if !avail && !(includeLimitedDetail && a.Status == "limited") {
						continue
					}
					p := acc[w.Label]
					if p == nil {
						p = &accPair{}
						acc[w.Label] = p
					}
					p.weightedUsed += w.PctUsed * wgt
					p.weight += wgt
					p.totalCnt++
					if w.Stale {
						p.staleCnt++
						if !w.Checked.IsZero() && (p.oldestChecked.IsZero() || w.Checked.Before(p.oldestChecked)) {
							p.oldestChecked = w.Checked
						}
					}
				}
			}
		}
		collectWins(pm)
		if !includeAllScoped && len(acc) == 0 && len(expiredReset) == 0 && pm != "" {
			collectWins("")
		}

		var nextAvail *time.Time
		if availCount == 0 {
			for _, a := range members {
				if a.AvailableAt != nil && a.AvailableAt.After(now) {
					if nextAvail == nil || a.AvailableAt.Before(*nextAvail) {
						t := *a.AvailableAt
						nextAvail = &t
					}
				}
			}
			if nextAvail == nil {
				nextAvail = earliestAnyReset
			}
		}

		labelSet := make(map[string]bool, len(acc)+len(expiredReset))
		labels := make([]string, 0, len(acc)+len(expiredReset))
		for l := range acc {
			labelSet[l] = true
			labels = append(labels, l)
		}
		for l := range expiredReset {
			if !labelSet[l] {
				labelSet[l] = true
				labels = append(labels, l)
			}
		}
		sort.Slice(labels, func(i, j int) bool {
			ri, rj := subWindowRank(labels[i], ""), subWindowRank(labels[j], "")
			if ri != rj {
				return ri < rj
			}
			return labels[i] < labels[j]
		})

		wins := make([]subPoolWindow, 0, len(labels))
		for _, l := range labels {
			if p, ok := acc[l]; ok {
				avgUsed := 0.0
				if p.weight > 0 {
					avgUsed = clampPct(p.weightedUsed / p.weight)
				}
				var rst *time.Time
				if t, ok := earliestReset[l]; ok {
					tt := t
					rst = &tt
				}
				winStale := p.staleCnt > 0
				var winChecked *time.Time
				if winStale && !p.oldestChecked.IsZero() {
					tt := p.oldestChecked
					winChecked = &tt
				}
				wins = append(wins, subPoolWindow{
					Label:       l,
					AvgUsed:     avgUsed,
					Remaining:   math.Max(0, 100-avgUsed),
					NextResetAt: rst,
					Stale:       winStale,
					CheckedAt:   winChecked,
				})
				continue
			}
			if rst, ok := expiredReset[l]; ok {
				if now.Sub(rst) < subRecentResetWindow {
					wins = append(wins, subPoolWindow{Label: l, AvgUsed: 0, Remaining: 100, JustReset: true})
				} else {
					t := rst
					wins = append(wins, subPoolWindow{Label: l, ExpiredStale: true, ExpiredResetAt: &t})
				}
			}
		}

		poolStale := staleCount > 0 && (staleCount == len(members) || (availCount > 0 && staleAvailCount == availCount))
		if poolStale && staleNote == "" {
			staleNote = "使用缓存"
		}
		var staleWinDescs []string
		for _, w := range wins {
			if !w.Stale || w.JustReset || w.ExpiredStale {
				continue
			}
			if w.CheckedAt != nil {
				if age := formatSubUsageAge(*w.CheckedAt, now); age != "" {
					staleWinDescs = append(staleWinDescs, fmt.Sprintf("%s %s 前", w.Label, age))
					continue
				}
			}
			staleWinDescs = append(staleWinDescs, w.Label)
		}
		hasStaleWindow := len(staleWinDescs) > 0
		staleWinNote := ""
		if !poolStale && hasStaleWindow {
			staleWinNote = "部分窗口使用缓存（" + strings.Join(staleWinDescs, "、") + "）"
		}
		ps := subPoolSummary{
			Provider:        prov,
			Available:       availCount,
			Total:           len(members),
			Windows:         wins,
			CreditLeft:      creditLeft,
			CreditUnit:      creditUnit,
			NextAvailableAt: nextAvail,
			Stale:           poolStale,
			StaleNote:       staleNote,
			HasStaleWindow:  hasStaleWindow,
			StaleWinNote:    staleWinNote,
		}
		if len(members) == 1 {
			ps.SingleTier = members[0].TierDisplay
			ps.SingleMachines = members[0].Machines
			ps.SingleStatus = members[0].Status
		}
		pools = append(pools, ps)
	}
	return pools
}

func pickSubPrimaryPool(pools []subPoolSummary, model, focusOverride string) *subPoolSummary {
	if len(pools) == 0 {
		return nil
	}
	if focusOverride != "" && focusOverride != "auto" && focusOverride != "all" {
		for i := range pools {
			if pools[i].Provider == focusOverride {
				return &pools[i]
			}
		}
	}
	for _, c := range subProvidersForModel(model) {
		for i := range pools {
			if pools[i].Provider == c {
				return &pools[i]
			}
		}
	}
	return &pools[0]
}
