package duomu

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func probeRouterNativeInference(ctx context.Context, endpoint string, headers http.Header, payload map[string]any, protocol string, now time.Time) routerQuotaProbe {
	fail := func(reason string) routerQuotaProbe { return routerQuotaProbe{Status: probeError, Reason: reason} }
	body, err := json.Marshal(payload)
	if err != nil {
		return fail("无法构造额度试探")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fail("无法构造额度试探")
	}
	req.Header = headers.Clone()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	client := subUsageHTTPClient(routerProbeTimeout)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return fail("额度试探超时或网络不可达")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return fail("无法读取额度试探结果")
	}
	if resp.StatusCode >= http.StatusBadRequest {
		if resp.StatusCode == http.StatusBadRequest && (bytes.Contains(raw, []byte("max_output_tokens")) || bytes.Contains(raw, []byte("max_tokens"))) {
			return fail("该提供方不接受单 token 额度试探")
		}
		detail := "HTTP " + strconv.Itoa(resp.StatusCode) + " " + string(bytes.TrimSpace(raw))
		return routerQuotaProbeResult("", "", detail, errors.New("inference rejected"), now)
	}
	if resp.StatusCode != http.StatusOK {
		return fail("试探服务返回了非预期的响应")
	}
	if protocol == smallModelProtoOpenAIResponses && strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		if routerProbeResponsesStream(raw) {
			return routerQuotaProbe{Status: probeHealthy}
		}
		if classifyRouterQuotaError(string(raw)) != quotaNone {
			return routerQuotaProbeResult("", "", string(raw), errors.New("inference rejected"), now)
		}
		return fail("模型未返回有效响应")
	}
	if routerProbeResponseHasText(protocol, raw) {
		return routerQuotaProbe{Status: probeHealthy}
	}
	return fail("模型未返回有效响应")
}

func routerProbeResponseHasText(protocol string, raw []byte) bool {
	details := &smallModelResponseDetails{}
	reply, err := parseSmallModelReply(protocol, raw, details)
	return strings.TrimSpace(reply) != "" && (err == nil || smallModelIsLengthTruncation(err) || (details.Status == "incomplete" && details.Reason == "max_output_tokens"))
}

func routerProbeResponsesStream(raw []byte) bool {
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	text := false
	complete := false
	for scanner.Scan() {
		data, ok := bytes.CutPrefix(scanner.Bytes(), []byte("data:"))
		if !ok {
			continue
		}
		var event struct {
			Type     string          `json:"type"`
			Delta    string          `json:"delta"`
			Response json.RawMessage `json:"response"`
		}
		if err := json.Unmarshal(bytes.TrimSpace(data), &event); err != nil {
			continue
		}
		switch event.Type {
		case "response.output_text.delta":
			text = text || strings.TrimSpace(event.Delta) != ""
		case "response.completed":
			complete = true
			text = text || routerProbeResponseHasText(smallModelProtoOpenAIResponses, event.Response)
		case "response.incomplete":
			return routerProbeResponseHasText(smallModelProtoOpenAIResponses, event.Response)
		case "error", "response.failed":
			return false
		}
	}
	return scanner.Err() == nil && complete && text
}
