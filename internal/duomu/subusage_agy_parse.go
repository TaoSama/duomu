package duomu

import (
	"bytes"
	"encoding/json"
	"math"
	"strings"
	"time"
)

func validAgyFraction(f *float64) bool {
	return f != nil && !math.IsNaN(*f) && !math.IsInf(*f, 0) && *f >= 0 && *f <= 1
}

// parseAgyRawFraction decodes a raw JSON remainingFraction field without
// letting overflow (e.g. 1e309) or non-numeric values abort sibling entries.
// present is false only when the field is omitted or JSON null.
func parseAgyRawFraction(raw json.RawMessage) (val float64, present, valid bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0, false, false
	}
	var f float64
	if err := json.Unmarshal(trimmed, &f); err != nil {
		return 0, true, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || f > 1 {
		return 0, true, false
	}
	return f, true, true
}

type agyQuotaSummaryWire struct {
	Groups []struct {
		DisplayName string `json:"displayName"`
		Description string `json:"description"`
		Buckets     []struct {
			BucketID          string          `json:"bucketId"`
			DisplayName       string          `json:"displayName"`
			Window            string          `json:"window"`
			RemainingFraction json.RawMessage `json:"remainingFraction"`
			ResetTime         string          `json:"resetTime"`
			Disabled          bool            `json:"disabled"`
		} `json:"buckets"`
	} `json:"groups"`
}

func (w agyQuotaSummaryWire) toSummaryAndInvalid() (agyQuotaSummaryResp, map[string]bool) {
	var sr agyQuotaSummaryResp
	var invalid map[string]bool
	mark := func(pool string) {
		if pool == "" {
			pool = "*"
		}
		if invalid == nil {
			invalid = map[string]bool{}
		}
		invalid[pool] = true
	}
	for _, g := range w.Groups {
		gText := strings.ToLower(strings.TrimSpace(g.DisplayName + " " + g.Description))
		sg := struct {
			DisplayName string `json:"displayName"`
			Description string `json:"description"`
			Buckets     []struct {
				BucketID          string   `json:"bucketId"`
				DisplayName       string   `json:"displayName"`
				Window            string   `json:"window"`
				RemainingFraction *float64 `json:"remainingFraction"`
				ResetTime         string   `json:"resetTime"`
				Disabled          bool     `json:"disabled"`
			} `json:"buckets"`
		}{
			DisplayName: g.DisplayName,
			Description: g.Description,
		}
		for _, b := range g.Buckets {
			var remPtr *float64
			if !b.Disabled {
				bid := strings.ToLower(strings.TrimSpace(b.BucketID))
				wStr := strings.ToLower(strings.TrimSpace(b.Window))
				bText := bid + " " + strings.ToLower(strings.TrimSpace(b.DisplayName))
				var scopedModel string
				switch {
				case strings.Contains(bid, "gemini") || strings.Contains(gText, "gemini"):
					scopedModel = "gemini"
				case strings.Contains(bid, "3p") || strings.Contains(bid, "partner") || strings.Contains(gText, "claude") || strings.Contains(gText, "gpt") || strings.Contains(gText, "partner"):
					scopedModel = "partner"
				}
				is5h := wStr == "5h" || wStr == "five_hour" || strings.Contains(bText, "5h") || strings.Contains(bText, "five hour")
				isWeekly := wStr == "weekly" || wStr == "week" || wStr == "7d" || strings.Contains(bText, "weekly") || strings.Contains(bText, "7d")
				val, _, ok := parseAgyRawFraction(b.RemainingFraction)
				if !ok || (!is5h && !isWeekly) {
					mark(scopedModel)
				} else {
					v := val
					remPtr = &v
				}
			}
			sg.Buckets = append(sg.Buckets, struct {
				BucketID          string   `json:"bucketId"`
				DisplayName       string   `json:"displayName"`
				Window            string   `json:"window"`
				RemainingFraction *float64 `json:"remainingFraction"`
				ResetTime         string   `json:"resetTime"`
				Disabled          bool     `json:"disabled"`
			}{
				BucketID:          b.BucketID,
				DisplayName:       b.DisplayName,
				Window:            b.Window,
				RemainingFraction: remPtr,
				ResetTime:         b.ResetTime,
				Disabled:          b.Disabled,
			})
		}
		sr.Groups = append(sr.Groups, sg)
	}
	return sr, invalid
}

type agyFetchModelsWire struct {
	Models map[string]struct {
		DisplayName string `json:"displayName"`
		QuotaInfo   *struct {
			RemainingFraction json.RawMessage `json:"remainingFraction"`
			ResetTime         string          `json:"resetTime"`
		} `json:"quotaInfo"`
	} `json:"models"`
}

