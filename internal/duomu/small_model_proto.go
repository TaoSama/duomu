package duomu

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

func parseSmallModelRetryAfter(raw string, now time.Time) (time.Duration, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	if secs, err := strconv.ParseInt(s, 10, 64); err == nil {
		if secs <= 0 {
			return 0, false
		}
		maxSecs := int64(smallModelRetryAfterMax / time.Second)
		if secs >= maxSecs {
			return smallModelRetryAfterMax, true
		}
		return time.Duration(secs) * time.Second, true
	} else if errors.Is(err, strconv.ErrRange) && !strings.HasPrefix(s, "-") {
		return smallModelRetryAfterMax, true
	}
	if at, err := http.ParseTime(s); err == nil {
		if d := at.Sub(now); d > 0 {
			if d > smallModelRetryAfterMax {
				return smallModelRetryAfterMax, true
			}
			return d, true
		}
	}
	return 0, false
}

// smallModelErrorTexts is what an error body says: its message, then what a
// gateway quotes from its upstream in error.raw, itself text or another body.
func smallModelErrorTexts(body []byte) (message, quoted string) {
	var details struct {
		Error struct {
			Message string          `json:"message"`
			Raw     json.RawMessage `json:"raw"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &details) != nil || details.Error.Message == "" && len(details.Error.Raw) == 0 {
		return string(body), ""
	}
	quoted = string(details.Error.Raw)
	var text string
	if json.Unmarshal(details.Error.Raw, &text) == nil {
		quoted = text
	}
	return details.Error.Message, quoted
}

// smallModelErrorWait is how long an error response asks to wait: by its
// Retry-After header or else by its text, 0 when neither says.
func smallModelErrorWait(header string, body []byte, now time.Time) time.Duration {
	if d, ok := parseSmallModelRetryAfter(header, now); ok {
		return d
	}
	message, quoted := smallModelErrorTexts(body)
	reset, _ := extractQuotaResetHint(message, now)
	if !reset.After(now) && quoted != "" {
		return smallModelErrorWait("", []byte(quoted), now)
	}
	return max(reset.Sub(now), 0)
}

// smallModelErrorSnippet is the start of an error body, and of the upstream
// error it quotes when only that one names the quota.
func smallModelErrorSnippet(body []byte, apiKey, proxyURL string) string {
	short := func(s string) string {
		return strings.TrimSpace(clip(scrubSmallModelSecrets(s, apiKey, proxyURL), 240))
	}
	snippet := short(string(body))
	if _, quoted := smallModelErrorTexts(body); !smallModelIsQuotaMessage(snippet) && smallModelIsQuotaMessage(quoted) {
		snippet += " · " + short(quoted)
	}
	return snippet
}

func validSmallModelProtocol(proto string) bool {
	switch proto {
	case smallModelProtoOpenAIChat, smallModelProtoOpenAIResponses, smallModelProtoAnthropicMessages:
		return true
	default:
		return false
	}
}

func normalizeSmallModelBaseURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("base_url is required")
	}
	if strings.IndexFunc(s, unicode.IsControl) >= 0 {
		return "", errors.New("base_url contains invalid control characters")
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("base_url must be a valid http:// or https:// URL")
	}
	if u.User != nil {
		return "", errors.New("base_url must not embed credentials")
	}
	u.Fragment = ""
	u.RawQuery = ""
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String(), nil
}

func smallModelEndpointURL(baseURL, proto string) (string, error) {
	base, err := normalizeSmallModelBaseURL(baseURL)
	if err != nil {
		return "", err
	}
	base = withDefaultSmallModelAPIPrefix(base)
	switch proto {
	case smallModelProtoOpenAIChat:
		if strings.HasSuffix(base, "/chat/completions") {
			return base, nil
		}
		return base + "/chat/completions", nil
	case smallModelProtoOpenAIResponses:
		if strings.HasSuffix(base, "/responses") {
			return base, nil
		}
		return base + "/responses", nil
	case smallModelProtoAnthropicMessages:
		if strings.HasSuffix(base, "/messages") {
			return base, nil
		}
		return base + "/messages", nil
	default:
		return "", fmt.Errorf("unsupported small-model protocol %q", proto)
	}
}

func smallModelModelsURL(baseURL string) (string, error) {
	base, err := normalizeSmallModelBaseURL(baseURL)
	if err != nil {
		return "", err
	}
	for _, suffix := range []string{"/chat/completions", "/responses", "/messages"} {
		if trimmed, ok := strings.CutSuffix(base, suffix); ok {
			base = strings.TrimRight(trimmed, "/")
			break
		}
	}
	if strings.HasSuffix(base, "/models") {
		return base, nil
	}
	return withDefaultSmallModelAPIPrefix(base) + "/models", nil
}

// withDefaultSmallModelAPIPrefix maps a bare host to its /v1 API root. Calls and the
// model list must share it, or a provider whose models list fine 404s on every call.
func withDefaultSmallModelAPIPrefix(base string) string {
	if u, err := url.Parse(base); err == nil && u.Path == "" {
		return base + "/v1"
	}
	return base
}

func scrubSecret(text, secret string) string {
	if secret == "" || text == "" {
		return text
	}
	return strings.ReplaceAll(text, secret, "[REDACTED]")
}

func normalizeSmallModelProxyURL(raw string) (string, error) {
	norm, err := normalizeExtProxy(raw)
	if err != nil || norm == "" || norm == extProxyDirect {
		return norm, err
	}
	u, err := url.Parse(norm)
	if err != nil || u.Hostname() == "" {
		return "", fmt.Errorf("网络代理写成 http://主机:端口（也支持 https、socks5），填 direct 直连，留空跟随这台电脑")
	}
	return norm, nil
}

func scrubSmallModelSecrets(text, apiKey, proxyURL string) string {
	text = scrubSecret(text, apiKey)
	if proxyURL != "" && proxyURL != extProxyDirect {
		if u, err := url.Parse(proxyURL); err == nil && u.User != nil {
			if pw, ok := u.User.Password(); ok && pw != "" {
				text = scrubSecret(text, pw)
			}
		}
	}
	return text
}

type smallModelImage struct {
	mime       string
	base64Data string
}

type smallModelCall struct {
	beforeSend                           func() error
	proto, baseURL, proxyURL, machine    string
	apiKey, model, sysPrompt, userPrompt string
	maxTokens                            int
	images                               []smallModelImage
	localImagePaths                      []string
	localImageBudget                     int
	upstreamTimeout                      time.Duration
	responseFormat                       json.RawMessage
	responseDetails                      *smallModelResponseDetails
}

// sendOnce keeps redirects and transport retries from repeating a request.
func sendOnce(client *http.Client, req *http.Request) *http.Client {
	once := *client
	once.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req.GetBody = nil
	return &once
}

func (sm *smallModelHost) callProtocol(ctx context.Context, call smallModelCall) (string, error) {
	proto, baseURL, proxyURL, machine := call.proto, call.baseURL, call.proxyURL, call.machine
	apiKey, model, sysPrompt, userPrompt, maxTokens := call.apiKey, call.model, call.sysPrompt, call.userPrompt, call.maxTokens
	endpoint, err := smallModelEndpointURL(baseURL, proto)
	if err != nil {
		return "", smallModelLocalRequestError(err, apiKey, proxyURL)
	}
	if strings.TrimSpace(model) == "" {
		return "", smallModelLocalRequestError(errors.New("模型名称不能为空"), apiKey, proxyURL)
	}
	if maxTokens <= 0 {
		maxTokens = smallModelDefaultMaxTokens
	}

	var payload any
	switch proto {
	case smallModelProtoOpenAIChat:
		if len(call.images) == 0 {
			payload = map[string]any{
				"model": model,
				"messages": []map[string]string{
					{"role": "system", "content": sysPrompt},
					{"role": "user", "content": userPrompt},
				},
				"max_tokens": maxTokens,
			}
		} else {
			parts := make([]map[string]any, 0, 1+len(call.images))
			parts = append(parts, map[string]any{"type": "text", "text": userPrompt})
			for _, img := range call.images {
				parts = append(parts, map[string]any{
					"type": "image_url",
					"image_url": map[string]string{
						"url": "data:" + img.mime + ";base64," + img.base64Data,
					},
				})
			}
			payload = map[string]any{
				"model": model,
				"messages": []map[string]any{
					{"role": "system", "content": sysPrompt},
					{"role": "user", "content": parts},
				},
				"max_tokens": maxTokens,
			}
		}
	case smallModelProtoOpenAIResponses:
		var input any = userPrompt
		if len(call.images) > 0 {
			parts := make([]map[string]any, 0, 1+len(call.images))
			parts = append(parts, map[string]any{"type": "input_text", "text": userPrompt})
			for _, img := range call.images {
				parts = append(parts, map[string]any{
					"type":      "input_image",
					"image_url": "data:" + img.mime + ";base64," + img.base64Data,
				})
			}
			input = []map[string]any{{"role": "user", "content": parts}}
		}
		responses := map[string]any{
			"model":             model,
			"instructions":      sysPrompt,
			"input":             input,
			"max_output_tokens": maxTokens,
		}
		if len(call.responseFormat) != 0 {
			responses["text"] = map[string]any{"format": call.responseFormat}
		}
		payload = responses
	case smallModelProtoAnthropicMessages:
		if len(call.images) == 0 {
			payload = map[string]any{
				"model":      model,
				"system":     sysPrompt,
				"messages":   []map[string]string{{"role": "user", "content": userPrompt}},
				"max_tokens": maxTokens,
			}
		} else {
			parts := make([]map[string]any, 0, 1+len(call.images))
			parts = append(parts, map[string]any{"type": "text", "text": userPrompt})
			for _, img := range call.images {
				parts = append(parts, map[string]any{
					"type": "image",
					"source": map[string]string{
						"type":       "base64",
						"media_type": img.mime,
						"data":       img.base64Data,
					},
				})
			}
			payload = map[string]any{
				"model":      model,
				"system":     sysPrompt,
				"messages":   []map[string]any{{"role": "user", "content": parts}},
				"max_tokens": maxTokens,
			}
		}
	default:
		return "", smallModelLocalRequestError(fmt.Errorf("不支持的协议类型 %q", proto), apiKey, proxyURL)
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", smallModelLocalRequestError(err, apiKey, proxyURL)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", smallModelLocalRequestError(err, apiKey, proxyURL)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if proto == smallModelProtoAnthropicMessages {
		req.Header.Set("anthropic-version", "2023-06-01")
		if apiKey != "" {
			req.Header.Set("x-api-key", apiKey)
		}
	} else if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	var resp *http.Response
	switch {
	case machine != "":
		if call.beforeSend != nil {
			if err := call.beforeSend(); err != nil {
				return "", err
			}
		}
		resp, err = sm.doNodeHTTPWithOpts(req, proxyURL, machine, smallModelNodeHTTPOpts{
			proto:            proto,
			localImagePaths:  call.localImagePaths,
			localImageBudget: call.localImageBudget,
			upstreamTimeout:  call.upstreamTimeout,
			sendOnce:         call.beforeSend != nil,
		})
	case call.beforeSend != nil:
		client, clientErr := sm.httpClientForProxy(proxyURL)
		if clientErr != nil {
			return "", smallModelLocalRequestError(clientErr, apiKey, proxyURL)
		}
		// A metered POST must not be replayed by redirects or transport retries.
		once := sendOnce(client, req)
		if err := call.beforeSend(); err != nil {
			return "", err
		}
		resp, err = once.Do(req)
	default:
		resp, err = sm.doHTTP(req, proxyURL, machine)
	}
	if err != nil {
		if errors.Is(err, errSmallModelLocalImageFallback) {
			return "", err
		}
		return "", smallModelTransportError(err, apiKey, proxyURL)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, smallModelMaxRespBytes))
	if err != nil {
		return "", smallModelTransportError(err, apiKey, proxyURL)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		upstream := &smallModelCallError{
			message: fmt.Sprintf("上游返回 HTTP %d", resp.StatusCode), httpStatus: resp.StatusCode,
		}
		upstream.retryAfter = smallModelErrorWait(resp.Header.Get("Retry-After"), raw, sm.now())
		snippet := smallModelErrorSnippet(raw, apiKey, proxyURL)
		if snippet != "" {
			upstream.message += ": " + snippet
		}
		// The OpenAI-style error envelope has an explicit model code. A bare
		// HTTP 404 does not distinguish an incorrect URL from a missing model.
		var details struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &details) == nil {
			if details.Error.Code == "model_not_found" {
				upstream.failure = smallModelCallModelNotFound
			}
			if call.responseDetails != nil {
				call.responseDetails.Reason = call.diagnosticText(details.Error.Code)
			}
		}
		if call.responseDetails != nil {
			call.responseDetails.Status = "http_error"
			call.responseDetails.Snippet = call.diagnosticText(string(raw))
		}
		return "", upstream
	}
	text, err := parseSmallModelReply(proto, raw, call.responseDetails)
	if call.responseDetails != nil {
		call.responseDetails.Status = call.diagnosticText(call.responseDetails.Status)
		call.responseDetails.Reason = call.diagnosticText(call.responseDetails.Reason)
		if err != nil && text == "" && call.responseDetails.Status == "" && call.responseDetails.Reason == "" {
			call.responseDetails.Snippet = call.diagnosticText(string(raw))
		} else {
			call.responseDetails.Snippet = call.diagnosticText(text)
		}
	}
	if err != nil {
		failure := smallModelCallInvalidReply
		if !json.Valid(raw) {
			failure = smallModelCallInvalidJSON
		}
		var cause error
		msg := err.Error()
		if errors.Is(err, errSmallModelTruncated) {
			failure = smallModelCallTruncated
			cause = err
			msg = strings.TrimPrefix(msg, errSmallModelTruncated.Error()+": ")
			logSmallModelTruncation(proto, model, maxTokens, err, raw)
		}
		return "", &smallModelCallError{message: scrubSmallModelSecrets(msg, apiKey, proxyURL), failure: failure, cause: cause}
	}
	return text, nil
}

// classifySSEPrefix inspects leading bytes of a response without a valid
// Content-Type header and returns:
//
//	+1: definitely SSE
//	-1: definitely not SSE
//	 0: ambiguous so far (partial UTF-8 BOM, whitespace, or incomplete SSE field prefix)
func classifySSEPrefix(prefix []byte) int {
	if len(prefix) > 0 && len(prefix) < 3 && bytes.HasPrefix([]byte{0xEF, 0xBB, 0xBF}, prefix) {
		return 0
	}
	s := bytes.TrimPrefix(prefix, []byte{0xEF, 0xBB, 0xBF})
	s = bytes.TrimLeft(s, " \t\r\n")
	if len(s) == 0 {
		return 0
	}
	if s[0] == '{' || s[0] == '[' {
		return -1
	}
	if s[0] == ':' {
		return 1
	}
	for _, kw := range [][]byte{[]byte("data:"), []byte("event:"), []byte("id:"), []byte("retry:")} {
		if bytes.HasPrefix(s, kw) {
			return 1
		}
		if len(s) < len(kw) && bytes.HasPrefix(kw, s) {
			return 0
		}
	}
	return -1
}

// sniffSSE performs bounded, first-chunk non-blocking SSE detection when a
// response lacks a parseable Content-Type header (for example, from an older
// remote node or non-standard proxy). It resolves as soon as the first read
// provides a decisive prefix rather than waiting for 256 bytes.
func sniffSSE(reader *bufio.Reader) (bool, error) {
	const maxSniff = 256
	need := 1
	for need <= maxSniff {
		if _, err := reader.Peek(need); err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
			return false, err
		}
		avail := reader.Buffered()
		if avail == 0 {
			return false, nil
		}
		buf, _ := reader.Peek(min(avail, maxSniff))
		switch classifySSEPrefix(buf) {
		case 1:
			return true, nil
		case -1:
			return false, nil
		}
		if avail >= maxSniff {
			return false, nil
		}
		if _, err := reader.Peek(avail + 1); errors.Is(err, io.EOF) {
			return false, nil
		} else if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			return false, err
		}
		need = avail + 1
	}
	return false, nil
}

// callProtocolStream invokes the small-model upstream with streaming enabled
// and delivers text deltas incrementally via onDelta. If onDelta returns a
// non-nil error (e.g. downstream SSE client disconnected) or ctx is cancelled,
// reading stops immediately.
func (sm *smallModelHost) callProtocolStream(ctx context.Context, call smallModelCall, onDelta func(string) error) (reply string, retErr error) {
	proto, baseURL, proxyURL, machine := call.proto, call.baseURL, call.proxyURL, call.machine
	apiKey, model, sysPrompt, userPrompt, maxTokens := call.apiKey, call.model, call.sysPrompt, call.userPrompt, call.maxTokens
	defer func() {
		if retErr == nil || errors.Is(retErr, context.Canceled) || errors.Is(retErr, context.DeadlineExceeded) {
			return
		}
		var callErr *smallModelCallError
		if errors.As(retErr, &callErr) {
			cp := *callErr
			cp.message = scrubSmallModelSecrets(cp.message, apiKey, proxyURL)
			retErr = &cp
			return
		}
		if errors.Is(retErr, errSmallModelTruncated) {
			msg := strings.TrimPrefix(retErr.Error(), errSmallModelTruncated.Error()+": ")
			retErr = fmt.Errorf("%w: %s", errSmallModelTruncated, scrubSmallModelSecrets(msg, apiKey, proxyURL))
			return
		}
		retErr = errors.New(scrubSmallModelSecrets(retErr.Error(), apiKey, proxyURL))
	}()
	endpoint, err := smallModelEndpointURL(baseURL, proto)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(model) == "" {
		return "", errors.New("模型名称不能为空")
	}
	if maxTokens <= 0 {
		maxTokens = smallModelDefaultMaxTokens
	}

	var payload map[string]any
	switch proto {
	case smallModelProtoOpenAIChat:
		payload = map[string]any{
			"model": model,
			"messages": []map[string]string{
				{"role": "system", "content": sysPrompt},
				{"role": "user", "content": userPrompt},
			},
			"max_tokens": maxTokens,
			"stream":     true,
		}
	case smallModelProtoOpenAIResponses:
		payload = map[string]any{
			"model":             model,
			"instructions":      sysPrompt,
			"input":             userPrompt,
			"max_output_tokens": maxTokens,
			"stream":            true,
		}
	case smallModelProtoAnthropicMessages:
		payload = map[string]any{
			"model":      model,
			"system":     sysPrompt,
			"messages":   []map[string]string{{"role": "user", "content": userPrompt}},
			"max_tokens": maxTokens,
			"stream":     true,
		}
	default:
		return "", fmt.Errorf("不支持的协议类型 %q", proto)
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", errors.New(scrubSmallModelSecrets(err.Error(), apiKey, proxyURL))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if proto == smallModelProtoAnthropicMessages {
		req.Header.Set("anthropic-version", "2023-06-01")
		if apiKey != "" {
			req.Header.Set("x-api-key", apiKey)
		}
	} else if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	var resp *http.Response
	if machine != "" {
		resp, err = sm.doNodeHTTPWithOpts(req, proxyURL, machine, smallModelNodeHTTPOpts{
			proto:            proto,
			localImagePaths:  call.localImagePaths,
			localImageBudget: call.localImageBudget,
			upstreamTimeout:  call.upstreamTimeout,
		})
	} else {
		resp, err = sm.doHTTP(req, proxyURL, machine)
	}
	if err != nil {
		if errors.Is(err, errSmallModelLocalImageFallback) {
			return "", err
		}
		return "", smallModelTransportError(err, apiKey, proxyURL)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, smallModelMaxRespBytes))
		upstream := &smallModelCallError{
			message: fmt.Sprintf("上游返回 HTTP %d", resp.StatusCode), httpStatus: resp.StatusCode,
		}
		upstream.retryAfter = smallModelErrorWait(resp.Header.Get("Retry-After"), raw, sm.now())
		snippet := smallModelErrorSnippet(raw, apiKey, proxyURL)
		if snippet != "" {
			upstream.message += ": " + snippet
		}
		var details struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &details) == nil && details.Error.Code == "model_not_found" {
			upstream.failure = smallModelCallModelNotFound
		}
		return "", upstream
	}

	reader := bufio.NewReaderSize(io.LimitReader(resp.Body, smallModelMaxRespBytes), 16*1024)
	rawCT := strings.TrimSpace(resp.Header.Get("Content-Type"))
	mediaType, _, parseErr := mime.ParseMediaType(rawCT)
	isSSE := parseErr == nil && strings.EqualFold(mediaType, "text/event-stream")
	if !isSSE && (rawCT == "" || parseErr != nil) {
		var sniffErr error
		isSSE, sniffErr = sniffSSE(reader)
		if sniffErr != nil {
			return "", smallModelTransportError(sniffErr, apiKey, proxyURL)
		}
	}
	if !isSSE {
		raw, rerr := io.ReadAll(reader)
		if rerr != nil {
			return "", smallModelTransportError(rerr, apiKey, proxyURL)
		}
		text, perr := parseSmallModelReply(proto, raw, call.responseDetails)
		if perr != nil {
			failure := smallModelCallInvalidReply
			var cause error
			msg := perr.Error()
			if errors.Is(perr, errSmallModelTruncated) {
				failure = smallModelCallTruncated
				cause = perr
				msg = strings.TrimPrefix(msg, errSmallModelTruncated.Error()+": ")
				logSmallModelTruncation(proto, model, maxTokens, perr, raw)
			}
			return "", &smallModelCallError{message: scrubSmallModelSecrets(msg, apiKey, proxyURL), failure: failure, cause: cause}
		}
		if text != "" && onDelta != nil {
			if werr := onDelta(text); werr != nil {
				return text, werr
			}
		}
		return text, nil
	}

	var full strings.Builder
	var eventName string
	var dataLines []string
	var completed bool
	var streamErr error
	var streamState smallModelStreamState

	dispatch := func() error {
		if len(dataLines) == 0 {
			eventName = ""
			return nil
		}
		data := strings.TrimSpace(strings.Join(dataLines, "\n"))
		evName := eventName
		eventName = ""
		dataLines = nil
		if data == "" {
			return nil
		}
		if data == "[DONE]" {
			if proto == smallModelProtoOpenAIChat {
				if err := streamState.finishError(proto); err != nil {
					logSmallModelTruncation(proto, model, maxTokens, err, nil)
					streamErr = err
					return streamErr
				}
				completed = true
			}
			return nil
		}
		delta, done, perr := parseSmallModelStreamEvent(proto, evName, []byte(data), &streamState)
		if delta != "" {
			full.WriteString(delta)
			if onDelta != nil {
				if werr := onDelta(delta); werr != nil {
					return werr
				}
			}
		}
		if perr != nil {
			failure := smallModelCallInvalidReply
			cause := error(nil)
			msg := perr.Error()
			if errors.Is(perr, errSmallModelTruncated) {
				failure = smallModelCallTruncated
				cause = perr
				msg = strings.TrimPrefix(msg, errSmallModelTruncated.Error()+": ")
				logSmallModelTruncation(proto, model, maxTokens, perr, nil)
			}
			streamErr = &smallModelCallError{
				message: scrubSmallModelSecrets(msg, apiKey, proxyURL),
				failure: failure,
				cause:   cause,
			}
			return streamErr
		}
		if done {
			completed = true
		}
		return nil
	}

	firstLine := true
	for {
		if ctx.Err() != nil {
			return full.String(), ctx.Err()
		}
		line, rerr := reader.ReadString('\n')
		if len(line) > 0 {
			trimmed := strings.TrimRight(line, "\r\n")
			if firstLine {
				trimmed = strings.TrimPrefix(trimmed, "\uFEFF")
				firstLine = false
			}
			if trimmed == "" {
				if err := dispatch(); err != nil {
					return full.String(), err
				}
				if completed {
					break
				}
			} else if strings.HasPrefix(trimmed, "event:") {
				eventName = strings.TrimSpace(strings.TrimPrefix(trimmed, "event:"))
			} else if strings.HasPrefix(trimmed, "data:") {
				dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(trimmed, "data:")))
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				if err := dispatch(); err != nil {
					return full.String(), err
				}
				break
			}
			return full.String(), smallModelTransportError(rerr, apiKey, proxyURL)
		}
	}
	if streamErr != nil {
		return full.String(), streamErr
	}
	if !completed {
		if err := streamState.finishError(proto); err != nil {
			logSmallModelTruncation(proto, model, maxTokens, err, nil)
			return full.String(), err
		}
		return full.String(), &smallModelCallError{message: "流式响应未收到结束信号（已中断）", failure: smallModelCallInvalidReply}
	}
	text := strings.TrimSpace(full.String())
	if text == "" {
		return "", &smallModelCallError{message: "流式响应未返回有效文本", failure: smallModelCallInvalidReply}
	}
	return text, nil
}

var errSmallModelTruncated = errors.New("model_response_truncated")

type smallModelTruncatedError struct {
	reason string
	msg    string
}

func (e *smallModelTruncatedError) Error() string {
	return errSmallModelTruncated.Error() + ": " + e.msg
}

func (e *smallModelTruncatedError) Unwrap() error { return errSmallModelTruncated }

// isSmallModelTruncatedError is the single shared check for truncated replies
// so failover, probes, provider alerts, and remote KB outcome queues all treat
// output-limit truncation consistently without blaming a healthy provider.
func isSmallModelTruncatedError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errSmallModelTruncated) {
		return true
	}
	var callErr *smallModelCallError
	return errors.As(err, &callErr) && callErr.failure == smallModelCallTruncated
}

func smallModelIsLengthFinishReason(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "length", "max_tokens", "max_output_tokens", "model_context_window_exceeded":
		return true
	default:
		return false
	}
}

func smallModelTruncationReason(err error) (string, bool) {
	var truncErr *smallModelTruncatedError
	if errors.As(err, &truncErr) {
		return truncErr.reason, true
	}
	return "", false
}

func smallModelIsLengthTruncation(err error) bool {
	reason, ok := smallModelTruncationReason(err)
	return ok && smallModelIsLengthFinishReason(reason)
}

func smallModelUsageLogSuffix(proto string, raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	var outTokens, reasoningTokens int
	switch proto {
	case smallModelProtoOpenAIChat:
		var u struct {
			Usage struct {
				CompletionTokens        int `json:"completion_tokens"`
				ReasoningTokens         int `json:"reasoning_tokens"`
				CompletionTokensDetails struct {
					ReasoningTokens int `json:"reasoning_tokens"`
				} `json:"completion_tokens_details"`
			} `json:"usage"`
		}
		if json.Unmarshal(raw, &u) == nil {
			outTokens = u.Usage.CompletionTokens
			reasoningTokens = cmp.Or(u.Usage.CompletionTokensDetails.ReasoningTokens, u.Usage.ReasoningTokens)
		}
	case smallModelProtoOpenAIResponses:
		var u struct {
			Usage struct {
				OutputTokens        int `json:"output_tokens"`
				OutputTokensDetails struct {
					ReasoningTokens int `json:"reasoning_tokens"`
				} `json:"output_tokens_details"`
			} `json:"usage"`
		}
		if json.Unmarshal(raw, &u) == nil {
			outTokens = u.Usage.OutputTokens
			reasoningTokens = u.Usage.OutputTokensDetails.ReasoningTokens
		}
	case smallModelProtoAnthropicMessages:
		var u struct {
			Usage struct {
				OutputTokens int `json:"output_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(raw, &u) == nil {
			outTokens = u.Usage.OutputTokens
		}
	}
	var b strings.Builder
	if outTokens > 0 {
		fmt.Fprintf(&b, ", output_tokens=%d", outTokens)
	}
	if reasoningTokens > 0 {
		fmt.Fprintf(&b, ", reasoning_tokens=%d", reasoningTokens)
	}
	return b.String()
}

