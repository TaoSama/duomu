package duomu

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// Default small-model failure alert thresholds.
	smallModelAlertConsecutiveFailures = 3
	smallModelAlertWindow              = 10 * time.Minute
	smallModelAlertWindowMinCalls      = 5
	smallModelAlertWindowFailureRate   = 0.50
	smallModelAlertCooldown            = time.Hour

	smallModelAlertKind      = "small_model_fail"
	smallModelAlertLogMuted  = "已静音，未推送"
	smallModelAlertLogFail   = "small_model_fail"
	smallModelAlertLogOK     = "small_model_ok"
	smallModelAlertTagPrefix = "small-model:"
	smallModelOKTagPrefix    = "small-model-ok:"
	smallModelSwitchHash     = "#/auto/hooks/ext/small-model"

	smallModelTunnelAlertKind      = "small_model_tunnel"
	smallModelTunnelAlertLogFail   = "small_model_tunnel"
	smallModelTunnelAlertLogOK     = "small_model_tunnel_ok"
	smallModelTunnelAlertTagPrefix = "small-model-tunnel:"
	smallModelTunnelOKTagPrefix    = "small-model-tunnel-ok:"

	smallModelAlertMaxSamples   = 4096
	smallModelAlertNoticeErrMax = 56
	smallModelAlertRawErrMax    = 240
	smallModelAlertUsageMax     = 54
)

var (
	smallModelInlineSecretRe = regexp.MustCompile(`(?i)\b(api[_-]?key|x-api-key|authorization|access[_-]?token|secret|password)\s*[:=]\s*["']?([^\s"',;}{]+)["']?`)
	smallModelURLCredRe      = regexp.MustCompile(`(https?://)([^/\s:@]+):([^/\s@]+)@`)
)

type smallModelAlertKey struct {
	providerID string
	model      string
}

type smallModelCallSample struct {
	at     time.Time
	failed bool
}

type smallModelOutcome struct {
	providerID   string
	providerName string
	model        string
	machine      string
	caller       string
	apiKey       string
	proxyURL     string
	err          error
	backup       smallModelAlertKey // the backup that answered; the model itself has not recovered
}

type smallModelAlertState struct {
	key          smallModelAlertKey
	providerName string

	samples             []smallModelCallSample
	consecutiveFailures int

	incidentFirstFailAt time.Time
	incidentFailCount   int
	lastFailureAt       time.Time
	lastCaller          string // of the last failure
	lastSafeError       string
	lastRawError        string

	alerting         bool
	quiet            bool // raised again within the push cooldown, so nothing was pushed
	lastAlertAt      time.Time
	mutedUntil       time.Time
	lastAlertSummary string
	lastAlertReason  string
}

type smallModelTunnelAlertState struct {
	machine      string
	machineLabel string
	lastKey      smallModelAlertKey
	lastProvider string

	samples             []smallModelCallSample
	consecutiveFailures int

	incidentFirstFailAt time.Time
	incidentFailCount   int
	lastFailureAt       time.Time
	lastCaller          string // of the last failure
	lastSafeError       string
	lastRawError        string

	alerting         bool
	quiet            bool // raised again within the push cooldown, so nothing was pushed
	lastAlertAt      time.Time
	mutedUntil       time.Time
	lastAlertSummary string
	lastAlertReason  string
}

type smallModelAlertTracker struct {
	mu           sync.Mutex
	states       map[smallModelAlertKey]*smallModelAlertState
	tunnelStates map[string]*smallModelTunnelAlertState
}

func smallModelTunnelAlertTag(machine string) string {
	return smallModelTunnelAlertTagPrefix + machine
}

func smallModelTunnelRecoveredTag(machine string) string {
	return smallModelTunnelOKTagPrefix + machine
}

func parseSmallModelTunnelAlertTag(tag string) (string, bool) {
	rest, ok := strings.CutPrefix(tag, smallModelTunnelAlertTagPrefix)
	if !ok || rest == "" {
		return "", false
	}
	return rest, true
}

func parseSmallModelTunnelRecoveredTag(tag string) (string, bool) {
	rest, ok := strings.CutPrefix(tag, smallModelTunnelOKTagPrefix)
	if !ok || rest == "" {
		return "", false
	}
	return rest, true
}

func smallModelAlertTag(key smallModelAlertKey) string {
	return smallModelAlertTagPrefix + key.providerID + ":" + key.model
}

func smallModelRecoveredTag(key smallModelAlertKey) string {
	return smallModelOKTagPrefix + key.providerID + ":" + key.model
}

func parseSmallModelAlertTag(tag string) (smallModelAlertKey, bool) {
	rest, ok := strings.CutPrefix(tag, smallModelAlertTagPrefix)
	if !ok {
		return smallModelAlertKey{}, false
	}
	sep := strings.IndexByte(rest, ':')
	if sep <= 0 || sep+1 >= len(rest) {
		return smallModelAlertKey{}, false
	}
	return smallModelAlertKey{providerID: rest[:sep], model: rest[sep+1:]}, true
}

func parseSmallModelRecoveredTag(tag string) (smallModelAlertKey, bool) {
	rest, ok := strings.CutPrefix(tag, smallModelOKTagPrefix)
	if !ok {
		return smallModelAlertKey{}, false
	}
	sep := strings.IndexByte(rest, ':')
	if sep <= 0 || sep+1 >= len(rest) {
		return smallModelAlertKey{}, false
	}
	return smallModelAlertKey{providerID: rest[:sep], model: rest[sep+1:]}, true
}

// isSmallModelCapabilityError reports whether err indicates an unsupported model
// capability (e.g. text-only model rejecting images, unsupported tools or
// response_format). Such errors reflect feature/model capability mismatch rather
// than provider outage and are excluded from failure alerting.
func isSmallModelCapabilityError(err error) bool {
	if err == nil {
		return false
	}
	if smallModelShouldCacheTextOnly(err) {
		return true
	}
	var callErr *smallModelCallError
	if errors.As(err, &callErr) {
		switch callErr.failure {
		case smallModelCallTimeout, smallModelCallUnattributedTimeout, smallModelCallInvalidJSON, smallModelCallInvalidReply,
			smallModelCallTruncated, smallModelCallModelNotFound, smallModelCallMachineOffline, smallModelCallNetwork,
			smallModelCallTunnelTimeout, smallModelCallTunnelDisconnect:
			return false
		}
		if callErr.httpStatus != 0 &&
			callErr.httpStatus != http.StatusBadRequest &&
			callErr.httpStatus != http.StatusUnsupportedMediaType &&
			callErr.httpStatus != http.StatusUnprocessableEntity {
			return false
		}
	}
	low := strings.ToLower(err.Error())

	for _, phrase := range []string{
		"not a vision model",
		"does not support file",
		"does not support pdf",
		"does not support tool",
		"tools are not supported",
		"does not support function",
		"function calling is not supported",
		"does not support system",
		"system role is not supported",
		"unsupported media type",
		"unsupported content type",
		"unsupported mime",
		"unsupported file type",
		"capability not supported",
		"not supported by this model",
		"not supported for this model",
		"text-only model",
		"only supports text",
		"only support text",
		"不支持图片",
		"不支持图像",
		"不支持视觉",
		"不支持多模态",
		"不支持输入图片",
		"不支持音频",
		"不支持视频",
		"不支持文件",
		"不支持工具",
		"不支持函数调用",
		"不支持结构化输出",
		"仅支持文本",
		"只支持文本",
	} {
		if strings.Contains(low, phrase) {
			return true
		}
	}

	hasUnsupported := strings.Contains(low, "not support") ||
		strings.Contains(low, "unsupported") ||
		strings.Contains(low, "doesn't support") ||
		strings.Contains(low, "不支持") ||
		strings.Contains(low, "仅支持")
	if !hasUnsupported {
		return false
	}
	for _, capTerm := range []string{
		"image",
		"vision", "multimodal", "multi-modal",
		"audio", "video",
		"response_format", "json_schema", "structured output", "reasoning_effort",
		"tool_choice", "function_call",
	} {
		if strings.Contains(low, capTerm) {
			return true
		}
	}
	return false
}

