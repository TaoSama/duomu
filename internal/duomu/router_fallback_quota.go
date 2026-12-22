package duomu

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type routerQuotaVerdict uint8

const (
	quotaNone routerQuotaVerdict = iota
	quotaSingleAccount
	quotaPoolExhausted
)

var (
	routerPoolExhaustedRe = regexp.MustCompile(`(?i)\b(?:no available accounts|all accounts (?:are )?(?:rate[- ]?limited|exhausted|cooling)|account pool exhausted|pool has no healthy)\b|账号池已?(?:耗尽|用完|无可用账号)|暂无可用账号|所有账号均已限流`)
	routerQuotaAccountRe  = regexp.MustCompile(`(?i)(?:^|[\s,"'{(])(?:account[_ -]?id|tenant[_ -]?id|账号\s*ID|租户\s*ID)["']?\s*[:=]\s*["']?([a-z0-9][a-z0-9_.@-]{0,127})(?:["',}\s)]|$)`)
	quotaChineseResetRe   = regexp.MustCompile(`(\d{1,4})\s*(天|小时|分钟)后重置`)
	quotaExplicitResetRe  = regexp.MustCompile(`(?i)(?:resets?\s+at\s+|重置(?:时间)?[：:\s]*)(\d{4}-\d\d-\d\d[T ]\d\d:\d\d(?::\d\d(?:\.\d+)?)?\s*(?:Z\b|UTC\b|[+-]\d\d:?\d\d))`)
	quotaResetLocalDayRe  = regexp.MustCompile(`(\d{1,2})月(\d{1,2})日\s*(\d{1,2}):(\d\d)`)
	quotaResetTomorrowRe  = regexp.MustCompile(`(?:明日|明天)\s*(\d{1,2}):(\d\d)`)
	quotaResetLocalRe     = regexp.MustCompile(`(?i)\bresets?\s+at\s+(\d{1,2}):(\d\d)(?:\s*(UTC|Z\b|[+-]\d\d:?\d\d))?([ \t]+[A-Za-z]{2,5}\b)?`)
	quotaResetUnknownRe   = regexp.MustCompile(`(?i)\bresets?\s+at\s+([0-9][0-9:./+\- ]{2,24}(?:[A-Z]{2,5}\b)?)`)

	agyQuotaWaitResetChoiceRe   = regexp.MustCompile(`(?i)^wait\s+until\s+quota\s+resets\b`)
	agyQuotaSwitchModelChoiceRe = regexp.MustCompile(`(?i)^(?:continue\s+with\s+another\s+available\s+model|switch\s+model)\s*\(/model\)$`)
	agyQuotaUpgradeChoiceRe     = regexp.MustCompile(`(?i)^(?:upgrade\s+to\s+keep\s+going|(?:use|add)\s+ai\s+credits)$`)
	agyQuotaNotNowChoiceRe      = regexp.MustCompile(`(?i)^not\s+now$`)
	agyQuotaHeaderRe            = regexp.MustCompile(`(?i)(?:\b(?:model\s+)?quota\s+limit\s+reached\b|\bmodel\s+quota\s+reached\b|\bindividual\s+quota\s+reached\b|\byou(?:'ve|\s+have)\s+reached\s+your(?:\s+[^\n.!?]{1,60})?\s+quota\s+limit\b|\bout\s+of\s+ai\s+credits\b|\byour\s+ai\s+credits\s+balance\s+is\s+too\s+low\b)`)
	agyQuotaApprovalGuardRe     = regexp.MustCompile(`(?i)^(?:yes,\s*(?:allow|i\s+trust|continue)|allow\s+(?:once|for\s+this|always)|trust\s+and\s+continue)\b`)
)

func classifyRouterQuotaError(raw string) routerQuotaVerdict {
	code, explicit := extractExplicitHTTPStatus(raw)
	if explicit && code != 429 && code != 409 {
		return quotaNone
	}
	if isRegionRestrictedError(raw) || routerNetworkErrRe.MatchString(raw) {
		return quotaNone
	}
	if routerPoolExhaustedRe.MatchString(raw) {
		return quotaPoolExhausted
	}
	if isLockedAccount429(raw) || (explicit && strings.Contains(raw, "不允许切换账号")) || hardQuotaLineMatches(raw) {
		return quotaSingleAccount
	}
	return quotaNone
}

func routerPlainPoolError(line string) bool {
	match := routerPoolExhaustedRe.FindStringIndex(line)
	return match != nil && match[0] == 0
}