func logSmallModelTruncation(proto, model string, maxTokens int, err error, raw []byte) {
	reason, _ := smallModelTruncationReason(err)
	if reason == "" {
		reason = "unknown"
	}
	log.Printf("small-model %s/%s: output truncated (reason=%s, max_tokens=%d%s)",
		proto, model, reason, maxTokens, smallModelUsageLogSuffix(proto, raw))
}

type smallModelStreamState struct {
	finishReason string
	stopReason   string
}

func smallModelTruncationErr(reason string) error {
	r := strings.ToLower(strings.TrimSpace(reason))
	switch r {
	case "length", "max_tokens", "max_output_tokens", "model_context_window_exceeded":
		return &smallModelTruncatedError{reason: r, msg: "生成未完成（达到长度上限被截断），请重试或缩短输入后继续"}
	case "content_filter", "refusal":
		return &smallModelTruncatedError{reason: r, msg: "生成未完成（内容触发安全策略被截断）"}
	case "incomplete", "cancelled", "canceled", "failed", "pause_turn", "tool_calls", "tool_use", "function_call":
		return &smallModelTruncatedError{reason: r, msg: fmt.Sprintf("生成未完成（模型异常中止：%s）", r)}
	default:
		return &smallModelTruncatedError{reason: r, msg: "生成未完成（模型异常中止）"}
	}
}