type smallModelRemoteError struct {
	safe  string
	raw   string
	fault *kbModelFault
}

func (e *smallModelRemoteError) Error() string {
	if e.raw != "" {
		return e.raw
	}
	return e.safe
}

func isContextCanceledOnly(err error) bool {
	return err != nil && errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
}

func isSmallModelCanceledError(err error) bool {
	if err == nil {
		return false
	}
	if isContextCanceledOnly(err) {
		return true
	}
	var callErr *smallModelCallError
	return errors.As(err, &callErr) && callErr.failure == smallModelCallCanceled
}

func isSmallModelIgnoredError(err error) bool {
	if err == nil {
		return false
	}
	if isSmallModelCanceledError(err) || isSmallModelTruncatedError(err) {
		return true
	}
	return isSmallModelCapabilityError(err)
}

func smallModelHTTPStatusSummary(code int) string {
	switch code {
	case http.StatusBadRequest:
		return "上游返回 HTTP 400（请求参数错误）"
	case http.StatusUnauthorized:
		return "上游返回 HTTP 401（鉴权失败）"
	case http.StatusPaymentRequired:
		return "上游返回 HTTP 402（余额不足）"
	case http.StatusForbidden:
		return "上游返回 HTTP 403（无权限或被拒绝）"
	case http.StatusNotFound:
		return "上游返回 HTTP 404（接口或模型不存在）"
	case http.StatusRequestTimeout:
		return "上游返回 HTTP 408（请求超时）"
	case http.StatusTooManyRequests:
		return "上游返回 HTTP 429（请求限流或额度不足）"
	case http.StatusInternalServerError:
		return "上游返回 HTTP 500（上游内部错误）"
	case http.StatusBadGateway:
		return "上游返回 HTTP 502（上游网关异常）"
	case http.StatusServiceUnavailable:
		return "上游返回 HTTP 503（上游服务不可用）"
	case http.StatusGatewayTimeout:
		return "上游返回 HTTP 504（上游网关超时）"
	default:
		return fmt.Sprintf("上游返回 HTTP %d", code)
	}
}

// summarizeSmallModelErrorForNotice produces a privacy-safe error category
// (HTTP status or failure class) for push notifications, webhooks and the
// status bar without echoing upstream response bodies or prompt text.
func summarizeSmallModelErrorForNotice(err error, apiKey, proxyURL string) string {
	if err == nil {
		return ""
	}
	var allErr *smallModelAllFailedError
	if errors.As(err, &allErr) {
		if allErr.backupFailed > 0 {
			inner := orStr(allErr.safeSummary, summarizeSmallModelErrorForNotice(allErr.cause, apiKey, proxyURL))
			return fmt.Sprintf("主通道及 %d 个备用通道均失败（%s）", allErr.backupFailed, inner)
		}
		return orStr(allErr.safeSummary, summarizeSmallModelErrorForNotice(allErr.cause, apiKey, proxyURL))
	}
	var remoteErr *smallModelRemoteError
	if errors.As(err, &remoteErr) {
		return orStr(strings.TrimSpace(remoteErr.safe), "调用失败")
	}
	if reason, ok := smallModelTruncationReason(err); ok {
		switch {
		case smallModelIsLengthFinishReason(reason):
			return "输出达到长度上限被截断"
		case reason == "content_filter" || reason == "refusal":
			return "输出触发安全策略被截断"
		default:
			return "输出未完成被截断"
		}
	}
	if errors.Is(err, errSmallModelTruncated) {
		return "输出未完成被截断"
	}
	var callErr *smallModelCallError
	if errors.As(err, &callErr) {
		switch callErr.failure {
		case smallModelCallTimeout, smallModelCallUnattributedTimeout:
			return "请求超时"
		case smallModelCallNetwork:
			return "网络连接失败"
		case smallModelCallMachineOffline:
			return "执行电脑离线"
		case smallModelCallTunnelTimeout:
			return "节点隧道超时"
		case smallModelCallTunnelDisconnect:
			return "节点隧道断连"
		case smallModelCallModelNotFound:
			return "模型不存在（model_not_found）"
		case smallModelCallInvalidJSON:
			return "返回不是合法 JSON"
		case smallModelCallInvalidReply:
			return "返回内容无法解析"
		case smallModelCallTruncated:
			return "输出未完成被截断"
		}
		if callErr.httpStatus != 0 {
			return smallModelHTTPStatusSummary(callErr.httpStatus)
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "请求超时"
	}
	if errors.Is(err, errKBInvalidJSON) {
		return "返回不是合法 JSON"
	}
	msg := sanitizeSmallModelError(err, apiKey, proxyURL, 0)
	if rest, ok := strings.CutPrefix(msg, "上游返回 HTTP "); ok {
		end := 0
		for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
			end++
		}
		if end > 0 {
			if code, parseErr := strconv.Atoi(rest[:end]); parseErr == nil {
				return smallModelHTTPStatusSummary(code)
			}
		}
	}
	if strings.Contains(msg, "无法解析") || strings.Contains(msg, "返回空内容") || strings.Contains(msg, "解析 ") || strings.Contains(msg, "缺少") {
		return "返回内容无法解析"
	}
	return "调用失败"
}

func smallModelProviderLabel(name string) string {
	if s := strings.TrimSpace(name); s != "" {
		return s
	}
	return "未命名提供方"
}

func sanitizeSmallModelError(err error, apiKey, proxyURL string, maxBytes int) string {
	if err == nil {
		return ""
	}
	s := scrubSmallModelSecrets(err.Error(), apiKey, proxyURL)
	s = smallModelURLCredRe.ReplaceAllString(s, "$1[REDACTED]@")
	s = secretBearerRe.ReplaceAllString(s, "$1 [REDACTED]")
	s = secretPrefixRe.ReplaceAllString(s, "[REDACTED]")
	s = smallModelInlineSecretRe.ReplaceAllString(s, "$1=[REDACTED]")
	s = oneLine(s)
	if maxBytes > 0 {
		s = clip(s, maxBytes)
	}
	return s
}

