package duomu

import (
	"regexp"
	"strings"
	"time"
)

var (
	subNonAlnumRe   = regexp.MustCompile(`[^a-z0-9]+`)
	subMultiplierRe = regexp.MustCompile(`(\d+)\s*x(?:[^a-z0-9]|$)`)
	subOpenAIORe    = regexp.MustCompile(`^o[134](?:-|$)`)
)
func resolveSubTier(provider, plan, planRaw, planDisplay string) string {
	txt := strings.ToLower(planRaw + " " + planDisplay + " " + plan)
	switch provider {
	case "", "claude":
		if m := subMultiplierRe.FindStringSubmatch(txt); len(m) == 2 {
			if m[1] == "20" {
				return "Ultra"
			}
			if m[1] == "5" {
				return "Max"
			}
		}
		if strings.Contains(txt, "ultra") {
			return "Ultra"
		}
		if strings.Contains(txt, "max") {
			return "Max"
		}
	case "codex":
		if strings.Contains(txt, "prolite") || strings.Contains(txt, "pro_lite") || strings.Contains(txt, "pro-lite") {
			return "Max"
		}
		if strings.Contains(txt, "pro") {
			return "Pro"
		}
	case "antigravity":
		if strings.Contains(txt, "ultra") {
			return "Ultra"
		}
		if strings.Contains(txt, "free") {
			return "Free"
		}
		if strings.Contains(txt, "pro") {
			return "Pro"
		}
	}
	p := strings.TrimSpace(plan)
	if p == "" {
		return ""
	}
	return strings.ToUpper(p[:1]) + p[1:]
}

func formatSubPlanDisplay(provider, plan, planRaw, planName string) string {
	raw := strings.ToLower(strings.TrimSpace(planRaw))
	p := strings.ToLower(strings.TrimSpace(plan))
	txt := strings.ToLower(strings.TrimSpace(planRaw + " " + planName + " " + plan))

	switch provider {
	case "", "claude":
		if strings.Contains(txt, "enterprise") {
			return "Enterprise"
		}
		if strings.Contains(txt, "team") {
			return "Team"
		}
		if m := subMultiplierRe.FindStringSubmatch(txt); len(m) == 2 {
			switch m[1] {
			case "20":
				return "Max 20x ($200)"
			case "5":
				return "Max 5x ($100)"
			default:
				return "Max " + m[1] + "x"
			}
		}
		if strings.Contains(txt, "ultra") {
			return "Max 20x ($200)"
		}
		if raw == "default_claude_ai" || raw == "claude_pro" || p == "pro" {
			return "Pro ($20)"
		}
		if strings.Contains(raw, "claude_max") || p == "max" {
			return "Max"
		}
	case "codex":
		if m := subMultiplierRe.FindStringSubmatch(txt); len(m) == 2 {
			return "Pro " + m[1] + "x"
		}
		switch {
		case raw == "prolite" || strings.Contains(raw, "prolite") || strings.Contains(raw, "pro_lite") || strings.Contains(raw, "pro-lite"):
			return "ProLite 5x"
		case raw == "pro" || p == "pro":
			return "Pro 20x"
		case raw == "plus" || p == "plus":
			return "Plus"
		case strings.Contains(txt, "team"):
			return "Team"
		case strings.Contains(txt, "enterprise"):
			return "Enterprise"
		case raw == "free" || p == "free":
			return "Free"
		}
	case "antigravity":
		switch raw {
		case "g1-ultra-lite-tier", "g1_ultra_lite_tier":
			return "G1 Ultra Lite"
		case "g1-ultra-tier", "g1_ultra_tier":
			return "G1 Ultra"
		case "g1-pro-tier", "g1_pro_tier":
			return "Pro"
		case "free-tier", "g1-free-tier", "g1_free_tier":
			return "Free"
		}
		if strings.TrimSpace(planName) != "" {
			return strings.TrimSpace(planName)
		}
		if raw != "" {
			return subTitleRaw(raw)
		}
	}
	if strings.TrimSpace(planName) != "" {
		return strings.TrimSpace(planName)
	}
	if raw != "" && p == "" {
		return subTitleRaw(raw)
	}
	if p != "" {
		return strings.ToUpper(p[:1]) + p[1:]
	}
	return ""
}

func subTitleRaw(raw string) string {
	parts := subNonAlnumRe.Split(raw, -1)
	var out []string
	for _, s := range parts {
		if s == "" {
			continue
		}
		if s[0] >= '0' && s[0] <= '9' {
			out = append(out, strings.ToUpper(s))
		} else {
			out = append(out, strings.ToUpper(s[:1])+s[1:])
		}
	}
	return strings.Join(out, " ")
}