func (w agyFetchModelsWire) toModelsAndInvalid() (agyFetchModelsResp, map[string]bool) {
	mr := agyFetchModelsResp{}
	if len(w.Models) > 0 {
		mr.Models = make(map[string]struct {
			DisplayName string `json:"displayName"`
			QuotaInfo   *struct {
				RemainingFraction *float64 `json:"remainingFraction"`
				ResetTime         string   `json:"resetTime"`
			} `json:"quotaInfo"`
		}, len(w.Models))
	}
	var invalid map[string]bool
	mark := func(pool string) {
		if pool == "" {
			pool = "*"
		}
		if invalid == nil {
			invalid = map[string]bool{}
		}
		invalid[pool] = true
	}
	for id, m := range w.Models {
		entry := struct {
			DisplayName string `json:"displayName"`
			QuotaInfo   *struct {
				RemainingFraction *float64 `json:"remainingFraction"`
				ResetTime         string   `json:"resetTime"`
			} `json:"quotaInfo"`
		}{DisplayName: m.DisplayName}
		if m.QuotaInfo != nil {
			val, present, ok := parseAgyRawFraction(m.QuotaInfo.RemainingFraction)
			if present && !ok {
				lid := strings.ToLower(strings.TrimSpace(id))
				if !strings.HasPrefix(lid, "tab_") {
					switch {
					case strings.HasPrefix(lid, "gemini-"):
						mark("gemini")
					case strings.HasPrefix(lid, "claude-") || strings.HasPrefix(lid, "gpt-oss-"):
						mark("partner")
					default:
						mark("*")
					}
				}
			} else if ok {
				v := val
				entry.QuotaInfo = &struct {
					RemainingFraction *float64 `json:"remainingFraction"`
					ResetTime         string   `json:"resetTime"`
				}{
					RemainingFraction: &v,
					ResetTime:         m.QuotaInfo.ResetTime,
				}
			}
		}
		mr.Models[id] = entry
	}
	return mr, invalid
}

func mergeInvalidPools(dst, src map[string]bool) map[string]bool {
	if len(src) == 0 {
		return dst
	}
	if dst == nil {
		dst = make(map[string]bool, len(src))
	}
	for k, v := range src {
		if v {
			dst[k] = true
		}
	}
	return dst
}

func parseAgyFetchModels(mr agyFetchModelsResp, checkedAt string) []subUsageWindow {
	type bucket struct {
		found    bool
		maxUsed  float64
		earliest time.Time
		resetRaw string
	}
	var geminiB, partnerB bucket
	updateBucket := func(b *bucket, rem float64, resetStr string) {
		used := clampPct((1 - rem) * 100)
		if !b.found || used > b.maxUsed {
			b.maxUsed = used
		}
		if t, ok := parseSubTime(resetStr); ok {
			if b.earliest.IsZero() || t.Before(b.earliest) {
				b.earliest = t
				b.resetRaw = t.UTC().Format(time.RFC3339)
			}
		}
		b.found = true
	}

	for id, m := range mr.Models {
		if m.QuotaInfo == nil || !validAgyFraction(m.QuotaInfo.RemainingFraction) {
			continue
		}
		lid := strings.ToLower(strings.TrimSpace(id))
		if strings.HasPrefix(lid, "tab_") {
			continue
		}
		rem := *m.QuotaInfo.RemainingFraction
		switch {
		case strings.HasPrefix(lid, "gemini-"):
			updateBucket(&geminiB, rem, m.QuotaInfo.ResetTime)
		case strings.HasPrefix(lid, "claude-") || strings.HasPrefix(lid, "gpt-oss-"):
			updateBucket(&partnerB, rem, m.QuotaInfo.ResetTime)
		}
	}

	var wins []subUsageWindow
	if geminiB.found {
		wins = append(wins, subUsageWindow{
			Kind:        "gemini_five_hour",
			Label:       "5H",
			Scope:       "model",
			ScopedModel: "gemini",
			UsedPercent: geminiB.maxUsed,
			ResetsAt:    geminiB.resetRaw,
			CheckedAt:   checkedAt,
		})
	}
	if partnerB.found {
		wins = append(wins, subUsageWindow{
			Kind:        "partner_five_hour",
			Label:       "Partner 5H",
			Scope:       "model",
			ScopedModel: "partner",
			UsedPercent: partnerB.maxUsed,
			ResetsAt:    partnerB.resetRaw,
			CheckedAt:   checkedAt,
		})
	}
	return wins
}