func pruneSmallModelSamples(samples []smallModelCallSample, cutoff time.Time) []smallModelCallSample {
	keep := 0
	for keep < len(samples) && samples[keep].at.Before(cutoff) {
		keep++
	}
	if keep == 0 {
		if len(samples) > smallModelAlertMaxSamples {
			trimmed := make([]smallModelCallSample, smallModelAlertMaxSamples)
			copy(trimmed, samples[len(samples)-smallModelAlertMaxSamples:])
			return trimmed
		}
		return samples
	}
	rem := len(samples) - keep
	if rem == 0 {
		return nil
	}
	if rem > smallModelAlertMaxSamples {
		keep = len(samples) - smallModelAlertMaxSamples
		rem = smallModelAlertMaxSamples
	}
	out := make([]smallModelCallSample, rem)
	copy(out, samples[keep:])
	return out
}

func countSmallModelWindow(samples []smallModelCallSample) (total, fails int, firstFail time.Time) {
	total = len(samples)
	for _, s := range samples {
		if s.failed {
			fails++
			if firstFail.IsZero() {
				firstFail = s.at
			}
		}
	}
	return total, fails, firstFail
}

type smallModelAlertTransition struct {
	kind                string // "fail" | "recover"
	key                 smallModelAlertKey
	machine             string
	machineLabel        string
	providerName        string
	caller              string
	byStreak            bool
	consecutiveFailures int
	incidentFailCount   int
	windowTotal         int
	windowFails         int
	firstFailAt         time.Time
	lastFailAt          time.Time
	lastSafeError       string
	lastRawError        string
	backupHandled       bool // recovered through a backup
	quiet               bool // the same outage was logged and pushed within the hour
	muted               bool
}

// surfaced is what the log says about the push, given what it says when pushed.
func (tr smallModelAlertTransition) surfaced(pushed string) string {
	if tr.muted {
		return smallModelAlertLogMuted
	}
	return pushed
}

func (sp *Super) smallModelMachineLabel(machineID string) string {
	if sp == nil || machineID == "" {
		return machineID
	}
	if sp.s != nil && sp.s.herdr != nil {
		for _, m := range sp.s.herdr.Machines() {
			if m.ID == machineID && strings.TrimSpace(m.Name) != "" {
				return strings.TrimSpace(m.Name)
			}
		}
	}
	sp.nodes.mu.Lock()
	label := ""
	if st := sp.nodes.machines[machineID]; st != nil {
		label = strings.TrimSpace(st.machineLabel)
	}
	sp.nodes.mu.Unlock()
	if label != "" {
		return label
	}
	return machineID
}

func (sp *Super) observeSmallModelOutcome(out smallModelOutcome) {
	if sp == nil {
		return
	}
	key := smallModelAlertKey{
		providerID: strings.TrimSpace(out.providerID),
		model:      strings.TrimSpace(out.model),
	}
	if key.providerID == "" || key.model == "" {
		return
	}
	if out.err != nil && isSmallModelCanceledError(out.err) {
		return
	}

	var callErr *smallModelCallError
	if errors.As(out.err, &callErr) &&
		(callErr.failure == smallModelCallLocalRequest || callErr.failure == smallModelCallNodeIncompatible) {
		return
	}

	now := sp.now()
	errMachine, _, isTunnel := isSmallModelTunnelFailure(out.err)
	machine := strings.TrimSpace(out.machine)
	if machine == "" {
		machine = strings.TrimSpace(errMachine)
	}
	if isTunnel {
		if machine == "" {
			machine = "node"
		}
		label := sp.smallModelMachineLabel(machine)
		if tr := sp.smallModelAlerts.recordTunnelFailure(machine, label, key, out, now); tr != nil {
			sp.emitSmallModelTunnelAlert(*tr, now)
		}
		return
	}

	unattributedTimeout := isSmallModelUnattributedTimeout(out.err)

	// Only outcomes backed by an actual response from the remote node confirm
	// tunnel health and count toward tunnel recovery. An unattributed/no-response
	// timeout (no HTTP response received from a node without timeout_ms
	// enforcement) must neither record tunnel recovery nor clear an active
	// tunnel alert.
	if machine != "" && !unattributedTimeout {
		if tr := sp.smallModelAlerts.recordTunnelSuccess(machine, out, now); tr != nil {
			sp.emitSmallModelTunnelRecoveryAlert(*tr, now)
		}
	}

	// While a node already has an active tunnel alert, unattributed no-response
	// timeouts from that node must not falsely escalate into a model alert.
	if unattributedTimeout && machine != "" && sp.smallModelAlerts.isTunnelAlerting(machine) {
		return
	}

	if out.err != nil && isSmallModelIgnoredError(out.err) {
		return
	}

	sp.recordSmallModelOutcome(key, out, now)
	if out.backup != (smallModelAlertKey{}) {
		// The backup may be another caller's primary, with an alert of its own.
		sp.recordSmallModelOutcome(out.backup, smallModelOutcome{caller: out.caller}, now)
	}
}

func (sp *Super) recordSmallModelOutcome(key smallModelAlertKey, out smallModelOutcome, now time.Time) {
	tr := sp.smallModelAlerts.record(key, out, now)
	if tr == nil {
		return
	}
	switch tr.kind {
	case "fail":
		sp.emitSmallModelFailureAlert(*tr, now)
	case "recover":
		if tr.backupHandled {
			// The bar goes away, but "recovered" would be wrong about the model.
			sp.resourceAlertChanged()
			return
		}
		sp.emitSmallModelRecoveryAlert(*tr, now)
	}
}

