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
	quotaResetTodayRe     = regexp.MustCompile(`(?:今日|今天)\s*(\d{1,2}):(\d\d)`)
	quotaResetTomorrowRe  = regexp.MustCompile(`(?:明日|明天)\s*(\d{1,2}):(\d\d)`)
	quotaResetLocalRe     = regexp.MustCompile(`(?i)\bresets?\s+at\s+(\d{1,2}):(\d\d)(?:\s*(UTC|Z\b|[+-]\d\d:?\d\d))?([ \t]+[A-Za-z]{2,5}\b)?`)
	quotaResetUnknownRe   = regexp.MustCompile(`(?i)\bresets?\s+at\s+([0-9][0-9:./+\- ]{2,24}(?:[A-Z]{2,5}\b)?)`)

	agyQuotaWaitResetChoiceRe   = regexp.MustCompile(`(?i)^(?:wait\s+until\s+quota\s+resets\b|等待(?:模型|个人|账户|账号)?(?:配额|额度|用量)(?:于|在)?[^\n]*重置)`)
	agyQuotaSwitchModelChoiceRe = regexp.MustCompile(`(?i)^(?:(?:continue\s+with\s+another\s+available\s+model|switch\s+model)\s*\(/model\)|(?:继续使用其他可用模型|切换(?:其他|可用)?模型|更换模型)\s*[（(]/model[)）])$`)
	agyQuotaUpgradeChoiceRe     = regexp.MustCompile(`(?i)^(?:upgrade\s+to\s+keep\s+going|(?:use|add)\s+ai\s+credits|升级(?:以继续|套餐|方案|计划)|(?:使用|购买|充值|添加)\s*(?:AI\s*)?(?:积分|点数|额度))$`)
	agyQuotaNotNowChoiceRe      = regexp.MustCompile(`(?i)^(?:not\s+now|暂不|稍后再说|以后再说|现在不用|暂时不用)$`)
	agyQuotaHeaderRe            = regexp.MustCompile(`(?i)(?:\b(?:model\s+)?quota\s+limit\s+reached\b|\bmodel\s+quota\s+reached\b|\bindividual\s+quota\s+reached\b|\byou(?:'ve|\s+have)\s+reached\s+your(?:\s+[^\n.!?]{1,60})?\s+quota\s+limit\b|\bout\s+of\s+ai\s+credits\b|\byour\s+ai\s+credits\s+balance\s+is\s+too\s+low\b|(?:模型|个人|账户|账号)?(?:配额|额度|用量)(?:上限)?(?:已|已经)?(?:达到上限|用完|用尽|耗尽|超限|满|不足)|(?:AI\s*)?(?:积分|点数|余额)(?:已|已经)?(?:用完|用尽|耗尽|不足))`)
	agyQuotaApprovalGuardRe     = regexp.MustCompile(`(?i)^(?:yes,\s*(?:allow|i\s+trust|continue|update|install|upgrade)|allow\s+(?:once|for\s+this|always)|trust\s+and\s+continue|update\s+now\b|install\s+update\b|skip\s+until\s+next\b|允许(?:本次|此次|一次|此任务|始终|并继续)?|始终允许|同意(?:并继续)?|信任此(?:目录|文件夹|项目)|信任并继续|立即更新|现在更新|安装更新|立即升级|跳过(?:此版本|直到下个版本|更新))`)
	agyDialogFooterRe           = regexp.MustCompile(`(?i)(?:^(?:auto|plan|normal|bypass)\s*·|\?\s*for\s+shortcuts|shift\+tab\s+to\s+cycle|·\s*(?:minimal|low|medium|high|xhigh|max)\s*$|context\s+\S+\s+used|⏎\s*send|←\s*for\s+agents)`)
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
	if m := quotaResetTodayRe.FindStringSubmatch(raw); m != nil {
		reset := quotaLocalClock(local.Year(), local.Month(), local.Day(), m[1], m[2], local.Location())
		if reset.After(now) {
			return reset, m[0]
		}
		return time.Time{}, m[0]
	}
	if m := quotaResetTomorrowRe.FindStringSubmatch(raw); m != nil {
		date := local.AddDate(0, 0, 1)
		return quotaLocalClock(date.Year(), date.Month(), date.Day(), m[1], m[2], date.Location()), m[0]
	}
	for _, line := range strings.Split(raw, "\n") {
		for _, m := range resetAtRe.FindAllStringSubmatch(line, -1) {
			val := strings.TrimSpace(m[1])
			if !resetAtValueFullRe.MatchString(val) {
				continue
			}
			if z := resetZoneRe.FindStringSubmatch(val); z != nil {
				if _, err := loadResetZone(orStr(z[1], z[2])); err != nil {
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

// agyLastNumberedChoiceText recovers wrapped continuation lines beneath the
// last numbered choice before classification (e.g. "6. Wait until quota\n
// resets tomorrow at 1:08 AM"), while refusing to absorb status-bar footers.
func agyLastNumberedChoiceText(c Choice, screen string) string {
	base := agyQuotaDialogChoiceText(c)
	if base == "" || c.Text == "" || screen == "" {
		return base
	}
	lines := strings.Split(screen, "\n")
	wantLabel := strings.ToLower(oneLine(c.Label))
	matchIdx := -1
	for i := len(lines) - 1; i >= 0; i-- {
		m := numberedRe.FindStringSubmatch(lines[i])
		if m == nil || m[2] != c.Text {
			continue
		}
		if wantLabel == "" || strings.HasPrefix(wantLabel, strings.ToLower(oneLine(m[3]))) {
			matchIdx = i
			break
		}
	}
	if matchIdx < 0 {
		return base
	}
	joined := base
	for j := matchIdx + 1; j < len(lines) && j <= matchIdx+3; j++ {
		next := lines[j]
		trimmed := strings.TrimSpace(next)
		if trimmed == "" || frameRe.MatchString(next) || numberedRe.MatchString(next) ||
			cursorRe.MatchString(next) || hintRe.MatchString(next) || idleRe.MatchString(next) ||
			isApprovalToolOutputLine(next) || agyDialogFooterRe.MatchString(trimmed) ||
			approvalIndent(next) < 2 {
			break
		}
		part := oneLine(trimmed)
		if part != "" && !strings.HasSuffix(strings.ToLower(joined), strings.ToLower(part)) {
			joined += " " + part
		}
	}
	return joined
}

func agyDialogChoiceTexts(a Approval) []string {
	out := make([]string, len(a.Choices))
	for i, c := range a.Choices {
		if i == len(a.Choices)-1 {
			out[i] = agyLastNumberedChoiceText(c, a.Screen)
		} else {
			out[i] = agyQuotaDialogChoiceText(c)
		}
	}
	return out
}

// agyDialogCurrentHeader returns only the title and the contiguous non-empty
// paragraph directly above the active menu so earlier scrollback (separated by
// blank lines) cannot contaminate the current dialog's classification.
func agyDialogCurrentHeader(a Approval) string {
	var cur []string
	for _, line := range strings.Split(a.Question, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			if len(cur) > 0 {
				cur = cur[:0]
			}
			continue
		}
		cur = append(cur, trimmed)
	}
	if title := oneLine(a.Title); title != "" {
		return strings.TrimSpace(title + "\n" + strings.Join(cur, "\n"))
	}
	return strings.Join(cur, "\n")
}

// agyQuotaExhaustedDialog recognizes Antigravity CLI's interactive quota /
// AI-credits recovery menu (English & localized Chinese, including views where
// the heading scrolled above the detection window or options wrapped across
// narrow columns) while rejecting ordinary tool approvals, /model pickers,
// CLI update prompts, folder trust, and onboarding menus.
func agyQuotaExhaustedDialog(a Approval) (string, bool) {
	if a.TerminalOnly || len(a.Choices) < 2 || isTrustDialog(a) {
		return "", false
	}
	if _, isUpdate := matchAutoSkipCLIUpdate(a); isUpdate {
		return "", false
	}
	var waitResetChoice string
	var hasSwitchModel, hasUpgradeOrCredits, hasNotNow bool
	for _, text := range agyDialogChoiceTexts(a) {
		if text == "" {
			continue
		}
		if agyQuotaApprovalGuardRe.MatchString(text) {
			return "", false
		}
		switch {
		case agyQuotaWaitResetChoiceRe.MatchString(text):
			if waitResetChoice == "" {
				waitResetChoice = text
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
	headerText := agyDialogCurrentHeader(a)
	for _, line := range strings.Split(headerText, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || !agyQuotaHeaderRe.MatchString(line) {
			continue
		}
		if workerHardQuotaNegZhRe.MatchString(line) && !workerHardQuotaExplicitZhRe.MatchString(line) {
			continue
		}
		quotaHeaderLine = line
	}

	matched := (waitResetChoice != "" && (hasSwitchModel || hasNotNow || hasUpgradeOrCredits || quotaHeaderLine != "")) ||
		(quotaHeaderLine != "" && (hasSwitchModel || hasUpgradeOrCredits)) ||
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

// dismissRouterQuotaDialog re-reads pane under the per-pane dialog submission
// lock and sends Esc only if the exact same quota dialog (matching sig) is
// still open and has not already been answered by the human or another caller.
func (sp *Super) dismissRouterQuotaDialog(ctx context.Context, pane, sig string) {
	if sp.s == nil || sp.s.herdr == nil || pane == "" || sig == "" {
		return
	}
	g := &sp.s.dialogs
	g.mu.Lock()
	for id, d := range g.panes {
		if !d.busy && time.Since(d.at) >= dialogRedraw {
			delete(g.panes, id)
		}
	}
	last := g.panes[pane]
	if last.busy || last.sig == sig {
		g.mu.Unlock()
		return
	}
	if g.panes == nil {
		g.panes = map[string]dialogSubmission{}
	}
	g.panes[pane] = dialogSubmission{busy: true}
	g.mu.Unlock()

	defer func() {
		g.mu.Lock()
		if last.sig == "" {
			delete(g.panes, pane)
		} else {
			g.panes[pane] = last
		}
		g.mu.Unlock()
	}()

	dctx, dcancel := context.WithTimeout(ctx, 2*time.Second)
	defer dcancel()
	cur, err := sp.s.herdr.Read(dctx, pane, "detection", "text", 0)
	if err != nil {
		return
	}
	curDlg, ok := visibleApproval(cur.Text)
	if !ok || askSig(curDlg) != sig {
		return
	}
	if _, stillQuota := agyQuotaExhaustedDialog(curDlg); !stillQuota {
		return
	}
	if err := sp.s.herdr.SendKeys(dctx, pane, "esc"); err != nil {
		if !notFound(err) {
			log.Printf("dismiss Router quota dialog in pane %s: %v", pane, err)
		}
		return
	}
	last = dialogSubmission{sig: sig, at: time.Now()}
	sp.s.wakes.wake(pane)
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
	sig := askSig(dlg)
	sp.mu.Lock()
	if !sp.routerCanHandleQuotaDialogLocked(router.Pane) {
		sp.mu.Unlock()
		return false
	}
	session := router.Session
	if session == "" {
		session = sp.routerQuotaSessionLocked(router.Pane)
	}
	_, committed := sp.handleRouterQuotaOutcomeLocked(router.Pane, session, raw, nil)
	sp.mu.Unlock()
	if !committed {
		return false
	}
	// Best-effort dismiss only after failover state persisted cleanly and only
	// if the exact same quota dialog is still visible on screen.
	sp.dismissRouterQuotaDialog(ctx, router.Pane, sig)
	return true
}