func mergeAgyWindows(summaryWins, modelWins []subUsageWindow, now time.Time) (wins []subUsageWindow, limited bool, availableAt string) {
	byKind := make(map[string]subUsageWindow, len(summaryWins)+len(modelWins))
	for _, w := range modelWins {
		byKind[w.Kind] = w
	}
	for _, w := range summaryWins {
		if prev, ok := byKind[w.Kind]; ok && w.ResetsAt == "" && prev.ResetsAt != "" {
			w.ResetsAt = prev.ResetsAt
		}
		byKind[w.Kind] = w
	}

	order := []string{"gemini_five_hour", "gemini_weekly", "partner_five_hour", "partner_weekly"}
	var hasGemini, geminiExhausted, hasPartner, partnerExhausted bool
	var earliestReset time.Time
	for _, kind := range order {
		w, ok := byKind[kind]
		if !ok {
			continue
		}
		wins = append(wins, w)
		t, hasReset := parseSubTime(w.ResetsAt)
		activeExhausted := w.UsedPercent >= 99.9 && (!hasReset || t.After(now))
		switch w.ScopedModel {
		case "gemini":
			hasGemini = true
			if activeExhausted {
				geminiExhausted = true
				if hasReset && (earliestReset.IsZero() || t.Before(earliestReset)) {
					earliestReset = t
				}
			}
		case "partner":
			hasPartner = true
			if activeExhausted {
				partnerExhausted = true
			}
		}
	}
	if hasGemini && geminiExhausted && (!hasPartner || partnerExhausted) {
		limited = true
		if !earliestReset.IsZero() {
			availableAt = earliestReset.UTC().Format(time.RFC3339)
		}
	}
	return wins, limited, availableAt
}

func parseAgyQuotaSummary(sr agyQuotaSummaryResp, checkedAt string) []subUsageWindow {
	type winKey struct {
		scopedModel string
		window      string // "5h" | "weekly"
	}
	type agg struct {
		kind        string
		label       string
		scopedModel string
		maxUsed     float64
		earliest    time.Time
		resetRaw    string
	}
	byKey := map[winKey]*agg{}

	for _, g := range sr.Groups {
		gText := strings.ToLower(strings.TrimSpace(g.DisplayName + " " + g.Description))
		for _, b := range g.Buckets {
			if b.Disabled || !validAgyFraction(b.RemainingFraction) {
				continue
			}
			bid := strings.ToLower(strings.TrimSpace(b.BucketID))
			wStr := strings.ToLower(strings.TrimSpace(b.Window))
			bText := bid + " " + strings.ToLower(strings.TrimSpace(b.DisplayName))

			var scopedModel string
			switch {
			case strings.Contains(bid, "gemini") || strings.Contains(gText, "gemini"):
				scopedModel = "gemini"
			case strings.Contains(bid, "3p") || strings.Contains(bid, "partner") || strings.Contains(gText, "claude") || strings.Contains(gText, "gpt") || strings.Contains(gText, "partner"):
				scopedModel = "partner"
			default:
				continue
			}

			var winNorm, kind, label string
			switch {
			case wStr == "5h" || wStr == "five_hour" || strings.Contains(bText, "5h") || strings.Contains(bText, "five hour"):
				winNorm = "5h"
				if scopedModel == "gemini" {
					kind, label = "gemini_five_hour", "5H"
				} else {
					kind, label = "partner_five_hour", "Partner 5H"
				}
			case wStr == "weekly" || wStr == "week" || wStr == "7d" || strings.Contains(bText, "weekly") || strings.Contains(bText, "7d"):
				winNorm = "weekly"
				if scopedModel == "gemini" {
					kind, label = "gemini_weekly", "7D"
				} else {
					kind, label = "partner_weekly", "Partner 7D"
				}
			default:
				continue
			}

			used := clampPct((1 - *b.RemainingFraction) * 100)
			k := winKey{scopedModel: scopedModel, window: winNorm}
			cur := byKey[k]
			if cur == nil {
				cur = &agg{kind: kind, label: label, scopedModel: scopedModel, maxUsed: used}
				byKey[k] = cur
			} else if used > cur.maxUsed {
				cur.maxUsed = used
			}
			if t, ok := parseSubTime(b.ResetTime); ok {
				if cur.earliest.IsZero() || t.Before(cur.earliest) {
					cur.earliest = t
					cur.resetRaw = t.UTC().Format(time.RFC3339)
				}
			}
		}
	}

	order := []winKey{
		{scopedModel: "gemini", window: "5h"},
		{scopedModel: "gemini", window: "weekly"},
		{scopedModel: "partner", window: "5h"},
		{scopedModel: "partner", window: "weekly"},
	}
	var wins []subUsageWindow
	for _, k := range order {
		cur := byKey[k]
		if cur == nil {
			continue
		}
		wins = append(wins, subUsageWindow{
			Kind:        cur.kind,
			Label:       cur.label,
			Scope:       "model",
			ScopedModel: cur.scopedModel,
			UsedPercent: cur.maxUsed,
			ResetsAt:    cur.resetRaw,
			CheckedAt:   checkedAt,
		})
	}
	return wins
}

func parseAgyProjectID(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var obj struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		return strings.TrimSpace(obj.ID)
	}
	return ""
}