func (t *smallModelAlertTracker) recordTunnelFailure(machine, machineLabel string, key smallModelAlertKey, out smallModelOutcome, now time.Time) *smallModelAlertTransition {
	t.mu.Lock()
	defer t.mu.Unlock()
	ensureMap(&t.tunnelStates)
	st := t.tunnelStates[machine]
	if st == nil {
		st = &smallModelTunnelAlertState{machine: machine}
		t.tunnelStates[machine] = st
	}
	if strings.TrimSpace(machineLabel) != "" {
		st.machineLabel = strings.TrimSpace(machineLabel)
	}
	if name := strings.TrimSpace(out.providerName); name != "" {
		st.lastProvider = name
	}
	st.lastKey = key

	cutoff := now.Add(-smallModelAlertWindow)
	st.samples = pruneSmallModelSamples(st.samples, cutoff)
	if !st.alerting && st.consecutiveFailures == 0 {
		if _, prevWinFails, _ := countSmallModelWindow(st.samples); prevWinFails == 0 {
			st.incidentFirstFailAt = time.Time{}
			st.incidentFailCount = 0
			st.lastFailureAt = time.Time{}
			st.lastSafeError = ""
			st.lastRawError = ""
		}
	}

	st.samples = append(st.samples, smallModelCallSample{at: now, failed: true})
	st.consecutiveFailures++
	st.lastCaller = strings.TrimSpace(out.caller)
	if st.incidentFirstFailAt.IsZero() {
		st.incidentFirstFailAt = now
	}
	st.incidentFailCount++
	st.lastFailureAt = now
	st.lastSafeError = summarizeSmallModelErrorForNotice(out.err, out.apiKey, out.proxyURL)
	st.lastRawError = st.lastSafeError

	winTotal, winFails, winFirstFail := countSmallModelWindow(st.samples)
	byStreak := st.consecutiveFailures >= smallModelAlertConsecutiveFailures
	byWindow := winTotal >= smallModelAlertWindowMinCalls &&
		float64(winFails)/float64(winTotal) >= smallModelAlertWindowFailureRate
	if !byStreak && !byWindow {
		return nil
	}
	quiet := !st.lastAlertAt.IsZero() && now.Sub(st.lastAlertAt) < smallModelAlertCooldown
	if quiet && st.alerting {
		return nil
	}
	st.alerting, st.quiet = true, quiet
	if !quiet {
		st.lastAlertAt = now
	}
	firstAt := st.incidentFirstFailAt
	if !byStreak && !winFirstFail.IsZero() {
		firstAt = winFirstFail
	}
	return &smallModelAlertTransition{
		kind:                "fail",
		key:                 key,
		machine:             machine,
		machineLabel:        orStr(st.machineLabel, machine),
		providerName:        smallModelProviderLabel(st.lastProvider),
		caller:              strings.TrimSpace(out.caller),
		byStreak:            byStreak,
		consecutiveFailures: st.consecutiveFailures,
		incidentFailCount:   st.incidentFailCount,
		windowTotal:         winTotal,
		windowFails:         winFails,
		firstFailAt:         firstAt,
		lastFailAt:          now,
		lastSafeError:       st.lastSafeError,
		lastRawError:        st.lastRawError,
		muted:               now.Before(st.mutedUntil),
		quiet:               quiet,
	}
}

func (t *smallModelAlertTracker) isTunnelAlerting(machine string) bool {
	if t == nil || machine == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.tunnelStates[machine]
	return st != nil && st.alerting
}

func (t *smallModelAlertTracker) recordTunnelSuccess(machine string, out smallModelOutcome, now time.Time) *smallModelAlertTransition {
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.tunnelStates[machine]
	if st == nil {
		return nil
	}
	cutoff := now.Add(-smallModelAlertWindow)
	st.samples = pruneSmallModelSamples(st.samples, cutoff)
	st.samples = append(st.samples, smallModelCallSample{at: now, failed: false})
	st.consecutiveFailures = 0
	if !st.alerting {
		if _, winFails, _ := countSmallModelWindow(st.samples); winFails == 0 {
			st.incidentFirstFailAt = time.Time{}
			st.incidentFailCount = 0
			st.lastFailureAt = time.Time{}
			st.lastSafeError = ""
			st.lastRawError = ""
		}
		return nil
	}
	tr := &smallModelAlertTransition{
		kind:              "recover",
		key:               st.lastKey,
		machine:           machine,
		machineLabel:      orStr(st.machineLabel, machine),
		providerName:      smallModelProviderLabel(st.lastProvider),
		caller:            strings.TrimSpace(out.caller),
		incidentFailCount: st.incidentFailCount,
		firstFailAt:       st.incidentFirstFailAt,
		lastFailAt:        st.lastFailureAt,
		muted:             now.Before(st.mutedUntil),
		quiet:             st.quiet,
	}
	st.clear()
	return tr
}