func extractQuotaResetHint(raw string, now time.Time) (time.Time, string) {
	if m := resetRelativeInRe.FindStringSubmatch(raw); m != nil {
		if wait := parseResetDuration(m[1]); wait > 0 {
			return now.Add(wait), strings.TrimSpace(m[0])
		}
	}
	for _, m := range resetInRe.FindAllStringSubmatch(raw, -1) {
		duration := orStr(m[1], m[2])
		if resetDurSuffixRe.MatchString(duration) {
			if wait := parseResetDuration(duration); wait > 0 {
				return now.Add(wait), strings.TrimSpace(m[0])
			}
		}
	}
	if m := quotaChineseResetRe.FindStringSubmatch(raw); m != nil {
		return now.Add(quotaDuration(m[1], map[string]byte{"天": 'd', "小时": 'h', "分钟": 'm'}[m[2]])), m[0]
	}
	if m := quotaExplicitResetRe.FindStringSubmatch(raw); m != nil {
		value := strings.ToUpper(strings.TrimSpace(m[1]))
		for _, layout := range []string{
			time.RFC3339Nano, "2006-01-02T15:04Z07:00", "2006-01-02 15:04:05Z07:00",
			"2006-01-02 15:04Z07:00", "2006-01-02 15:04:05 MST", "2006-01-02 15:04 MST",
			"2006-01-02 15:04 -0700", "2006-01-02 15:04 -07:00", "2006-01-02T15:04-0700",
		} {
			if reset, err := time.Parse(layout, value); err == nil {
				return reset, m[1]
			}
		}
		return time.Time{}, m[1]
	}
	local := now.In(time.Local)
	if m := quotaResetLocalDayRe.FindStringSubmatch(raw); m != nil {
		month, day := int(quotaNumber(m[1])), int(quotaNumber(m[2]))
		reset := quotaLocalClock(local.Year(), time.Month(month), day, m[3], m[4], local.Location())
		if reset.After(now) {
			return reset, m[0]
		}
		return time.Time{}, m[0]
	}
	if m := quotaResetTomorrowRe.FindStringSubmatch(raw); m != nil {
		date := local.AddDate(0, 0, 1)
		return quotaLocalClock(date.Year(), date.Month(), date.Day(), m[1], m[2], date.Location()), m[0]
	}
	for _, m := range resetAtRe.FindAllStringSubmatch(raw, -1) {
		val := strings.TrimSpace(m[1])
		if !resetAtValueFullRe.MatchString(val) {
			continue
		}
		if z := resetZoneRe.FindStringSubmatch(val); z != nil {
			if _, err := time.LoadLocation(orStr(z[1], z[2])); err != nil {
				return time.Time{}, val
			}
		}
		if reset, ok := parseResetAt(m[0], time.Time{}, local, 0); ok {
			md, dm := resetMDRe.FindStringSubmatch(val), resetDMRe.FindStringSubmatch(val)
			// A month/day without a year can identify a day in this year when it is still ahead.
			if ((md != nil && md[3] == "") || (dm != nil && dm[3] == "")) && reset.Year() != now.In(reset.Location()).Year() {
				return time.Time{}, val
			}
			relDay := resetRelDayRe.MatchString(val)
			if relDay && !reset.After(now) {
				return time.Time{}, val
			}
			if !reset.After(now) && md == nil && dm == nil && !resetDayRe.MatchString(val) && !relDay {
				reset = reset.AddDate(0, 0, 1)
			}
			return reset, val
		}
	}
	if m := quotaResetLocalRe.FindStringSubmatch(raw); m != nil {
		return quotaClockReset(m, local), strings.TrimSpace(m[0])
	}
	if m := quotaResetUnknownRe.FindStringSubmatch(raw); m != nil {
		return time.Time{}, strings.TrimSpace(m[1])
	}
	return time.Time{}, ""
}

func quotaClockReset(m []string, now time.Time) time.Time {
	if m[4] != "" {
		return time.Time{}
	}
	loc := now.Location()
	if m[3] != "" {
		switch strings.ToUpper(m[3]) {
		case "UTC", "Z":
			loc = time.UTC
		default:
			offset := strings.ReplaceAll(m[3][1:], ":", "")
			hours, minutes := quotaNumber(offset[:2]), quotaNumber(offset[2:])
			if hours > 23 || minutes > 59 {
				return time.Time{}
			}
			sign := 1
			if m[3][0] == '-' {
				sign = -1
			}
			loc = time.FixedZone(m[3], sign*(hours*3600+minutes*60))
		}
	}
	date := now.In(loc)
	reset := quotaLocalClock(date.Year(), date.Month(), date.Day(), m[1], m[2], loc)
	if !reset.IsZero() && !reset.After(now) {
		reset = reset.AddDate(0, 0, 1)
	}
	return reset
}

func quotaNumber(raw string) int {
	n, err := strconv.Atoi(raw)
	if err != nil {
		return -1
	}
	return n
}