func subAccountAvailable(a aggSubAccount, now time.Time) bool {
	if a.Status == "expired" || a.Status == "error" {
		return false
	}
	if a.Status == "limited" {
		return a.AvailableAt != nil && !a.AvailableAt.After(now)
	}
	return true
}

func subAccountWeight(a aggSubAccount) float64 {
	tier := strings.ToLower(a.Tier)
	switch a.Provider {
	case "antigravity":
		switch tier {
		case "ultra":
			return 6
		case "free":
			return 0.25
		default:
			return 1
		}
	case "codex":
		if tier == "pro" {
			return 16
		}
		if tier == "max" {
			return 5
		}
		return 1
	default:
		switch tier {
		case "ultra":
			return 12
		case "max":
			return 5
		default:
			return 1
		}
	}
}

func subLeafModel(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	if i := strings.LastIndexByte(id, '/'); i >= 0 {
		id = id[i+1:]
	}
	if i := strings.IndexByte(id, '['); i >= 0 {
		id = id[:i]
	}
	return strings.ToLower(strings.TrimSpace(id))
}

func subProvidersForModel(model string) []string {
	trimmed := strings.ToLower(strings.TrimSpace(model))
	leaf := subLeafModel(model)
	if leaf == "" {
		return nil
	}
	if segs := strings.Split(trimmed, "/"); len(segs) >= 2 {
		switch segs[len(segs)-2] {
		case "antigravity", "google":
			return []string{"antigravity"}
		case "codex", "openai":
			return []string{"codex"}
		case "claude", "anthropic":
			return []string{"claude"}
		}
	}
	switch {
	case strings.HasPrefix(leaf, "gemini-") || leaf == "antigravity" || leaf == "agy":
		return []string{"antigravity"}
	case strings.HasPrefix(leaf, "claude-") || strings.HasPrefix(leaf, "opus") || strings.HasPrefix(leaf, "sonnet") || strings.HasPrefix(leaf, "haiku"):
		return []string{"claude", "antigravity"}
	case strings.HasPrefix(leaf, "gpt-") || strings.HasPrefix(leaf, "codex") || subOpenAIORe.MatchString(leaf):
		return []string{"codex", "antigravity"}
	default:
		return nil
	}
}

func subProviderOrder(p string) int {
	switch p {
	case "claude":
		return 0
	case "codex":
		return 1
	case "antigravity":
		return 2
	default:
		return 10
	}
}

func subProviderLabel(provider, model string) string {
	switch strings.ToLower(provider) {
	case "claude":
		return "Claude"
	case "codex":
		return "Codex"
	case "antigravity":
		leaf := subLeafModel(model)
		if leaf == "" || strings.HasPrefix(leaf, "gemini-") || !strings.HasPrefix(strings.ToLower(strings.TrimSpace(model)), "antigravity/") {
			return "Gemini"
		}
		return "Antigravity"
	default:
		if provider == "" {
			return "?"
		}
		return strings.ToUpper(provider[:1]) + provider[1:]
	}
}

func subProviderGroupTitle(provider string) string {
	switch strings.ToLower(provider) {
	case "claude":
		return "Claude"
	case "codex":
		return "Codex"
	case "antigravity":
		return "Antigravity · Gemini"
	default:
		return subProviderLabel(provider, "")
	}
}

func subProviderRowName(provider string) string {
	switch strings.ToLower(provider) {
	case "claude":
		return "Claude"
	case "codex":
		return "Codex"
	case "antigravity":
		return "Antigravity"
	default:
		return subProviderLabel(provider, "")
	}
}

func subProviderIconKey(provider string) string {
	switch strings.ToLower(provider) {
	case "claude":
		return "claude"
	case "codex":
		return "codex"
	case "antigravity":
		return "agy"
	default:
		return ""
	}
}

func subProviderAccentKey(provider string) string {
	switch strings.ToLower(provider) {
	case "claude":
		return "claude"
	case "codex":
		return "codex"
	case "antigravity":
		return "gemini"
	default:
		return ""
	}
}

func subWindowHasReset(w parsedSubWindow, now time.Time) bool {
	return w.ResetsAt != nil && !w.ResetsAt.After(now)
}

func subWindowAppliesToModel(w parsedSubWindow, model string) bool {
	if w.Model == "" {
		return true
	}
	trimmed := strings.ToLower(strings.TrimSpace(model))
	leaf := subLeafModel(model)
	if leaf == "" {
		return w.Model == "gemini"
	}
	if w.Model == "partner" {
		return strings.HasPrefix(trimmed, "antigravity/") && (strings.HasPrefix(leaf, "claude-") || strings.HasPrefix(leaf, "gpt-oss-"))
	}
	return strings.Contains("-"+subSlug(leaf)+"-", "-"+w.Model+"-")
}

func subSlug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = subNonAlnumRe.ReplaceAllString(s, "-")
	return strings.Trim(s, "-")
}