func (t *smallModelAlertTracker) record(key smallModelAlertKey, out smallModelOutcome, now time.Time) *smallModelAlertTransition {
	if out.err != nil && isSmallModelTruncatedError(out.err) {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	ensureMap(&t.states)
	st := t.states[key]
	if st == nil {
		st = &smallModelAlertState{key: key}
		t.states[key] = st
	}
	if name := strings.TrimSpace(out.providerName); name != "" {
		st.providerName = name
	}

	cutoff := now.Add(-smallModelAlertWindow)
	st.samples = pruneSmallModelSamples(st.samples, cutoff)
	if !st.alerting && st.consecutiveFailures == 0 {
		if _, prevWinFails, _ := countSmallModelWindow(st.samples); prevWinFails == 0 {
			st.endIncident()
		}
	}

	if out.err != nil {
		st.samples = append(st.samples, smallModelCallSample{at: now, failed: true})
		st.consecutiveFailures++
		st.lastCaller = strings.TrimSpace(out.caller)
		if st.incidentFirstFailAt.IsZero() {
			st.incidentFirstFailAt = now
		}
		st.incidentFailCount++
		st.lastFailureAt = now
		st.lastSafeError = summarizeSmallModelErrorForNotice(out.err, out.apiKey, out.proxyURL)
		st.lastRawError = sanitizeSmallModelError(out.err, out.apiKey, out.proxyURL, smallModelAlertRawErrMax)

		winTotal, winFails, winFirstFail := countSmallModelWindow(st.samples)
		byStreak := st.consecutiveFailures >= smallModelAlertConsecutiveFailures
		byWindow := winTotal >= smallModelAlertWindowMinCalls &&
			float64(winFails)/float64(winTotal) >= smallModelAlertWindowFailureRate
		if !byStreak && !byWindow {
			return nil
		}
		// The cooldown limits how often it pushes. A new incident within it still
		// shows the bar, or an outage right after a recovery would go unseen.
		quiet := !st.lastAlertAt.IsZero() && now.Sub(st.lastAlertAt) < smallModelAlertCooldown
		if quiet && st.alerting {
			return nil
		}
		st.alerting, st.quiet = true, quiet
		if !quiet {
			st.lastAlertAt = now
		}
		firstAt := st.incidentFirstFailAt
		if !byStreak && !winFirstFail.IsZero() {
			firstAt = winFirstFail
		}
		return &smallModelAlertTransition{
			kind:                "fail",
			key:                 key,
			providerName:        smallModelProviderLabel(st.providerName),
			caller:              strings.TrimSpace(out.caller),
			byStreak:            byStreak,
			consecutiveFailures: st.consecutiveFailures,
			incidentFailCount:   st.incidentFailCount,
			windowTotal:         winTotal,
			windowFails:         winFails,
			firstFailAt:         firstAt,
			lastFailAt:          now,
			lastSafeError:       st.lastSafeError,
			lastRawError:        st.lastRawError,
			muted:               now.Before(st.mutedUntil),
			quiet:               quiet,
		}
	}

	// One answer, from the model or from a backup, shows that calls work again.
	st.consecutiveFailures = 0
	if !st.alerting {
		st.samples = append(st.samples, smallModelCallSample{at: now, failed: false})
		if _, winFails, _ := countSmallModelWindow(st.samples); winFails == 0 {
			st.endIncident()
		}
		return nil
	}
	tr := &smallModelAlertTransition{
		kind:              "recover",
		key:               key,
		providerName:      smallModelProviderLabel(st.providerName),
		caller:            strings.TrimSpace(out.caller),
		incidentFailCount: st.incidentFailCount,
		firstFailAt:       st.incidentFirstFailAt,
		lastFailAt:        st.lastFailureAt,
		backupHandled:     out.backup != (smallModelAlertKey{}),
		muted:             now.Before(st.mutedUntil),
		quiet:             st.quiet,
	}
	st.clear()
	return tr
}

// clear ends the alert. The next incident has to show its own failures, and
// what the user muted and when it last pushed still count for it.
func (st *smallModelAlertState) clear() {
	*st = smallModelAlertState{key: st.key, providerName: st.providerName, lastAlertAt: st.lastAlertAt, mutedUntil: st.mutedUntil}
}

func (st *smallModelTunnelAlertState) clear() {
	*st = smallModelTunnelAlertState{machine: st.machine, machineLabel: st.machineLabel, lastAlertAt: st.lastAlertAt, mutedUntil: st.mutedUntil}
}

func (st *smallModelAlertState) endIncident() {
	st.incidentFirstFailAt = time.Time{}
	st.incidentFailCount = 0
	st.lastFailureAt = time.Time{}
	st.lastSafeError = ""
	st.lastRawError = ""
}

type smallModelUsageInfo struct {
	labels   []string
	hasRules bool
	hasLark  bool
	hasKB    bool
}

func (u smallModelUsageInfo) text(maxBytes int) string {
	if len(u.labels) == 0 {
		return "小模型调用"
	}
	full := strings.Join(u.labels, "、")
	if maxBytes <= 0 || len(full) <= maxBytes {
		return full
	}
	var kept []string
	for i, lbl := range u.labels {
		candidate := strings.Join(append(kept, lbl), "、")
		if len(u.labels)-i-1 > 0 {
			candidate = fmt.Sprintf("%s等 %d 项", candidate, len(u.labels))
		}
		if i > 0 && len(candidate) > maxBytes {
			break
		}
		kept = append(kept, lbl)
		if len(kept) >= 3 {
			break
		}
	}
	if len(kept) < len(u.labels) {
		suffix := fmt.Sprintf("等 %d 项", len(u.labels))
		prefix := strings.Join(kept, "、")
		if len(prefix)+len(suffix) <= maxBytes {
			return prefix + suffix
		}
		budget := maxBytes - len(suffix) - len(" …")
		if budget <= 0 {
			return suffix
		}
		clipped := clip(prefix, budget)
		if strings.Count(clipped, "「") > strings.Count(clipped, "」") {
			clipped += "」"
		}
		return clipped + suffix
	}
	clipped := clip(strings.Join(kept, "、"), maxBytes)
	if strings.Count(clipped, "「") > strings.Count(clipped, "」") {
		clipped += "」"
	}
	return clipped
}

func (u smallModelUsageInfo) shortAdvice() string {
	switch {
	case u.hasRules && u.hasKB:
		return "到「接入 → 小模型」、回复规则或知识库设置换模型"
	case u.hasLark:
		return "到「接入 → 小模型」或飞书回复规则换模型"
	case u.hasRules:
		return "到「接入 → 小模型」或对应回复规则换模型"
	case u.hasKB:
		return "到「接入 → 小模型」或知识库设置换模型"
	default:
		return "到「接入 → 小模型」检查或换模型"
	}
}

func (u smallModelUsageInfo) advice() string {
	switch {
	case u.hasRules && u.hasKB:
		return "到「自动化 → 接入 → 小模型」、对应消息回复规则或「自动化 → 知识库 → 设置」切换模型"
	case u.hasLark:
		return "到「自动化 → 接入 → 小模型」或「接入 → 飞书 → 消息回复规则」切换模型"
	case u.hasRules:
		return "到「自动化 → 接入 → 小模型」或对应消息回复规则切换模型"
	case u.hasKB:
		return "到「自动化 → 接入 → 小模型」或「自动化 → 知识库 → 设置」切换模型"
	default:
		return "到「自动化 → 接入 → 小模型」检查配置或切换模型"
	}
}

func watchRuleUsageLabel(rule ExtWatchRule) string {
	prefix := "消息规则"
	switch rule.Filter.Channel {
	case larkxID, larkBotID:
		prefix = "飞书规则"
	case wechatBuiltin:
		prefix = "微信规则"
	}
	name := strings.TrimSpace(rule.Name)
	if name == "" {
		return prefix
	}
	return fmt.Sprintf("%s「%s」", prefix, clip(oneLine(name), 36))
}

func smallModelResolvedRuleModel(cfg WatchSemanticConfig, prov *SmallModelProvider) string {
	model := strings.TrimSpace(cfg.Model)
	if model != "" || prov == nil {
		return model
	}
	if prov.DefaultModel != "" && (len(prov.Models) == 0 || slices.Contains(prov.Models, prov.DefaultModel)) {
		return prov.DefaultModel
	}
	if len(prov.Models) > 0 {
		return prov.Models[0]
	}
	return ""
}

func (sp *Super) smallModelUsers() (rules []ExtWatchRule, kb *kbEngine) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	for _, w := range sp.watches {
		if w != nil && w.Enabled && w.Action == watchActionSemantic {
			rules = append(rules, *w)
		}
	}
	return rules, sp.kb
}

func (sp *Super) smallModelUsageInfo(providerID, model, fallbackCaller string) smallModelUsageInfo {
	var info smallModelUsageInfo
	var prov *SmallModelProvider
	if sp.s != nil && sp.extHost() != nil && sp.extHost().smallModel != nil {
		if p, _, ok := sp.extHost().smallModel.providerWithSecret(providerID); ok {
			prov = &p
		}
	}

	rules, kb := sp.smallModelUsers()
	var ruleLabels []string
	for _, w := range rules {
		cfg := parseWatchSemanticConfig(w.Semantic)
		if cfg.isDirectFilter() || cfg.ProviderID != providerID {
			continue
		}
		if smallModelResolvedRuleModel(cfg, prov) != model {
			continue
		}
		info.hasRules = true
		if w.Filter.Channel == larkxID || w.Filter.Channel == larkBotID {
			info.hasLark = true
		}
		ruleLabels = append(ruleLabels, watchRuleUsageLabel(w))
	}
	sort.Strings(ruleLabels)
	for _, lbl := range ruleLabels {
		if !slices.Contains(info.labels, lbl) {
			info.labels = append(info.labels, lbl)
		}
	}

	if kb != nil {
		kbCfg := kb.currentSettings()
		if kbCfg.Enabled && kbCfg.ProviderID == providerID && strings.TrimSpace(kbCfg.Model) == model {
			info.hasKB = true
			info.labels = append(info.labels, "知识库整理")
		}
	}

	if len(info.labels) == 0 && fallbackCaller != "" {
		info.labels = append(info.labels, fallbackCaller)
		if strings.HasPrefix(fallbackCaller, "飞书规则") {
			info.hasRules = true
			info.hasLark = true
		} else if strings.HasPrefix(fallbackCaller, "微信规则") || strings.HasPrefix(fallbackCaller, "消息规则") {
			info.hasRules = true
		} else if fallbackCaller == "知识库整理" {
			info.hasKB = true
		}
	}
	return info
}