func (st *smallModelStreamState) finishError(proto string) error {
	switch proto {
	case smallModelProtoOpenAIChat:
		if st.finishReason != "" && st.finishReason != "stop" {
			truncErr := smallModelTruncationErr(st.finishReason)
			return &smallModelCallError{
				message: strings.TrimPrefix(truncErr.Error(), errSmallModelTruncated.Error()+": "),
				failure: smallModelCallTruncated,
				cause:   truncErr,
			}
		}
	case smallModelProtoAnthropicMessages:
		if st.stopReason != "" && st.stopReason != "end_turn" && st.stopReason != "stop_sequence" {
			truncErr := smallModelTruncationErr(st.stopReason)
			return &smallModelCallError{
				message: strings.TrimPrefix(truncErr.Error(), errSmallModelTruncated.Error()+": "),
				failure: smallModelCallTruncated,
				cause:   truncErr,
			}
		}
	}
	return nil
}

func parseSmallModelStreamEvent(proto, eventName string, raw []byte, state *smallModelStreamState) (delta string, done bool, err error) {
	if state == nil {
		state = &smallModelStreamState{}
	}
	switch proto {
	case smallModelProtoOpenAIChat:
		var ev struct {
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Delta        struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if json.Unmarshal(raw, &ev) != nil {
			return "", false, nil
		}
		if ev.Error != nil && strings.TrimSpace(ev.Error.Message) != "" {
			return "", false, errors.New(strings.TrimSpace(ev.Error.Message))
		}
		if len(ev.Choices) > 0 {
			ch := ev.Choices[0]
			reason := strings.TrimSpace(ch.FinishReason)
			if reason != "" {
				state.finishReason = reason
				if reason == "stop" {
					return ch.Delta.Content, true, nil
				}
				return ch.Delta.Content, false, smallModelTruncationErr(reason)
			}
			return ch.Delta.Content, false, nil
		}
	case smallModelProtoOpenAIResponses:
		var ev struct {
			Type  string `json:"type"`
			Delta string `json:"delta"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
			Response *struct {
				Status string `json:"status"`
				Error  *struct {
					Message string `json:"message"`
				} `json:"error"`
				IncompleteDetails *struct {
					Reason string `json:"reason"`
				} `json:"incomplete_details"`
			} `json:"response"`
		}
		if json.Unmarshal(raw, &ev) != nil {
			return "", false, nil
		}
		t := cmp.Or(ev.Type, eventName)
		switch t {
		case "response.output_text.delta":
			return ev.Delta, false, nil
		case "response.completed":
			if ev.Response != nil {
				if ev.Response.IncompleteDetails != nil && strings.TrimSpace(ev.Response.IncompleteDetails.Reason) != "" {
					return "", false, smallModelTruncationErr(strings.TrimSpace(ev.Response.IncompleteDetails.Reason))
				}
				if ev.Response.Status != "" && ev.Response.Status != "completed" {
					return "", false, smallModelTruncationErr(ev.Response.Status)
				}
			}
			return "", true, nil
		case "response.incomplete":
			reason := ""
			if ev.Response != nil && ev.Response.IncompleteDetails != nil {
				reason = strings.TrimSpace(ev.Response.IncompleteDetails.Reason)
			}
			if reason == "" {
				reason = "incomplete"
			}
			return "", false, smallModelTruncationErr(reason)
		case "response.failed", "error":
			msg := ""
			if ev.Error != nil {
				msg = ev.Error.Message
			}
			if msg == "" && ev.Response != nil && ev.Response.Error != nil {
				msg = ev.Response.Error.Message
			}
			return "", false, errors.New(cmp.Or(strings.TrimSpace(msg), "模型流式响应失败"))
		}
	case smallModelProtoAnthropicMessages:
		var ev struct {
			Type  string `json:"type"`
			Delta struct {
				Type       string `json:"type"`
				Text       string `json:"text"`
				StopReason string `json:"stop_reason"`
			} `json:"delta"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &ev) != nil {
			return "", false, nil
		}
		t := cmp.Or(ev.Type, eventName)
		switch t {
		case "content_block_delta":
			if ev.Delta.Type == "text_delta" {
				return ev.Delta.Text, false, nil
			}
		case "message_delta":
			if reason := strings.TrimSpace(ev.Delta.StopReason); reason != "" {
				state.stopReason = reason
			}
		case "message_stop":
			if state.stopReason != "" && state.stopReason != "end_turn" && state.stopReason != "stop_sequence" {
				return "", false, smallModelTruncationErr(state.stopReason)
			}
			return "", true, nil
		case "error":
			msg := ""
			if ev.Error != nil {
				msg = ev.Error.Message
			}
			return "", false, errors.New(cmp.Or(strings.TrimSpace(msg), "Anthropic 流式响应失败"))
		}
	}
	return "", false, nil
}

func parseSmallModelReply(proto string, raw []byte, details *smallModelResponseDetails) (string, error) {
	switch proto {
	case smallModelProtoOpenAIChat:
		var out struct {
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Message      struct {
					Content json.RawMessage `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return "", fmt.Errorf("解析 OpenAI Chat 响应失败: %v", err)
		}
		if len(out.Choices) == 0 {
			return "", errors.New("OpenAI Chat 响应缺少 choices")
		}
		var text string
		contentOK := false
		var s string
		if len(out.Choices[0].Message.Content) > 0 && json.Unmarshal(out.Choices[0].Message.Content, &s) == nil {
			text = strings.TrimSpace(s)
			contentOK = true
		} else {
			var parts []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			if len(out.Choices[0].Message.Content) > 0 && json.Unmarshal(out.Choices[0].Message.Content, &parts) == nil {
				var b strings.Builder
				for _, part := range parts {
					if part.Text != "" {
						b.WriteString(part.Text)
					}
				}
				text = strings.TrimSpace(b.String())
				contentOK = true
			}
		}
		finishReason := strings.ToLower(strings.TrimSpace(out.Choices[0].FinishReason))
		if smallModelIsLengthFinishReason(finishReason) || finishReason == "content_filter" || finishReason == "refusal" {
			if details != nil {
				details.Status = "incomplete"
				details.Reason = clip(finishReason, smallModelDiagnosticLimit)
			}
			return text, smallModelTruncationErr(finishReason)
		}
		if !contentOK {
			return "", errors.New("OpenAI Chat 响应 content 格式不支持")
		}
		return text, nil

	case smallModelProtoOpenAIResponses:
		return parseSmallModelResponses(raw, details)

	case smallModelProtoAnthropicMessages:
		var out struct {
			StopReason string `json:"stop_reason"`
			Content    []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return "", fmt.Errorf("解析 Anthropic Messages 响应失败: %v", err)
		}
		var b strings.Builder
		for _, c := range out.Content {
			if c.Type == "text" && c.Text != "" {
				if b.Len() > 0 {
					b.WriteByte('\n')
				}
				b.WriteString(c.Text)
			}
		}
		text := strings.TrimSpace(b.String())
		stopReason := strings.ToLower(strings.TrimSpace(out.StopReason))
		if smallModelIsLengthFinishReason(stopReason) || stopReason == "refusal" {
			if details != nil {
				details.Status = "incomplete"
				details.Reason = clip(stopReason, smallModelDiagnosticLimit)
			}
			return text, smallModelTruncationErr(stopReason)
		}
		if text == "" {
			return "", errors.New("Anthropic Messages 响应缺少 text 内容")
		}
		return text, nil
	default:
		return "", fmt.Errorf("不支持的协议类型 %q", proto)
	}
}

func (sm *smallModelHost) fetchModels(ctx context.Context, spec SmallModelTestSpec) ([]string, error) {
	proto, baseURL, apiKey := strings.TrimSpace(spec.Protocol), strings.TrimSpace(spec.BaseURL), strings.TrimSpace(spec.APIKey)
	var proxyURL string
	hasProxyOverride := spec.ProxyURL != nil
	if hasProxyOverride {
		proxyURL = strings.TrimSpace(*spec.ProxyURL)
	}
	if spec.ProviderID != "" {
		if p, savedKey, ok := sm.providerWithSecret(spec.ProviderID); ok {
			if proto == "" {
				proto = p.Protocol
			}
			if baseURL == "" {
				baseURL = p.BaseURL
			}
			if apiKey == "" {
				apiKey = savedKey
			}
			if !hasProxyOverride {
				proxyURL = p.ProxyURL
			}
		}
	}
	if proto == "" {
		proto = smallModelProtoOpenAIChat
	}
	if !validSmallModelProtocol(proto) {
		return nil, fmt.Errorf("不支持的协议类型 %q", proto)
	}
	modelsURL, err := smallModelModelsURL(baseURL)
	if err != nil {
		return nil, err
	}
	machine := sm.specMachine(spec)
	fctx, cancel := context.WithTimeout(ctx, smallModelFetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(fctx, http.MethodGet, modelsURL, nil)
	if err != nil {
		return nil, errors.New(scrubSmallModelSecrets(err.Error(), apiKey, proxyURL))
	}
	req.Header.Set("Accept", "application/json")
	if proto == smallModelProtoAnthropicMessages {
		req.Header.Set("anthropic-version", "2023-06-01")
		if apiKey != "" {
			req.Header.Set("x-api-key", apiKey)
		}
	} else if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	resp, err := sm.doHTTP(req, proxyURL, machine)
	if err != nil {
		return nil, errors.New(scrubSmallModelSecrets(err.Error(), apiKey, proxyURL))
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, smallModelMaxRespBytes))
	if err != nil {
		return nil, errors.New(scrubSmallModelSecrets(err.Error(), apiKey, proxyURL))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := strings.TrimSpace(clip(scrubSmallModelSecrets(string(raw), apiKey, proxyURL), 240))
		return nil, fmt.Errorf("拉取模型列表失败（HTTP %d）: %s", resp.StatusCode, snippet)
	}
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		Models []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("解析模型列表失败: %v", err)
	}
	var ids []string
	for _, item := range payload.Data {
		if id := strings.TrimSpace(item.ID); id != "" {
			ids = append(ids, id)
		}
	}
	for _, item := range payload.Models {
		id := strings.TrimSpace(item.ID)
		if id == "" {
			id = strings.TrimSpace(item.Name)
		}
		if id != "" {
			ids = append(ids, id)
		}
	}
	ids = cleanModelList(ids)
	sort.Strings(ids)
	return ids, nil
}

func (sm *smallModelHost) testConnection(ctx context.Context, spec SmallModelTestSpec) SmallModelTestResult {
	proto, baseURL, model, apiKey := strings.TrimSpace(spec.Protocol), strings.TrimSpace(spec.BaseURL), strings.TrimSpace(spec.Model), strings.TrimSpace(spec.APIKey)
	var proxyURL string
	hasProxyOverride := spec.ProxyURL != nil
	if hasProxyOverride {
		proxyURL = strings.TrimSpace(*spec.ProxyURL)
	}
	if spec.ProviderID != "" {
		if p, savedKey, ok := sm.providerWithSecret(spec.ProviderID); ok {
			if proto == "" {
				proto = p.Protocol
			}
			if baseURL == "" {
				baseURL = p.BaseURL
			}
			if model == "" {
				model = p.DefaultModel
				if model == "" && len(p.Models) > 0 {
					model = p.Models[0]
				}
			}
			if apiKey == "" {
				apiKey = savedKey
			}
			if !hasProxyOverride {
				proxyURL = p.ProxyURL
			}
		}
	}
	res := SmallModelTestResult{Protocol: proto, Model: model}
	if !validSmallModelProtocol(proto) {
		res.Error = fmt.Sprintf("不支持的协议类型 %q", proto)
		return res
	}
	if model == "" {
		res.Error = "请先填写或选择一个模型名再测试连通性"
		return res
	}
	machine := sm.specMachine(spec)
	tctx, cancel := context.WithTimeout(ctx, smallModelTestTimeout)
	defer cancel()
	start := time.Now()
	reply, err := sm.callProtocol(tctx, smallModelCall{
		proto: proto, baseURL: baseURL, proxyURL: proxyURL, machine: machine,
		apiKey: apiKey, model: model, sysPrompt: "You are a connectivity check endpoint. Reply with exactly: OK",
		userPrompt: "ping", maxTokens: smallModelDefaultMaxTokens,
	})
	res.LatencyMs = time.Since(start).Milliseconds()
	if err != nil {
		res.Error = scrubSmallModelSecrets(err.Error(), apiKey, proxyURL)
		return res
	}
	res.OK = true
	res.Reply = clip(oneLine(reply), 80)
	return res
}
