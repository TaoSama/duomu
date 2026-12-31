package duomu

import (
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type routerErrorClass int

const (
	routerErrServerTransient routerErrorClass = iota // upstream 5xx (except 505) / 429 burst / overload / network / timeout
	routerErrQuickTransient                          // local executor state glitch / canceled / aborted / empty conv id
	routerErrRegion                                  // region-restricted 400 / proxy region mismatch: 0 retries with proxy hint
	routerErrPermanent                               // deterministic auth / 413 / 505 / model / bad-request / not-installed
)

func (c routerErrorClass) logLabel() string {
	switch c {
	case routerErrQuickTransient:
		return "transient-cancel"
	case routerErrRegion:
		return "region-restricted"
	case routerErrPermanent:
		return "permanent"
	default:
		return "transient-api"
	}
}

type httpPhraseEntry struct {
	code int
	re   *regexp.Regexp
}

func httpPhraseRule(code int, phrase string) httpPhraseEntry {
	return httpPhraseEntry{
		code: code,
		re:   regexp.MustCompile(fmt.Sprintf(`(?i)(?:\b%d\s+(?:%s)\b|\b(?:%s)\s*\(%d\))`, code, phrase, phrase, code)),
	}
}

var (
	// Tier 1a: explicitly labeled HTTP statuses always take highest priority
	// over generic CLI error prefixes, status phrases, or prose.
	routerLabeledHTTPStatusRe = regexp.MustCompile(`(?i)(?:` +
		`\bunexpected status\s+([45]\d{2})\b|` +
		`\bhttp(?:/\d(?:\.\d)?)?(?:\s+error)?[\s:]+(?:([45]\d{2})\b|\(([45]\d{2})\))|` +
		`\bstatus(?:\s+code)?[\s:=]+(?:([45]\d{2})\b|\(([45]\d{2})\))|` +
		`^[■⚠⎿●⏺∷\s]*(401|403|429)(?:$|\s*[:：·—])` +
		`)`)

	// A relay may answer 502 and quote its upstream: "502 Bad Gateway: status
	// code: 429, message: …".
	routerRelayed429Re = regexp.MustCompile(`(?i)\bstatus code: 429, message:`)

	// Tier 1b: generic CLI error prefixes followed directly by a bare or
	// parenthesized status code (e.g. "API Error: 413", "API Error:(413)",
	// "Error: 403", "API Error: 505 HTTP Version Not Supported").
	routerPrefixHTTPStatusRe = regexp.MustCompile(`(?i)(?:\b(?:api error|send message error)|^[■⚠⎿●⏺∷✗✘\s]*error)\s*[:：]\s*(?:([45]\d{2})\b|\(([45]\d{2})\))`)

	// Tier 2a: explicitly scoped parenthesized request/error statuses
	// (e.g. "Request rejected (413)").
	routerParenHTTPStatusRe = regexp.MustCompile(`(?i)\b(?:request\s+(?:failed|rejected)|api\s+error|http(?:\s+error)?|status(?:\s+code)?)\s*[:：]?\s*\(([45]\d{2})\)`)

	// Tier 2b: standard RFC 9110 (plus 429/431/451/529) HTTP status phrases
	// paired with their matching code in either "<code> <phrase>" or
	// "<phrase> (<code>)" order.
	routerHTTPStatusPhrases = []httpPhraseEntry{
		httpPhraseRule(400, `bad request`),
		httpPhraseRule(401, `unauthorized`),
		httpPhraseRule(402, `payment required`),
		httpPhraseRule(403, `forbidden`),
		httpPhraseRule(404, `not found`),
		httpPhraseRule(405, `method not allowed`),
		httpPhraseRule(406, `not acceptable`),
		httpPhraseRule(407, `proxy authentication required`),
		httpPhraseRule(408, `request timeout`),
		httpPhraseRule(409, `conflict`),
		httpPhraseRule(410, `gone`),
		httpPhraseRule(411, `length required`),
		httpPhraseRule(412, `precondition failed`),
		httpPhraseRule(413, `(?:payload|request entity|content) too large`),
		httpPhraseRule(414, `(?:uri|request-uri) too long`),
		httpPhraseRule(415, `unsupported media type`),
		httpPhraseRule(416, `(?:range|requested range) not satisfiable`),
		httpPhraseRule(417, `expectation failed`),
		httpPhraseRule(421, `misdirected request`),
		httpPhraseRule(422, `unprocessable(?: entity| content)?`),
		httpPhraseRule(426, `upgrade required`),
		httpPhraseRule(428, `precondition required`),
		httpPhraseRule(429, `too many requests`),
		httpPhraseRule(431, `request header fields too large`),
		httpPhraseRule(451, `unavailable for legal reasons`),
		httpPhraseRule(500, `internal server error`),
		httpPhraseRule(501, `not implemented`),
		httpPhraseRule(502, `bad gateway`),
		httpPhraseRule(503, `service unavailable`),
		httpPhraseRule(504, `gateway timeout`),
		httpPhraseRule(505, `http version not supported`),
		httpPhraseRule(529, `overloaded`),
	}

	routerRegionErrRe = regexp.MustCompile(`(?i)(?:user\s+location\s+is\s+not\s+supported(?:\s+for\s+the\s+api\s+use)?|location\s+is\s+not\s+supported|region\s+is\s+not\s+supported|unsupported\s+region|not\s+available\s+in\s+your\s+(?:country|region)|country,\s*region,\s*or\s*territory\s+not\s+supported|location_not_supported|region_restricted|当前网络出口落在了该引擎不支持的地区|当前地区不支持|所在地区不支持)`)

	routerAuthErrRe = regexp.MustCompile(`(?i)(` +
		`invalid api key|no api key|missing api key|api key is invalid|credentials or api key are invalid|` +
		`(?:please\s+)?(?:run|type|use)\s+/login\b|log ?in again\b|login\s+(?:reached\s+its\s+time\s+limit|timed?\s*out|expired|failed|required)\b|` +
		`not logged in|not signed in|not authenticated|authentication(?:_error| (?:required|failed|timed?\s*out))|` +
		accountVerificationPat + `|` +
		`\bunauthori[sz]ed\b|\bunauthenticated\b|\bforbidden\b|\bpermission[_\s]+denied\b|` +
		`token(?:\s+has)?\s+expired|auth_unavailable|\breauth\b|` +
		`credit\s+balance|out\s+of\s+credits?|insufficient\s+(?:balance|credits?)|` +
		`登录(?:超时|已?过期|已?失效|态已?(?:失效|过期)|状态已?(?:失效|过期))|未登录|请重新登录|凭[据证]失效|鉴权失败|认证失败` +
		`)`)

	routerPermanentErrRe = regexp.MustCompile(`(?i)(` +
		`invalid api key|no api key|missing api key|api key is invalid|credentials or api key are invalid|` +
		`(?:please\s+)?(?:run|type|use)\s+/login\b|log ?in again\b|login\s+(?:reached\s+its\s+time\s+limit|timed?\s*out|expired|failed|required)\b|` +
		`not logged in|not signed in|not authenticated|authentication(?:_error| (?:required|failed|timed?\s*out))|` +
		accountVerificationPat + `|` +
		`\bunauthori[sz]ed\b|\bunauthenticated\b|\bforbidden\b|\bpermission[_\s]+denied\b|` +
		`token(?:\s+has)?\s+expired|auth_unavailable|\breauth\b|` +
		`credit\s+balance|out\s+of\s+credits?|insufficient\s+(?:balance|credits?)|` +
		`invalid model|unsupported model|unknown model|model not found|no models?\s+(?:available|configured)|` +
		`invalid_request_error|failed_precondition|` +
		`context\s+length\s+exceeded|maximum\s+context\s+length|prompt\s+is\s+too\s+long|input\s+is\s+too\s+long|too\s+many\s+tokens|request\s+too\s+large|` +
		`executable\s+file\s+not\s+found|command\s+not\s+found|failed\s+to\s+initialize\s+session\s+services|` +
		`登录(?:超时|已?过期|已?失效|态已?(?:失效|过期)|状态已?(?:失效|过期))|未登录|请重新登录|凭[据证]失效|鉴权失败|认证失败|账号被禁用|账号异常|触发风控|内容审核|模型不可用|不支持的模型|上下文超限|不允许切换账号` +
		`)`)

	routerServerBackoffErrRe = regexp.MustCompile(`(?i)(` +
		`rate.?limit(?:ed|_error|\s+exceeded|\s+reached)?\b|too\s+many\s+requests|retry-after|resource.?exhausted|` +
		`usage\s+limit|limit\s+reached|quota\s+exceeded|` + quotaReachedPat + `|exceeded\s+your(?:\s+current)?\s+quota|daily\s+limit|` +
		`(?:hit|reached)\s+your(?:\s+\w+)?\s+limit|try\s+again\s+(?:at|in)\s+|` +
		`overloaded(?:_error)?\b|service[\s_-]+unavailable|\btemporarily\s+unavailable\b|bad[\s_-]+gateway|gateway[\s_-]+timeout|internal\s+server\s+error|` +
		`connection\s+(?:dropped|reset|refused|closed|error)(?:\s+by\s+peer)?|\beconnreset\b|\beconnrefused\b|\betimedout\b|socket\s+hang\s+up|fetch\s+failed|` +
		`dial\s+tcp|no\s+such\s+host|network\s+is\s+unreachable|broken\s+pipe|unexpected\s+eof|tls\s+handshake\s+timeout|deadline[_\s]+exceeded|request\s+timed?\s*out|\btimed?\s*out\b|` +
		`upstream\s+stream\s+error|stream\s+(?:error|disconnected)|server\s+error\s+mid-response|api\s+error:\s*server\s+error\b|` +
		`请求频率过高|触发限流|频率限制|网络连接|连接超时` +
		`)`)

	routerQuickTransientErrRe = regexp.MustCompile(`(?i)(` +
		`cortex_step_status_cancell?ed|step_status_cancell?ed|` +
		`expected\s+pending(?:\s+\w+){0,3}\s+step|` +
		`agent\s+executor\s+error|executor\s+error|` +
		`invalid\s+step\s+state|unexpected\s+step\s+status|step\s+already\s+completed|step\s+not\s+pending|` +
		`(?:context|operation|request|turn|step|stream|execution|task)\s+cancell?ed|` +
		`(?:code|status)\s*[:=]\s*cancell?ed|\bstatus\s+[a-z0-9_]*cancell?ed\b|\bcancell?ed\b|` +
		`(?:request|operation|stream|turn|execution)\s+aborted|\berr_aborted\b|\babort\s*error\b|` +
		`(?:turn|execution|step)\s+interrupted|` +
		`failed\s+to\s+start\s+a\s+conversation|backend\s+returned\s+an\s+empty\s+conversation\s+id|` +
		`操作被取消|请求已取消|执行被中断|已取消` +
		`)`)

	routerLockedAccount429Re = regexp.MustCompile(`(?i)(?:该会话绑定的账号|绑定账号|绑定的账号|bound\s+account|locked\s+account)`)
	routerModelErrRe         = regexp.MustCompile(`(?i)(invalid model|unsupported model|unknown model|model not found|no models?\s+(?:available|configured)|模型不可用|不支持的模型)`)
	routerContextErrRe       = regexp.MustCompile(`(?i)(context\s+length\s+exceeded|maximum\s+context\s+length|prompt\s+is\s+too\s+long|input\s+is\s+too\s+long|too\s+many\s+tokens|request\s+too\s+large|上下文超限)`)
	routerNotInstalledErrRe  = regexp.MustCompile(`(?i)(executable\s+file\s+not\s+found|command\s+not\s+found)`)
	routerRateErrRe          = regexp.MustCompile(`(?i)(rate.?limit|too\s+many\s+requests|retry-after|resource.?exhausted|usage\s+limit|limit\s+reached|quota\s+exceeded|` + quotaReachedPat + `|exceeded\s+your(?:\s+current)?\s+quota|daily\s+limit|(?:hit|reached)\s+your(?:\s+\w+)?\s+limit|try\s+again\s+(?:at|in)\s+|请求频率过高|触发限流|频率限制)`)
	routerNetworkErrRe       = regexp.MustCompile(`(?i)(connection\s+(?:dropped|reset|refused|closed|error)|econnreset|econnrefused|etimedout|socket\s+hang\s+up|fetch\s+failed|dial\s+tcp|no\s+such\s+host|network\s+is\s+unreachable|broken\s+pipe|unexpected\s+eof|tls\s+handshake\s+timeout|deadline[_\s]+exceeded|timed?\s*out|网络连接|连接超时)`)
)

func isRegionRestrictedError(msg string) bool {
	return routerRegionErrRe.MatchString(strings.TrimSpace(msg))
}

func isLockedAccount429(msg string) bool {
	code, ok := extractExplicitHTTPStatus(msg)
	return ok && code == 429 && routerLockedAccount429Re.MatchString(msg)
}

func matchHTTPStatus(re *regexp.Regexp, s string) (int, bool) {
	m := re.FindStringSubmatch(s)
	for i := 1; i < len(m); i++ {
		if m[i] != "" {
			code, err := strconv.Atoi(m[i])
			return code, err == nil
		}
	}
	return 0, false
}

func extractExplicitHTTPStatus(s string) (int, bool) {
	if code, ok := matchHTTPStatus(routerLabeledHTTPStatusRe, s); ok {
		if code >= 500 && routerRelayed429Re.MatchString(s) {
			return http.StatusTooManyRequests, true
		}
		return code, true
	}
	if code, ok := matchHTTPStatus(routerPrefixHTTPStatusRe, s); ok {
		return code, true
	}
	if code, ok := matchHTTPStatus(routerParenHTTPStatusRe, s); ok {
		return code, true
	}
	bestIdx, bestCode := -1, 0
	for _, entry := range routerHTTPStatusPhrases {
		if loc := entry.re.FindStringIndex(s); loc != nil && (bestIdx < 0 || loc[0] < bestIdx) {
			bestIdx, bestCode = loc[0], entry.code
		}
	}
	if bestIdx >= 0 {
		return bestCode, true
	}
	return 0, false
}

// classifyRouterFailure derives both the 4-tier retry class and the Router
// stop kind from a single precedence chain: explicit HTTP status codes always
// take priority over prose words or incidental numbers in the error body,
// falling back to text patterns only when no trustworthy status is present.
func classifyRouterFailure(msg string) (routerErrorClass, agentStop) {
	s := strings.TrimSpace(msg)
	if s == "" {
		return routerErrServerTransient, stopBlip
	}
	if code, ok := extractExplicitHTTPStatus(s); ok {
		switch {
		case code == 413:
			return routerErrPermanent, stopPayload
		case code == 400:
			if isRegionRestrictedError(s) {
				return routerErrRegion, stopBlip
			}
			if agentPayloadRe.MatchString(s) {
				return routerErrPermanent, stopPayload
			}
			return routerErrPermanent, stopBlip
		case code == 401 || code == 403 || code == 407:
			return routerErrPermanent, stopHandOff
		case code == 429:
			return routerErrServerTransient, stopQuota
		case code == 505:
			return routerErrPermanent, stopBlip
		case code == 408 || (code >= 500 && code <= 599):
			return routerErrServerTransient, stopBlip
		case code >= 400 && code <= 499:
			return routerErrPermanent, stopBlip
		}
	}
	if agentPayloadRe.MatchString(s) {
		return routerErrPermanent, stopPayload
	}
	if isRegionRestrictedError(s) {
		return routerErrRegion, stopBlip
	}
	if routerPermanentErrRe.MatchString(s) {
		if routerAuthErrRe.MatchString(s) {
			return routerErrPermanent, stopHandOff
		}
		return routerErrPermanent, stopBlip
	}
	if routerServerBackoffErrRe.MatchString(s) {
		if routerRateErrRe.MatchString(s) {
			return routerErrServerTransient, stopQuota
		}
		return routerErrServerTransient, stopBlip
	}
	if routerQuickTransientErrRe.MatchString(s) {
		return routerErrQuickTransient, stopBlip
	}
	return routerErrServerTransient, stopBlip
}

func classifyRouterTurnError(msg string) routerErrorClass {
	class, _ := classifyRouterFailure(msg)
	return class
}

// routerTurnFailClass returns the compact persisted classification tag stored
// on routerTurn so turn.problem() stays consistent with the unclipped diagnosis
// while never revealing private turn details beyond 413 payload notices.
func routerTurnFailClass(class routerErrorClass, kind agentStop, private bool) string {
	if kind == stopPayload {
		return "payload"
	}
	if private {
		return "redacted"
	}
	switch class {
	case routerErrRegion:
		return "region"
	case routerErrPermanent:
		return "permanent"
	default:
		return "transient"
	}
}

func routerRetrySchedule(class routerErrorClass) []time.Duration {
	switch class {
	case routerErrQuickTransient:
		return routerQuickRetryWait
	case routerErrRegion, routerErrPermanent:
		return nil
	default:
		return routerRetryWait
	}
}

func formatRouterErrorNotice(rawMsg, displayMsg string, kind agentStop, class routerErrorClass, retries int, private bool) string {
	if kind == stopPayload {
		return "Duomu " + routerPayloadStopNotice
	}
	if private {
		return "Duomu 出错了：" + displayMsg + "。可以在终端里让它继续，或点「换 Agent 重试」。"
	}
	if class == routerErrRegion {
		if retries > 0 {
			return fmt.Sprintf("Duomu 当前网络出口落在了该引擎不支持的地区（常见为代理节点波动），自动重试 %d 次后仍未恢复；可切换代理后在终端重试，或点「换 Agent 重试」。", retries)
		}
		return "Duomu 当前网络出口落在了该引擎不支持的地区（常见为代理节点波动）；可切换代理后在终端重试，或点「换 Agent 重试」。"
	}
	if class == routerErrPermanent {
		switch {
		case routerNotInstalledErrRe.MatchString(rawMsg):
			return "Duomu 当前配置的引擎未安装或不可用，请检查环境或点「换 Agent 重试」。"
		case routerModelErrRe.MatchString(rawMsg):
			return "Duomu 当前配置的模型不可用，请检查设置或点「换 Agent 重试」。"
		case routerContextErrRe.MatchString(rawMsg):
			return "Duomu 当前会话上下文超出模型限制，可以重启会话或点「换 Agent 重试」。"
		case kind == stopHandOff:
			return "Duomu 当前引擎登录态或鉴权失效（" + displayMsg + "），请重新登录后重试，或点「换 Agent 重试」。"
		default:
			return "Duomu 当前请求被模型服务拒绝（" + displayMsg + "），请稍后再试，或点「换 Agent 重试」。"
		}
	}
	if retries <= 0 {
		retries = 1
	}
	if class == routerErrQuickTransient {
		return fmt.Sprintf("Duomu 连续遇到执行中断，自动重试 %d 次后仍未恢复；可以在终端里让它继续，或点「换 Agent 重试」。", retries)
	}
	switch {
	case kind == stopQuota || routerRateErrRe.MatchString(rawMsg):
		return fmt.Sprintf("Duomu 触发了模型频率限制，自动重试 %d 次后仍未恢复；可以稍后再试，或点「换 Agent 重试」。", retries)
	case routerNetworkErrRe.MatchString(rawMsg):
		return fmt.Sprintf("Duomu 连接模型服务超时或网络异常，自动重试 %d 次后仍未恢复；请检查网络或代理后再试，或点「换 Agent 重试」。", retries)
	default:
		return fmt.Sprintf("Duomu 遇到模型服务异常（%s），自动重试 %d 次后仍未恢复；可以在终端里让它继续，或点「换 Agent 重试」。", displayMsg, retries)
	}
}