func formatSmallModelTimeRange(start, end time.Time) string {
	if start.IsZero() && end.IsZero() {
		return ""
	}
	if start.IsZero() {
		return end.Format("15:04")
	}
	if end.IsZero() || !end.After(start) {
		return start.Format("15:04")
	}
	s := start
	e := end.In(s.Location())
	if s.Year() == e.Year() && s.Month() == e.Month() && s.Day() == e.Day() {
		sHM, eHM := s.Format("15:04"), e.Format("15:04")
		if sHM == eHM {
			return sHM
		}
		return sHM + "–" + eHM
	}
	return s.Format("01-02 15:04") + "–" + e.Format("01-02 15:04")
}

func formatSmallModelFailureStats(tr smallModelAlertTransition) string {
	span := formatSmallModelTimeRange(tr.firstFailAt, tr.lastFailAt)
	if tr.byStreak {
		if tr.incidentFailCount > tr.consecutiveFailures {
			return fmt.Sprintf("连续失败 %d 次（累计 %d 次，%s）", tr.consecutiveFailures, tr.incidentFailCount, span)
		}
		return fmt.Sprintf("连续失败 %d 次（%s）", tr.consecutiveFailures, span)
	}
	pct := 0
	if tr.windowTotal > 0 {
		pct = int(math.Round(float64(tr.windowFails) * 100 / float64(tr.windowTotal)))
	}
	return fmt.Sprintf("近 10 分钟失败 %d/%d 次（%d%%，%s）", tr.windowFails, tr.windowTotal, pct, span)
}

func (sp *Super) emitSmallModelFailureAlert(tr smallModelAlertTransition, now time.Time) {
	usage := sp.smallModelUsageInfo(tr.key.providerID, tr.key.model, tr.caller)
	stats := formatSmallModelFailureStats(tr)
	advice := usage.advice()
	target := tr.providerName + " / " + tr.key.model
	summary := "小模型调用失败：" + target
	shortUsage := usage.text(smallModelAlertUsageMax)
	fullUsage := usage.text(0)
	shortErr := clip(tr.lastSafeError, smallModelAlertNoticeErrMax)
	if shortErr == "" {
		shortErr = "调用失败"
	}
	fullErr := shortErr

	barReason := fmt.Sprintf("%s；使用方：%s；最近报错：%s；建议：%s", stats, shortUsage, shortErr, advice)
	noticeText := fmt.Sprintf("小模型失败：%s\n影响：%s\n失败：%s\n报错：%s\n建议：%s",
		target, shortUsage, stats, shortErr, usage.shortAdvice())
	fullText := fmt.Sprintf("%s\n提供方：%s\n模型：%s\n正在使用：%s\n失败情况：%s\n最近报错：%s\n处理建议：%s",
		summary, tr.providerName, tr.key.model, fullUsage, stats, fullErr, advice)

	sp.smallModelAlerts.mu.Lock()
	if st := sp.smallModelAlerts.states[tr.key]; st != nil && st.alerting {
		st.lastAlertSummary = summary
		st.lastAlertReason = barReason
	}
	sp.smallModelAlerts.mu.Unlock()

	if sp.db != nil && !tr.quiet {
		if err := sp.recordActivityLog(ActivityLogInput{
			At:       now,
			Category: "alert",
			Kind:     smallModelAlertLogFail,
			Severity: "danger",
			Machine:  "hub",
			Summary:  fmt.Sprintf("%s（%s）", summary, stats),
			Surfaced: tr.surfaced("已升级提示主会话状态条并推送"),
			DedupKey: smallModelAlertTag(tr.key),
			RefID:    fmt.Sprintf("small-model-fail:%s:%s:%d", tr.key.providerID, tr.key.model, now.UnixNano()),
			Detail: map[string]string{
				"source": "小模型调用监测",
				"action": advice,
				"basis":  fmt.Sprintf("%s；使用方：%s", stats, fullUsage),
				"raw":    fullText,
			},
		}); err != nil {
			log.Printf("record small-model failure alert: %v", err)
		}
	}

	sp.resourceAlertBecameVisibleWithHash(noticeText, smallModelAlertTag(tr.key), smallModelSwitchHash, tr.quiet || tr.muted)
}

func (sp *Super) emitSmallModelRecoveryAlert(tr smallModelAlertTransition, now time.Time) {
	usage := sp.smallModelUsageInfo(tr.key.providerID, tr.key.model, tr.caller)
	target := tr.providerName + " / " + tr.key.model
	summary := "小模型已恢复：" + target
	shortUsage := usage.text(smallModelAlertUsageMax)
	fullUsage := usage.text(0)
	span := formatSmallModelTimeRange(tr.firstFailAt, tr.lastFailAt)

	stats := "已连续成功 1 次"
	if tr.incidentFailCount > 0 && span != "" {
		stats = fmt.Sprintf("已连续成功 1 次（此前共失败 %d 次，%s）", tr.incidentFailCount, span)
	}
	noticeText := fmt.Sprintf("%s\n影响：%s\n恢复：%s", summary, shortUsage, stats)
	fullText := fmt.Sprintf("%s\n提供方：%s\n模型：%s\n正在使用：%s\n恢复情况：%s",
		summary, tr.providerName, tr.key.model, fullUsage, stats)

	if sp.db != nil && !tr.quiet {
		if err := sp.recordActivityLog(ActivityLogInput{
			At:       now,
			Category: "alert",
			Kind:     smallModelAlertLogOK,
			Severity: "ok",
			Machine:  "hub",
			Summary:  fmt.Sprintf("%s（%s）", summary, stats),
			Surfaced: tr.surfaced("主会话状态条已自动收起并推送恢复"),
			RefID:    fmt.Sprintf("small-model-ok:%s:%s:%d", tr.key.providerID, tr.key.model, now.UnixNano()),
			Detail: map[string]string{
				"source": "小模型调用监测",
				"action": "已恢复正常调用",
				"basis":  fmt.Sprintf("%s；使用方：%s", stats, fullUsage),
				"raw":    fullText,
			},
		}); err != nil {
			log.Printf("record small-model recovery alert: %v", err)
		}
	}

	sp.smallModelAlertRecovered(noticeText, smallModelRecoveredTag(tr.key), tr.quiet || tr.muted)
}