func quotaDuration(raw string, unit byte) time.Duration {
	n := time.Duration(quotaNumber(raw))
	switch unit {
	case 'd':
		return n * 24 * time.Hour
	case 'h':
		return n * time.Hour
	default:
		return n * time.Minute
	}
}

func quotaLocalClock(year int, month time.Month, day int, hours, minutes string, loc *time.Location) time.Time {
	h, m := quotaNumber(hours), quotaNumber(minutes)
	reset := time.Date(year, month, day, h, m, 0, 0, loc)
	if reset.Month() != month || reset.Day() != day || reset.Hour() != h || reset.Minute() != m {
		return time.Time{}
	}
	return reset
}

func routerEndpointProvider(kind, baseURL string) string {
	provider := kinds[kind]
	if provider == "" {
		provider = kind
	}
	if baseURL == "" {
		return provider
	}
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	host := strings.ToLower(u.Host)
	if (u.Scheme == "https" && u.Port() == "443") || (u.Scheme == "http" && u.Port() == "80") {
		host = strings.ToLower(u.Hostname())
	}
	prefix := ""
	if u.EscapedPath() != "" {
		prefix = strings.TrimSuffix(path.Clean(u.EscapedPath()), "/")
	}
	sum := sha256.Sum256([]byte(u.Scheme + "://" + host + prefix))
	return provider + ":" + hex.EncodeToString(sum[:])
}

func (sp *Super) routerQuotaEvidence(target routerTargetRef, session, raw string, now time.Time) *confirmedAccountEvidence {
	if session == "" {
		return nil
	}
	if m := routerQuotaAccountRe.FindStringSubmatch(raw); m != nil {
		provider := sp.routerProbeProvider(target)
		if provider != "" {
			return &confirmedAccountEvidence{
				Machine: target.Machine, EndpointProvider: provider, SessionID: session,
				AccountHash: hashAccountKey(routerQuotaAccountNamespace(target.Kind), m[1]), PoolKey: sp.routerProbeModelPool(target),
				Source: "error_header", CapturedAt: now,
			}
		}
	}
	return sp.routerFallbackSessionEvidence(target, session, now)
}

func repeatedRouterAccount(old, next *confirmedAccountEvidence) bool {
	return old != nil && next != nil && old.SessionID != "" && next.SessionID != "" && old.SessionID != next.SessionID &&
		old.AccountHash != "" && next.AccountHash == old.AccountHash && old.Machine == next.Machine &&
		old.EndpointProvider != "" && old.EndpointProvider == next.EndpointProvider && old.PoolKey == next.PoolKey
}

func routerQuotaAccountNamespace(kind string) string {
	if kinds[kind] == "agy" {
		return "antigravity"
	}
	return kinds[kind]
}

func agyQuotaDialogChoiceText(c Choice) string {
	label, desc := oneLine(c.Label), oneLine(c.Desc)
	if label == "" {
		return desc
	}
	if desc == "" {
		return label
	}
	return label + " " + desc
}

// agyWaitQuotaResetText recovers wrapped continuation lines beneath the last
// numbered option (e.g. "6. Wait until quota resets\n   tomorrow at 1:08 AM"),
// which parseApproval leaves after the menu slice when the option is last.
func agyWaitQuotaResetText(choiceText, screen string) string {
	if strings.TrimSpace(choiceText) == "" || screen == "" {
		return choiceText
	}
	lines := strings.Split(screen, "\n")
	want := strings.ToLower(oneLine(choiceText))
	for i, line := range lines {
		if !strings.Contains(strings.ToLower(oneLine(line)), want) {
			continue
		}
		joined := choiceText
		for j := i + 1; j < len(lines) && j <= i+2; j++ {
			next := lines[j]
			trimmed := strings.TrimSpace(next)
			if trimmed == "" || numberedRe.MatchString(next) || cursorRe.MatchString(next) ||
				hintRe.MatchString(next) || idleRe.MatchString(next) || approvalIndent(next) < 2 {
				break
			}
			joined += " " + oneLine(trimmed)
		}
		return joined
	}
	return choiceText
}