func (sp *Super) emitSmallModelTunnelAlert(tr smallModelAlertTransition, now time.Time) {
	usage := sp.smallModelUsageInfo(tr.key.providerID, tr.key.model, tr.caller)
	stats := formatSmallModelFailureStats(tr)
	machineLabel := orStr(strings.TrimSpace(tr.machineLabel), tr.machine)
	summary := "节点隧道异常（小模型调用受影响）：" + machineLabel
	advice := fmt.Sprintf("检查节点 %s 的网络连接与运行状态，无需更换模型", machineLabel)
	shortAdvice := "检查节点网络连接与运行状态，无需更换模型"
	target := tr.providerName + " / " + tr.key.model
	shortUsage := usage.text(smallModelAlertUsageMax)
	fullUsage := usage.text(0)
	shortErr := clip(tr.lastSafeError, smallModelAlertNoticeErrMax)
	if shortErr == "" {
		shortErr = "节点隧道断连"
	}
	fullErr := shortErr

	barReason := fmt.Sprintf("%s；使用方：%s；最近报错：%s；建议：%s", stats, shortUsage, shortErr, advice)
	noticeText := fmt.Sprintf("节点隧道异常：%s\n模型：%s\n影响：%s\n失败：%s\n报错：%s\n建议：%s",
		machineLabel, target, shortUsage, stats, shortErr, shortAdvice)
	fullText := fmt.Sprintf("%s\n节点：%s\n提供方：%s\n模型：%s\n正在使用：%s\n失败情况：%s\n最近报错：%s\n处理建议：%s",
		summary, machineLabel, tr.providerName, tr.key.model, fullUsage, stats, fullErr, advice)

	sp.smallModelAlerts.mu.Lock()
	if st := sp.smallModelAlerts.tunnelStates[tr.machine]; st != nil && st.alerting {
		st.lastAlertSummary = summary
		st.lastAlertReason = barReason
	}
	sp.smallModelAlerts.mu.Unlock()

	if sp.db != nil && !tr.quiet {
		if err := sp.recordActivityLog(ActivityLogInput{
			At:       now,
			Category: "alert",
			Kind:     smallModelTunnelAlertLogFail,
			Severity: "warn",
			Machine:  tr.machine,
			Summary:  fmt.Sprintf("%s（%s）", summary, stats),
			Surfaced: tr.surfaced("已升级提示主会话状态条并推送"),
			DedupKey: smallModelTunnelAlertTag(tr.machine),
			RefID:    fmt.Sprintf("small-model-tunnel:%s:%d", tr.machine, now.UnixNano()),
			Detail: map[string]string{
				"source":               "小模型节点隧道监测",
				"action":               advice,
				"basis":                fmt.Sprintf("%s；使用方：%s", stats, fullUsage),
				"raw":                  fullText,
				"machine_label":        machineLabel,
				"usage":                fullUsage,
				"safe_error":           shortErr,
				"time_span":            formatSmallModelTimeRange(tr.firstFailAt, tr.lastFailAt),
				"by_streak":            strconv.FormatBool(tr.byStreak),
				"consecutive_failures": strconv.Itoa(tr.consecutiveFailures),
				"incident_fail_count":  strconv.Itoa(tr.incidentFailCount),
				"window_fails":         strconv.Itoa(tr.windowFails),
				"window_total":         strconv.Itoa(tr.windowTotal),
			},
		}); err != nil {
			log.Printf("record small-model tunnel alert: %v", err)
		}
	}

	// Intentionally omit smallModelSwitchHash so neither push notifications nor
	// Lark cards show a misleading "switch model" button for tunnel glitches.
	sp.resourceAlertBecameVisible(noticeText, smallModelTunnelAlertTag(tr.machine), tr.quiet || tr.muted)
}

func (sp *Super) emitSmallModelTunnelRecoveryAlert(tr smallModelAlertTransition, now time.Time) {
	usage := sp.smallModelUsageInfo(tr.key.providerID, tr.key.model, tr.caller)
	machineLabel := orStr(strings.TrimSpace(tr.machineLabel), tr.machine)
	summary := "节点隧道已恢复：" + machineLabel
	shortUsage := usage.text(smallModelAlertUsageMax)
	fullUsage := usage.text(0)
	span := formatSmallModelTimeRange(tr.firstFailAt, tr.lastFailAt)

	stats := "已连续成功 1 次"
	if tr.incidentFailCount > 0 && span != "" {
		stats = fmt.Sprintf("已连续成功 1 次（此前共失败 %d 次，%s）", tr.incidentFailCount, span)
	}
	noticeText := fmt.Sprintf("%s\n影响：%s\n恢复：%s", summary, shortUsage, stats)
	fullText := fmt.Sprintf("%s\n节点：%s\n正在使用：%s\n恢复情况：%s", summary, machineLabel, fullUsage, stats)

	if sp.db != nil && !tr.quiet {
		if err := sp.recordActivityLog(ActivityLogInput{
			At:       now,
			Category: "alert",
			Kind:     smallModelTunnelAlertLogOK,
			Severity: "ok",
			Machine:  tr.machine,
			Summary:  fmt.Sprintf("%s（%s）", summary, stats),
			Surfaced: tr.surfaced("主会话状态条已自动收起并推送恢复"),
			RefID:    fmt.Sprintf("small-model-tunnel-ok:%s:%d", tr.machine, now.UnixNano()),
			Detail: map[string]string{
				"source":              "小模型节点隧道监测",
				"action":              "节点隧道已恢复正常调用",
				"basis":               fmt.Sprintf("%s；使用方：%s", stats, fullUsage),
				"raw":                 fullText,
				"machine_label":       machineLabel,
				"usage":               fullUsage,
				"time_span":           span,
				"incident_fail_count": strconv.Itoa(tr.incidentFailCount),
				"recovery_successes":  "1",
			},
		}); err != nil {
			log.Printf("record small-model tunnel recovery alert: %v", err)
		}
	}

	sp.smallModelAlertRecovered(noticeText, smallModelTunnelRecoveredTag(tr.machine), tr.quiet || tr.muted)
}

func (sp *Super) smallModelAlertRecovered(text, tag string, muted bool) {
	sp.mu.Lock()
	if !muted && (sp.st.Settings.NotifyWebhook != "" || sp.st.Settings.NotifyLark || sp.hasPushTargets()) {
		sp.notifyBuf = append(sp.notifyBuf, notice{tone: "", text: text, alertTag: tag})
	}
	sp.notifySubscribersLocked()
	sp.mu.Unlock()
}

func (sp *Super) smallModelAlertViews(now time.Time) []resourceAlertView {
	if sp == nil {
		return nil
	}
	sp.smallModelAlerts.mu.Lock()
	defer sp.smallModelAlerts.mu.Unlock()
	items := []resourceAlertView{}
	for key, st := range sp.smallModelAlerts.states {
		if st == nil || !st.alerting {
			continue
		}
		since := st.incidentFirstFailAt
		if since.IsZero() {
			since = st.lastAlertAt
		}
		summary := st.lastAlertSummary
		if summary == "" {
			summary = "小模型调用失败：" + smallModelProviderLabel(st.providerName) + " / " + key.model
		}
		item := resourceAlertView{
			ID:        smallModelAlertTag(key),
			MachineID: "hub",
			Machine:   "hub",
			Kind:      smallModelAlertKind,
			Severity:  "danger",
			Summary:   summary,
			Reason:    st.lastAlertReason,
			Since:     since,
		}
		if now.Before(st.mutedUntil) {
			item.MutedUntil = st.mutedUntil
		}
		items = append(items, item)
	}
	for machine, st := range sp.smallModelAlerts.tunnelStates {
		if st == nil || !st.alerting {
			continue
		}
		since := st.incidentFirstFailAt
		if since.IsZero() {
			since = st.lastAlertAt
		}
		label := orStr(strings.TrimSpace(st.machineLabel), machine)
		summary := st.lastAlertSummary
		if summary == "" {
			summary = "节点隧道异常（小模型调用受影响）：" + label
		}
		item := resourceAlertView{
			ID:        smallModelTunnelAlertTag(machine),
			MachineID: machine,
			Machine:   label,
			Kind:      smallModelTunnelAlertKind,
			Severity:  "warn",
			Summary:   summary,
			Reason:    st.lastAlertReason,
			Since:     since,
		}
		if now.Before(st.mutedUntil) {
			item.MutedUntil = st.mutedUntil
		}
		items = append(items, item)
	}
	return items
}