// agyQuotaExhaustedDialog recognizes Antigravity CLI's interactive quota /
// AI-credits recovery menu (including views where the heading has scrolled
// above the detection window) while rejecting ordinary tool approvals,
// /model pickers, CLI update prompts, folder trust, and onboarding menus.
func agyQuotaExhaustedDialog(a Approval) (string, bool) {
	if a.TerminalOnly || len(a.Choices) < 2 {
		return "", false
	}
	var waitResetChoice string
	var hasSwitchModel, hasUpgradeOrCredits, hasNotNow bool
	for _, c := range a.Choices {
		text := agyQuotaDialogChoiceText(c)
		if text == "" {
			continue
		}
		if agyQuotaApprovalGuardRe.MatchString(text) {
			return "", false
		}
		switch {
		case agyQuotaWaitResetChoiceRe.MatchString(text):
			if waitResetChoice == "" {
				waitResetChoice = agyWaitQuotaResetText(text, a.Screen)
			}
		case agyQuotaSwitchModelChoiceRe.MatchString(text):
			hasSwitchModel = true
		case agyQuotaUpgradeChoiceRe.MatchString(text):
			hasUpgradeOrCredits = true
		case agyQuotaNotNowChoiceRe.MatchString(text):
			hasNotNow = true
		}
	}

	var quotaHeaderLine string
	headerText := strings.TrimSpace(oneLine(a.Title) + "\n" + a.Question)
	for _, line := range strings.Split(headerText, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && agyQuotaHeaderRe.MatchString(line) {
			quotaHeaderLine = line
		}
	}

	matched := (waitResetChoice != "" && (hasSwitchModel || hasNotNow || hasUpgradeOrCredits || quotaHeaderLine != "")) ||
		(quotaHeaderLine != "" && (hasSwitchModel || hasUpgradeOrCredits || hasNotNow)) ||
		(hasSwitchModel && hasUpgradeOrCredits)
	if !matched {
		return "", false
	}
	if waitResetChoice == "" && quotaHeaderLine == "" &&
		(isRegionRestrictedError(headerText) || routerModelErrRe.MatchString(headerText)) {
		return "", false
	}

	parts := make([]string, 0, 3)
	if quotaHeaderLine != "" {
		parts = append(parts, quotaHeaderLine)
	}
	if waitResetChoice != "" {
		parts = append(parts, waitResetChoice)
	}
	raw := strings.Join(parts, "\n")
	if raw == "" || classifyRouterQuotaError(raw) == quotaNone {
		if raw == "" {
			raw = "Quota limit reached"
		} else {
			raw = "Quota limit reached\n" + raw
		}
	}
	return raw, true
}

func (sp *Super) routerCanHandleQuotaDialogLocked(pane string) bool {
	if pane == "" || sp.s == nil || sp.s.herdr == nil || !sp.st.Settings.RouterFailover.Enabled || sp.st.Settings.Paused {
		return false
	}
	if sp.routerFallbackBlocksLaunchLocked() || sp.routerFallback.CascadeProbe ||
		sp.routerRestarting || sp.routerLaunching || sp.routerSwitch != nil ||
		sp.handover != nil || sp.dream != nil || sp.routerBusySendingLocked() ||
		sp.privateAskPane == pane {
		return false
	}
	if intent := sp.routerFallback.Intent; intent != nil && intent.NewPane != pane {
		return false
	}
	if listed := sp.listedRouterPaneLocked(); listed != "" && listed != pane {
		return false
	}
	return true
}

// checkRouterQuotaDialog inspects a blocked Antigravity Router pane and hands
// an interactive quota-exhaustion menu over to the Router failover state
// machine instead of leaving the human stuck on a terminal confirmation card.
func (sp *Super) checkRouterQuotaDialog(ctx context.Context, router liveAgent) bool {
	if router.Pane == "" || router.Status != "blocked" || externalKinds[router.Kind] != "agy" {
		return false
	}
	sp.mu.Lock()
	ok := sp.routerCanHandleQuotaDialogLocked(router.Pane)
	sp.mu.Unlock()
	if !ok {
		return false
	}
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := sp.s.herdr.Read(rctx, router.Pane, "detection", "text", 0)
	if err != nil {
		return false
	}
	dlg, visible := visibleApproval(res.Text)
	if !visible {
		return false
	}
	raw, isQuota := agyQuotaExhaustedDialog(dlg)
	if !isQuota {
		return false
	}
	sp.mu.Lock()
	if !sp.routerCanHandleQuotaDialogLocked(router.Pane) {
		sp.mu.Unlock()
		return false
	}
	session := router.Session
	if session == "" {
		session = sp.routerQuotaSessionLocked(router.Pane)
	}
	handled := sp.handleRouterQuotaLocked(router.Pane, session, raw, nil)
	sp.mu.Unlock()
	if !handled {
		return false
	}
	// Best-effort dismiss so the old pane leaves the "blocked" state right away
	// during same-alias cooldown waits or when all failover channels are exhausted.
	dctx, dcancel := context.WithTimeout(ctx, 2*time.Second)
	defer dcancel()
	if err := sp.s.herdr.SendKeys(dctx, router.Pane, "esc"); err != nil && !notFound(err) {
		log.Printf("dismiss Router quota dialog in pane %s: %v", router.Pane, err)
	}
	return true
}