func (sp *Super) muteSmallModelTunnelAlert(machineID string, now time.Time) bool {
	if sp == nil {
		return false
	}
	sp.smallModelAlerts.mu.Lock()
	defer sp.smallModelAlerts.mu.Unlock()
	found := false
	for machine, st := range sp.smallModelAlerts.tunnelStates {
		if st != nil && st.alerting && (machineID == "" || machine == machineID) {
			st.mutedUntil = now.Add(resourceAlertMuteDuration)
			found = true
		}
	}
	return found
}

func (sp *Super) forgetSmallModelTunnelAlerts(machineID string) {
	if sp == nil || machineID == "" {
		return
	}
	sp.smallModelAlerts.mu.Lock()
	delete(sp.smallModelAlerts.tunnelStates, machineID)
	sp.smallModelAlerts.mu.Unlock()
}

func (sp *Super) muteSmallModelAlerts(now time.Time) bool {
	if sp == nil {
		return false
	}
	sp.smallModelAlerts.mu.Lock()
	defer sp.smallModelAlerts.mu.Unlock()
	found := false
	for _, st := range sp.smallModelAlerts.states {
		if st != nil && st.alerting {
			st.mutedUntil = now.Add(resourceAlertMuteDuration)
			found = true
		}
	}
	return found
}

func (sp *Super) forgetSmallModelProviderAlerts(providerID string) {
	if sp == nil || providerID == "" {
		return
	}
	sp.smallModelAlerts.mu.Lock()
	hadVisible := false
	for key, st := range sp.smallModelAlerts.states {
		if key.providerID == providerID {
			hadVisible = hadVisible || st.alerting
			st.clear()
		}
	}
	sp.smallModelAlerts.mu.Unlock()
	if hadVisible {
		sp.resourceAlertChanged()
	}
}

// dropUnusedSmallModelAlerts ends alerts about a model nothing uses any more:
// after the rule, the setting or the switch behind it changed, no call is left
// that could show it works again.
func (sp *Super) dropUnusedSmallModelAlerts() bool {
	if sp == nil || sp.s == nil || sp.extHost() == nil || sp.extHost().smallModel == nil {
		return false
	}
	sp.smallModelAlerts.mu.Lock()
	models, tunnels := map[smallModelAlertKey]string{}, map[string]string{} // → who called last
	for key, st := range sp.smallModelAlerts.states {
		if st.alerting {
			models[key] = st.lastCaller
		}
	}
	for machine, st := range sp.smallModelAlerts.tunnelStates {
		if st.alerting {
			tunnels[machine] = st.lastCaller
		}
	}
	sp.smallModelAlerts.mu.Unlock()
	maps.DeleteFunc(models, sp.smallModelInUse)
	maps.DeleteFunc(tunnels, sp.smallModelMachineInUse)
	sp.smallModelAlerts.mu.Lock()
	defer sp.smallModelAlerts.mu.Unlock()
	for key := range models {
		sp.smallModelAlerts.states[key].clear()
	}
	for machine := range tunnels {
		if st := sp.smallModelAlerts.tunnelStates[machine]; st != nil {
			st.clear()
		}
	}
	return len(models)+len(tunnels) > 0
}

// smallModelInUse reports whether anything still calls the model. Previews fall
// back to the first provider, so they count only when they are what failed.
func (sp *Super) smallModelInUse(key smallModelAlertKey, caller string) bool {
	if !sp.extHost().featureOn(featureSmallModel) {
		return false
	}
	if len(sp.smallModelUsageInfo(key.providerID, key.model, "").labels) > 0 {
		return true
	}
	if m := sp.s.daySummaryModel(); m.missing == "" && m.provider.ID == key.providerID && m.model == key.model {
		return true
	}
	if caller != promptButtonsCaller {
		return false
	}
	p, _, model, ready := sp.s.resolveSmallModelPreviewTarget(sp.s.promptButtonsPreviewPrefs())
	return ready && p.ID == key.providerID && model == key.model
}

// smallModelMachineInUse reports whether small-model calls still go through the machine.
func (sp *Super) smallModelMachineInUse(machine, caller string) bool {
	if !sp.extHost().featureOn(featureSmallModel) {
		return false
	}
	sm := sp.extHost().smallModel
	rules, kb := sp.smallModelUsers()
	for _, w := range rules {
		if parseWatchSemanticConfig(w.Semantic).isDirectFilter() {
			continue
		}
		channels := []string{w.Filter.Channel}
		if w.Filter.Channel == "" { // takes messages from everywhere
			channels = []string{larkxID, larkBotID}
		}
		if slices.ContainsFunc(channels, func(c string) bool { return sm.sourceMachine(c) == machine }) {
			return true
		}
	}
	if kb != nil {
		if cfg := kb.currentSettings(); cfg.Enabled && cfg.Machine == machine {
			return true
		}
	}
	return sm.defaultMachine() == machine && (caller == promptButtonsCaller || sp.s.daySummaryModel().missing == "")
}

func (sp *Super) smallModelAlertTagLive(tag string, now time.Time) (live bool, matched bool) {
	if key, ok := parseSmallModelAlertTag(tag); ok {
		sp.smallModelAlerts.mu.Lock()
		st := sp.smallModelAlerts.states[key]
		live = st != nil && st.alerting && !now.Before(st.mutedUntil)
		sp.smallModelAlerts.mu.Unlock()
		return live, true
	}
	if key, ok := parseSmallModelRecoveredTag(tag); ok {
		sp.smallModelAlerts.mu.Lock()
		st := sp.smallModelAlerts.states[key]
		live = st == nil || !st.alerting
		sp.smallModelAlerts.mu.Unlock()
		return live, true
	}
	if machine, ok := parseSmallModelTunnelAlertTag(tag); ok {
		sp.smallModelAlerts.mu.Lock()
		st := sp.smallModelAlerts.tunnelStates[machine]
		live = st != nil && st.alerting && !now.Before(st.mutedUntil)
		sp.smallModelAlerts.mu.Unlock()
		return live, true
	}
	if machine, ok := parseSmallModelTunnelRecoveredTag(tag); ok {
		sp.smallModelAlerts.mu.Lock()
		st := sp.smallModelAlerts.tunnelStates[machine]
		live = st == nil || !st.alerting
		sp.smallModelAlerts.mu.Unlock()
		return live, true
	}
	return false, false
}

func (sm *smallModelHost) observeCallOutcome(out smallModelOutcome) {
	if sm == nil || sm.h == nil || sm.h.sp == nil {
		return
	}
	sm.h.sp.observeSmallModelOutcome(out)
}
